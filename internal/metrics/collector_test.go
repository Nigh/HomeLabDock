package metrics

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCollectorReadsHostProcAndCalculatesCPUFromTwoSamples(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "net"), 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("stat", "cpu 100 0 100 700 100 0 0 0 500 200\ncpu0 1 0 1 2 0 0 0 0\n")
	put("diskstats", "   8       0 sda 100 0 20 1 200 0 30 2 0 0 0\n 259       0 nvme0n1 10 0 4 1 20 0 8 1 0 0 0\n")
	put("meminfo", "MemTotal:       100000 kB\nMemAvailable:    40000 kB\n")
	put("loadavg", "0.15 0.10 0.05 1/100 20\n")
	put("uptime", "12345.5 50000.0\n")
	put("net/dev", "Inter-| Receive | Transmit\n face |bytes packets errs drop fifo frame compressed multicast|bytes packets errs drop fifo colls carrier compressed\n eth0: 4096 1 0 0 0 0 0 0 8192 2 0 0 0 0 0 0\n lo: 10 1 0 0 0 0 0 0 20 1 0 0 0 0 0 0\n")
	c := NewCollector(root)
	first, err := c.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if first.CPUPercent != nil {
		t.Fatal("first CPU sample should not fabricate a percentage")
	}
	put("stat", "cpu 200 0 200 1300 300 0 0 0 1000 400\ncpu0 2 0 2 4 0 0 0 0\n")
	second, err := c.Collect()
	if err != nil {
		t.Fatal(err)
	}
	if second.CPUPercent == nil || *second.CPUPercent < 19.9 || *second.CPUPercent > 20.1 {
		t.Fatalf("CPU percent = %v", second.CPUPercent)
	}
	if second.MemoryTotalBytes != 102400000 || second.MemoryAvailableBytes != 40960000 || second.MemoryUsedPercent < 59.9 || second.MemoryUsedPercent > 60.1 {
		t.Fatalf("unexpected memory sample: %+v", second)
	}
	if second.NetworkReceivedBytes != 4106 || second.NetworkSentBytes != 8212 {
		t.Fatalf("unexpected network sample: %+v", second)
	}
	if second.DiskReadBytes != 24*512 || second.DiskWriteBytes != 38*512 {
		t.Fatalf("unexpected disk I/O sample: %+v", second)
	}
	if second.UptimeSeconds != 12345.5 || second.Load1 != 0.15 {
		t.Fatalf("unexpected runtime sample: %+v", second)
	}
	disk, err := NewCollector(root, t.TempDir()).Collect()
	if err != nil || disk.DiskTotalBytes == 0 || disk.DiskAvailableBytes == 0 || disk.DiskUsedPercent == nil {
		t.Fatalf("optional filesystem metrics unavailable: %+v err=%v", disk, err)
	}
	if err = os.Remove(filepath.Join(root, "diskstats")); err != nil {
		t.Fatal(err)
	}
	withoutDiskIO, err := c.Collect()
	if err != nil || withoutDiskIO.DiskReadBytes != 0 || withoutDiskIO.DiskWriteBytes != 0 {
		t.Fatalf("missing optional diskstats affected host collection: %+v err=%v", withoutDiskIO, err)
	}
}

func TestParseDiskStatsRejectsMalformedCounters(t *testing.T) {
	for _, input := range []string{"8 0 sda 0", "8 0 sda 0 0 nope 0 0 0 1 0"} {
		if _, _, err := parseDiskStats([]byte(input)); err == nil {
			t.Fatalf("expected invalid diskstats input to fail: %q", input)
		}
	}
}
