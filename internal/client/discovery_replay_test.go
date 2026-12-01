package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/Nigh/HomeLabDock/internal/discovery"
)

func TestDiscoveryAndServiceMetricsReplayAfterReconnect(t *testing.T) {
	bin := t.TempDir()
	systemctl := "#!/bin/sh\ncase \"$1\" in\n  list-units) echo 'demo.service loaded active running Demo service' ;;\n  list-unit-files) echo 'demo.service enabled' ;;\n  show) printf 'MemoryCurrent=4096\\nNRestarts=0\\nCPUUsageNSec=100\\n' ;;\n  *) exit 2 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte(systemctl), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	online := false
	var receivedSnapshot discovery.Snapshot
	var receivedMetrics discovery.ServiceMetricBatch
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer node-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !online {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/api/discoveries":
			if err := json.NewDecoder(r.Body).Decode(&receivedSnapshot); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		case "/api/node/service-metrics":
			if err := json.NewDecoder(r.Body).Decode(&receivedMetrics); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		default:
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	dataDir := t.TempDir()
	c, err := New(Config{ServerURL: server.URL, Name: "offline-service-metrics", SSH: "127.0.0.1:22", DataDir: dataDir, Token: "node-token", SystemdDiscovery: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.collectDiscoveriesOnce(context.Background()); err == nil {
		t.Fatal("offline collection unexpectedly uploaded successfully")
	}
	queued, err := os.ReadFile(c.serviceMetrics.path())
	if err != nil || len(queued) == 0 {
		t.Fatalf("offline service metrics were not durably queued: bytes=%d err=%v", len(queued), err)
	}

	online = true
	if err := c.collectDiscoveriesOnce(context.Background()); err != nil {
		t.Fatalf("reconnected collection failed: %v", err)
	}
	if len(receivedSnapshot.Services) != 1 || receivedSnapshot.Services[0].RuntimeID != "demo.service" || len(receivedSnapshot.ServiceMetrics) != 1 {
		t.Fatalf("reconnected discovery snapshot = %+v", receivedSnapshot)
	}
	if len(receivedMetrics.Metrics) != 2 {
		t.Fatalf("service metric replay batch has %d samples, want offline and current samples", len(receivedMetrics.Metrics))
	}
	for _, sample := range receivedMetrics.Metrics {
		if sample.ServiceID != receivedSnapshot.Services[0].ID || sample.MemoryUsedBytes != 4096 {
			t.Fatalf("replayed service metric = %+v", sample)
		}
	}
	queued, err = os.ReadFile(c.serviceMetrics.path())
	if err != nil || len(queued) != 0 {
		t.Fatalf("acknowledged service metric queue was not cleared: bytes=%d err=%v", len(queued), err)
	}
}
