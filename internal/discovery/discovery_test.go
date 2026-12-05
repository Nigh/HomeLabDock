package discovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestNormalizeUsesStableComposeIdentityAndSeparateObservations(t *testing.T) {
	at := time.Now().UTC()
	one := containerSummary{ID: "first-container-id", Names: []string{"/media-1"}, Image: "example/media:v2", State: "running", Status: "Up 2 minutes (healthy)", Labels: map[string]string{"com.docker.compose.project": "media", "com.docker.compose.service": "server", "com.docker.compose.container-number": "1"}, Ports: []struct {
		PrivatePort uint16 `json:"PrivatePort"`
	}{{8080}, {8080}}}
	two := one
	two.ID = "replacement-container-id"
	first := Normalize([]containerSummary{one}, at)
	second := Normalize([]containerSummary{two}, at)
	if first.Services[0].ID != second.Services[0].ID {
		t.Fatalf("compose identity changed across container replacement: %q != %q", first.Services[0].ID, second.Services[0].ID)
	}
	service := first.Services[0]
	if service.Name != "media-1" || service.ComposeProject != "media" || service.ComposeService != "server" || service.Health != "healthy" || len(service.Ports) != 1 || service.Ports[0] != 8080 {
		t.Fatalf("normalized service: %+v", service)
	}
	if err := first.Validate(at); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotRejectsDuplicateAndOutOfRangeObservations(t *testing.T) {
	at := time.Now().UTC()
	service := Service{ID: StableID("compose/app/web/1"), Name: "web", Runtime: "docker", RuntimeID: "id", State: "running", ObservedAt: at}
	snapshot := Snapshot{CollectedAt: at, Services: []Service{service, service}}
	if err := snapshot.Validate(at); err == nil {
		t.Fatal("duplicate discovered service accepted")
	}
	service.ID = StableID("compose/app/web/2")
	service.Ports = []int{70000}
	snapshot.Services = []Service{service}
	if err := snapshot.Validate(at); err == nil {
		t.Fatal("invalid container port accepted")
	}
}
func TestSnapshotAcceptsCaddyPluginRouteEvidence(t *testing.T) {
	at := time.Now().UTC()
	route := Service{
		ID: "caddy-route", Name: "app.example.net", Runtime: "caddy", RuntimeID: "apps/frontend",
		State: "configured", ComposeProject: "apps", ComposeService: "frontend", Ports: []int{443}, ObservedAt: at,
	}
	snapshot := Snapshot{CollectedAt: at, Collectors: map[string]string{"caddy": "ok"}, Services: []Service{route}}
	if err := snapshot.Validate(at); err != nil {
		t.Fatalf("valid Caddy route evidence rejected: %v", err)
	}

	snapshot.Collectors = map[string]string{"Caddy": "ok"}
	if err := snapshot.Validate(at); err == nil {
		t.Fatal("invalid plugin collector name accepted")
	}
}


func TestProcessDiscoveryAggregatesRSSAndKeepsAbsentSelectors(t *testing.T) {
	root := t.TempDir()
	for pid, statm := range map[string]string{"101": "100 2 0 0 0 0 0", "102": "200 3 0 0 0 0 0", "103": "50 4 0 0 0 0 0"} {
		dir := filepath.Join(root, pid)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		name := "worker\n"
		if pid == "103" {
			name = "other\n"
		}
		if err := os.WriteFile(filepath.Join(dir, "comm"), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "statm"), []byte(statm), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte("DO_NOT_COLLECT"), 0o600); err != nil {
			t.Fatal(err)
		}
		if pid != "103" {
			if err := os.WriteFile(filepath.Join(dir, "stat"), processStatFixture(10, 5, 77), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	writeProcessSystemTicks(t, root, 100, 100)
	collector := NewProcess(root, []string{"worker", "missing"})
	snapshot, err := collector.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Services) != 2 || snapshot.Services[0].Runtime != "process" || snapshot.Services[0].State != "running" || snapshot.Services[0].ID != stableRuntimeID("process", "worker") || snapshot.Services[0].StartedAt == nil || !snapshot.Services[0].StartedAt.Equal(time.Unix(testProcessBootTime, 770_000_000).UTC()) || snapshot.Services[1].State != "exited" || snapshot.Services[1].StartedAt != nil || len(snapshot.ServiceMetrics) != 1 || snapshot.ServiceMetrics[0].ServiceID != snapshot.Services[0].ID || snapshot.ServiceMetrics[0].MemoryUsedBytes != 5*uint64(os.Getpagesize()) || snapshot.ServiceMetrics[0].CPUPercent != nil {
		t.Fatalf("process snapshot = %+v", snapshot)
	}
	if err := snapshot.Validate(snapshot.CollectedAt); err != nil {
		t.Fatalf("valid process snapshot rejected: %v", err)
	}
	for _, pid := range []string{"101", "102"} {
		if err := os.WriteFile(filepath.Join(root, pid, "stat"), processStatFixture(20, 10, 77), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeProcessSystemTicks(t, root, 120, 120)
	snapshot, err = collector.Collect(context.Background())
	if err != nil || len(snapshot.ServiceMetrics) != 1 || snapshot.ServiceMetrics[0].CPUPercent == nil || *snapshot.ServiceMetrics[0].CPUPercent != 150 {
		t.Fatalf("process CPU sample = %+v, err=%v", snapshot.ServiceMetrics, err)
	}
	for _, pid := range []string{"101", "102"} {
		if err := os.WriteFile(filepath.Join(root, pid, "stat"), processStatFixture(40, 20, 78), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeProcessSystemTicks(t, root, 130, 130)
	snapshot, err = collector.Collect(context.Background())
	if err != nil || len(snapshot.ServiceMetrics) != 1 || snapshot.ServiceMetrics[0].CPUPercent != nil {
		t.Fatalf("PID reuse produced a false CPU delta: %+v, err=%v", snapshot.ServiceMetrics, err)
	}
}

func processStatFixture(user, system, start uint64) []byte {
	return []byte(fmt.Sprintf("101 (worker with ) text) S 1 1 1 0 -1 0 0 0 0 0 %d %d 0 0 20 0 1 0 %d 0 0\n", user, system, start))
}

func writeProcessSystemTicks(t *testing.T, root string, user, idle uint64) {
	t.Helper()
	data := fmt.Sprintf("cpu %d 0 0 %d 0 0 0 0 0 0\ncpu0 %d 0 0 %d 0 0 0 0\ncpu1 %d 0 0 %d 0 0 0 0\nbtime %d\n", user, idle, user/2, idle/2, user/2, idle/2, testProcessBootTime)
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

const testProcessBootTime = 1_700_000_000

func TestProcessDiscoveryRejectsUnsafeOrUnboundedSelectors(t *testing.T) {
	for _, selectors := range [][]string{{"worker;id"}, {"worker", "worker"}, make([]string, maxProcessSelectors+1)} {
		if err := ValidateProcessSelectors(selectors); err == nil {
			t.Fatalf("invalid selectors accepted: %q", selectors)
		}
	}
	root := t.TempDir()
	writeProcessSystemTicks(t, root, 100, 100)
	if _, err := NewProcess(root, []string{"worker"}).Collect(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeSystemdPreservesUnitIdentityAndState(t *testing.T) {
	at := time.Now().UTC()
	snapshot, err := NormalizeSystemd([]byte("sshd.service loaded active running OpenSSH server\nbackup@daily.service loaded inactive dead Daily backup\nfailed.service loaded failed failed Failed service\n"), at)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Services) != 3 {
		t.Fatalf("services = %d", len(snapshot.Services))
	}
	want := []string{"running", "exited", "dead"}
	for i, service := range snapshot.Services {
		if service.Runtime != "systemd" || service.RuntimeID != service.Name || service.State != want[i] {
			t.Fatalf("service %d = %+v", i, service)
		}
	}
	if snapshot.Services[0].SubState != "running" || snapshot.Services[0].Description != "OpenSSH server" {
		t.Fatalf("systemd detail metadata = %+v", snapshot.Services[0])
	}
	if err = snapshot.Validate(at); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeSystemdRejectsMalformedOrUnboundedOutput(t *testing.T) {
	if _, err := NormalizeSystemd([]byte("unit.service loaded weird state description\n"), time.Now()); err == nil {
		t.Fatal("unsupported systemd state accepted")
	}
	if _, err := NormalizeSystemd(bytes.Repeat([]byte{'x'}, maxSystemdOutput+1), time.Now()); err == nil {
		t.Fatal("oversized systemd output accepted")
	}
}

func TestDiscoveryValidationAllowsPartialResultsWhenACollectorFails(t *testing.T) {
	at := time.Now().UTC()
	snapshot := Snapshot{
		CollectedAt:     at,
		CollectorStatus: "error",
		CollectorError:  "Docker socket unavailable",
		Collectors:      map[string]string{"docker": "error", "network": "ok"},
		Services:        []Service{{ID: "systemd-ssh", Name: "ssh.service", Runtime: "systemd", RuntimeID: "ssh.service", State: "running", ObservedAt: at}},
	}
	if err := snapshot.Validate(at); err != nil {
		t.Fatalf("partial successful observation was rejected: %v", err)
	}
}

func TestSystemdCollectorReadsUnitAndUnitFileMetadata(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemctl is a Linux collector")
	}
	bin := t.TempDir()
	script := filepath.Join(bin, "systemctl")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncase $1 in\n  list-units) printf '%s\\n' 'ssh.service loaded active running OpenSSH server';;\n  list-unit-files) printf '%s\\n' 'ssh.service enabled enabled';;\n  show) printf '%s\\n' 'CPUUsageNSec=1000000000' 'MemoryCurrent=4096' 'NRestarts=2';;\n  *) exit 3;;\nesac\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	snapshot, err := NewSystemd(true, false).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Services) != 1 || snapshot.Services[0].Name != "ssh.service" || snapshot.Services[0].Description != "OpenSSH server" || snapshot.Services[0].SubState != "running" || snapshot.Services[0].UnitFileState != "enabled" || !strings.HasPrefix(snapshot.Services[0].ID, "systemd-") || snapshot.Services[0].RestartCount == nil || *snapshot.Services[0].RestartCount != 2 || len(snapshot.ServiceMetrics) != 1 || snapshot.ServiceMetrics[0].MemoryUsedBytes != 4096 || snapshot.ServiceMetrics[0].CPUPercent != nil {
		t.Fatalf("systemd snapshot = %+v", snapshot)
	}
	if err := snapshot.Validate(snapshot.CollectedAt); err != nil {
		t.Fatalf("valid systemd resource snapshot rejected: %v", err)
	}
}

func TestNormalizeSystemdUnitFilesRejectsMalformedRows(t *testing.T) {
	states, err := normalizeSystemdUnitFiles([]byte("ssh.service enabled enabled\nbackup.service static -\n"))
	if err != nil || states["ssh.service"] != "enabled" || states["backup.service"] != "static" {
		t.Fatalf("unit-file state map = %v, err=%v", states, err)
	}
	for _, output := range [][]byte{[]byte("bad unit state\n"), bytes.Repeat([]byte{'x'}, maxSystemdOutput+1)} {
		if _, err = normalizeSystemdUnitFiles(output); err == nil {
			t.Fatalf("invalid unit-file output accepted: %q", output[:min(len(output), 40)])
		}
	}
}

func TestSystemdMetricsUseCumulativeCPUAndExposeMemoryAndRestarts(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemctl is a Linux collector")
	}
	bin := t.TempDir()
	script := filepath.Join(bin, "systemctl")
	body := "#!/bin/sh\n[ \"$1\" = show ] || exit 3\nprintf 'CPUUsageNSec=%s\\nMemoryCurrent=2048\\nNRestarts=4\\n' \"$CPU_USAGE\"\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CPU_USAGE", "1000000000")
	collector := NewSystemd(true, false)
	at := time.Now().UTC()
	services := []Service{{ID: "systemd-api", Name: "api.service", Runtime: "systemd", RuntimeID: "api.service", State: "running"}}
	first, truncated, err := collector.collectSystemdMetrics(context.Background(), services, false, at)
	if err != nil || truncated || len(first) != 1 || first[0].CPUPercent != nil || first[0].MemoryUsedBytes != 2048 || services[0].RestartCount == nil || *services[0].RestartCount != 4 {
		t.Fatalf("first systemd sample = %+v services=%+v truncated=%v err=%v", first, services, truncated, err)
	}
	if err = os.Setenv("CPU_USAGE", "1500000000"); err != nil {
		t.Fatal(err)
	}
	second, _, err := collector.collectSystemdMetrics(context.Background(), services, false, at.Add(time.Second))
	if err != nil || len(second) != 1 || second[0].CPUPercent == nil || *second[0].CPUPercent != 50 || second[0].MemoryUsedBytes != 2048 {
		t.Fatalf("subsequent systemd sample = %+v err=%v", second, err)
	}
}

func TestSystemdMetricsRotateAndKeepLastKnownRestartCounts(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemctl is a Linux collector")
	}
	bin := t.TempDir()
	script := filepath.Join(bin, "systemctl")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n[ \"$1\" = show ] || exit 3\nprintf '%s\\n' 'CPUUsageNSec=1000000000' 'MemoryCurrent=2048' 'NRestarts=1'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	services := make([]Service, 33)
	for i := range services {
		id := fmt.Sprintf("systemd-unit-%02d", i)
		services[i] = Service{ID: id, Name: id + ".service", Runtime: "systemd", RuntimeID: id + ".service", State: "running"}
	}
	collector := NewSystemd(true, false)
	collector.metricsAt[0] = 32
	collector.restartCounts = map[string]uint64{"systemd:systemd-unit-31": 7}
	metrics, truncated, err := collector.collectSystemdMetrics(context.Background(), services, false, time.Now().UTC())
	if err != nil || !truncated || len(metrics) != 32 || services[32].RestartCount == nil || *services[32].RestartCount != 1 || services[31].RestartCount == nil || *services[31].RestartCount != 7 {
		t.Fatalf("rotating systemd sample lost bounds or cached restart counts: metrics=%d truncated=%v selected=%+v cached=%+v err=%v", len(metrics), truncated, services[32], services[31], err)
	}
}

func TestSystemdCollectorIncludesUserManagerAndKeepsSystemResultsOnUserBusFailure(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemctl is a Linux collector")
	}
	bin := t.TempDir()
	script := filepath.Join(bin, "systemctl")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncase \"$1:$2\" in\n  --user:list-units) printf '%s\\n' 'app.service loaded active running User application';;\n  --user:list-unit-files) printf '%s\\n' 'app.service enabled-runtime enabled';;\n  --user:show) printf '%s\\n' 'CPUUsageNSec=1000000000' 'MemoryCurrent=4096' 'NRestarts=1';;\n  list-units:*) printf '%s\\n' 'ssh.service loaded active running OpenSSH';;\n  list-unit-files:*) printf '%s\\n' 'ssh.service enabled enabled';;\n  show:*) printf '%s\\n' 'CPUUsageNSec=1000000000' 'MemoryCurrent=2048' 'NRestarts=2';;\n  *) exit 3;;\nesac\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	snapshot, err := NewSystemd(true, true).Collect(context.Background())
	if err != nil || len(snapshot.Services) != 2 || snapshot.Services[0].Name != "ssh.service" || snapshot.Services[1].Name != "user/app.service" || snapshot.Services[0].ID == snapshot.Services[1].ID {
		t.Fatalf("system and user systemd observations = %+v, err=%v", snapshot, err)
	}
	if err = os.WriteFile(script, []byte("#!/bin/sh\n[ \"$1\" = --user ] || exit 5\nif [ \"$2\" = list-units ]; then printf '%s\\n' 'app.service loaded active running User application'; else printf '%s\\n' 'app.service enabled-runtime enabled'; fi\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	snapshot, err = NewSystemd(false, true).Collect(context.Background())
	if err != nil || len(snapshot.Services) != 1 || snapshot.Services[0].Name != "user/app.service" {
		t.Fatalf("user-only systemd observations = %+v, err=%v", snapshot, err)
	}
	if err = os.WriteFile(script, []byte("#!/bin/sh\n[ \"$1\" = --user ] && exit 4\nif [ \"$1\" = list-units ]; then printf '%s\\n' 'ssh.service loaded active running OpenSSH'; else printf '%s\\n' 'ssh.service enabled enabled'; fi\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	snapshot, err = NewSystemd(true, true).Collect(context.Background())
	if err == nil || len(snapshot.Services) != 1 || snapshot.Services[0].Name != "ssh.service" || snapshot.CollectorStatus != "error" {
		t.Fatalf("systemd user-bus failure lost system observations: %+v, err=%v", snapshot, err)
	}
	if err = os.WriteFile(script, []byte("#!/bin/sh\n[ \"$1\" = list-units ] || exit 6\nprintf '%s\\n' 'ssh.service loaded active running OpenSSH'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	snapshot, err = NewSystemd(true, false).Collect(context.Background())
	if err == nil || len(snapshot.Services) != 1 || snapshot.Services[0].Name != "ssh.service" {
		t.Fatalf("unit-file metadata failure lost service state: %+v, err=%v", snapshot, err)
	}
}

func TestSystemdUserSnapshotKeepsPerUserIdentityAndMetrics(t *testing.T) {
	collector := NewSystemdWithUserSnapshot(false, false, "/unused")
	at := time.Now().UTC().Truncate(time.Second)
	restarts, cpu, memory := uint64(3), uint64(1_000_000_000), uint64(4096)
	snapshot := systemdUserSnapshot{CollectedAt: at, Users: []systemdSnapshotUser{{Name: "alice", Units: "api.service loaded active running API server\n", UnitFiles: "api.service enabled enabled\n"}}, Metrics: []systemdSnapshotMetric{{User: "alice", Unit: "api.service", RestartCount: &restarts, CPUUsageNSec: &cpu, MemoryCurrent: &memory}}}
	services, metrics, err := collector.normalizeUserSnapshot(snapshot)
	if err != nil || len(services) != 1 || services[0].Name != "user/alice/api.service" || services[0].RuntimeID != "user:alice:api.service" || services[0].State != "running" || services[0].UnitFileState != "enabled" || services[0].RestartCount == nil || *services[0].RestartCount != restarts || len(metrics) != 1 || metrics[0].MemoryUsedBytes != memory || metrics[0].CPUPercent != nil {
		t.Fatalf("first multi-user systemd sample = services:%+v metrics:%+v err:%v", services, metrics, err)
	}
	cpu += 2_000_000_000
	snapshot.CollectedAt = at.Add(time.Minute)
	snapshot.Metrics[0].CPUUsageNSec = &cpu
	services, metrics, err = collector.normalizeUserSnapshot(snapshot)
	if err != nil || len(metrics) != 1 || metrics[0].CPUPercent == nil || *metrics[0].CPUPercent != 3.3333333333333335 {
		t.Fatalf("subsequent multi-user systemd metric = %+v err:%v", metrics, err)
	}
	if err := (Snapshot{CollectedAt: snapshot.CollectedAt, Services: services}).Validate(snapshot.CollectedAt); err != nil {
		t.Fatalf("multi-user runtime identity was rejected: %v", err)
	}
}

func TestSystemdHostSnapshotPreservesSystemIdentityAndMetrics(t *testing.T) {
	collector := NewSystemd(false, false)
	at := time.Now().UTC().Truncate(time.Second)
	restarts, cpu, memory := uint64(4), uint64(1_000_000_000), uint64(8192)
	snapshot := systemdHostSnapshot{CollectedAt: at, Units: "ssh.service loaded active running OpenSSH server\n", UnitFiles: "ssh.service enabled enabled\n", Metrics: []systemdHostMetric{{Unit: "ssh.service", RestartCount: &restarts, CPUUsageNSec: &cpu, MemoryCurrent: &memory}}}
	services, metrics, err := collector.normalizeHostSnapshot(snapshot)
	if err != nil || len(services) != 1 || services[0].Name != "ssh.service" || services[0].RuntimeID != "ssh.service" || services[0].UnitFileState != "enabled" || services[0].RestartCount == nil || *services[0].RestartCount != restarts || len(metrics) != 1 || metrics[0].MemoryUsedBytes != memory || metrics[0].CPUPercent != nil {
		t.Fatalf("first host systemd sample = services:%+v metrics:%+v err:%v", services, metrics, err)
	}
	cpu += 1_500_000_000
	snapshot.CollectedAt = at.Add(time.Minute)
	snapshot.Metrics[0].CPUUsageNSec = &cpu
	services, metrics, err = collector.normalizeHostSnapshot(snapshot)
	if err != nil || len(metrics) != 1 || metrics[0].CPUPercent == nil || *metrics[0].CPUPercent != 2.5 {
		t.Fatalf("subsequent host systemd metric = %+v err:%v", metrics, err)
	}
	if err := (Snapshot{CollectedAt: snapshot.CollectedAt, Services: services, ServiceMetrics: metrics}).Validate(snapshot.CollectedAt); err != nil {
		t.Fatalf("host systemd observations were rejected: %v", err)
	}
	snapshot.Metrics[0].Unit = "missing.service"
	if _, _, err := collector.normalizeHostSnapshot(snapshot); err == nil {
		t.Fatal("systemd host metric for an unknown unit was accepted")
	}
}

func TestReadSystemdHostSnapshotRejectsStaleAndSymlinkFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "systemd.json")
	write := func(at time.Time) {
		t.Helper()
		data, err := json.Marshal(systemdHostSnapshot{SchemaVersion: 1, CollectedAt: at, Units: "ssh.service loaded active running OpenSSH\n", UnitFiles: "ssh.service enabled enabled\n", Metrics: []systemdHostMetric{}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	write(now.Add(-4 * time.Minute))
	if _, err := readSystemdHostSnapshot(path, now); err == nil {
		t.Fatal("stale systemd host snapshot accepted")
	}
	outside := path + ".outside"
	write(now)
	if err := os.Rename(path, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if _, err := readSystemdHostSnapshot(path, now); err == nil {
		t.Fatal("symlinked systemd host snapshot accepted")
	}
}

func TestLimitSystemdBatchHandlesExhaustedCombinedLimit(t *testing.T) {
	service := Service{ID: "systemd-one"}
	metric := ServiceMetric{ServiceID: service.ID}
	services, metrics, truncated := limitSystemdBatch([]Service{service}, []ServiceMetric{metric}, -1)
	if !truncated || len(services) != 0 || len(metrics) != 0 {
		t.Fatalf("exhausted systemd limit = services:%v metrics:%v truncated:%v", services, metrics, truncated)
	}
	services, metrics, truncated = limitSystemdBatch([]Service{service}, []ServiceMetric{metric}, 1)
	if truncated || len(services) != 1 || len(metrics) != 1 {
		t.Fatalf("sufficient systemd limit = services:%v metrics:%v truncated:%v", services, metrics, truncated)
	}
}

func TestSystemdUserSnapshotRejectsStaleAndSymlinkFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "systemd-users.json")
	write := func(at time.Time) {
		t.Helper()
		data, err := json.Marshal(systemdUserSnapshot{SchemaVersion: 1, CollectedAt: at, Users: []systemdSnapshotUser{{Name: "alice"}}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	write(now.Add(-4 * time.Minute))
	if _, err := readSystemdUserSnapshot(path, now); err == nil {
		t.Fatal("stale systemd user snapshot accepted")
	}
	outside := path + ".outside"
	write(now)
	if err := os.Rename(path, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if _, err := readSystemdUserSnapshot(path, now); err == nil {
		t.Fatal("symlinked systemd user snapshot accepted")
	}
}

func TestSafeSystemdUnitAcceptsEscapedSystemdCharacters(t *testing.T) {
	for _, unit := range []string{"api.service", `getty@tty\x2dS0.service`, `device\x2dmapper\x2droot.device`} {
		if !safeSystemdUnit(unit) {
			t.Errorf("valid escaped systemd unit rejected: %q", unit)
		}
	}
	for _, unit := range []string{`api\x2.service`, `api\xZZ.service`, `api\x2d../../bad.service`} {
		if safeSystemdUnit(unit) {
			t.Errorf("invalid systemd unit accepted: %q", unit)
		}
	}
}

func TestPM2CollectorSupportsMultipleHomesWithoutPersistingEnvironment(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("PM2 collector test uses a Linux command shim")
	}
	bin := t.TempDir()
	script := filepath.Join(bin, "pm2")
	body := "#!/bin/sh\n[ \"$#\" -eq 1 ] && [ \"$1\" = jlist ] && [ -n \"$PM2_HOME\" ] || exit 3\nprintf '%s\\n' '[{\"name\":\"api\",\"monit\":{\"cpu\":12.5,\"memory\":4096},\"pm2_env\":{\"status\":\"online\",\"namespace\":\"prod\",\"restart_time\":3,\"pm_uptime\":1700000000000,\"env\":{\"DB_PASSWORD\":\"never-store-this\"}}}]'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	snapshot, err := NewPM2([]string{"/home/alice/.pm2", "/home/bob/.pm2"}).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Services) != 2 || snapshot.Services[0].ID == snapshot.Services[1].ID {
		t.Fatalf("PM2 services do not keep separate home identities: %+v", snapshot.Services)
	}
	if len(snapshot.ServiceMetrics) != 2 || snapshot.ServiceMetrics[0].CPUPercent == nil || *snapshot.ServiceMetrics[0].CPUPercent != 12.5 || snapshot.ServiceMetrics[0].MemoryUsedBytes != 4096 || snapshot.Services[0].RestartCount == nil || *snapshot.Services[0].RestartCount != 3 || snapshot.Services[0].StartedAt == nil || !snapshot.Services[0].StartedAt.Equal(time.UnixMilli(1700000000000).UTC()) {
		t.Fatalf("PM2 process resource and lifecycle observations = %+v / %+v", snapshot.ServiceMetrics, snapshot.Services)
	}
	if err = snapshot.Validate(snapshot.CollectedAt); err != nil {
		t.Fatal(err)
	}
	serialized, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serialized), "never-store-this") {
		t.Fatal("PM2 environment value leaked into discovery snapshot")
	}
}

func TestPM2SnapshotSupportsSanitizedMultiUserStateAndRejectsStaleFiles(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	var applications []pm2Entry
	for _, user := range []string{"alice", "bob"} {
		home := filepath.Join(t.TempDir(), user, ".pm2")
		logs := filepath.Join(home, "logs")
		if err := os.MkdirAll(logs, 0700); err != nil {
			t.Fatal(err)
		}
		logPath := filepath.Join(logs, "api-out.log")
		if err := os.WriteFile(logPath, []byte("log\n"), 0600); err != nil {
			t.Fatal(err)
		}
		entry := pm2Entry{PM2Home: home, Name: "api"}
		entry.PM2Env.Status = "online"
		entry.PM2Env.OutLogPath = logPath
		applications = append(applications, entry)
	}
	path := filepath.Join(t.TempDir(), "pm2.json")
	write := func(collected time.Time) {
		t.Helper()
		data, err := json.Marshal(pm2Snapshot{SchemaVersion: 1, CollectedAt: collected, Applications: applications})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(now)
	collector := NewPM2Snapshot(path)
	snapshot, err := collector.Collect(context.Background())
	if err != nil || len(snapshot.Services) != 2 || snapshot.Services[0].ID == snapshot.Services[1].ID {
		t.Fatalf("multi-user PM2 snapshot = %+v, err=%v", snapshot, err)
	}
	if !snapshot.Services[0].ObservedAt.Equal(now) {
		t.Fatalf("PM2 service timestamp = %s, want host collection time %s", snapshot.Services[0].ObservedAt, now)
	}
	files, err := collector.LogFiles(context.Background())
	if err != nil || len(files) != 2 {
		t.Fatalf("PM2 snapshot log paths = %#v, err=%v", files, err)
	}
	write(now.Add(-4 * time.Minute))
	if _, err = collector.Collect(context.Background()); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("stale PM2 snapshot error = %v", err)
	}
}

func TestPM2CollectorPreservesReachableHomesWhenAnotherHomeFails(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("PM2 collector test uses a Linux command shim")
	}
	bin := t.TempDir()
	command := filepath.Join(bin, "pm2")
	body := "#!/bin/sh\n[ \"$1\" = jlist ] || exit 3\nif [ \"$PM2_HOME\" = /home/alice/.pm2 ]; then printf '%s\\n' '[{\"name\":\"api\",\"pm2_env\":{\"status\":\"online\"}}]'; else echo inaccessible >&2; exit 2; fi\n"
	if err := os.WriteFile(command, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	snapshot, err := NewPM2([]string{"/home/alice/.pm2", "/home/bob/.pm2"}).Collect(context.Background())
	if err == nil || snapshot.CollectorStatus != "error" || len(snapshot.Services) != 1 || snapshot.Services[0].Name != "api" || !strings.Contains(snapshot.CollectorError, "PM2 home 2") {
		t.Fatalf("partial PM2 observation = %+v, err=%v", snapshot, err)
	}
	if err = snapshot.Validate(snapshot.CollectedAt); err != nil {
		t.Fatalf("partial PM2 observation is invalid: %v", err)
	}
}

func TestPM2ResourceSamplesRotatePastBound(t *testing.T) {
	collector := NewPM2(nil)
	samples := make([]ServiceMetric, maxPM2MetricSamples+1)
	for i := range samples {
		samples[i].ServiceID = fmt.Sprintf("pm2-%d", i)
	}
	first := collector.nextMetricBatch(samples)
	second := collector.nextMetricBatch(samples)
	if len(first) != maxPM2MetricSamples || first[0].ServiceID != "pm2-0" || first[len(first)-1].ServiceID != "pm2-31" || len(second) != maxPM2MetricSamples || second[0].ServiceID != "pm2-32" || second[1].ServiceID != "pm2-0" {
		t.Fatalf("PM2 metric batches did not rotate: first=%+v second=%+v", first, second)
	}
}

func TestPM2LogFilesStayInsideConfiguredHomeLogs(t *testing.T) {
	home := t.TempDir()
	logsDir := filepath.Join(home, "logs")
	binDir := t.TempDir()
	if err := os.Mkdir(logsDir, 0700); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(logsDir, "api-out.log")
	errPath := filepath.Join(logsDir, "api-error.log")
	if err := os.WriteFile(outPath, []byte("out\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(errPath, []byte("err\n"), 0600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(home, "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(logsDir, "escape.log")); err != nil {
		t.Fatal(err)
	}
	entries, err := json.Marshal([]map[string]any{
		{"name": "api", "pm2_env": map[string]string{"pm_out_log_path": outPath, "pm_err_log_path": errPath}},
		{"name": "escape", "pm2_env": map[string]string{"pm_out_log_path": outside}},
		{"name": "symlink", "pm2_env": map[string]string{"pm_out_log_path": filepath.Join(logsDir, "escape.log")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(home, "mock-jlist.json"), entries, 0600); err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(binDir, "pm2")
	if err = os.WriteFile(command, []byte("#!/bin/sh\nexec /bin/cat \"$PM2_HOME/mock-jlist.json\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	files, err := NewPM2([]string{home}).LogFiles(context.Background())
	if err != nil || len(files) != 2 || files[outPath] != "api" || files[errPath] != "api" {
		t.Fatalf("PM2 log paths = %#v, err=%v", files, err)
	}
}

func TestPM2LogFilesPreserveReachableHomesWhenAnotherHomeFails(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("PM2 collector test uses a Linux command shim")
	}
	home := t.TempDir()
	logsDir := filepath.Join(home, "logs")
	if err := os.Mkdir(logsDir, 0700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logsDir, "api-out.log")
	if err := os.WriteFile(logPath, []byte("existing\n"), 0600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	command := filepath.Join(bin, "pm2")
	body := "#!/bin/sh\n[ \"$1\" = jlist ] || exit 3\nif [ \"$PM2_HOME\" = \"" + home + "\" ]; then printf '%s\\n' '[{\"name\":\"api\",\"pm2_env\":{\"status\":\"online\",\"pm_out_log_path\":\"" + logPath + "\"}}]'; else exit 2; fi\n"
	if err := os.WriteFile(command, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	files, err := NewPM2([]string{home, filepath.Join(t.TempDir(), "inaccessible")}).LogFiles(context.Background())
	if err == nil || len(files) != 1 || files[logPath] != "api" {
		t.Fatalf("partial PM2 log sources = %#v, err=%v", files, err)
	}
}

func TestPM2QueryHonorsCallerCancellation(t *testing.T) {
	binDir := t.TempDir()
	command := filepath.Join(binDir, "pm2")
	if err := os.WriteFile(command, []byte("#!/bin/sh\nexec /bin/sleep 5\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := readPM2Home(ctx, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatalf("PM2 query cancellation error = %v", err)
	}
}

func TestDockerCollectorReadsMetadataAndBoundedResourceMetricsFromUnixSocket(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			_ = json.NewEncoder(w).Encode(map[string]string{"ApiVersion": "1.52", "MinAPIVersion": "1.44"})
		case "/v1.44/containers/json":
			if r.URL.Query().Get("all") != "1" {
				http.Error(w, "bad request", 400)
				return
			}
			_ = json.NewEncoder(w).Encode([]containerSummary{
				{ID: "abc123", Names: []string{"/web-1"}, Image: "nginx:1.27", State: "running", Status: "Up 3 minutes (healthy)", Labels: map[string]string{"com.docker.compose.project": "site", "com.docker.compose.service": "web", "com.docker.compose.container-number": "1"}},
				{ID: "abc456", Names: []string{"/old-worker"}, Image: "worker:1.0", State: "exited", Status: "Exited (17)"},
			})
		case "/v1.44/containers/abc123/stats":
			if r.URL.Query().Get("stream") != "false" {
				http.Error(w, "bad request", 400)
				return
			}
			_, _ = io.WriteString(w, `{"cpu_stats":{"cpu_usage":{"total_usage":300,"percpu_usage":[1,1]},"system_cpu_usage":1000,"online_cpus":2},"precpu_stats":{"cpu_usage":{"total_usage":100},"system_cpu_usage":900},"memory_stats":{"usage":1000,"limit":2000,"stats":{"total_inactive_file":200}}}`)
		case "/v1.44/containers/abc123/json":
			_ = json.NewEncoder(w).Encode(map[string]any{"RestartCount": 2, "State": map[string]any{"StartedAt": time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "FinishedAt": "0001-01-01T00:00:00Z", "ExitCode": 0}})
		case "/v1.44/containers/abc456/json":
			_ = json.NewEncoder(w).Encode(map[string]any{"RestartCount": 3, "State": map[string]any{"StartedAt": time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano), "FinishedAt": time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano), "ExitCode": 17}})
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Shutdown(context.Background())
	snapshot, err := NewDocker(socket).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.CollectorStatus != "ok" || len(snapshot.Services) != 2 {
		t.Fatalf("Docker observation: %+v", snapshot)
	}
	services := map[string]Service{}
	for _, service := range snapshot.Services {
		services[service.RuntimeID] = service
	}
	running, exited := services["abc123"], services["abc456"]
	if running.ComposeService != "web" || running.State != "running" || running.RestartCount == nil || *running.RestartCount != 2 || running.StartedAt == nil || running.ExitCode != nil || exited.State != "exited" || exited.RestartCount == nil || *exited.RestartCount != 3 || exited.StartedAt == nil || exited.ExitCode == nil || *exited.ExitCode != 17 || snapshot.DetailsTruncated {
		t.Fatalf("Docker inspect metadata: running=%+v exited=%+v truncated=%t", running, exited, snapshot.DetailsTruncated)
	}
	if len(snapshot.ServiceMetrics) != 1 || snapshot.ServiceMetrics[0].MemoryUsedBytes != 800 || snapshot.ServiceMetrics[0].MemoryLimitBytes != 2000 || snapshot.ServiceMetrics[0].CPUPercent == nil || *snapshot.ServiceMetrics[0].CPUPercent != 400 {
		t.Fatalf("Docker resource metrics: %+v", snapshot.ServiceMetrics)
	}
	if err = snapshot.Validate(snapshot.CollectedAt); err != nil {
		t.Fatalf("valid resource metrics were rejected: %v", err)
	}
	if _, err = os.Stat(socket); err != nil {
		t.Fatal(err)
	}
}

func TestDockerDetailsRotatePastBatchCap(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"RestartCount":1,"State":{}}`)
	}))
	defer server.Close()
	address := strings.TrimPrefix(server.URL, "http://")
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", address)
	}}}
	containers := make([]containerSummary, maxDockerMetricSamples+1)
	for i := range containers {
		containers[i].ID = fmt.Sprintf("container-%03d", i)
	}
	docker := NewDocker("")
	first, firstTruncated, err := docker.collectServiceDetails(context.Background(), client, "v1.44", containers, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	second, secondTruncated, err := docker.collectServiceDetails(context.Background(), client, "v1.44", containers, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool, len(containers))
	for id := range first {
		seen[id] = true
	}
	for id := range second {
		seen[id] = true
	}
	if len(first) != maxDockerMetricSamples || len(second) != maxDockerMetricSamples || !firstTruncated || !secondTruncated || len(seen) != len(containers) {
		t.Fatalf("Docker details batches: first=%d second=%d union=%d truncated=%t/%t", len(first), len(second), len(seen), firstTruncated, secondTruncated)
	}
}

func TestDockerComposeHealthUsesEngineHealthAndDistinguishesUnknown(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	health, state, present, replicas, missingHealth := "healthy", "running", true, false, false
	healthByID := map[string]string{}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			_ = json.NewEncoder(w).Encode(map[string]string{"ApiVersion": "1.41", "MinAPIVersion": "1.24"})
		case "/v1.41/containers/json":
			if r.URL.Query().Get("all") != "1" || !strings.Contains(r.URL.Query().Get("filters"), "com.docker.compose.project=site") || !strings.Contains(r.URL.Query().Get("filters"), "com.docker.compose.service=web") {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			if present {
				containers := []containerSummary{{ID: "abc123", State: state}}
				if replicas {
					containers = append(containers, containerSummary{ID: "abc456", State: state})
				}
				_ = json.NewEncoder(w).Encode(containers)
			} else {
				_, _ = io.WriteString(w, "[]")
			}
		case "/v1.41/containers/abc123/json", "/v1.41/containers/abc456/json":
			if missingHealth {
				_, _ = io.WriteString(w, `{"State":{}}`)
				return
			}
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1.41/containers/"), "/json")
			status := healthByID[id]
			if status == "" {
				status = health
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"State": map[string]any{"Health": map[string]string{"Status": status}}})
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Shutdown(context.Background())
	docker := NewDocker(socket)
	for _, test := range []struct {
		name          string
		present       bool
		state         string
		health        string
		healthByID    map[string]string
		replicas      bool
		missingHealth bool
		want          string
	}{
		{name: "healthy", present: true, state: "running", health: "healthy", want: "healthy"},
		{name: "unhealthy", present: true, state: "running", health: "unhealthy", want: "down"},
		{name: "replica unhealthy", present: true, state: "running", replicas: true, healthByID: map[string]string{"abc123": "healthy", "abc456": "unhealthy"}, want: "down"},
		{name: "starting", present: true, state: "running", health: "starting", want: "unknown"},
		{name: "missing health metadata", present: true, state: "running", missingHealth: true, want: "unknown"},
		{name: "stopped", present: true, state: "exited", health: "", want: "down"},
		{name: "missing", present: false, want: "down"},
	} {
		t.Run(test.name, func(t *testing.T) {
			present, state, health, replicas, missingHealth, healthByID = test.present, test.state, test.health, test.replicas, test.missingHealth, test.healthByID
			got, err := docker.ComposeHealth(context.Background(), "site", "web")
			if err != nil || got != test.want {
				t.Fatalf("ComposeHealth() = %q, %v; want %q", got, err, test.want)
			}
		})
	}
	if got, err := docker.ComposeHealth(context.Background(), "site;id", "web"); err == nil || got != "unknown" {
		t.Fatalf("unsafe selector result = %q, %v", got, err)
	}
}

func TestDockerMetricSampleBatchRotatesPastTheCap(t *testing.T) {
	containers := make([]containerSummary, maxDockerMetricSamples+1)
	for i := range containers {
		containers[i].ID = fmt.Sprintf("container-%03d", i)
	}
	collector := NewDocker("unused")
	first, truncated := collector.nextStatsBatch(containers)
	if !truncated || len(first) != maxDockerMetricSamples || first[0].ID != "container-000" || first[len(first)-1].ID != "container-127" {
		t.Fatalf("first Docker stats batch has %d containers (truncated=%v): %+v", len(first), truncated, first[:min(len(first), 2)])
	}
	second, truncated := collector.nextStatsBatch(containers)
	if !truncated || len(second) != maxDockerMetricSamples || second[0].ID != "container-128" {
		t.Fatalf("second Docker stats batch did not rotate: count=%d truncated=%v first=%+v", len(second), truncated, second[:min(len(second), 2)])
	}
}

func TestSnapshotRejectsUnboundOrInvalidServiceMetrics(t *testing.T) {
	at := time.Now().UTC()
	service := Service{ID: "docker-web", Name: "web", Runtime: "docker", RuntimeID: "container-1", State: "running", ObservedAt: at}
	base := Snapshot{CollectedAt: at, Services: []Service{service}}
	unknown := base
	unknown.ServiceMetrics = []ServiceMetric{{ServiceID: "docker-other", CollectedAt: at}}
	if unknown.Validate(at) == nil {
		t.Fatal("metric for an unreported service was accepted")
	}
	invalidMemory := base
	invalidMemory.ServiceMetrics = []ServiceMetric{{ServiceID: service.ID, CollectedAt: at, MemoryUsedBytes: 2, MemoryLimitBytes: 1}}
	if invalidMemory.Validate(at) == nil {
		t.Fatal("memory usage above the reported limit was accepted")
	}
	tooMany := base
	tooMany.ServiceMetrics = make([]ServiceMetric, maxDockerMetricSamples+1)
	if tooMany.Validate(at) == nil {
		t.Fatal("unbounded service metric batch was accepted")
	}
	restartCount := uint64(2)
	dockerLifecycle := base
	started := at.Add(-time.Minute)
	dockerLifecycle.Services = []Service{{ID: "docker-web", Name: "web", Runtime: "docker", RuntimeID: "container-1", State: "running", RestartCount: &restartCount, StartedAt: &started, ObservedAt: at}}
	if err := dockerLifecycle.Validate(at); err != nil {
		t.Fatalf("Docker lifecycle metadata was rejected: %v", err)
	}
	invalidLifecycle := base
	invalidLifecycle.Services = []Service{{ID: "docker-web", Name: "web", Runtime: "process", RuntimeID: "nginx", State: "running", RestartCount: &restartCount, ObservedAt: at}}
	if invalidLifecycle.Validate(at) == nil {
		t.Fatal("Docker restart metadata on a process candidate was accepted")
	}
	futureStart := at.Add(2 * time.Minute)
	serviceWithFutureStart := base
	serviceWithFutureStart.Services = []Service{{ID: "pm2-web", Name: "web", Runtime: "pm2", RuntimeID: "default/web", State: "running", StartedAt: &futureStart, ObservedAt: at}}
	if serviceWithFutureStart.Validate(at) == nil {
		t.Fatal("future PM2 start time was accepted")
	}
}

func TestServiceMetricBatchValidatesHistoricalReplayAndBounds(t *testing.T) {
	now := time.Now().UTC()
	cpu := 25.0
	batch := ServiceMetricBatch{Metrics: []ServiceMetric{
		{ServiceID: "docker-web", CollectedAt: now.Add(-2 * time.Hour), MemoryUsedBytes: 5},
		{ServiceID: "pm2-worker", CollectedAt: now.Add(-time.Hour), CPUPercent: &cpu},
	}}
	if err := batch.Validate(now); err != nil {
		t.Fatalf("valid offline samples were rejected: %v", err)
	}
	sameBucket := ServiceMetricBatch{Metrics: []ServiceMetric{{ServiceID: "docker-web", CollectedAt: now}, {ServiceID: "docker-web", CollectedAt: now.Add(20 * time.Second)}}}
	if err := sameBucket.Validate(now); err != nil {
		t.Fatalf("samples in one storage bucket should be safely deduplicated: %v", err)
	}
	future := ServiceMetricBatch{Metrics: []ServiceMetric{{ServiceID: "docker-web", CollectedAt: now.Add(2 * time.Minute)}}}
	if future.Validate(now) == nil {
		t.Fatal("future service metrics were accepted")
	}
	tooMany := ServiceMetricBatch{Metrics: make([]ServiceMetric, 129)}
	if tooMany.Validate(now) == nil {
		t.Fatal("oversized service metric batch was accepted")
	}
	invalidMemory := ServiceMetricBatch{Metrics: []ServiceMetric{{ServiceID: "docker-web", CollectedAt: now, MemoryUsedBytes: 2, MemoryLimitBytes: 1}}}
	if invalidMemory.Validate(now) == nil {
		t.Fatal("service memory above its limit was accepted")
	}
}
