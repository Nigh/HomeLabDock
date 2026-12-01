package client

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/metrics"
	"github.com/Nigh/HomeLabDock/internal/protocol"
)

func TestServiceMetricBatchUploadUsesNodeCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/node/service-metrics" || r.Header.Get("Authorization") != "Bearer node-token" || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "invalid service metric upload", http.StatusBadRequest)
			return
		}
		var batch discovery.ServiceMetricBatch
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil || len(batch.Metrics) != 1 || batch.Metrics[0].ServiceID != "docker-web" {
			http.Error(w, "invalid batch", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	client, err := New(Config{ServerURL: server.URL, Name: "test-node", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "node-token"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err = client.uploadServiceMetrics(context.Background(), []discovery.ServiceMetric{{ServiceID: "docker-web", CollectedAt: time.Now().UTC()}}); err != nil {
		t.Fatalf("upload service metrics: %v", err)
	}
}

func TestClientServiceMetricUploadsHonorConfiguredBatchSize(t *testing.T) {
	var batches []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/node/service-metrics" || r.Header.Get("Authorization") != "Bearer node-token" {
			http.Error(w, "invalid metric request", http.StatusBadRequest)
			return
		}
		var batch discovery.ServiceMetricBatch
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil || len(batch.Metrics) > 2 {
			http.Error(w, "invalid batch", http.StatusBadRequest)
			return
		}
		batches = append(batches, len(batch.Metrics))
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	client, err := New(Config{ServerURL: server.URL, Name: "metric-batcher", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "node-token", UploadBatchSize: 2}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if err := client.serviceMetrics.Enqueue(discovery.ServiceMetric{ServiceID: "service", CollectedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.flushServiceMetricQueue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 3 || batches[0] != 2 || batches[1] != 2 || batches[2] != 1 {
		t.Fatalf("uploaded service metric batches = %v, want [2 2 1]", batches)
	}
}

func TestClientHostMetricUploadsHonorConfiguredBatchSize(t *testing.T) {
	var batches []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/node/metrics" || r.Header.Get("Authorization") != "Bearer node-token" {
			http.Error(w, "invalid metric request", http.StatusBadRequest)
			return
		}
		var batch metrics.SnapshotBatch
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil || len(batch.Metrics) > 2 {
			http.Error(w, "invalid batch", http.StatusBadRequest)
			return
		}
		batches = append(batches, len(batch.Metrics))
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	client, err := New(Config{ServerURL: server.URL, Name: "host-metric-batcher", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "node-token", UploadBatchSize: 2}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if err := client.queue.Enqueue(metrics.Snapshot{CollectedAt: time.Now().UTC().Add(time.Duration(i) * time.Second), MemoryTotalBytes: uint64(i + 1)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.flushMetricQueue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 3 || batches[0] != 2 || batches[1] != 2 || batches[2] != 1 {
		t.Fatalf("uploaded host metric batches = %v, want [2 2 1]", batches)
	}
}

func TestDroppedQueueCountIsUploadedAndRestoredWhenRejected(t *testing.T) {
	t.Run("accepted by server", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/logs" || r.Header.Get("Authorization") != "Bearer node-token" {
				http.Error(w, "invalid log upload", http.StatusUnauthorized)
				return
			}
			var body struct {
				Records []struct {
					Service string `json:"service"`
					Source  string `json:"source"`
					Message string `json:"message"`
				} `json:"records"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Records) != 1 || body.Records[0].Service != "homelabdock-client" || body.Records[0].Source != "offline-queue" || !strings.Contains(body.Records[0].Message, "host-metrics queue dropped 5 records") {
				http.Error(w, "invalid queue loss record", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusAccepted)
		}))
		defer server.Close()
		client, err := New(Config{ServerURL: server.URL, Name: "queue-reporter", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "node-token"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		queue := newMetricQueue(t.TempDir(), defaultOfflineQueueLimit)
		if err = queue.addDropped(5); err != nil {
			t.Fatal(err)
		}
		count, err := queue.DrainDropped()
		if err != nil || count != 5 {
			t.Fatalf("drain dropped count = %d, err=%v", count, err)
		}
		client.reportDroppedQueue(context.Background(), "host-metrics", count, queue.addDropped)
		if count, err = queue.DrainDropped(); err != nil || count != 0 {
			t.Fatalf("accepted count was not cleared: %d, err=%v", count, err)
		}
	})

	t.Run("rejected by server", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		defer server.Close()
		client, err := New(Config{ServerURL: server.URL, Name: "queue-retry", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "node-token"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		queue := newLogQueue(t.TempDir(), defaultOfflineQueueLimit)
		if err = queue.addDropped(7); err != nil {
			t.Fatal(err)
		}
		count, err := queue.DrainDropped()
		if err != nil || count != 7 {
			t.Fatalf("drain dropped count = %d, err=%v", count, err)
		}
		client.reportDroppedQueue(context.Background(), "logs", count, queue.addDropped)
		if count, err = queue.DrainDropped(); err != nil || count != 7 {
			t.Fatalf("rejected count was not retained: %d, err=%v", count, err)
		}
	})
}

func TestTelemetryContinuesWhenWebSocketIsUnavailable(t *testing.T) {
	var metricUploads atomic.Int32
	var discoveryUploads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/node/connect":
			http.Error(w, "WebSocket transport unavailable", http.StatusServiceUnavailable)
		case r.Method == http.MethodPost && r.URL.Path == "/api/node/metrics":
			if r.Header.Get("Authorization") != "Bearer persistent-token" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			var batch metrics.SnapshotBatch
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil || len(batch.Metrics) == 0 {
				http.Error(w, "invalid metric batch", http.StatusBadRequest)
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

func TestRunBuffersConfiguredLogsDuringUnavailableServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/node/connect", "/api/logs":
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
		case "/api/node/healthchecks":
			http.Error(w, "not enrolled", http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "service.log")
	if err := os.WriteFile(logPath, []byte("history before start\n"), 0600); err != nil {
		t.Fatal(err)
	}
	client, err := New(Config{
		ServerURL: server.URL, Name: "offline-logs", SSH: "127.0.0.1:22", DataDir: filepath.Join(dir, "data"),
		Token: "persistent-token", LogFiles: []string{logPath}, ReconnectMin: time.Second, ReconnectMax: time.Second,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { _ = client.Run(ctx); close(done) }()
	defer func() {
		cancel()
		<-done
	}()
	cursorPath := filepath.Join(client.cfg.DataDir, "log-cursors.json")
	for {
		if _, err := os.Stat(cursorPath); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("Client did not initialize its log cursor")
		case <-time.After(20 * time.Millisecond):
		}
	}
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("buffer while offline\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	queuePath := client.logQueue.path()
	for {
		data, readErr := os.ReadFile(queuePath)
		if readErr == nil && strings.Contains(string(data), "buffer while offline") {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("Client did not queue offline logs: %v", readErr)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func TestRefreshControlRunsConfiguredObservationCollectors(t *testing.T) {
	var metrics, discoveries, healthChecks atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer persistent-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /api/node/metrics":
			metrics.Add(1)
			w.WriteHeader(http.StatusAccepted)
		case "POST /api/discoveries":
			discoveries.Add(1)
			w.WriteHeader(http.StatusAccepted)
		case "GET /api/node/healthchecks":
			healthChecks.Add(1)
			_, _ = io.WriteString(w, `{"checks":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := New(Config{ServerURL: server.URL, Name: "refresh-node", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "persistent-token"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	result := make(chan error, 1)
	go func() { result <- client.handleStream(context.Background(), left) }()
	if _, err = io.WriteString(right, protocol.CapabilityRefresh+"\n"); err != nil {
		t.Fatal(err)
	}
	var response protocol.ControlResponse
	if err = json.NewDecoder(right).Decode(&response); err != nil || response.Type != "refresh_accepted" {
		t.Fatalf("refresh response = %+v, err=%v", response, err)
	}
	if err = <-result; err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { client.refreshWG.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("observation refresh did not finish")
	}
	if metrics.Load() != 1 || discoveries.Load() != 1 || healthChecks.Load() != 1 {
		t.Fatalf("refresh uploads: metrics=%d discoveries=%d health checks=%d", metrics.Load(), discoveries.Load(), healthChecks.Load())
	}
}
