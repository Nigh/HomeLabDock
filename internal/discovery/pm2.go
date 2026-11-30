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
)

type PM2 struct {
	homes     []string
	metricsAt int
}

func NewPM2(homes []string) *PM2 { return &PM2{homes: append([]string(nil), homes...)} }

type pm2Entry struct {
	Name  string `json:"name"`
	Monit struct {
		CPU    *float64 `json:"cpu"`
		Memory *uint64  `json:"memory"`
	} `json:"monit"`
	PM2Env struct {
		Status       string `json:"status"`
		Namespace    string `json:"namespace"`
		RestartCount uint64 `json:"restart_time"`
		StartedAtMS  int64  `json:"pm_uptime"`
	} `json:"pm2_env"`
}

func (p *PM2) Collect(ctx context.Context) (Snapshot, error) {
	if len(p.homes) == 0 {
		return Snapshot{}, errors.New("PM2 discovery requires at least one PM2_HOME")
	}
	at := time.Now().UTC()
	services := make([]Service, 0)
	metrics := make([]ServiceMetric, 0)
	for _, home := range p.homes {
		if home == "" || len(home) > 4096 {
			return Snapshot{}, errors.New("invalid PM2_HOME path")
		}
		cmd := exec.CommandContext(ctx, "pm2", "jlist")
		cmd.Env = append(envWithoutPM2Home(os.Environ()), "PM2_HOME="+home)
		var stdout, stderr cappedBuffer
		stdout.limit, stderr.limit = maxPM2Output, 4096
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				return Snapshot{}, ctx.Err()
			}
			return Snapshot{}, fmt.Errorf("PM2 query failed for configured home: %w: %s", err, strings.TrimSpace(stderr.String()))
		}
		batch, samples, err := normalizePM2(stdout.Bytes(), home, at)
		if err != nil {
			return Snapshot{}, err
		}
		services = append(services, batch...)
		metrics = append(metrics, samples...)
		if len(services) > 2048 {
			return Snapshot{}, errors.New("PM2 hosts more than 2048 applications")
		}
	}
	truncated := len(metrics) > maxPM2MetricSamples
	metrics = p.nextMetricBatch(metrics)
	return Snapshot{CollectedAt: at, CollectorStatus: "ok", Services: services, ServiceMetrics: metrics, MetricsTruncated: truncated}, nil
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
		service := Service{ID: serviceID, Name: name, Runtime: "pm2", RuntimeID: namespace + "/" + name, State: state, RestartCount: &restartCount, ObservedAt: at}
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
