package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Nigh/HomeLabDock/internal/logs"
)

const (
	dockerLogAPI      = "v1.41"
	dockerLogBatch    = 128
	dockerLogPageSize = 32
	dockerLogMaxBytes = 4 << 20
	dockerLogMaxFrame = 1 << 20
)

type dockerLogCursor struct {
	At   time.Time `json:"at"`
	Name string    `json:"name"`
	TTY  bool      `json:"tty"`
}

type dockerLogState struct {
	Containers map[string]dockerLogCursor `json:"containers"`
	RecentIDs  []string                   `json:"recent_ids"`
	Next       int                        `json:"next"`
}

type dockerLogContainer struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	State  string            `json:"State"`
	Labels map[string]string `json:"Labels"`
}

type dockerLogCollector struct {
	socket  string
	state   string
	pending *dockerLogState
}

func newDockerLogCollector(socket, dataDir string) *dockerLogCollector {
	return &dockerLogCollector{socket: socket, state: filepath.Join(dataDir, "docker-log-cursors.json")}
}

func (c *dockerLogCollector) Collect(ctx context.Context) ([]logs.Record, error) {
	c.pending = nil
	state := dockerLogState{Containers: map[string]dockerLogCursor{}}
	if data, err := os.ReadFile(c.state); err == nil {
		if err = json.Unmarshal(data, &state); err != nil {
			return nil, fmt.Errorf("decode Docker log cursor state: %w", err)
		}
		if state.Containers == nil {
			state.Containers = map[string]dockerLogCursor{}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	seenIDs := make(map[string]struct{}, len(state.RecentIDs))
	for _, id := range state.RecentIDs {
		seenIDs[id] = struct{}{}
	}
	path, err := filepath.Abs(c.socket)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 8 * time.Second}
	containers, err := listDockerLogContainers(ctx, client)
	if err != nil {
		return nil, err
	}
	sort.Slice(containers, func(i, j int) bool { return containers[i].ID < containers[j].ID })
	if len(containers) == 0 {
		state.Next = 0
		c.pending = &state
		return nil, nil
	}
	start := state.Next
	if start < 0 {
		start = 0
	}
	start %= len(containers)
	count := min(len(containers), dockerLogPageSize)
	state.Next = (start + count) % len(containers)
	var records []logs.Record
	var failures []error
	seenContainers := make(map[string]bool, count)
	for i := 0; i < count && len(records) < dockerLogBatch; i++ {
		container := containers[(start+i)%len(containers)]
		seenContainers[container.ID] = true
		name := dockerLogService(container)
		cursor, ok := state.Containers[container.ID]
		if !ok || cursor.At.IsZero() {
			if container.State != "running" {
				continue
			}
			cursor, err = inspectDockerLogContainer(ctx, client, container.ID, name)
			if err != nil {
				failures = append(failures, fmt.Errorf("inspect Docker container %s: %w", container.ID[:min(12, len(container.ID))], err))
				continue
			}
			state.Containers[container.ID] = cursor
			continue
		}
		cursor.Name = name
		batch, latest, logErr := readDockerContainerLogs(ctx, client, container, cursor, dockerLogBatch-len(records))
		if logErr != nil {
			failures = append(failures, fmt.Errorf("read Docker logs for %s: %w", container.ID[:min(12, len(container.ID))], logErr))
			continue
		}
		if latest.After(cursor.At) {
			cursor.At = latest
		}
		state.Containers[container.ID] = cursor
		for _, record := range batch {
			if _, duplicate := seenIDs[record.ID]; duplicate {
				continue
			}
			seenIDs[record.ID] = struct{}{}
			state.RecentIDs = append(state.RecentIDs, record.ID)
			records = append(records, record)
		}
	}
	for id, cursor := range state.Containers {
		if !seenContainers[id] && time.Since(cursor.At) > 30*24*time.Hour {
			delete(state.Containers, id)
		}
	}
	if len(state.RecentIDs) > 4096 {
		state.RecentIDs = append([]string(nil), state.RecentIDs[len(state.RecentIDs)-4096:]...)
	}
	c.pending = &state
	return records, errors.Join(failures...)
}

func (c *dockerLogCollector) Commit() error {
	if c.pending == nil {
		return nil
	}
	if err := writeJSONAtomic(c.state, c.pending); err != nil {
		return err
	}
	c.pending = nil
	return nil
}

func listDockerLogContainers(ctx context.Context, client *http.Client) ([]dockerLogContainer, error) {
	u := url.URL{Scheme: "http", Host: "docker", Path: "/" + dockerLogAPI + "/containers/json"}
	u.RawQuery = "all=1"
	resp, err := dockerLogRequest(ctx, client, http.MethodGet, u.String())
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Docker Engine returned %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, dockerLogMaxBytes+1))
	if err != nil || len(data) > dockerLogMaxBytes {
		return nil, errors.New("Docker container list exceeded its size limit")
	}
	var containers []dockerLogContainer
	if err = json.Unmarshal(data, &containers); err != nil {
		return nil, fmt.Errorf("decode Docker container list: %w", err)
	}
	if len(containers) > 2048 {
		return nil, errors.New("Docker host has more than 2048 containers")
	}
	return containers, nil
}

func inspectDockerLogContainer(ctx context.Context, client *http.Client, id, name string) (dockerLogCursor, error) {
	u := url.URL{Scheme: "http", Host: "docker", Path: "/" + dockerLogAPI + "/containers/" + url.PathEscape(id) + "/json"}
	resp, err := dockerLogRequest(ctx, client, http.MethodGet, u.String())
	if err != nil {
		return dockerLogCursor{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return dockerLogCursor{}, fmt.Errorf("Docker Engine returned %s", resp.Status)
	}
	var inspect struct {
		Config struct {
			TTY bool `json:"Tty"`
		} `json:"Config"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&inspect); err != nil {
		return dockerLogCursor{}, err
	}
	return dockerLogCursor{At: time.Now().UTC(), Name: name, TTY: inspect.Config.TTY}, nil
}

func readDockerContainerLogs(ctx context.Context, client *http.Client, container dockerLogContainer, cursor dockerLogCursor, limit int) ([]logs.Record, time.Time, error) {
	u := url.URL{Scheme: "http", Host: "docker", Path: "/" + dockerLogAPI + "/containers/" + url.PathEscape(container.ID) + "/logs"}
	q := u.Query()
	q.Set("stdout", "1")
	q.Set("stderr", "1")
	q.Set("timestamps", "1")
	q.Set("since", cursor.At.UTC().Format(time.RFC3339Nano))
	u.RawQuery = q.Encode()
	resp, err := dockerLogRequest(ctx, client, http.MethodGet, u.String())
	if err != nil {
		return nil, time.Time{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, time.Time{}, fmt.Errorf("Docker Engine returned %s", resp.Status)
	}
	limited := &io.LimitedReader{R: resp.Body, N: dockerLogMaxBytes + 1}
	records, latest, err := parseDockerLogStream(limited, cursor.TTY, container.ID, cursor.Name, limit)
	if err == nil && limited.N == 0 {
		err = errors.New("Docker log response exceeded its size limit")
	}
	return records, latest, err
}

func dockerLogRequest(ctx context.Context, client *http.Client, method, target string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return nil, err
	}
	return client.Do(req)
}

func dockerLogService(container dockerLogContainer) string {
	name := ""
	if service := container.Labels["com.docker.compose.service"]; service != "" {
		name = service
	} else if len(container.Names) > 0 {
		name = strings.TrimPrefix(container.Names[0], "/")
	} else {
		name = container.ID[:min(12, len(container.ID))]
	}
	return name[:min(len(name), 256)]
}

func parseDockerLogStream(r io.Reader, tty bool, containerID, service string, maxRecords int) ([]logs.Record, time.Time, error) {
	var records []logs.Record
	var latest time.Time
	occurrences := map[string]int{}
	pending := map[byte][]byte{1: {}, 2: {}}
	truncated := map[byte]bool{}
	emit := func(data []byte, stream string) error {
		line := strings.TrimSuffix(string(data), "\r")
		stamp, message := parseLogTimestamp(line)
		if stamp.IsZero() {
			return errors.New("Docker log line did not include a valid timestamp")
		}
		if stamp.After(time.Now().Add(time.Minute)) {
			return errors.New("Docker log timestamp is more than one minute in the future")
		}
		if len(message) > 64<<10 {
			message = message[:64<<10-12] + "…[truncated]"
		}
		key := stamp.UTC().Format(time.RFC3339Nano) + "\x00" + stream + "\x00" + message
		occurrence := occurrences[key]
		occurrences[key]++
		digest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d", containerID, key, occurrence)))
		records = append(records, logs.Record{ID: hex.EncodeToString(digest[:16]), Timestamp: stamp.UTC(), Service: service, Source: "docker://" + containerID, Stream: stream, Severity: severityOf(message), Message: message})
		if stamp.After(latest) {
			latest = stamp
		}
		return nil
	}
	consume := func(stream byte, chunk []byte, flush bool) error {
		if truncated[stream] {
			if end := bytes.IndexByte(chunk, '\n'); end >= 0 {
				chunk = chunk[end+1:]
				truncated[stream] = false
				if err := emit(append(pending[stream], []byte("…[truncated]")...), dockerStreamName(stream)); err != nil {
					return err
				}
				pending[stream] = nil
				if len(records) >= maxRecords {
					return nil
				}
			} else if !flush {
				return nil
			} else {
				truncated[stream] = false
				return emit(append(pending[stream], []byte("…[truncated]")...), dockerStreamName(stream))
			}
		}
		pending[stream] = append(pending[stream], chunk...)
		for {
			end := bytes.IndexByte(pending[stream], '\n')
			if end < 0 {
				break
			}
			line := pending[stream][:end]
			if len(line) > 64<<10 {
				line = append(append([]byte(nil), line[:64<<10]...), []byte("…[truncated]")...)
			}
			if err := emit(line, dockerStreamName(stream)); err != nil {
				return err
			}
			pending[stream] = pending[stream][end+1:]
			if len(records) >= maxRecords {
				return nil
			}
		}
		if len(pending[stream]) > 64<<10 {
			pending[stream] = pending[stream][:64<<10]
			truncated[stream] = true
		}
		if flush && len(pending[stream]) != 0 {
			if err := emit(pending[stream], dockerStreamName(stream)); err != nil {
				return err
			}
			pending[stream] = nil
		}
		return nil
	}
	if maxRecords < 1 {
		return nil, latest, nil
	}
	if tty {
		buf := make([]byte, 32<<10)
		for len(records) < maxRecords {
			n, err := r.Read(buf)
			if n > 0 {
				if consumeErr := consume(1, buf[:n], false); consumeErr != nil {
					return records, latest, consumeErr
				}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return records, latest, err
			}
		}
		if len(records) < maxRecords {
			if err := consume(1, nil, true); err != nil {
				return records, latest, err
			}
		}
		return records, latest, nil
	}
	for len(records) < maxRecords {
		var header [8]byte
		if _, err := io.ReadFull(r, header[:]); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return records, latest, err
		}
		stream := header[0]
		length := binary.BigEndian.Uint32(header[4:])
		if (stream != 1 && stream != 2) || length == 0 || length > dockerLogMaxFrame {
			return records, latest, errors.New("invalid Docker log frame")
		}
		data := make([]byte, length)
		if _, err := io.ReadFull(r, data); err != nil {
			return records, latest, err
		}
		if err := consume(stream, data, false); err != nil {
			return records, latest, err
		}
	}
	if len(records) < maxRecords {
		for _, stream := range []byte{1, 2} {
			if err := consume(stream, nil, true); err != nil {
				return records, latest, err
			}
		}
	}
	return records, latest, nil
}

func dockerStreamName(stream byte) string {
	if stream == 2 {
		return "stderr"
	}
	return "stdout"
}
