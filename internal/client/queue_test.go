package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/metrics"
)

func TestMetricQueuePersistsRetriesAndReportsDroppedRows(t *testing.T) {
	q := newMetricQueue(t.TempDir(), defaultOfflineQueueLimit)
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

func TestMetricQueueAcknowledgesOnlyReportedDropCount(t *testing.T) {
	q := newMetricQueue(t.TempDir(), defaultOfflineQueueLimit)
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

func TestMetricQueueDropsOldestWhenBoundIsReached(t *testing.T) {
	q := newMetricQueue(t.TempDir(), 32)
	first := append(bytes.Repeat([]byte("a"), 16), '\n')
	second := append(bytes.Repeat([]byte("b"), 16), '\n')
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
	if len(data) > q.limit || len(data) == 0 || data[0] != 'b' {
		t.Fatalf("queue did not retain the newest bounded data: len=%d first=%q", len(data), data[0])
	}
	dropped, err := q.DrainDropped()
	if err != nil || dropped != 1 {
		t.Fatalf("dropped count=%d err=%v", dropped, err)
	}
}

func TestMetricQueueDoesNotDropRowsIfDropCountCannotPersist(t *testing.T) {
	q := newMetricQueue(t.TempDir(), 32)
	original := []byte("aaaaaaaaaaaaaaaa\nbbbbbbbbbbbbbbbb\n")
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

func TestMetricQueueBatchesAndRetainsUnacknowledgedSamples(t *testing.T) {
	q := newMetricQueue(t.TempDir(), 1<<20)
	for index := range 5 {
		if err := q.Enqueue(metrics.Snapshot{CollectedAt: time.Now().UTC().Add(time.Duration(index) * time.Second), MemoryTotalBytes: uint64(index + 1)}); err != nil {
			t.Fatal(err)
		}
	}
	var accepted []uint64
	err := q.FlushBatch(context.Background(), 2, func(_ context.Context, batch []metrics.Snapshot) error {
		if len(batch) > 2 {
			t.Fatalf("host metric batch size = %d, want at most 2", len(batch))
		}
		if len(accepted) > 0 {
			return errors.New("server unavailable")
		}
		for _, sample := range batch {
			accepted = append(accepted, sample.MemoryTotalBytes)
		}
		return nil
	})
	if err == nil || len(accepted) != 2 || accepted[0] != 1 || accepted[1] != 2 {
		t.Fatalf("first acknowledged host metric batch = %v, err=%v", accepted, err)
	}
	restarted := newMetricQueue(q.dir, 1<<20)
	var replayed []uint64
	if err = restarted.FlushBatch(context.Background(), 2, func(_ context.Context, batch []metrics.Snapshot) error {
		for _, sample := range batch {
			replayed = append(replayed, sample.MemoryTotalBytes)
		}
		return nil
	}); err != nil || len(replayed) != 3 || replayed[0] != 3 || replayed[2] != 5 {
		t.Fatalf("replayed host metrics = %v err=%v", replayed, err)
	}
}

func TestMetricQueueSkipsCorruptRowsAndKeepsFollowingSamples(t *testing.T) {
	q := newMetricQueue(t.TempDir(), 1<<20)
	valid, err := json.Marshal(metrics.Snapshot{MemoryTotalBytes: 42})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(q.path(), append(append([]byte("{truncated}\n"), valid...), '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	var got []uint64
	if err = q.Flush(context.Background(), func(_ context.Context, sample metrics.Snapshot) error {
		got = append(got, sample.MemoryTotalBytes)
		return nil
	}); err != nil || len(got) != 1 || got[0] != 42 {
		t.Fatalf("valid samples after corrupt row = %v, err=%v", got, err)
	}
	if dropped, err := q.DrainDropped(); err != nil || dropped != 1 {
		t.Fatalf("corrupt row drop count=%d err=%v", dropped, err)
	}
}

func TestServiceMetricQueueBatchesAndRetainsUnacknowledgedSamples(t *testing.T) {
	q := newServiceMetricQueue(t.TempDir(), 1<<20)
	for index := range 3 {
		if err := q.Enqueue(discovery.ServiceMetric{ServiceID: fmt.Sprintf("docker-%d", index), CollectedAt: time.Now().UTC().Add(time.Duration(index) * time.Minute), MemoryUsedBytes: uint64(index + 1)}); err != nil {
			t.Fatal(err)
		}
	}
	var accepted []string
	err := q.FlushBatch(context.Background(), 2, func(_ context.Context, batch []discovery.ServiceMetric) error {
		if len(batch) == 2 {
			accepted = append(accepted, batch[0].ServiceID, batch[1].ServiceID)
			return nil
		}
		return errors.New("server unavailable")
	})
	if err == nil || !bytes.Equal([]byte(strings.Join(accepted, ",")), []byte("docker-0,docker-1")) {
		t.Fatalf("first acknowledged batch = %v, err=%v", accepted, err)
	}
	restarted := newServiceMetricQueue(q.dir, 1<<20)
	data, err := os.ReadFile(restarted.path())
	if err != nil {
		t.Fatal(err)
	}
	var remaining discovery.ServiceMetric
	if err = json.Unmarshal(bytes.TrimSpace(data), &remaining); err != nil || remaining.ServiceID != "docker-2" {
		t.Fatalf("unacknowledged queue contents = %s, metric=%+v err=%v", data, remaining, err)
	}
	var replayed []string
	if err = restarted.FlushBatch(context.Background(), 2, func(_ context.Context, batch []discovery.ServiceMetric) error {
		for _, sample := range batch {
			replayed = append(replayed, sample.ServiceID)
		}
		return nil
	}); err != nil || strings.Join(replayed, ",") != "docker-2" {
		t.Fatalf("offline metric replay = %v err=%v", replayed, err)
	}
}
