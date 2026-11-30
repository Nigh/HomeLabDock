package healthcheck

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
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
		result := Run(context.Background(), "web", "nas", target.check)
		if result.State != target.want || result.ProbeNode != "nas" || result.CheckedAt.IsZero() {
			t.Fatalf("probe result = %+v", result)
		}
	}
}

func TestRunTreatsServerErrorsAsDown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer server.Close()
	result := Run(context.Background(), "web", "nas", inventory.HealthCheck{Type: "http", Target: server.URL})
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
	result := Run(context.Background(), "slow", "nas", inventory.HealthCheck{Type: "http", Target: "http://" + listener.Addr().String(), Timeout: 1})
	if result.State != "down" || result.Detail == "" || result.Duration < 0 {
		t.Fatalf("failure result = %+v", result)
	}
}
