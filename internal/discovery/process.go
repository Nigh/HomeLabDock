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
	procRoot  string
	selectors []string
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
	memory := make(map[string]uint64, len(p.selectors))
	running := make(map[string]bool, len(p.selectors))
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
			snapshot.ServiceMetrics = append(snapshot.ServiceMetrics, ServiceMetric{ServiceID: id, CollectedAt: at, MemoryUsedBytes: memory[name]})
		}
		snapshot.Services = append(snapshot.Services, Service{ID: stableRuntimeID("process", name), Name: name, Runtime: "process", RuntimeID: name, State: state, ObservedAt: at})
	}
	return snapshot, nil
}

func containsProcessSelector(selectors []string, name string) bool {
	for _, selector := range selectors {
		if selector == name {
			return true
		}
	}
	return false
}
