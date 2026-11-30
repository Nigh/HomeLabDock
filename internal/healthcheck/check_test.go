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
