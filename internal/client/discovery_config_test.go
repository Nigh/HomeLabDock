package client

import (
	"errors"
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
		MetricsInterval:  30 * time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("New rejected independent collectors: %v", err)
	}
	if c.docker == nil || c.systemd == nil || c.pm2 == nil {
		t.Fatal("not all configured collectors were initialized")
	}
}

func TestCombineDiscoveryResultsKeepsSuccessfulCollectorsOnPartialFailure(t *testing.T) {
	at := time.Now().UTC()
	snapshot := combineDiscoveryResults(at,
		discoveryResult{snapshot: discovery.Snapshot{Services: []discovery.Service{{ID: "systemd-ssh", Name: "ssh.service", Runtime: "systemd", RuntimeID: "ssh.service", State: "running"}}}},
		discoveryResult{snapshot: discovery.Snapshot{Services: []discovery.Service{{ID: "systemd-user-app", Name: "user/app.service", Runtime: "systemd", RuntimeID: "user:app.service", State: "running"}}}, err: errors.New("user systemd bus unavailable")},
		discoveryResult{err: errors.New("PM2 daemon unavailable")},
	)
	if snapshot.CollectorStatus != "error" || !strings.Contains(snapshot.CollectorError, "PM2 daemon unavailable") || len(snapshot.Services) != 2 || !snapshot.Services[0].ObservedAt.Equal(at) || !snapshot.Services[1].ObservedAt.Equal(at) {
		t.Fatalf("partial collector result = %+v", snapshot)
	}
}

func TestCombineDiscoveryResultsCapsMergedServices(t *testing.T) {
	at := time.Now().UTC()
	services := make([]discovery.Service, 2049)
	for i := range services {
		services[i] = discovery.Service{ID: "runtime-" + strconv.Itoa(i), Name: "service", Runtime: "systemd", RuntimeID: "service", State: "running"}
	}
	snapshot := combineDiscoveryResults(at, discoveryResult{snapshot: discovery.Snapshot{Services: services}})
	if snapshot.CollectorStatus != "error" || len(snapshot.Services) != 2048 || !strings.Contains(snapshot.CollectorError, "capped") {
		t.Fatalf("combined discovery was not bounded: status=%s services=%d error=%q", snapshot.CollectorStatus, len(snapshot.Services), snapshot.CollectorError)
	}
}
