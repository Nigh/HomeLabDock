package healthcheck

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Nigh/HomeLabDock/internal/inventory"
)

func TestRunHTTPAndTCP(t *testing.T) {
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer httpServer.Close()
	for _, target := range []struct {
		check inventory.HealthCheck
		want  string
	}{
		{inventory.HealthCheck{Type: "http", Target: httpServer.URL}, "healthy"},
		{inventory.HealthCheck{Type: "tcp", Target: httpServer.Listener.Addr().String()}, "healthy"},
	} {
		result := Run(context.Background(), "web", "nas", target.check, "/proc", "")
		if result.State != target.want || result.ProbeNode != "nas" || result.CheckedAt.IsZero() {
			t.Fatalf("probe result = %+v", result)
		}
	}
}

func TestICMPHealthCheckUsesPingAndReportsUnavailableSeparately(t *testing.T) {
	bin := t.TempDir()
	ping := filepath.Join(bin, "ping")
	for _, tc := range []struct {
		exit, state, detail string
	}{{"0", "healthy", ""}, {"1", "down", "no ICMP reply"}, {"2", "unknown", "ICMP probe unavailable"}} {
		if err := os.WriteFile(ping, []byte("#!/bin/sh\n[ \"$1\" = \"-n\" ] || exit 2\nexit "+tc.exit+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		got := Run(context.Background(), "web", "probe", inventory.HealthCheck{Type: "icmp", Target: "192.0.2.2", Timeout: 1}, "/proc", "")
		if got.State != tc.state || got.Detail != tc.detail {
			t.Fatalf("ICMP exit %s returned %+v", tc.exit, got)
		}
	}
	if err := os.WriteFile(ping, []byte("#!/bin/sh\n/bin/sleep 5\n"), 0700); err != nil {
		t.Fatal(err)
	}
	got := Run(context.Background(), "web", "probe", inventory.HealthCheck{Type: "icmp", Target: "192.0.2.2", Timeout: 1}, "/proc", "")
	if got.State != "down" || got.Detail != "timeout" {
		t.Fatalf("timed out ICMP probe returned %+v", got)
	}
	t.Setenv("PATH", t.TempDir())
	got = Run(context.Background(), "web", "probe", inventory.HealthCheck{Type: "icmp", Target: "192.0.2.2"}, "/proc", "")
	if got.State != "unknown" || got.Detail != "ICMP utility unavailable" {
		t.Fatalf("missing ping utility returned %+v", got)
	}
	got = Run(context.Background(), "web", "probe", inventory.HealthCheck{Type: "icmp", Target: "-n"}, "/proc", "")
	if got.State != "unknown" || got.Detail != "invalid ICMP target" {
		t.Fatalf("invalid ICMP target returned %+v", got)
	}
}

func TestCustomHealthCheckRunsArgvWithoutInheritingClientEnvironment(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "probe")
	output := filepath.Join(dir, "environment")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s' \"${HOMELABDOCK_NODE_TOKEN-}\" > \"$1\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOMELABDOCK_NODE_TOKEN", "must-not-be-inherited")
	result := Run(context.Background(), "api", "probe", inventory.HealthCheck{Type: "command", Command: []string{script, output}, Timeout: 2}, "/proc", "")
	if result.State != "healthy" {
		t.Fatalf("successful custom command result = %+v", result)
	}
	if contents, err := os.ReadFile(output); err != nil || len(contents) != 0 {
		t.Fatalf("custom command inherited client environment %q, err=%v", contents, err)
	}

	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	failed := Run(context.Background(), "api", "probe", inventory.HealthCheck{Type: "command", Command: []string{script}, Timeout: 2}, "/proc", "")
	if failed.State != "down" || failed.Detail != "custom health check failed" {
		t.Fatalf("failed custom command result = %+v", failed)
	}
	if err := os.WriteFile(script, []byte("#!/bin/sh\n/bin/sleep 5\n"), 0700); err != nil {
		t.Fatal(err)
	}
	timedOut := Run(context.Background(), "api", "probe", inventory.HealthCheck{Type: "command", Command: []string{script}, Timeout: 1}, "/proc", "")
	if timedOut.State != "down" || timedOut.Detail != "timeout" {
		t.Fatalf("timed out custom command result = %+v", timedOut)
	}
	missing := Run(context.Background(), "api", "probe", inventory.HealthCheck{Type: "command", Command: []string{filepath.Join(dir, "missing")}}, "/proc", "")
	if missing.State != "unknown" || missing.Detail != "custom health check unavailable" {
		t.Fatalf("missing custom command result = %+v", missing)
	}
}

func TestRunTreatsServerErrorsAsDown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer server.Close()
	result := Run(context.Background(), "web", "nas", inventory.HealthCheck{Type: "http", Target: server.URL}, "/proc", "")
	if result.State != "down" || result.Detail != http.StatusText(http.StatusServiceUnavailable) {
		t.Fatalf("unhealthy HTTP response = %+v", result)
	}
}

func TestRunReportsFailureWithoutTargetDetails(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		time.Sleep(200 * time.Millisecond)
	}()
	result := Run(context.Background(), "slow", "nas", inventory.HealthCheck{Type: "http", Target: "http://" + listener.Addr().String(), Timeout: 1}, "/proc", "")
	if result.State != "down" || result.Detail == "" || result.Duration < 0 {
		t.Fatalf("failure result = %+v", result)
	}
}

func TestRunChecksProcessPresenceInConfiguredProcRoot(t *testing.T) {
	procRoot := t.TempDir()
	if err := os.Mkdir(filepath.Join(procRoot, "123"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procRoot, "123", "comm"), []byte("nginx\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		target string
		want   string
		detail string
	}{
		{"nginx", "healthy", ""},
		{"sshd", "down", "process not running"},
		{"nginx;id", "unknown", "invalid process selector"},
	} {
		result := Run(context.Background(), "web", "probe", inventory.HealthCheck{Type: "process", Target: check.target}, procRoot, "")
		if result.State != check.want || result.Detail != check.detail {
			t.Fatalf("process check %q = %+v", check.target, result)
		}
	}
	unavailable := Run(context.Background(), "web", "probe", inventory.HealthCheck{Type: "process", Target: "nginx"}, filepath.Join(procRoot, "missing"), "")
	if unavailable.State != "unknown" || unavailable.Detail != "process scan failed" {
		t.Fatalf("unavailable procfs should be unknown: %+v", unavailable)
	}
}

func TestDockerHealthCheckReportsUnknownWhenUnavailableOrInvalid(t *testing.T) {
	for _, check := range []inventory.HealthCheck{
		{Type: "docker", Target: "compose:site/api"},
		{Type: "docker", Target: "compose:site;id/api"},
	} {
		result := Run(context.Background(), "api", "app", check, "/proc", "")
		if result.State != "unknown" || result.Detail == "" {
			t.Fatalf("Docker check %+v = %+v", check, result)
		}
	}
}
