package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxPM2Output        = 4 << 20
	maxPM2MetricSamples = 32
	maxPM2LogFiles      = 4096
	pm2QueryTimeout     = 5 * time.Second
)

type PM2 struct {
	homes     []string
	snapshot  string
	metricsAt int
}

func NewPM2(homes []string) *PM2 { return &PM2{homes: append([]string(nil), homes...)} }

func NewPM2Snapshot(path string) *PM2 { return &PM2{snapshot: path} }

type pm2Entry struct {
	PM2Home string `json:"homelabdock_pm2_home,omitempty"`
	Name    string `json:"name"`
	PMID    *int   `json:"pm_id"`
	Monit   struct {
		CPU    *float64 `json:"cpu"`
		Memory *uint64  `json:"memory"`
	} `json:"monit"`
	PM2Env struct {
		Status       string `json:"status"`
		Namespace    string `json:"namespace"`
		RestartCount uint64 `json:"restart_time"`
		StartedAtMS  int64  `json:"pm_uptime"`
		OutLogPath   string `json:"pm_out_log_path"`
		ErrorLogPath string `json:"pm_err_log_path"`
	} `json:"pm2_env"`
}

func (p *PM2) Collect(ctx context.Context) (Snapshot, error) {
	if len(p.homes) == 0 && p.snapshot == "" {
		return Snapshot{}, errors.New("PM2 discovery requires at least one PM2_HOME")
	}
	at := time.Now().UTC()
	services := make([]Service, 0)
	metrics := make([]ServiceMetric, 0)
	var failures []string
	serviceLimitReached := false
	homes, err := p.readHomes(ctx, at)
	if err != nil {
		return Snapshot{CollectedAt: at, CollectorStatus: "error", CollectorError: truncatePM2Error(err.Error())}, err
	}
	for i, item := range homes {
		home, entries := item.home, item.entries
		if home == "" || len(home) > 4096 {
			failures = append(failures, fmt.Sprintf("PM2 home %d: invalid PM2_HOME path", i+1))
			continue
		}
		if entries == nil {
			entries, err = readPM2Home(ctx, home)
		}
		if err != nil {
			failures = append(failures, fmt.Sprintf("PM2 home %d: %v", i+1, err))
			continue
		}
		observedAt := item.collectedAt
		if observedAt.IsZero() {
			observedAt = at
		}
		batch, samples, err := normalizePM2Entries(entries, home, observedAt)
		if err != nil {
			failures = append(failures, fmt.Sprintf("PM2 home %d: %v", i+1, err))
			continue
		}
		remaining := 2048 - len(services)
		if len(batch) > remaining {
			batch = batch[:remaining]
			failures = append(failures, "PM2 hosts more than 2048 applications")
			serviceLimitReached = true
		}
		accepted := make(map[string]bool, len(batch))
		for _, service := range batch {
			accepted[service.ID] = true
		}
		services = append(services, batch...)
		for _, sample := range samples {
			if accepted[sample.ServiceID] {
				metrics = append(metrics, sample)
			}
		}
		if serviceLimitReached {
			break
		}
	}
	truncated := len(metrics) > maxPM2MetricSamples
	metrics = p.nextMetricBatch(metrics)
	snapshot := Snapshot{CollectedAt: at, CollectorStatus: "ok", Services: services, ServiceMetrics: metrics, MetricsTruncated: truncated}
	if len(failures) != 0 {
		snapshot.CollectorStatus = "error"
		snapshot.CollectorError = truncatePM2Error(strings.Join(failures, "; "))
		return snapshot, errors.New(snapshot.CollectorError)
	}
	return snapshot, nil
}

// LogFiles returns PM2 output/error files that resolve inside each configured PM2_HOME/logs.
func (p *PM2) LogFiles(ctx context.Context) (map[string]string, error) {
	files := make(map[string]string)
	var failures []string
	fileLimitReached := false
	homes, err := p.readHomes(ctx, time.Now().UTC())
	if err != nil {
		return files, err
	}
	for i, item := range homes {
		home, entries := item.home, item.entries
		if home == "" || len(home) > 4096 {
			failures = append(failures, fmt.Sprintf("PM2 home %d: invalid PM2_HOME path", i+1))
			continue
		}
		if entries == nil {
			entries, err = readPM2Home(ctx, home)
		}
		if err != nil {
			failures = append(failures, fmt.Sprintf("PM2 home %d: %v", i+1, err))
			continue
		}
		for _, entry := range entries {
			if entry.Name == "" || len(entry.Name) > 256 {
				continue
			}
			for _, path := range []string{entry.PM2Env.OutLogPath, entry.PM2Env.ErrorLogPath} {
				if path == "" {
					continue
				}
				resolved, ok := pm2LogPath(home, path)
				if ok {
					if _, exists := files[resolved]; !exists && len(files) == maxPM2LogFiles {
						failures = append(failures, "PM2 has more than 4096 log files")
						fileLimitReached = true
						break
					}
					files[resolved] = entry.Name
				}
			}
			if fileLimitReached {
				break
			}
		}
		if fileLimitReached {
			break
		}
	}
	if len(failures) != 0 {
		return files, errors.New(truncatePM2Error(strings.Join(failures, "; ")))
	}
	return files, nil
}

type pm2Home struct {
	home        string
	entries     []pm2Entry
	collectedAt time.Time
}

type pm2Snapshot struct {
	SchemaVersion int        `json:"schema_version"`
	CollectedAt   time.Time  `json:"collected_at"`
	Applications  []pm2Entry `json:"applications"`
}

func (p *PM2) readHomes(ctx context.Context, now time.Time) ([]pm2Home, error) {
	if p.snapshot == "" {
		homes := make([]pm2Home, len(p.homes))
		for i, home := range p.homes {
			homes[i].home = home
		}
		return homes, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Lstat(p.snapshot)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxPM2Output {
		return nil, errors.New("PM2 snapshot is missing, not a regular file, or exceeds 4 MiB")
	}
	data, err := os.ReadFile(p.snapshot)
	if err != nil {
		return nil, fmt.Errorf("read PM2 snapshot: %w", err)
	}
	var snapshot pm2Snapshot
	if err = json.Unmarshal(data, &snapshot); err != nil || snapshot.SchemaVersion != 1 || snapshot.CollectedAt.IsZero() {
		return nil, errors.New("PM2 snapshot has an unsupported or invalid schema")
	}
	if snapshot.CollectedAt.After(now.Add(time.Minute)) || now.Sub(snapshot.CollectedAt) > 3*time.Minute {
		return nil, errors.New("PM2 snapshot is stale")
	}
	byHome := make(map[string][]pm2Entry)
	order := make([]string, 0)
	for _, entry := range snapshot.Applications {
		home := entry.PM2Home
		entry.PM2Home = ""
		if home == "" || len(home) > 4096 {
			return nil, errors.New("PM2 snapshot contains an invalid home path")
		}
		if _, ok := byHome[home]; !ok {
			order = append(order, home)
		}
		byHome[home] = append(byHome[home], entry)
	}
	if len(snapshot.Applications) > 2048 {
		return nil, errors.New("PM2 snapshot contains more than 2048 applications")
	}
	homes := make([]pm2Home, 0, len(order))
	for _, home := range order {
		homes = append(homes, pm2Home{home: home, entries: byHome[home], collectedAt: snapshot.CollectedAt})
	}
	return homes, nil
}

func truncatePM2Error(message string) string {
	if len(message) > 256 {
		return message[:256]
	}
	return message
}

func readPM2Home(ctx context.Context, home string) ([]pm2Entry, error) {
	if home == "" || len(home) > 4096 {
		return nil, errors.New("invalid PM2_HOME path")
	}
	queryCtx, cancel := context.WithTimeout(ctx, pm2QueryTimeout)
	defer cancel()
	cmd := exec.CommandContext(queryCtx, "pm2", "jlist")
	cmd.Env = append(envWithoutPM2Home(os.Environ()), "PM2_HOME="+home)
	var stdout, stderr cappedBuffer
	stdout.limit, stderr.limit = maxPM2Output, 4096
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if queryCtx.Err() != nil {
			return nil, queryCtx.Err()
		}
		return nil, fmt.Errorf("PM2 query failed for configured home: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var entries []pm2Entry
	if err := json.Unmarshal(stdout.Bytes(), &entries); err != nil {
		return nil, fmt.Errorf("decode PM2 process list: %w", err)
	}
	if len(entries) > 2048 {
		return nil, errors.New("PM2 hosts more than 2048 applications")
	}
	return entries, nil
}

func pm2LogPath(home, path string) (string, bool) {
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		return "", false
	}
	root, err := filepath.EvalSymlinks(filepath.Join(home, "logs"))
	if err != nil || !isWithin(home, root) {
		return "", false
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(home, path)
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil || !isWithin(root, path) {
		return "", false
	}
	info, err := os.Stat(path)
	return path, err == nil && info.Mode().IsRegular()
}

func isWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func (p *PM2) nextMetricBatch(metrics []ServiceMetric) []ServiceMetric {
	if len(metrics) <= maxPM2MetricSamples {
		p.metricsAt = 0
		return metrics
	}
	start := p.metricsAt % len(metrics)
	count := maxPM2MetricSamples
	p.metricsAt = (start + count) % len(metrics)
	selected := make([]ServiceMetric, count)
	for i := range selected {
		selected[i] = metrics[(start+i)%len(metrics)]
	}
	return selected
}

func normalizePM2(output []byte, home string, at time.Time) ([]Service, []ServiceMetric, error) {
	if len(output) > maxPM2Output {
		return nil, nil, errors.New("PM2 output exceeds 4 MiB")
	}
	var entries []pm2Entry
	if err := json.Unmarshal(output, &entries); err != nil {
		return nil, nil, fmt.Errorf("decode PM2 process list: %w", err)
	}
	return normalizePM2Entries(entries, home, at)
}

func normalizePM2Entries(entries []pm2Entry, home string, at time.Time) ([]Service, []ServiceMetric, error) {
	services := make([]Service, 0, len(entries))
	metrics := make([]ServiceMetric, 0, len(entries))
	for _, entry := range entries {
		name := strings.TrimSpace(entry.Name)
		if name == "" || len(name) > 256 || strings.ContainsRune(name, '\x00') {
			return nil, nil, errors.New("PM2 returned an invalid application name")
		}
		state, ok := pm2State(entry.PM2Env.Status)
		if !ok {
			return nil, nil, fmt.Errorf("PM2 returned unsupported application state %q", entry.PM2Env.Status)
		}
		namespace := strings.TrimSpace(entry.PM2Env.Namespace)
		if namespace == "" {
			namespace = "default"
		}
		identity := filepath.Clean(home) + "/" + namespace + "/" + name
		serviceID := stableRuntimeID("pm2", identity)
		restartCount := entry.PM2Env.RestartCount
		service := Service{ID: serviceID, Name: name, Runtime: "pm2", RuntimeID: namespace + "/" + name, State: state, RestartCount: &restartCount, ObservedAt: at, pm2Home: filepath.Clean(home)}
		if entry.PMID != nil {
			if *entry.PMID < 0 {
				return nil, nil, errors.New("PM2 returned an invalid process identifier")
			}
			service.pm2ID = *entry.PMID
			service.pm2IDValid = true
		}
		if entry.PM2Env.StartedAtMS > 0 {
			startedAt := time.UnixMilli(entry.PM2Env.StartedAtMS).UTC()
			if startedAt.After(at.Add(time.Minute)) {
				return nil, nil, errors.New("PM2 returned a future application start time")
			}
			service.StartedAt = &startedAt
		}
		services = append(services, service)
		if state == "running" && (entry.Monit.CPU != nil || entry.Monit.Memory != nil) {
			metric := ServiceMetric{ServiceID: serviceID, CollectedAt: at, MemoryLimitBytes: 0}
			if entry.Monit.CPU != nil {
				cpu := *entry.Monit.CPU
				if math.IsNaN(cpu) || math.IsInf(cpu, 0) || cpu < 0 || cpu > 10000 {
					return nil, nil, errors.New("PM2 returned an invalid CPU observation")
				}
				metric.CPUPercent = &cpu
			}
			if entry.Monit.Memory != nil {
				if *entry.Monit.Memory > 1<<63-1 {
					return nil, nil, errors.New("PM2 returned an invalid memory observation")
				}
				metric.MemoryUsedBytes = *entry.Monit.Memory
			}
			metrics = append(metrics, metric)
		}
	}
	return services, metrics, nil
}

func pm2State(status string) (string, bool) {
	switch status {
	case "online":
		return "running", true
	case "launching", "stopping", "waiting restart":
		return "restarting", true
	case "stopped":
		return "exited", true
	case "errored":
		return "dead", true
	default:
		return "", false
	}
}

func envWithoutPM2Home(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, item := range env {
		if !strings.HasPrefix(item, "PM2_HOME=") {
			filtered = append(filtered, item)
		}
	}
	return filtered
}
