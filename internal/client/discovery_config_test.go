package client

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Nigh/HomeLabDock/internal/discovery"
)

func TestNewAllowsConcurrentRuntimeCollectors(t *testing.T) {
	c, err := New(Config{
		ServerURL:        "https://ops.example.com",
		Name:             "mixed-host",
		SSH:              "127.0.0.1:22",
		DataDir:          t.TempDir(),
		Token:            "enrollment-token",
		DockerSocket:     "/var/run/docker.sock",
		SystemdDiscovery: true,
		PM2Homes:         []string{"/home/ops/.pm2"},
		ProcessNames:     []string{"my-app"},
		MetricsInterval:  30 * time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("New rejected independent collectors: %v", err)
	}
	if c.docker == nil || c.systemd == nil || c.pm2 == nil || c.process == nil {
		t.Fatal("not all configured collectors were initialized")
	}
	if len(c.sem) != 0 || cap(c.sem) != maxStreams {
		t.Fatalf("default stream limit = %d, want %d", cap(c.sem), maxStreams)
	}
}

func TestNewUsesPM2SnapshotInsteadOfLocalHomes(t *testing.T) {
	dir := t.TempDir()
	snapshot := filepath.Join(dir, "pm2.json")
	if err := os.WriteFile(snapshot, []byte(`{"schema_version":1,"collected_at":"`+time.Now().UTC().Format(time.RFC3339)+`","applications":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{ServerURL: "https://ops.example.com", Name: "snapshot-host", SSH: "127.0.0.1:22", DataDir: filepath.Join(dir, "data"), Token: "enrollment-token", PM2Snapshot: snapshot}, nil)
	if err != nil {
		t.Fatalf("New rejected PM2 snapshot source: %v", err)
	}
	if c.pm2 == nil {
		t.Fatal("PM2 snapshot collector was not initialized")
	}
	if _, err = c.pm2.Collect(context.Background()); err != nil {
		t.Fatalf("PM2 snapshot collector was not selected: %v", err)
	}
	_, err = New(Config{ServerURL: "https://ops.example.com", Name: "mixed-host", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "enrollment-token", PM2Homes: []string{"/home/ops/.pm2"}, PM2Snapshot: "/run/homelabdock/pm2.json"}, nil)
	if err == nil || !strings.Contains(err.Error(), "either PM2 homes or a PM2 snapshot") {
		t.Fatalf("ambiguous PM2 source configuration error = %v", err)
	}
	_, err = New(Config{ServerURL: "https://ops.example.com", Name: "relative-host", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "enrollment-token", PM2Snapshot: "pm2.json"}, nil)
	if err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("relative PM2 snapshot path error = %v", err)
	}
}

func TestNewUsesSystemdUserSnapshot(t *testing.T) {
	dir := t.TempDir()
	snapshot := filepath.Join(dir, "systemd-users.json")
	data := `{"schema_version":1,"collected_at":"` + time.Now().UTC().Format(time.RFC3339) + `","users":[{"name":"alice","units":"api.service loaded active running API server\n","unit_files":"api.service enabled enabled\n"}],"metrics":[]}`
	if err := os.WriteFile(snapshot, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{ServerURL: "https://ops.example.com", Name: "snapshot-host", SSH: "127.0.0.1:22", DataDir: filepath.Join(dir, "data"), Token: "enrollment-token", SystemdUserSnapshot: snapshot}, nil)
	if err != nil {
		t.Fatalf("New rejected systemd user snapshot: %v", err)
	}
	collected, err := c.systemd.Collect(context.Background())
	if err != nil || len(collected.Services) != 1 || collected.Services[0].Name != "user/alice/api.service" {
		t.Fatalf("systemd user snapshot collector = %+v err=%v", collected, err)
	}
	_, err = New(Config{ServerURL: "https://ops.example.com", Name: "relative-host", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "enrollment-token", SystemdUserSnapshot: "systemd-users.json"}, nil)
	if err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("relative systemd user snapshot path error = %v", err)
	}
}

func TestNewUsesSystemdHostSnapshot(t *testing.T) {
	dir := t.TempDir()
	snapshot := filepath.Join(dir, "systemd.json")
	data := `{"schema_version":1,"collected_at":"` + time.Now().UTC().Format(time.RFC3339) + `","units":"ssh.service loaded active running OpenSSH server\n","unit_files":"ssh.service enabled enabled\n","metrics":[]}`
	if err := os.WriteFile(snapshot, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{ServerURL: "https://ops.example.com", Name: "snapshot-host", SSH: "127.0.0.1:22", DataDir: filepath.Join(dir, "data"), Token: "enrollment-token", SystemdSnapshot: snapshot}, nil)
	if err != nil {
		t.Fatalf("New rejected systemd snapshot: %v", err)
	}
	collected, err := c.systemd.Collect(context.Background())
	if err != nil || len(collected.Services) != 1 || collected.Services[0].Name != "ssh.service" {
		t.Fatalf("systemd host snapshot collector = %+v err=%v", collected, err)
	}
	_, err = New(Config{ServerURL: "https://ops.example.com", Name: "relative-host", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "enrollment-token", SystemdSnapshot: "systemd.json"}, nil)
	if err == nil || !strings.Contains(err.Error(), "absolute path") {
		t.Fatalf("relative systemd snapshot path error = %v", err)
	}
}

func TestNewAppliesBoundedStreamLimit(t *testing.T) {
	for _, limit := range []int{0, 1, 64, 256} {
		c, err := New(Config{ServerURL: "https://ops.example.com", Name: "node", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "token", MaxStreams: limit}, nil)
		if err != nil {
			t.Fatalf("limit %d rejected: %v", limit, err)
		}
		want := limit
		if want == 0 {
			want = maxStreams
		}
		if cap(c.sem) != want {
			t.Fatalf("limit %d produced semaphore size %d", limit, cap(c.sem))
		}
	}
	for _, limit := range []int{-1, 257} {
		if _, err := New(Config{ServerURL: "https://ops.example.com", Name: "node", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "token", MaxStreams: limit}, nil); err == nil {
			t.Fatalf("out-of-range limit %d accepted", limit)
		}
	}
}

func TestNewValidatesReconnectDelayBounds(t *testing.T) {
	base := Config{ServerURL: "https://ops.example.com", Name: "node", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "token"}
	for _, config := range []Config{
		{ServerURL: base.ServerURL, Name: base.Name, SSH: base.SSH, DataDir: t.TempDir(), Token: base.Token, ReconnectMin: time.Second, ReconnectMax: 5 * time.Second},
		{ServerURL: base.ServerURL, Name: base.Name, SSH: base.SSH, DataDir: t.TempDir(), Token: base.Token},
	} {
		if _, err := New(config, nil); err != nil {
			t.Fatalf("valid reconnect delays rejected: %v", err)
		}
	}
	for _, bounds := range [][2]time.Duration{{time.Millisecond, time.Second}, {5 * time.Second, time.Second}, {time.Second, 6 * time.Minute}} {
		config := base
		config.DataDir = t.TempDir()
		config.ReconnectMin, config.ReconnectMax = bounds[0], bounds[1]
		if _, err := New(config, nil); err == nil {
			t.Fatalf("invalid reconnect bounds %v accepted", bounds)
		}
	}
}

func TestNewValidatesHeartbeatInterval(t *testing.T) {
	for _, interval := range []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute} {
		_, err := New(Config{ServerURL: "https://ops.example.com", Name: "node", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "token", HeartbeatInterval: interval}, nil)
		if err != nil {
			t.Fatalf("heartbeat interval %s rejected: %v", interval, err)
		}
	}
	for _, interval := range []time.Duration{time.Second, 3 * time.Minute} {
		if _, err := New(Config{ServerURL: "https://ops.example.com", Name: "node", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "token", HeartbeatInterval: interval}, nil); err == nil {
			t.Fatalf("heartbeat interval %s accepted", interval)
		}
	}
}

func TestNewConfiguresBoundedOfflineQueues(t *testing.T) {
	for _, value := range []int{0, 1, 32, 64} {
		c, err := New(Config{ServerURL: "https://ops.example.com", Name: "node", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "token", OfflineQueueMB: value}, nil)
		if err != nil {
			t.Fatalf("queue size %d rejected: %v", value, err)
		}
		want := value << 20
		if value == 0 {
			want = defaultOfflineQueueLimit
		}
		if c.queue.limit != want || c.logQueue.limit != want {
			t.Fatalf("queue size %d gave limits metrics=%d logs=%d, want %d", value, c.queue.limit, c.logQueue.limit, want)
		}
	}
	for _, value := range []int{-1, 65} {
		if _, err := New(Config{ServerURL: "https://ops.example.com", Name: "node", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "token", OfflineQueueMB: value}, nil); err == nil {
			t.Fatalf("out-of-range queue size %d accepted", value)
		}
	}
}

func TestNewValidatesUploadBatchSize(t *testing.T) {
	for _, value := range []int{0, 1, 64, 128} {
		c, err := New(Config{ServerURL: "https://ops.example.com", Name: "node", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "token", UploadBatchSize: value}, nil)
		if err != nil {
			t.Fatalf("batch size %d rejected: %v", value, err)
		}
		want := value
		if want == 0 {
			want = maxUploadBatchSize
		}
		if c.cfg.UploadBatchSize != want {
			t.Fatalf("batch size %d produced %d, want %d", value, c.cfg.UploadBatchSize, want)
		}
	}
	for _, value := range []int{-1, 129} {
		if _, err := New(Config{ServerURL: "https://ops.example.com", Name: "node", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "token", UploadBatchSize: value}, nil); err == nil {
			t.Fatalf("out-of-range batch size %d accepted", value)
		}
	}
}

func TestCombineDiscoveryResultsKeepsSuccessfulCollectorsOnPartialFailure(t *testing.T) {
	at := time.Now().UTC()
	snapshot := combineDiscoveryResults(at,
		discoveryResult{runtime: "systemd", snapshot: discovery.Snapshot{Services: []discovery.Service{{ID: "systemd-ssh", Name: "ssh.service", Runtime: "systemd", RuntimeID: "ssh.service", State: "running"}}}},
		discoveryResult{runtime: "docker", snapshot: discovery.Snapshot{Services: []discovery.Service{{ID: "docker-web", Name: "web", Runtime: "docker", RuntimeID: "container-1", State: "running"}}, ServiceMetrics: []discovery.ServiceMetric{{ServiceID: "docker-web", MemoryUsedBytes: 1234}}}},
		discoveryResult{runtime: "pm2", err: errors.New("PM2 daemon unavailable")},
	)
	if snapshot.CollectorStatus != "error" || !strings.Contains(snapshot.CollectorError, "PM2 daemon unavailable") || snapshot.Collectors["docker"] != "ok" || snapshot.Collectors["pm2"] != "error" || len(snapshot.Services) != 2 || !snapshot.Services[0].ObservedAt.Equal(at) || !snapshot.Services[1].ObservedAt.Equal(at) || len(snapshot.ServiceMetrics) != 1 || !snapshot.ServiceMetrics[0].CollectedAt.Equal(at) || snapshot.Validate(at) != nil {
		t.Fatalf("partial collector result = %+v", snapshot)
	}
}

func TestCombineDiscoveryResultsCapsMergedServices(t *testing.T) {
	at := time.Now().UTC()
	services := make([]discovery.Service, 2049)
	for i := range services {
		services[i] = discovery.Service{ID: "runtime-" + strconv.Itoa(i), Name: "service", Runtime: "systemd", RuntimeID: "service", State: "running"}
	}
	snapshot := combineDiscoveryResults(at, discoveryResult{snapshot: discovery.Snapshot{Services: services, ServiceMetrics: []discovery.ServiceMetric{{ServiceID: services[2048].ID, MemoryUsedBytes: 5}}}})
	if snapshot.CollectorStatus != "error" || len(snapshot.Services) != 2048 || !strings.Contains(snapshot.CollectorError, "capped") || len(snapshot.ServiceMetrics) != 0 || !snapshot.MetricsTruncated || snapshot.Validate(at) != nil {
		t.Fatalf("combined discovery was not bounded: status=%s services=%d error=%q", snapshot.CollectorStatus, len(snapshot.Services), snapshot.CollectorError)
	}
}

func TestCombineDiscoveryResultsRotatesMetricsAcrossCollectorsWithinUploadBound(t *testing.T) {
	at := time.Now().UTC()
	dockerServices := make([]discovery.Service, 128)
	dockerMetrics := make([]discovery.ServiceMetric, 128)
	for i := range dockerServices {
		id := "docker-" + strconv.Itoa(i)
		dockerServices[i] = discovery.Service{ID: id, Name: id, Runtime: "docker", RuntimeID: id, State: "running"}
		dockerMetrics[i] = discovery.ServiceMetric{ServiceID: id}
	}
	pm2Services := make([]discovery.Service, 32)
	pm2Metrics := make([]discovery.ServiceMetric, 32)
	for i := range pm2Services {
		id := "pm2-" + strconv.Itoa(i)
		pm2Services[i] = discovery.Service{ID: id, Name: id, Runtime: "pm2", RuntimeID: "default/" + id, State: "running"}
		pm2Metrics[i] = discovery.ServiceMetric{ServiceID: id}
	}
	results := []discoveryResult{
		{runtime: "docker", snapshot: discovery.Snapshot{Services: dockerServices, ServiceMetrics: dockerMetrics}},
		{runtime: "pm2", snapshot: discovery.Snapshot{Services: pm2Services, ServiceMetrics: pm2Metrics}},
	}
	seen := make(map[string]bool, 160)
	offset := 0
	for cycle := 0; cycle < 5; cycle++ {
		snapshot, nextOffset := combineDiscoveryResultsAtOffset(at, offset, results...)
		if len(snapshot.ServiceMetrics) != 128 || !snapshot.MetricsTruncated || snapshot.Validate(at) != nil {
			t.Fatalf("cycle %d snapshot count=%d truncated=%v validation=%v", cycle, len(snapshot.ServiceMetrics), snapshot.MetricsTruncated, snapshot.Validate(at))
		}
		for _, metric := range snapshot.ServiceMetrics {
			seen[metric.ServiceID] = true
		}
		offset = nextOffset
	}
	if len(seen) != 160 {
		t.Fatalf("rotating snapshot sampling covered %d of 160 services", len(seen))
	}
}
