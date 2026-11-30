package client

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
