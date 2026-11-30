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

	"github.com/Nigh/HomeLabDock/internal/metrics"
)

const defaultOfflineQueueLimit = 8 << 20

type metricQueue struct {
	dir   string
	limit int
	mu    sync.Mutex
}

func newMetricQueue(dir string, limit int) *metricQueue { return &metricQueue{dir: dir, limit: limit} }
func (q *metricQueue) path() string                     { return filepath.Join(q.dir, "metrics.queue.jsonl") }
func (q *metricQueue) droppedPath() string              { return filepath.Join(q.dir, "metrics.queue.dropped") }

func (q *metricQueue) Enqueue(sample metrics.Snapshot) error {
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

func (q *metricQueue) trim() error {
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
	if err = q.writeAtomic(q.path(), data); err != nil {
		return err
	}
	return q.addDropped(drop)
}

func (q *metricQueue) Flush(ctx context.Context, send func(context.Context, metrics.Snapshot) error) error {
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
	failed := false
	var sendErr error
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			if !failed {
				var sample metrics.Snapshot
				if err = json.Unmarshal(line, &sample); err == nil {
					err = send(ctx, sample)
				}
				if err != nil {
					failed = true
					sendErr = err
					remaining = append(remaining, line...)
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
	if err = f.Close(); err != nil {
		return err
	}
	if !failed {
		remaining = nil
	}
	if err = q.writeAtomic(q.path(), remaining); err != nil {
		return err
	}
	return sendErr
}

func (q *metricQueue) DrainDropped() (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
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
	if err = q.writeAtomic(q.droppedPath(), []byte("0\n")); err != nil {
		return 0, err
	}
	return n, nil
}

func (q *metricQueue) addDropped(n int) error {
	current := 0
	if b, err := os.ReadFile(q.droppedPath()); err == nil {
		current, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return q.writeAtomic(q.droppedPath(), []byte(fmt.Sprintf("%d\n", current+n)))
}

func (q *metricQueue) writeAtomic(path string, data []byte) error {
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
