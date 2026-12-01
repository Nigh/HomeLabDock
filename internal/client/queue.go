package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/metrics"
)

const defaultOfflineQueueLimit = 8 << 20

type jsonLineQueue[T any] struct {
	dir, filename, droppedFilename string
	limit                          int
	mu                             sync.Mutex
}

func newJSONLineQueue[T any](dir, filename, droppedFilename string, limit int) *jsonLineQueue[T] {
	return &jsonLineQueue[T]{dir: dir, filename: filename, droppedFilename: droppedFilename, limit: limit}
}

type metricQueue struct {
	*jsonLineQueue[metrics.Snapshot]
}
type serviceMetricQueue struct {
	*jsonLineQueue[discovery.ServiceMetric]
}

func newMetricQueue(dir string, limit int) *metricQueue {
	return &metricQueue{newJSONLineQueue[metrics.Snapshot](dir, "metrics.queue.jsonl", "metrics.queue.dropped", limit)}
}

func newServiceMetricQueue(dir string, limit int) *serviceMetricQueue {
	return &serviceMetricQueue{newJSONLineQueue[discovery.ServiceMetric](dir, "service-metrics.queue.jsonl", "service-metrics.queue.dropped", limit)}
}

func (q *jsonLineQueue[T]) path() string        { return filepath.Join(q.dir, q.filename) }
func (q *jsonLineQueue[T]) droppedPath() string { return filepath.Join(q.dir, q.droppedFilename) }

func (q *jsonLineQueue[T]) Enqueue(sample T) error {
	line, err := json.Marshal(sample)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	q.mu.Lock()
	defer q.mu.Unlock()
	if err = os.MkdirAll(q.dir, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(q.path(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	if err = f.Chmod(0600); err != nil {
		f.Close()
		return err
	}
	if _, err = f.Write(line); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return q.trim()
}

func (q *jsonLineQueue[T]) trim() error {
	data, err := os.ReadFile(q.path())
	if err != nil {
		return err
	}
	if len(data) <= q.limit {
		return nil
	}
	drop := 0
	for len(data) > q.limit {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			data = nil
			drop++
			break
		}
		data = data[i+1:]
		drop++
	}
	if err = q.addDropped(drop); err != nil {
		return err
	}
	return q.writeAtomic(q.path(), data)
}

func (q *jsonLineQueue[T]) Flush(ctx context.Context, send func(context.Context, T) error) error {
	return q.FlushBatch(ctx, 1, func(ctx context.Context, batch []T) error {
		for _, item := range batch {
			if err := send(ctx, item); err != nil {
				return err
			}
		}
		return nil
	})
}

func (q *jsonLineQueue[T]) FlushBatch(ctx context.Context, batchSize int, send func(context.Context, []T) error) error {
	if batchSize < 1 {
		return errors.New("queue batch size must be positive")
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	f, err := os.Open(q.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	reader := bufio.NewReader(f)
	remaining := make([]byte, 0)
	batch := make([]T, 0, batchSize)
	batchLines := make([][]byte, 0, batchSize)
	failed := false
	var sendErr error
	dropped := 0
	flush := func() {
		if len(batch) == 0 || failed {
			return
		}
		if err := send(ctx, batch); err != nil {
			failed, sendErr = true, err
			for _, pending := range batchLines {
				remaining = append(remaining, pending...)
			}
		}
		batch = batch[:0]
		batchLines = batchLines[:0]
	}
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			if !failed {
				var sample T
				if err = json.Unmarshal(line, &sample); err == nil {
					batch = append(batch, sample)
					batchLines = append(batchLines, append([]byte(nil), line...))
					if len(batch) == batchSize {
						flush()
					}
				} else {
					flush()
					if failed {
						remaining = append(remaining, line...)
					} else {
						dropped++
					}
				}
			} else {
				remaining = append(remaining, line...)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			f.Close()
			return readErr
		}
	}
	flush()
	if failed && len(batchLines) != 0 {
		for _, pending := range batchLines {
			remaining = append(remaining, pending...)
		}
	}
	if err = f.Close(); err != nil {
		return err
	}
	if !failed {
		remaining = nil
	}
	if dropped > 0 {
		if err = q.addDropped(dropped); err != nil {
			return err
		}
	}
	if err = q.writeAtomic(q.path(), remaining); err != nil {
		return err
	}
	return sendErr
}

func (q *jsonLineQueue[T]) DrainDropped() (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	n, err := q.readDroppedLocked()
	if err != nil {
		return 0, err
	}
	if err = q.writeAtomic(q.droppedPath(), []byte("0\n")); err != nil {
		return 0, err
	}
	return n, nil
}

func (q *jsonLineQueue[T]) DroppedCount() (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.readDroppedLocked()
}

func (q *jsonLineQueue[T]) AckDropped(n int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	current, err := q.readDroppedLocked()
	if err != nil {
		return err
	}
	if n < 0 || n > current {
		return errors.New("invalid offline queue drop acknowledgement")
	}
	return q.writeAtomic(q.droppedPath(), []byte(strconv.Itoa(current-n)+"\n"))
}

func (q *jsonLineQueue[T]) readDroppedLocked() (int, error) {
	b, err := os.ReadFile(q.droppedPath())
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0, err
	}
	return n, nil
}

func (q *jsonLineQueue[T]) addDropped(n int) error {
	current := 0
	if b, err := os.ReadFile(q.droppedPath()); err == nil {
		current, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return q.writeAtomic(q.droppedPath(), []byte(fmt.Sprintf("%d\n", current+n)))
}

func (q *jsonLineQueue[T]) writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(q.dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(q.dir, "queue-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(data)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, path)
}
