package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/Nigh/HomeLabDock/internal/logs"
)

type logQueue struct {
	dir   string
	limit int
	mu    sync.Mutex
}

func newLogQueue(dir string, limit int) *logQueue { return &logQueue{dir: dir, limit: limit} }
func (q *logQueue) path() string                  { return filepath.Join(q.dir, "logs.queue.jsonl") }
func (q *logQueue) droppedPath() string           { return filepath.Join(q.dir, "logs.queue.dropped") }

func (q *logQueue) Enqueue(records []logs.Record) error {
	if len(records) == 0 {
		return nil
	}
	var batch bytes.Buffer
	for _, record := range records {
		line, err := json.Marshal(record)
		if err != nil {
			return err
		}
		batch.Write(line)
		batch.WriteByte('\n')
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if err := os.MkdirAll(q.dir, 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(q.path(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(batch.Bytes()); err == nil {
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

func (q *logQueue) trim() error {
	data, err := os.ReadFile(q.path())
	if err != nil || len(data) <= q.limit {
		return err
	}
	dropped := 0
	for len(data) > q.limit {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			data = nil
			dropped++
			break
		}
		data = data[i+1:]
		dropped++
	}
	if err = q.addDropped(dropped); err != nil {
		return err
	}
	return writeBytesAtomic(q.path(), data)
}

func (q *logQueue) addDropped(n int) error {
	current := 0
	if old, err := os.ReadFile(q.droppedPath()); err == nil {
		current, _ = strconv.Atoi(strings.TrimSpace(string(old)))
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeBytesAtomic(q.droppedPath(), []byte(strconv.Itoa(current+n)+"\n"))
}

func (q *logQueue) DrainDropped() (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	data, err := os.ReadFile(q.droppedPath())
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, err
	}
	return n, writeBytesAtomic(q.droppedPath(), []byte("0\n"))
}

func (q *logQueue) DroppedCount() (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	data, err := os.ReadFile(q.droppedPath())
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(data)))
}

func (q *logQueue) AckDropped(n int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	data, err := os.ReadFile(q.droppedPath())
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("offline queue drop count disappeared before acknowledgement")
	}
	if err != nil {
		return err
	}
	current, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return err
	}
	if n < 0 || n > current {
		return errors.New("invalid offline queue drop acknowledgement")
	}
	return writeBytesAtomic(q.droppedPath(), []byte(strconv.Itoa(current-n)+"\n"))
}

func (q *logQueue) Flush(ctx context.Context, send func(context.Context, []logs.Record) error) error {
	return q.FlushBatch(ctx, maxUploadBatchSize, send)
}

func (q *logQueue) FlushBatch(ctx context.Context, batchSize int, send func(context.Context, []logs.Record) error) error {
	if batchSize < 1 || batchSize > maxUploadBatchSize {
		return errors.New("log upload batch size is out of range")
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
	var remaining bytes.Buffer
	var batch []logs.Record
	var lines [][]byte
	batchBytes := 0
	failed := false
	var sendErr error
	dropped := 0
	flush := func() {
		if len(batch) == 0 || failed {
			return
		}
		if err := send(ctx, batch); err != nil {
			failed, sendErr = true, err
			for _, line := range lines {
				remaining.Write(line)
			}
		}
		batch, lines, batchBytes = nil, nil, 0
	}
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			var record logs.Record
			if json.Unmarshal(line, &record) != nil {
				flush()
				if failed {
					remaining.Write(line)
				} else {
					dropped++
				}
			} else if failed {
				remaining.Write(line)
			} else {
				batch = append(batch, record)
				lines = append(lines, append([]byte(nil), line...))
				batchBytes += len(line)
				if len(batch) == batchSize || batchBytes >= 512<<10 {
					flush()
				}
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
	if closeErr := f.Close(); closeErr != nil {
		return closeErr
	}
	if dropped > 0 {
		if err = q.addDropped(dropped); err != nil {
			return err
		}
	}
	if err = writeBytesAtomic(q.path(), remaining.Bytes()); err != nil {
		return err
	}
	return sendErr
}

func writeBytesAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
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
	return os.Rename(tmp.Name(), path)
}

func (c *Client) uploadLogs(ctx context.Context, records []logs.Record) error {
	u, err := url.Parse(c.cfg.ServerURL)
	if err != nil {
		return err
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/api/logs"
	body, err := json.Marshal(struct {
		Records []logs.Record `json:"records"`
	}{records})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.authToken())
	req.Header.Set("Content-Type", "application/json")
	if id := os.Getenv("HOMELABDOCK_ACCESS_CLIENT_ID"); id != "" {
		req.Header.Set("CF-Access-Client-Id", id)
	}
	if secret := os.Getenv("HOMELABDOCK_ACCESS_CLIENT_SECRET"); secret != "" {
		req.Header.Set("CF-Access-Client-Secret", secret)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		return errors.New("server rejected log batch: " + resp.Status)
	}
	return nil
}
