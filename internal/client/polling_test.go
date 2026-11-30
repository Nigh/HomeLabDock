package client

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestTelemetryContinuesWhenWebSocketIsUnavailable(t *testing.T) {
	var metricUploads atomic.Int32
	var discoveryUploads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/node/connect":
			http.Error(w, "WebSocket transport unavailable", http.StatusServiceUnavailable)
		case r.Method == http.MethodPost && r.URL.Path == "/api/observations":
			if r.Header.Get("Authorization") != "Bearer persistent-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			metricUploads.Add(1)
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodPost && r.URL.Path == "/api/discoveries":
			if r.Header.Get("Authorization") != "Bearer persistent-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			discoveryUploads.Add(1)
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodGet && r.URL.Path == "/api/node/healthchecks":
			if r.Header.Get("Authorization") != "Bearer persistent-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			_, _ = io.WriteString(w, `{"checks":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := New(Config{
		ServerURL:       server.URL,
		Name:            "test-node",
		SSH:             "127.0.0.1:22",
		DataDir:         t.TempDir(),
		Token:           "persistent-token",
		MetricsInterval: 40 * time.Millisecond,
		ReconnectMin:    time.Second,
		ReconnectMax:    time.Second,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = client.Run(ctx) }()
	deadline := time.After(2 * time.Second)
	for metricUploads.Load() == 0 || discoveryUploads.Load() == 0 {
		select {
		case <-deadline:
			cancel()
			<-done
			t.Fatalf("HTTPS telemetry was blocked by unavailable WebSocket: metrics=%d discovery=%d", metricUploads.Load(), discoveryUploads.Load())
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	<-done
}
