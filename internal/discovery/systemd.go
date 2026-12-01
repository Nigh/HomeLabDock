package discovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxSystemdOutput       = 1 << 20
	maxSystemdMetricSample = 32
	systemdMetricWorkers   = 8
)

type Systemd struct {
	includeSystem, includeUser   bool
	systemSnapshot, userSnapshot string
	metricsAt                    [2]int
	previousCPU                  map[string]systemdCPUObservation
	restartCounts                map[string]uint64
}

type systemdCPUObservation struct {
	usageNS uint64
	at      time.Time
}

func NewSystemd(includeSystem, includeUser bool) *Systemd {
	return &Systemd{includeSystem: includeSystem, includeUser: includeUser}
}

func NewSystemdWithUserSnapshot(includeSystem, includeUser bool, snapshot string) *Systemd {
	systemd := NewSystemd(includeSystem, includeUser)
	systemd.userSnapshot = snapshot
	return systemd
}

func NewSystemdWithSnapshots(includeSystem, includeUser bool, systemSnapshot, userSnapshot string) *Systemd {
	systemd := NewSystemdWithUserSnapshot(includeSystem, includeUser, userSnapshot)
	systemd.systemSnapshot = systemSnapshot
	return systemd
}

func (s *Systemd) Collect(ctx context.Context) (Snapshot, error) {
	at := time.Now().UTC()
	snapshot := Snapshot{CollectedAt: at, CollectorStatus: "ok", Services: make([]Service, 0)}
	var failures []string
	for _, user := range []bool{false, true} {
		if !user && !s.includeSystem || user && !s.includeUser {
			continue
		}
		if !user && s.systemSnapshot != "" {
			continue
		}
		services, err := collectSystemdManager(ctx, at, user)
		if err != nil {
			failures = append(failures, err.Error())
		}
		metrics, truncated, metricErr := s.collectSystemdMetrics(ctx, services, user, at)
		snapshot.Services = append(snapshot.Services, services...)
		snapshot.ServiceMetrics = append(snapshot.ServiceMetrics, metrics...)
		snapshot.MetricsTruncated = snapshot.MetricsTruncated || truncated
		if metricErr != nil {
			failures = append(failures, metricErr.Error())
		}
	}
	if s.systemSnapshot != "" {
		hostSnapshot, err := readSystemdHostSnapshot(s.systemSnapshot, at)
		if err != nil {
			failures = append(failures, err.Error())
		} else {
			services, metrics, err := s.normalizeHostSnapshot(hostSnapshot)
			if err != nil {
				failures = append(failures, err.Error())
			} else {
				services, metrics, truncated := limitSystemdBatch(services, metrics, 2048-len(snapshot.Services))
				if truncated {
					failures = append(failures, "combined systemd observations exceed 2048 services")
				}
				snapshot.Services = append(snapshot.Services, services...)
				snapshot.ServiceMetrics = append(snapshot.ServiceMetrics, metrics...)
				snapshot.MetricsTruncated = snapshot.MetricsTruncated || hostSnapshot.MetricsTruncated || truncated
			}
		}
	}
	if s.userSnapshot != "" {
		userSnapshot, err := readSystemdUserSnapshot(s.userSnapshot, at)
		if err != nil {
			failures = append(failures, err.Error())
		} else {
			services, metrics, err := s.normalizeUserSnapshot(userSnapshot)
			services, metrics, truncated := limitSystemdBatch(services, metrics, 2048-len(snapshot.Services))
			if truncated {
				err = errors.New("combined systemd observations exceed 2048 services")
			}
			snapshot.Services = append(snapshot.Services, services...)
			snapshot.ServiceMetrics = append(snapshot.ServiceMetrics, metrics...)
			snapshot.MetricsTruncated = snapshot.MetricsTruncated || userSnapshot.MetricsTruncated || truncated
			if err != nil {
				failures = append(failures, err.Error())
			}
		}
	}
	if len(failures) != 0 {
		snapshot.CollectorStatus = "error"
		snapshot.CollectorError = truncateSystemdError(strings.Join(failures, "; "), 256)
		return snapshot, errors.New(snapshot.CollectorError)
	}
	return snapshot, nil
}

func limitSystemdBatch(services []Service, metrics []ServiceMetric, remaining int) ([]Service, []ServiceMetric, bool) {
	if len(services) <= remaining {
		return services, metrics, false
	}
	if remaining < 0 {
		remaining = 0
	}
	services = services[:remaining]
	accepted := make(map[string]bool, len(services))
	for _, service := range services {
		accepted[service.ID] = true
	}
	filtered := metrics[:0]
	for _, metric := range metrics {
		if accepted[metric.ServiceID] {
			filtered = append(filtered, metric)
		}
	}
	return services, filtered, true
}

const maxSystemdUserSnapshot = 4 << 20
const maxSystemdHostSnapshot = 4 << 20

type systemdHostSnapshot struct {
	SchemaVersion    int                 `json:"schema_version"`
	CollectedAt      time.Time           `json:"collected_at"`
	Units            string              `json:"units"`
	UnitFiles        string              `json:"unit_files"`
	Metrics          []systemdHostMetric `json:"metrics"`
	MetricsTruncated bool                `json:"metrics_truncated,omitempty"`
}

type systemdHostMetric struct {
	Unit          string  `json:"unit"`
	RestartCount  *uint64 `json:"restart_count"`
	CPUUsageNSec  *uint64 `json:"cpu_usage_nsec"`
	MemoryCurrent *uint64 `json:"memory_current"`
}

func readSystemdHostSnapshot(path string, now time.Time) (systemdHostSnapshot, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSystemdHostSnapshot {
		return systemdHostSnapshot{}, errors.New("systemd host snapshot is missing, not a regular file, or exceeds 4 MiB")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return systemdHostSnapshot{}, fmt.Errorf("read systemd host snapshot: %w", err)
	}
	var snapshot systemdHostSnapshot
	if err = json.Unmarshal(data, &snapshot); err != nil || snapshot.SchemaVersion != 1 || snapshot.CollectedAt.IsZero() {
		return systemdHostSnapshot{}, errors.New("systemd host snapshot has an unsupported or invalid schema")
	}
	if snapshot.CollectedAt.After(now.Add(time.Minute)) || now.Sub(snapshot.CollectedAt) > 3*time.Minute {
		return systemdHostSnapshot{}, errors.New("systemd host snapshot is stale")
	}
	return snapshot, nil
}

func (s *Systemd) normalizeHostSnapshot(snapshot systemdHostSnapshot) ([]Service, []ServiceMetric, error) {
	if len(snapshot.Metrics) > maxSystemdMetricSample {
		return nil, nil, errors.New("systemd host snapshot exceeds metric sample limit")
	}
	services, err := normalizeSystemd([]byte(snapshot.Units), snapshot.CollectedAt, false)
	if err != nil {
		return nil, nil, fmt.Errorf("systemd host snapshot unit list is invalid: %w", err)
	}
	fileStates, err := normalizeSystemdUnitFiles([]byte(snapshot.UnitFiles))
	if err != nil {
		return nil, nil, fmt.Errorf("systemd host snapshot unit-file list is invalid: %w", err)
	}
	serviceByUnit := make(map[string]int, len(services))
	for i := range services {
		services[i].UnitFileState = fileStates[services[i].RuntimeID]
		serviceByUnit[services[i].RuntimeID] = i
	}
	if s.previousCPU == nil {
		s.previousCPU = make(map[string]systemdCPUObservation)
	}
	seenMetrics := make(map[string]bool, len(snapshot.Metrics))
	runningIDs := make(map[string]bool, len(services))
	for _, service := range services {
		if service.State == "running" {
			runningIDs["systemd-host-snapshot:"+service.ID] = true
		}
	}
	metrics := make([]ServiceMetric, 0, len(snapshot.Metrics))
	for _, sample := range snapshot.Metrics {
		index, exists := serviceByUnit[sample.Unit]
		if !safeSystemdUnit(sample.Unit) || !exists || seenMetrics[sample.Unit] || sample.RestartCount != nil && *sample.RestartCount > 1<<63-1 || sample.MemoryCurrent != nil && *sample.MemoryCurrent > 1<<63-1 {
			return nil, nil, errors.New("systemd host snapshot contains invalid or unknown metric metadata")
		}
		seenMetrics[sample.Unit] = true
		service := &services[index]
		if sample.RestartCount != nil {
			count := *sample.RestartCount
			service.RestartCount = &count
		}
		if service.State != "running" {
			continue
		}
		metric := ServiceMetric{ServiceID: service.ID, CollectedAt: snapshot.CollectedAt}
		valid := false
		if sample.MemoryCurrent != nil {
			metric.MemoryUsedBytes = *sample.MemoryCurrent
			valid = true
		}
		cpuKey := "systemd-host-snapshot:" + service.ID
		if sample.CPUUsageNSec != nil {
			if previous, exists := s.previousCPU[cpuKey]; exists && *sample.CPUUsageNSec >= previous.usageNS && snapshot.CollectedAt.After(previous.at) {
				cpu := float64(*sample.CPUUsageNSec-previous.usageNS) * 100 / float64(snapshot.CollectedAt.Sub(previous.at).Nanoseconds())
				if cpu <= 10000 {
					metric.CPUPercent = &cpu
					valid = true
				}
			}
			s.previousCPU[cpuKey] = systemdCPUObservation{usageNS: *sample.CPUUsageNSec, at: snapshot.CollectedAt}
		}
		if valid {
			metrics = append(metrics, metric)
		}
	}
	for key := range s.previousCPU {
		if strings.HasPrefix(key, "systemd-host-snapshot:") && !runningIDs[key] {
			delete(s.previousCPU, key)
		}
	}
	return services, metrics, nil
}

type systemdUserSnapshot struct {
	SchemaVersion    int                     `json:"schema_version"`
	CollectedAt      time.Time               `json:"collected_at"`
	Users            []systemdSnapshotUser   `json:"users"`
	Metrics          []systemdSnapshotMetric `json:"metrics"`
	MetricsTruncated bool                    `json:"metrics_truncated,omitempty"`
}

type systemdSnapshotUser struct {
	Name      string `json:"name"`
	Units     string `json:"units"`
	UnitFiles string `json:"unit_files"`
}

type systemdSnapshotMetric struct {
	User          string  `json:"user"`
	Unit          string  `json:"unit"`
	RestartCount  *uint64 `json:"restart_count"`
	CPUUsageNSec  *uint64 `json:"cpu_usage_nsec"`
	MemoryCurrent *uint64 `json:"memory_current"`
}

func readSystemdUserSnapshot(path string, now time.Time) (systemdUserSnapshot, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSystemdUserSnapshot {
		return systemdUserSnapshot{}, errors.New("systemd user snapshot is missing, not a regular file, or exceeds 4 MiB")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return systemdUserSnapshot{}, fmt.Errorf("read systemd user snapshot: %w", err)
	}
	var snapshot systemdUserSnapshot
	if err = json.Unmarshal(data, &snapshot); err != nil || snapshot.SchemaVersion != 1 || snapshot.CollectedAt.IsZero() {
		return systemdUserSnapshot{}, errors.New("systemd user snapshot has an unsupported or invalid schema")
	}
	if snapshot.CollectedAt.After(now.Add(time.Minute)) || now.Sub(snapshot.CollectedAt) > 3*time.Minute {
		return systemdUserSnapshot{}, errors.New("systemd user snapshot is stale")
	}
	return snapshot, nil
}

func (s *Systemd) normalizeUserSnapshot(snapshot systemdUserSnapshot) ([]Service, []ServiceMetric, error) {
	if len(snapshot.Users) == 0 || len(snapshot.Users) > 32 || len(snapshot.Metrics) > maxSystemdMetricSample {
		return nil, nil, errors.New("systemd user snapshot exceeds user or metric limits")
	}
	services := make([]Service, 0)
	metrics := make([]ServiceMetric, 0)
	seenUsers := make(map[string]bool)
	seenUnits := make(map[string]bool)
	currentCPU := make(map[string]bool)
	metricByUnit := make(map[string]systemdSnapshotMetric, len(snapshot.Metrics))
	for _, metric := range snapshot.Metrics {
		if !safeSystemdUser(metric.User) || !safeSystemdUnit(metric.Unit) || metric.RestartCount != nil && *metric.RestartCount > 1<<63-1 || metric.MemoryCurrent != nil && *metric.MemoryCurrent > 1<<63-1 {
			return nil, nil, errors.New("systemd user snapshot contains invalid resource metadata")
		}
		key := "user:" + metric.User + ":" + metric.Unit
		if _, exists := metricByUnit[key]; exists {
			return nil, nil, errors.New("systemd user snapshot contains duplicate resource metadata")
		}
		metricByUnit[key] = metric
	}
	if s.previousCPU == nil {
		s.previousCPU = make(map[string]systemdCPUObservation)
	}
	if s.restartCounts == nil {
		s.restartCounts = make(map[string]uint64)
	}
	for _, user := range snapshot.Users {
		if !safeSystemdUser(user.Name) || seenUsers[user.Name] || len(user.Units) > maxSystemdOutput || len(user.UnitFiles) > maxSystemdOutput {
			return services, metrics, errors.New("systemd user snapshot contains an invalid user or exceeds 2048 services")
		}
		seenUsers[user.Name] = true
		batch, err := normalizeSystemd([]byte(user.Units), snapshot.CollectedAt, true)
		if err != nil {
			return services, metrics, fmt.Errorf("systemd user snapshot unit list is invalid: %w", err)
		}
		fileStates, err := normalizeSystemdUnitFiles([]byte(user.UnitFiles))
		if err != nil {
			return services, metrics, fmt.Errorf("systemd user snapshot unit-file list is invalid: %w", err)
		}
		if len(batch) > 2048-len(services) {
			return services, metrics, errors.New("systemd user snapshot exceeds 2048 services")
		}
		for _, service := range batch {
			unitName := strings.TrimPrefix(service.RuntimeID, "user:")
			identity := "user:" + user.Name + ":" + unitName
			if seenUnits[identity] {
				return services, metrics, errors.New("systemd user snapshot contains duplicate services")
			}
			seenUnits[identity] = true
			service.ID = systemdID(identity)
			service.Name = "user/" + user.Name + "/" + unitName
			service.RuntimeID = identity
			service.UnitFileState = fileStates[unitName]
			service.ObservedAt = snapshot.CollectedAt
			services = append(services, service)
			unitMetric, hasMetric := metricByUnit[identity]
			metric := ServiceMetric{ServiceID: service.ID, CollectedAt: snapshot.CollectedAt}
			valid := false
			if hasMetric && unitMetric.RestartCount != nil {
				count := *unitMetric.RestartCount
				service.RestartCount = &count
				services[len(services)-1].RestartCount = &count
			}
			if hasMetric && unitMetric.MemoryCurrent != nil {
				metric.MemoryUsedBytes = *unitMetric.MemoryCurrent
				valid = true
			}
			cpuKey := "systemd-user-snapshot:" + identity
			currentCPU[cpuKey] = true
			if hasMetric && unitMetric.CPUUsageNSec != nil {
				if previous, exists := s.previousCPU[cpuKey]; exists && *unitMetric.CPUUsageNSec >= previous.usageNS && snapshot.CollectedAt.After(previous.at) {
					cpu := float64(*unitMetric.CPUUsageNSec-previous.usageNS) * 100 / float64(snapshot.CollectedAt.Sub(previous.at).Nanoseconds())
					if cpu <= 10000 {
						metric.CPUPercent = &cpu
						valid = true
					}
				}
				s.previousCPU[cpuKey] = systemdCPUObservation{usageNS: *unitMetric.CPUUsageNSec, at: snapshot.CollectedAt}
			}
			if service.State == "running" && valid && len(metrics) < maxSystemdMetricSample {
				metrics = append(metrics, metric)
			}
		}
	}
	for key := range metricByUnit {
		if !seenUnits[key] {
			return services, metrics, errors.New("systemd user snapshot contains metrics for an unknown service")
		}
	}
	for key := range s.previousCPU {
		if strings.HasPrefix(key, "systemd-user-snapshot:") && !currentCPU[key] {
			delete(s.previousCPU, key)
		}
	}
	return services, metrics, nil
}

func safeSystemdUser(name string) bool {
	if name == "" || len(name) > 32 || name[0] == '-' {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_.-", r)) {
			return false
		}
	}
	return true
}

func (s *Systemd) collectSystemdMetrics(ctx context.Context, services []Service, user bool, at time.Time) ([]ServiceMetric, bool, error) {
	candidates := make([]Service, 0, len(services))
	for _, service := range services {
		if service.Runtime == "systemd" {
			candidates = append(candidates, service)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	if len(candidates) == 0 {
		return nil, false, nil
	}
	truncated := len(candidates) > maxSystemdMetricSample
	selected := candidates
	cursor := 0
	if user {
		cursor = 1
	}
	if truncated {
		start := s.metricsAt[cursor] % len(candidates)
		s.metricsAt[cursor] = (start + maxSystemdMetricSample) % len(candidates)
		selected = make([]Service, maxSystemdMetricSample)
		for i := range selected {
			selected[i] = candidates[(start+i)%len(candidates)]
		}
	} else {
		s.metricsAt[cursor] = 0
	}
	type result struct {
		service Service
		values  map[string]string
		err     error
	}
	jobs := make(chan Service)
	results := make(chan result, len(selected))
	workers := min(systemdMetricWorkers, len(selected))
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for service := range jobs {
				values, err := systemctlServiceMetrics(ctx, user, strings.TrimPrefix(service.RuntimeID, "user:"))
				results <- result{service: service, values: values, err: err}
			}
		}()
	}
feedJobs:
	for _, service := range selected {
		select {
		case jobs <- service:
		case <-ctx.Done():
			break feedJobs
		}
	}
	close(jobs)
	wg.Wait()
	close(results)
	if s.previousCPU == nil {
		s.previousCPU = make(map[string]systemdCPUObservation)
	}
	if s.restartCounts == nil {
		s.restartCounts = make(map[string]uint64)
	}
	scopePrefix := "systemd:"
	if user {
		scopePrefix = "systemd-user:"
	}
	currentIDs := make(map[string]bool, len(services))
	runningIDs := make(map[string]bool, len(candidates))
	for _, service := range services {
		if service.Runtime == "systemd" {
			currentIDs[scopePrefix+service.ID] = true
			if service.State == "running" {
				runningIDs[scopePrefix+service.ID] = true
			}
		}
	}
	metrics := make([]ServiceMetric, 0, len(selected))
	failures := 0
	for result := range results {
		if result.err != nil {
			failures++
			continue
		}
		serviceIndex := -1
		for i := range services {
			if services[i].ID == result.service.ID {
				serviceIndex = i
				break
			}
		}
		if serviceIndex < 0 {
			continue
		}
		if count, ok := parseSystemdCounter(result.values["NRestarts"]); ok {
			s.restartCounts[scopePrefix+result.service.ID] = count
		}
		if count, ok := s.restartCounts[scopePrefix+result.service.ID]; ok {
			serviceCount := count
			services[serviceIndex].RestartCount = &serviceCount
		}
		if result.service.State != "running" {
			continue
		}
		metric := ServiceMetric{ServiceID: result.service.ID, CollectedAt: at}
		valid := false
		if memory, ok := parseSystemdCounter(result.values["MemoryCurrent"]); ok && memory <= 1<<63-1 {
			metric.MemoryUsedBytes = memory
			valid = true
		}
		cpuKey := scopePrefix + result.service.ID
		if usage, ok := parseSystemdCounter(result.values["CPUUsageNSec"]); ok {
			if previous, exists := s.previousCPU[cpuKey]; exists && usage >= previous.usageNS && at.After(previous.at) {
				cpu := float64(usage-previous.usageNS) * 100 / float64(at.Sub(previous.at).Nanoseconds())
				if cpu <= 10000 {
					metric.CPUPercent = &cpu
					valid = true
				}
			}
			s.previousCPU[cpuKey] = systemdCPUObservation{usageNS: usage, at: at}
		}
		if valid {
			metrics = append(metrics, metric)
		}
	}
	for i := range services {
		if services[i].Runtime == "systemd" {
			if count, ok := s.restartCounts[scopePrefix+services[i].ID]; ok {
				serviceCount := count
				services[i].RestartCount = &serviceCount
			}
		}
	}
	for key := range s.previousCPU {
		if strings.HasPrefix(key, scopePrefix) && !runningIDs[key] {
			delete(s.previousCPU, key)
		}
	}
	for key := range s.restartCounts {
		if strings.HasPrefix(key, scopePrefix) && !currentIDs[key] {
			delete(s.restartCounts, key)
		}
	}
	if ctx.Err() != nil {
		return metrics, truncated, ctx.Err()
	}
	if failures > 0 {
		return metrics, truncated, fmt.Errorf("systemd metrics unavailable for %d services", failures)
	}
	return metrics, truncated, nil
}

func systemctlServiceMetrics(ctx context.Context, user bool, unit string) (map[string]string, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args := []string{"show", "--no-pager", "--property=CPUUsageNSec,MemoryCurrent,NRestarts", "--", unit}
	if user {
		args = append([]string{"--user"}, args...)
	}
	cmd := exec.CommandContext(queryCtx, "systemctl", args...)
	var stdout, stderr cappedBuffer
	stdout.limit, stderr.limit = 16<<10, 2048
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if queryCtx.Err() != nil {
			return nil, queryCtx.Err()
		}
		return nil, fmt.Errorf("systemd metrics query failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	values := make(map[string]string, 3)
	for _, line := range bytes.Split(stdout.Bytes(), []byte{'\n'}) {
		key, value, ok := strings.Cut(string(line), "=")
		if ok && (key == "CPUUsageNSec" || key == "MemoryCurrent" || key == "NRestarts") {
			values[key] = value
		}
	}
	return values, nil
}

func parseSystemdCounter(value string) (uint64, bool) {
	if value == "" || value == "infinity" {
		return 0, false
	}
	parsed, err := strconv.ParseUint(value, 10, 64)
	return parsed, err == nil
}

func collectSystemdManager(ctx context.Context, at time.Time, user bool) ([]Service, error) {
	units, err := runSystemctl(ctx, user, "list-units", "--all", "--type=service", "--no-legend", "--no-pager", "--plain", "--full")
	if err != nil {
		return nil, fmt.Errorf("systemd %s service listing failed: %w", systemdScope(user), err)
	}
	services, err := normalizeSystemd(units, at, user)
	if err != nil {
		return nil, err
	}
	unitFiles, err := runSystemctl(ctx, user, "list-unit-files", "--type=service", "--no-legend", "--no-pager")
	if err != nil {
		return services, fmt.Errorf("systemd %s unit-file listing failed: %w", systemdScope(user), err)
	}
	states, err := normalizeSystemdUnitFiles(unitFiles)
	if err != nil {
		return services, err
	}
	for i := range services {
		services[i].UnitFileState = states[strings.TrimPrefix(services[i].RuntimeID, "user:")]
	}
	return services, nil
}

func runSystemctl(ctx context.Context, user bool, args ...string) ([]byte, error) {
	if user {
		args = append([]string{"--user"}, args...)
	}
	cmd := exec.CommandContext(ctx, "systemctl", args...)
	var stdout, stderr cappedBuffer
	stdout.limit, stderr.limit = maxSystemdOutput, 4096
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

func systemdScope(user bool) string {
	if user {
		return "user"
	}
	return "system"
}

func NormalizeSystemd(output []byte, at time.Time) (Snapshot, error) {
	services, err := normalizeSystemd(output, at, false)
	if err != nil {
		return Snapshot{}, err
	}
	return Snapshot{CollectedAt: at, CollectorStatus: "ok", Services: services}, nil
}

func normalizeSystemd(output []byte, at time.Time, user bool) ([]Service, error) {
	if len(output) > maxSystemdOutput {
		return nil, errors.New("systemd service listing exceeds 1 MiB")
	}
	services := make([]Service, 0)
	for _, line := range bytes.Split(output, []byte{'\n'}) {
		fields := strings.Fields(string(line))
		if len(fields) == 0 {
			continue
		}
		if strings.HasPrefix(strings.ToLower(fields[0]), "no units listed") || strings.Contains(strings.ToLower(string(line)), "loaded units listed") {
			continue
		}
		if len(fields) < 4 || !safeSystemdUnit(fields[0]) {
			return nil, errors.New("systemd returned an invalid service row")
		}
		state, ok := systemdState(fields[2])
		if !ok {
			return nil, fmt.Errorf("systemd returned unsupported active state %q", fields[2])
		}
		unit := fields[0]
		subState := fields[3]
		if !validSystemdDetail(subState) {
			return nil, errors.New("systemd returned an invalid service substate")
		}
		description := ""
		if len(fields) > 4 {
			description = truncateSystemdText(strings.Join(fields[4:], " "), 512)
		}
		identity, name := unit, unit
		if user {
			if len(unit) > 123 {
				return nil, errors.New("systemd user unit name exceeds 123 bytes")
			}
			identity, name = "user:"+unit, "user/"+unit
		}
		services = append(services, Service{ID: systemdID(identity), Name: name, Runtime: "systemd", RuntimeID: identity, State: state, Description: description, SubState: subState, ObservedAt: at})
		if len(services) > 2048 {
			return nil, errors.New("systemd host has more than 2048 services")
		}
	}
	return services, nil
}

func normalizeSystemdUnitFiles(output []byte) (map[string]string, error) {
	if len(output) > maxSystemdOutput {
		return nil, errors.New("systemd unit-file listing exceeds 1 MiB")
	}
	states := make(map[string]string)
	for _, line := range bytes.Split(output, []byte{'\n'}) {
		fields := strings.Fields(string(line))
		if len(fields) == 0 || fields[0] == "UNIT" || strings.HasPrefix(strings.ToLower(fields[0]), "no files found") {
			continue
		}
		if len(fields) < 2 || !safeSystemdUnit(fields[0]) || !allowedSystemdUnitFileStates[fields[1]] {
			return nil, errors.New("systemd returned an invalid unit-file row")
		}
		states[fields[0]] = fields[1]
		if len(states) > 8192 {
			return nil, errors.New("systemd unit-file listing exceeds 8192 services")
		}
	}
	return states, nil
}

var allowedSystemdUnitFileStates = map[string]bool{
	"enabled": true, "enabled-runtime": true, "linked": true, "linked-runtime": true,
	"masked": true, "masked-runtime": true, "static": true, "disabled": true,
	"indirect": true, "generated": true, "transient": true, "bad": true, "alias": true,
}

func truncateSystemdText(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	for limit > 0 && value[limit]&0xc0 == 0x80 {
		limit--
	}
	return value[:limit]
}

func truncateSystemdError(message string, limit int) string {
	if len(message) <= limit {
		return message
	}
	return message[:limit]
}

func systemdState(active string) (string, bool) {
	switch active {
	case "active", "reloading":
		return "running", true
	case "inactive":
		return "exited", true
	case "failed", "maintenance":
		return "dead", true
	case "activating":
		return "restarting", true
	case "deactivating":
		return "removing", true
	default:
		return "", false
	}
}

func safeSystemdUnit(unit string) bool {
	if unit == "" || len(unit) > 128 || strings.Contains(unit, "..") {
		return false
	}
	for i := 0; i < len(unit); i++ {
		c := unit[i]
		if c == '\\' {
			if i+3 >= len(unit) || unit[i+1] != 'x' || !isHex(unit[i+2]) || !isHex(unit[i+3]) {
				return false
			}
			i += 3
			continue
		}
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._@:-", rune(c))) {
			return false
		}
	}
	return true
}

func isHex(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

func systemdID(unit string) string { return stableRuntimeID("systemd", unit) }

type cappedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		return 0, errors.New("command output limit exceeded")
	}
	return b.Buffer.Write(p)
}
