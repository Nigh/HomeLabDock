package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/logs"
)

func TestFileCollectorIncrementalAndLogQueueReplay(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "service.log")
	if err := os.WriteFile(path, []byte("old line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c := newFileCollector([]string{path}, filepath.Join(dir, "state"))
	if records, err := c.Collect(); err != nil || len(records) != 0 {
		t.Fatalf("first scan should start at the current end, records=%v err=%v", records, err)
	}
	if err := c.Commit(); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("2026-11-30T01:02:03Z ERROR first\nINFO second\npartial")
	_ = f.Close()
	records, err := c.Collect()
	if err != nil || len(records) != 2 {
		t.Fatalf("collect appended lines: %d %v", len(records), err)
	}
	if records[0].Severity != "ERROR" || records[0].Message != "ERROR first" || records[1].Message != "INFO second" {
		t.Fatalf("unexpected parsed records: %#v", records)
	}
	q := newLogQueue(filepath.Join(dir, "state"), defaultOfflineQueueLimit)
	if err = q.Enqueue(records); err != nil {
		t.Fatal(err)
	}
	if err = c.Commit(); err != nil {
		t.Fatal(err)
	}
	var received int
	if err = q.Flush(context.Background(), func(_ context.Context, batch []logs.Record) error { received += len(batch); return nil }); err != nil {
		t.Fatal(err)
	}
	if received != 2 {
		t.Fatalf("expected two durably queued records, got %d", received)
	}
	records, err = c.Collect()
	if err != nil || len(records) != 0 {
		t.Fatalf("partial trailing line must wait for newline, records=%v err=%v", records, err)
	}
	if err = os.WriteFile(path, []byte("rotated replacement\n"), 0600); err != nil {
		t.Fatal(err)
	}
	records, err = c.Collect()
	if err != nil || len(records) != 1 || records[0].Message != "rotated replacement" {
		t.Fatalf("truncated/replaced file was not followed: records=%v err=%v", records, err)
	}
	if err = q.Enqueue([]logs.Record{{ID: "retry", Message: "retry"}}); err != nil {
		t.Fatal(err)
	}
	if err = q.Flush(context.Background(), func(context.Context, []logs.Record) error { return errors.New("offline") }); err == nil {
		t.Fatal("expected failed upload")
	}
	var retried int
	if err = q.Flush(context.Background(), func(_ context.Context, batch []logs.Record) error { retried += len(batch); return nil }); err != nil || retried != 1 {
		t.Fatalf("retry did not preserve queued batch: count=%d err=%v", retried, err)
	}
}

func TestLogQueueFlushBatchRespectsConfiguredLimit(t *testing.T) {
	q := newLogQueue(t.TempDir(), defaultOfflineQueueLimit)
	records := make([]logs.Record, 5)
	for i := range records {
		records[i] = logs.Record{ID: fmt.Sprintf("record-%d", i), Message: "queued"}
	}
	if err := q.Enqueue(records); err != nil {
		t.Fatal(err)
	}
	var batchSizes []int
	if err := q.FlushBatch(context.Background(), 2, func(_ context.Context, batch []logs.Record) error {
		batchSizes = append(batchSizes, len(batch))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(batchSizes) != 3 || batchSizes[0] != 2 || batchSizes[1] != 2 || batchSizes[2] != 1 {
		t.Fatalf("upload batches = %v, want [2 2 1]", batchSizes)
	}
	if err := q.FlushBatch(context.Background(), maxUploadBatchSize+1, func(context.Context, []logs.Record) error { return nil }); err == nil {
		t.Fatal("batch size exceeding the Server protocol limit was accepted")
	}
}

func TestClientLogUploadsHonorConfiguredBatchSize(t *testing.T) {
	var batches []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/logs" || r.Header.Get("Authorization") != "Bearer token" {
			http.Error(w, "invalid log request", http.StatusBadRequest)
			return
		}
		var input struct {
			Records []logs.Record `json:"records"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.Records) > 2 {
			http.Error(w, "invalid batch", http.StatusBadRequest)
			return
		}
		batches = append(batches, len(input.Records))
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	client, err := New(Config{ServerURL: server.URL, Name: "log-batcher", SSH: "127.0.0.1:22", DataDir: t.TempDir(), Token: "token", UploadBatchSize: 2}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	records := make([]logs.Record, 5)
	for i := range records {
		records[i] = logs.Record{ID: fmt.Sprintf("log-%d", i), Message: "queued"}
	}
	if err = client.logQueue.Enqueue(records); err != nil {
		t.Fatal(err)
	}
	client.collectLogsOnce(context.Background())
	if len(batches) != 3 || batches[0] != 2 || batches[1] != 2 || batches[2] != 1 {
		t.Fatalf("uploaded log batches = %v, want [2 2 1]", batches)
	}
}

func TestFileCollectorUsesPerSourceServiceLabels(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pm2-out.log")
	if err := os.WriteFile(path, []byte("existing\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c := newFileCollectorWithCursor(nil, filepath.Join(dir, "state"), "pm2-cursors.json")
	if records, err := c.CollectPaths([]string{path}, map[string]string{path: "api"}); err != nil || len(records) != 0 {
		t.Fatalf("first PM2 scan should skip history: records=%v err=%v", records, err)
	}
	if err := c.Commit(); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("ERROR request failed\n")
	_ = f.Close()
	records, err := c.CollectPaths([]string{path}, map[string]string{path: "api"})
	if err != nil || len(records) != 1 || records[0].Service != "api" || records[0].Severity != "ERROR" {
		t.Fatalf("PM2 log metadata = %#v, err=%v", records, err)
	}
}

func TestPM2LogCollectorKeepsReachableHomesWhenAnotherHomeFails(t *testing.T) {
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
	body := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = jlist ] || exit 3\nif [ \"$PM2_HOME\" = \"%s\" ]; then printf '%%s\\n' '[{\"name\":\"api\",\"pm2_env\":{\"status\":\"online\",\"pm_out_log_path\":\"%s\"}}]'; else exit 2; fi\n", home, logPath)
	if err := os.WriteFile(command, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	collector := newPM2LogCollector(discovery.NewPM2([]string{home, filepath.Join(t.TempDir(), "inaccessible")}), t.TempDir())
	if records, err := collector.Collect(context.Background()); err == nil || len(records) != 0 {
		t.Fatalf("initial partial PM2 scan = %#v, err=%v", records, err)
	}
	if err := collector.Commit(); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.WriteString("ERROR request failed\n"); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	records, err := collector.Collect(context.Background())
	if err == nil || len(records) != 1 || records[0].Service != "api" || records[0].Message != "ERROR request failed" {
		t.Fatalf("PM2 log from reachable home was lost: records=%#v err=%v", records, err)
	}
}

func TestCollectLogsPersistsAndReplaysWhileServerIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "service.log")
	if err := os.WriteFile(path, []byte("historical line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var accepting atomic.Bool
	var mu sync.Mutex
	var uploaded []logs.Record
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/logs" || r.Header.Get("Authorization") != "Bearer persistent-token" {
			http.Error(w, "unexpected request", http.StatusUnauthorized)
			return
		}
		var input struct {
			Records []logs.Record `json:"records"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&input); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if !accepting.Load() {
			http.Error(w, "offline", http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		uploaded = append(uploaded, input.Records...)
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	client, err := New(Config{
		ServerURL: server.URL, Name: "offline-log-node", SSH: "127.0.0.1:22",
		DataDir: filepath.Join(dir, "data"), Token: "persistent-token", LogFiles: []string{path},
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	client.collectLogsOnce(ctx)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("offline marker\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	client.collectLogsOnce(ctx)

	queued, err := os.ReadFile(client.logQueue.path())
	if err != nil || !strings.Contains(string(queued), "offline marker") {
		t.Fatalf("offline log was not durably queued: data=%q err=%v", queued, err)
	}
	accepting.Store(true)
	client.collectLogsOnce(ctx)
	queued, err = os.ReadFile(client.logQueue.path())
	if err != nil || len(queued) != 0 {
		t.Fatalf("acknowledged log queue was not drained: data=%q err=%v", queued, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(uploaded) != 1 || uploaded[0].Message != "offline marker" {
		t.Fatalf("replayed logs = %#v", uploaded)
	}
}

func TestLogQueueDropsOldestAtConfiguredLimit(t *testing.T) {
	q := newLogQueue(t.TempDir(), 64)
	data := strings.Repeat("a", 30) + "\n" + strings.Repeat("b", 30) + "\n" + strings.Repeat("c", 30) + "\n"
	if err := os.WriteFile(q.path(), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if err := q.trim(); err != nil {
		t.Fatal(err)
	}
	remaining, err := os.ReadFile(q.path())
	if err != nil {
		t.Fatal(err)
	}
	if len(remaining) > q.limit || !strings.HasPrefix(string(remaining), strings.Repeat("b", 30)) {
		t.Fatalf("log queue did not preserve newest bounded records: %q", remaining)
	}
	dropped, err := q.DrainDropped()
	if err != nil || dropped != 1 {
		t.Fatalf("dropped count=%d err=%v", dropped, err)
	}
}

func TestLogQueueDoesNotDropRowsIfDropCountCannotPersist(t *testing.T) {
	q := newLogQueue(t.TempDir(), 64)
	original := []byte(strings.Repeat("a", 30) + "\n" + strings.Repeat("b", 30) + "\n" + strings.Repeat("c", 30) + "\n")
	if err := os.WriteFile(q.path(), original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(q.droppedPath(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := q.trim(); err == nil {
		t.Fatal("trim succeeded without persisting the drop count")
	}
	data, err := os.ReadFile(q.path())
	if err != nil || !bytes.Equal(data, original) {
		t.Fatalf("queue changed before drop count was durable: %q err=%v", data, err)
	}
}

func TestLogQueueAcknowledgesOnlyReportedDropCount(t *testing.T) {
	q := newLogQueue(t.TempDir(), defaultOfflineQueueLimit)
	if err := q.addDropped(5); err != nil {
		t.Fatal(err)
	}
	reported, err := q.DroppedCount()
	if err != nil || reported != 5 {
		t.Fatalf("pending drop count = %d, err=%v", reported, err)
	}
	if err = q.addDropped(2); err != nil {
		t.Fatal(err)
	}
	if err = q.AckDropped(reported); err != nil {
		t.Fatal(err)
	}
	if remaining, err := q.DroppedCount(); err != nil || remaining != 2 {
		t.Fatalf("unreported drops were lost: %d, err=%v", remaining, err)
	}
}

func TestLogQueueSkipsCorruptRowsAndKeepsFollowingRecords(t *testing.T) {
	q := newLogQueue(t.TempDir(), 1<<20)
	valid, err := json.Marshal(logs.Record{Message: "survives"})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(q.path(), append(append([]byte("{truncated}\n"), valid...), '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err = q.Flush(context.Background(), func(_ context.Context, records []logs.Record) error {
		for _, record := range records {
			got = append(got, record.Message)
		}
		return nil
	}); err != nil || len(got) != 1 || got[0] != "survives" {
		t.Fatalf("valid logs after corrupt row = %v, err=%v", got, err)
	}
	if dropped, err := q.DrainDropped(); err != nil || dropped != 1 {
		t.Fatalf("corrupt log row drop count=%d err=%v", dropped, err)
	}
}
