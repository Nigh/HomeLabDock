package discovery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	includeSystem, includeUser bool
	metricsAt                  [2]int
	previousCPU                map[string]systemdCPUObservation
	restartCounts              map[string]uint64
}

type systemdCPUObservation struct {
	usageNS uint64
	at      time.Time
}

func NewSystemd(includeSystem, includeUser bool) *Systemd {
	return &Systemd{includeSystem: includeSystem, includeUser: includeUser}
}

func (s *Systemd) Collect(ctx context.Context) (Snapshot, error) {
	at := time.Now().UTC()
	snapshot := Snapshot{CollectedAt: at, CollectorStatus: "ok", Services: make([]Service, 0)}
	var failures []string
	for _, user := range []bool{false, true} {
		if !user && !s.includeSystem || user && !s.includeUser {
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
	if len(failures) != 0 {
		snapshot.CollectorStatus = "error"
		snapshot.CollectorError = truncateSystemdError(strings.Join(failures, "; "), 256)
		return snapshot, errors.New(snapshot.CollectorError)
	}
	return snapshot, nil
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
	for _, r := range unit {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._@:-", r)) {
			return false
		}
	}
	return true
}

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
