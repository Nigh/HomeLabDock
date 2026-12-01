package discovery

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxProcessSelectors = 32

var processSelector = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,15}$`)

type Process struct {
	procRoot       string
	selectors      []string
	previous       map[string]processCPU
	previousSystem uint64
}

// Linux procfs exposes process start ticks in USER_HZ units.
const procClockTicks = 100

type processCPU struct {
	ticks     uint64
	startTime uint64
}

func NewProcess(procRoot string, selectors []string) *Process {
	if procRoot == "" {
		procRoot = "/proc"
	}
	return &Process{procRoot: procRoot, selectors: append([]string(nil), selectors...)}
}

func ValidateProcessSelectors(selectors []string) error {
	if len(selectors) > maxProcessSelectors {
		return fmt.Errorf("at most %d process names may be configured", maxProcessSelectors)
	}
	seen := make(map[string]bool, len(selectors))
	for _, selector := range selectors {
		if !processSelector.MatchString(selector) || seen[selector] {
			return fmt.Errorf("invalid or duplicate process name %q (expected 1-15 letters, digits, dot, underscore, plus, or hyphen)", selector)
		}
		seen[selector] = true
	}
	return nil
}

func (p *Process) Collect(ctx context.Context) (Snapshot, error) {
	at := time.Now().UTC()
	snapshot := Snapshot{CollectedAt: at, CollectorStatus: "ok", Services: make([]Service, 0, len(p.selectors))}
	if err := ValidateProcessSelectors(p.selectors); err != nil {
		return snapshot, err
	}
	entries, err := os.ReadDir(p.procRoot)
	if err != nil {
		return snapshot, err
	}
	if len(entries) > 65536 {
		return snapshot, errors.New("procfs PID scan exceeds 65536 entries")
	}
	systemTicks, cpuCount, bootTime, err := processSystemTicks(p.procRoot)
	if err != nil {
		return snapshot, err
	}
	memory := make(map[string]uint64, len(p.selectors))
	running := make(map[string]bool, len(p.selectors))
	cpuTicks := make(map[string]uint64, len(p.selectors))
	hasCPU := make(map[string]bool, len(p.selectors))
	current := make(map[string]processCPU)
	startedAt := make(map[string]time.Time)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return snapshot, err
		}
		if _, err := strconv.ParseUint(entry.Name(), 10, 32); err != nil {
			continue
		}
		comm, err := os.ReadFile(filepath.Join(p.procRoot, entry.Name(), "comm"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return snapshot, err
		}
		name := strings.TrimSuffix(string(comm), "\n")
		if !processSelector.MatchString(name) {
			continue
		}
		if !containsProcessSelector(p.selectors, name) {
			continue
		}
		stat, err := os.ReadFile(filepath.Join(p.procRoot, entry.Name(), "stat"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return snapshot, err
		}
		processTicks, startTime, err := parseProcessStat(stat)
		if err != nil {
			return snapshot, fmt.Errorf("invalid stat for PID %s: %w", entry.Name(), err)
		}
		uptimeSeconds := uint64(at.Sub(bootTime) / time.Second)
		if at.Before(bootTime) || startTime/procClockTicks > uptimeSeconds+60 {
			return snapshot, fmt.Errorf("invalid start time for PID %s", entry.Name())
		}
		current[entry.Name()] = processCPU{ticks: processTicks, startTime: startTime}
		processStartedAt := bootTime.Add(time.Duration(startTime/procClockTicks)*time.Second + time.Duration(startTime%procClockTicks)*(time.Second/procClockTicks))
		if currentStart, ok := startedAt[name]; !ok || processStartedAt.Before(currentStart) {
			startedAt[name] = processStartedAt
		}
		if previous, ok := p.previous[entry.Name()]; ok && previous.startTime == startTime && processTicks >= previous.ticks {
			cpuTicks[name] += processTicks - previous.ticks
			hasCPU[name] = true
		}
		statm, err := os.ReadFile(filepath.Join(p.procRoot, entry.Name(), "statm"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return snapshot, err
		}
		fields := strings.Fields(string(statm))
		if len(fields) < 2 {
			return snapshot, fmt.Errorf("invalid statm for PID %s", entry.Name())
		}
		pages, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil || pages > math.MaxUint64/uint64(os.Getpagesize()) {
			return snapshot, fmt.Errorf("invalid resident page count for PID %s", entry.Name())
		}
		bytes := pages * uint64(os.Getpagesize())
		if memory[name] > math.MaxUint64-bytes {
			return snapshot, fmt.Errorf("resident memory overflow for process %s", name)
		}
		memory[name] += bytes
		running[name] = true
	}
	for _, name := range p.selectors {
		state := "exited"
		if running[name] {
			state = "running"
			id := stableRuntimeID("process", name)
			metric := ServiceMetric{ServiceID: id, CollectedAt: at, MemoryUsedBytes: memory[name]}
			if hasCPU[name] && systemTicks > p.previousSystem {
				cpu := float64(cpuTicks[name]) * float64(cpuCount) * 100 / float64(systemTicks-p.previousSystem)
				if cpu <= 10000 {
					metric.CPUPercent = &cpu
				}
			}
			snapshot.ServiceMetrics = append(snapshot.ServiceMetrics, metric)
		}
		service := Service{ID: stableRuntimeID("process", name), Name: name, Runtime: "process", RuntimeID: name, State: state, ObservedAt: at}
		if state == "running" {
			started := startedAt[name]
			service.StartedAt = &started
		}
		snapshot.Services = append(snapshot.Services, service)
	}
	p.previous = current
	p.previousSystem = systemTicks
	return snapshot, nil
}

func processSystemTicks(procRoot string) (uint64, uint64, time.Time, error) {
	data, err := os.ReadFile(filepath.Join(procRoot, "stat"))
	if err != nil {
		return 0, 0, time.Time{}, err
	}
	var total, cores uint64
	var bootTime time.Time
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[0] == "cpu" {
			for _, field := range fields[1:min(len(fields), 9)] {
				ticks, parseErr := strconv.ParseUint(field, 10, 64)
				if parseErr != nil || total > math.MaxUint64-ticks {
					return 0, 0, time.Time{}, errors.New("invalid aggregate CPU counters in procfs")
				}
				total += ticks
			}
			continue
		}
		if fields[0] == "btime" && len(fields) == 2 {
			seconds, parseErr := strconv.ParseInt(fields[1], 10, 64)
			if parseErr != nil || seconds <= 0 {
				return 0, 0, time.Time{}, errors.New("invalid boot time in procfs")
			}
			bootTime = time.Unix(seconds, 0).UTC()
		}
		if strings.HasPrefix(fields[0], "cpu") {
			if _, parseErr := strconv.ParseUint(strings.TrimPrefix(fields[0], "cpu"), 10, 32); parseErr == nil {
				cores++
			}
		}
	}
	if total == 0 || cores == 0 {
		return 0, 0, time.Time{}, errors.New("procfs does not contain aggregate and per-core CPU counters")
	}
	if bootTime.IsZero() {
		return 0, 0, time.Time{}, errors.New("procfs does not contain a valid boot time")
	}
	return total, cores, bootTime, nil
}

func parseProcessStat(data []byte) (uint64, uint64, error) {
	close := strings.LastIndexByte(string(data), ')')
	if close < 0 || close+1 >= len(data) {
		return 0, 0, errors.New("missing command delimiter")
	}
	fields := strings.Fields(string(data[close+1:]))
	if len(fields) <= 19 {
		return 0, 0, errors.New("missing CPU or start-time fields")
	}
	user, err := strconv.ParseUint(fields[11], 10, 64)
	if err != nil {
		return 0, 0, err
	}
	system, err := strconv.ParseUint(fields[12], 10, 64)
	if err != nil || user > math.MaxUint64-system {
		return 0, 0, errors.New("invalid CPU counters")
	}
	start, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, 0, err
	}
	return user + system, start, nil
}

func containsProcessSelector(selectors []string, name string) bool {
	for _, selector := range selectors {
		if selector == name {
			return true
		}
	}
	return false
}
