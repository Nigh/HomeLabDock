package metrics

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type Snapshot struct {
	CollectedAt          time.Time `json:"collected_at"`
	CPUPercent           *float64  `json:"cpu_percent,omitempty"`
	MemoryTotalBytes     uint64    `json:"memory_total_bytes"`
	MemoryAvailableBytes uint64    `json:"memory_available_bytes"`
	MemoryUsedPercent    float64   `json:"memory_used_percent"`
	Load1                float64   `json:"load_1"`
	Load5                float64   `json:"load_5"`
	Load15               float64   `json:"load_15"`
	UptimeSeconds        float64   `json:"uptime_seconds"`
	NetworkReceivedBytes uint64    `json:"network_received_bytes"`
	NetworkSentBytes     uint64    `json:"network_sent_bytes"`
	DiskReadBytes        uint64    `json:"disk_read_bytes,omitempty"`
	DiskWriteBytes       uint64    `json:"disk_write_bytes,omitempty"`
	DiskTotalBytes       uint64    `json:"disk_total_bytes,omitempty"`
	DiskAvailableBytes   uint64    `json:"disk_available_bytes,omitempty"`
	DiskUsedPercent      *float64  `json:"disk_used_percent,omitempty"`
}

type cpuCounters struct{ total, idle uint64 }
type Collector struct {
	procRoot string
	diskRoot string
	previous *cpuCounters
}

func NewCollector(procRoot string, diskRoot ...string) *Collector {
	c := &Collector{procRoot: procRoot}
	if len(diskRoot) > 0 {
		c.diskRoot = diskRoot[0]
	}
	return c
}

func (c *Collector) Collect() (Snapshot, error) {
	if c.procRoot == "" {
		c.procRoot = "/proc"
	}
	cpuText, err := os.ReadFile(filepath.Join(c.procRoot, "stat"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read proc stat: %w", err)
	}
	current, err := parseCPU(cpuText)
	if err != nil {
		return Snapshot{}, err
	}
	s := Snapshot{CollectedAt: time.Now().UTC()}
	if c.previous != nil && current.total > c.previous.total && current.idle >= c.previous.idle {
		deltaTotal := current.total - c.previous.total
		deltaIdle := current.idle - c.previous.idle
		percent := float64(deltaTotal-deltaIdle) * 100 / float64(deltaTotal)
		s.CPUPercent = &percent
	}
	c.previous = &current
	mem, err := os.ReadFile(filepath.Join(c.procRoot, "meminfo"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read proc meminfo: %w", err)
	}
	if s.MemoryTotalBytes, s.MemoryAvailableBytes, err = parseMemory(mem); err != nil {
		return Snapshot{}, err
	}
	if s.MemoryTotalBytes > 0 {
		used := float64(s.MemoryTotalBytes-s.MemoryAvailableBytes) * 100 / float64(s.MemoryTotalBytes)
		s.MemoryUsedPercent = used
	}
	load, err := os.ReadFile(filepath.Join(c.procRoot, "loadavg"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read proc loadavg: %w", err)
	}
	if s.Load1, s.Load5, s.Load15, err = parseLoad(load); err != nil {
		return Snapshot{}, err
	}
	up, err := os.ReadFile(filepath.Join(c.procRoot, "uptime"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read proc uptime: %w", err)
	}
	if s.UptimeSeconds, err = parseUptime(up); err != nil {
		return Snapshot{}, err
	}
	netdev, err := os.Open(filepath.Join(c.procRoot, "net", "dev"))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read proc net/dev: %w", err)
	}
	s.NetworkReceivedBytes, s.NetworkSentBytes, err = parseNetwork(netdev)
	_ = netdev.Close()
	if err != nil {
		return Snapshot{}, err
	}
	if diskStats, readErr := os.ReadFile(filepath.Join(c.procRoot, "diskstats")); readErr == nil {
		if s.DiskReadBytes, s.DiskWriteBytes, err = parseDiskStats(diskStats); err != nil {
			return Snapshot{}, err
		}
	}
	if c.diskRoot != "" {
		var stat syscall.Statfs_t
		if err = syscall.Statfs(c.diskRoot, &stat); err != nil {
			return Snapshot{}, fmt.Errorf("stat filesystem: %w", err)
		}
		s.DiskTotalBytes = uint64(stat.Blocks) * uint64(stat.Bsize)
		s.DiskAvailableBytes = uint64(stat.Bavail) * uint64(stat.Bsize)
		free := uint64(stat.Bfree) * uint64(stat.Bsize)
		if s.DiskTotalBytes > 0 {
			used := float64(s.DiskTotalBytes-free) * 100 / float64(s.DiskTotalBytes)
			s.DiskUsedPercent = &used
		}
	}
	return s, nil
}

func parseDiskStats(data []byte) (uint64, uint64, error) {
	var readSectors, writeSectors uint64
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 10 {
			return 0, 0, errors.New("invalid /proc/diskstats record")
		}
		read, readErr := strconv.ParseUint(fields[5], 10, 64)
		written, writeErr := strconv.ParseUint(fields[9], 10, 64)
		if readErr != nil || writeErr != nil {
			return 0, 0, errors.New("invalid /proc/diskstats counter")
		}
		if read > ^uint64(0)-readSectors || written > ^uint64(0)-writeSectors {
			return 0, 0, errors.New("/proc/diskstats counter overflow")
		}
		readSectors += read
		writeSectors += written
	}
	if readSectors > ^uint64(0)/512 || writeSectors > ^uint64(0)/512 {
		return 0, 0, errors.New("/proc/diskstats byte counter overflow")
	}
	return readSectors * 512, writeSectors * 512, nil
}

func parseCPU(data []byte) (cpuCounters, error) {
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return cpuCounters{}, errors.New("invalid /proc/stat CPU record")
		}
		var total, idle uint64
		counters := fields[1:]
		if len(counters) > 8 {
			counters = counters[:8] // guest and guest_nice are already included in user and nice.
		}
		for i, v := range counters {
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				return cpuCounters{}, errors.New("invalid /proc/stat CPU counter")
			}
			total += n
			if i == 3 || i == 4 {
				idle += n
			}
		}
		if total == 0 {
			return cpuCounters{}, errors.New("empty /proc/stat CPU counters")
		}
		return cpuCounters{total, idle}, nil
	}
	return cpuCounters{}, errors.New("missing aggregate CPU counters")
}

func parseMemory(data []byte) (uint64, uint64, error) {
	values := map[string]uint64{}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		if f[0] != "MemTotal:" && f[0] != "MemAvailable:" {
			continue
		}
		n, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			return 0, 0, errors.New("invalid /proc/meminfo value")
		}
		values[f[0]] = n * 1024
	}
	total, okTotal := values["MemTotal:"]
	available, okAvailable := values["MemAvailable:"]
	if !okTotal || !okAvailable || total == 0 {
		return 0, 0, errors.New("missing memory totals in /proc/meminfo")
	}
	if available > total {
		available = total
	}
	return total, available, nil
}

func parseLoad(data []byte) (float64, float64, float64, error) {
	f := strings.Fields(string(data))
	if len(f) < 3 {
		return 0, 0, 0, errors.New("invalid /proc/loadavg")
	}
	a, e1 := strconv.ParseFloat(f[0], 64)
	b, e2 := strconv.ParseFloat(f[1], 64)
	c, e3 := strconv.ParseFloat(f[2], 64)
	if e1 != nil || e2 != nil || e3 != nil {
		return 0, 0, 0, errors.New("invalid /proc/loadavg value")
	}
	return a, b, c, nil
}
func parseUptime(data []byte) (float64, error) {
	f := strings.Fields(string(data))
	if len(f) < 1 {
		return 0, errors.New("invalid /proc/uptime")
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil || v < 0 {
		return 0, errors.New("invalid /proc/uptime value")
	}
	return v, nil
}
func parseNetwork(f *os.File) (uint64, uint64, error) {
	scanner := bufio.NewScanner(f)
	var rx, tx uint64
	found := false
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.Contains(line, ":") {
			continue
		}
		parts := strings.SplitN(line, ":", 2)
		fields := strings.Fields(parts[1])
		if len(fields) < 9 {
			return 0, 0, errors.New("invalid /proc/net/dev record")
		}
		r, e1 := strconv.ParseUint(fields[0], 10, 64)
		w, e2 := strconv.ParseUint(fields[8], 10, 64)
		if e1 != nil || e2 != nil {
			return 0, 0, errors.New("invalid /proc/net/dev counter")
		}
		rx += r
		tx += w
		found = true
	}
	if err := scanner.Err(); err != nil {
		return 0, 0, err
	}
	if !found {
		return 0, 0, errors.New("no network counters in /proc/net/dev")
	}
	return rx, tx, nil
}
