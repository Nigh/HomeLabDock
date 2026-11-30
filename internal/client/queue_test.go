package client

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/Nigh/HomeLabDock/internal/metrics"
)

func TestMetricQueuePersistsRetriesAndReportsDroppedRows(t *testing.T) {
	q := newMetricQueue(t.TempDir())
	if err := q.Enqueue(metrics.Snapshot{CollectedAt: time.Now().UTC(), MemoryTotalBytes: 1}); err != nil {
		t.Fatal(err)
	}
	if err := q.Flush(context.Background(), func(context.Context, metrics.Snapshot) error { return errors.New("offline") }); err == nil {
		t.Fatal("failed upload should retain queue")
	}
	if err := q.Flush(context.Background(), func(_ context.Context, s metrics.Snapshot) error {
		if s.MemoryTotalBytes != 1 {
			t.Fatalf("queued sample changed: %+v", s)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(q.path())
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 0 {
		t.Fatalf("queue remains after acknowledgement: %s", data)
	}

	if err = q.addDropped(3); err != nil {
		t.Fatal(err)
	}
	count, err := q.DrainDropped()
	if err != nil || count != 3 {
		t.Fatalf("dropped count = %d, err=%v", count, err)
	}
	count, err = q.DrainDropped()
	if err != nil || count != 0 {
		t.Fatalf("dropped count was not cleared: %d, err=%v", count, err)
	}
}

func TestMetricQueueDropsOldestWhenBoundIsReached(t *testing.T) {
	q := newMetricQueue(t.TempDir())
	first := append(bytes.Repeat([]byte("a"), metricsQueueLimit/2), '\n')
	second := append(bytes.Repeat([]byte("b"), metricsQueueLimit/2), '\n')
	if err := os.WriteFile(q.path(), append(first, second...), 0600); err != nil {
		t.Fatal(err)
	}
	if err := q.trim(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(q.path())
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > metricsQueueLimit || len(data) == 0 || data[0] != 'b' {
		t.Fatalf("queue did not retain the newest bounded data: len=%d first=%q", len(data), data[0])
	}
	dropped, err := q.DrainDropped()
	if err != nil || dropped != 1 {
		t.Fatalf("dropped count=%d err=%v", dropped, err)
	}
}
