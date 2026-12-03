package client

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDockerLogParserHandlesMultiplexedAndTTYStreams(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second).Format(time.RFC3339Nano)
	data := append(dockerLogFrame(1, []byte(at+" INFO stdout line\n")), dockerLogFrame(2, []byte(at+" ERROR stderr line\n"))...)
	records, latest, err := parseDockerLogStream(strings.NewReader(string(data)), false, "container", "api", 10)
	if err != nil || len(records) != 2 || latest.Format(time.RFC3339Nano) != at {
		t.Fatalf("multiplexed records=%+v latest=%s err=%v", records, latest, err)
	}
	if records[0].Stream != "stdout" || records[0].Severity != "INFO" || records[1].Stream != "stderr" || records[1].Severity != "ERROR" {
		t.Fatalf("stream metadata = %+v", records)
	}
	plain := at + " INFO tty line\n"
	records, _, err = parseDockerLogStream(strings.NewReader(plain), true, "tty-container", "tty", 10)
	if err != nil || len(records) != 1 || records[0].Message != "INFO tty line" || records[0].Stream != "stdout" {
		t.Fatalf("TTY records=%+v err=%v", records, err)
	}
	if _, _, err = parseDockerLogStream(strings.NewReader(string(dockerLogFrame(9, []byte("bad")))), false, "container", "api", 10); err == nil {
		t.Fatal("invalid Docker stream frame was accepted")
	}
}

func TestDockerLogCollectorPersistsCursorAndSuppressesReplayedRecords(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Second).Add(-10 * time.Second)
	frames := append(dockerLogFrame(1, []byte(at.Format(time.RFC3339Nano)+" INFO started\n")), dockerLogFrame(2, []byte(at.Add(time.Second).Format(time.RFC3339Nano)+" ERROR failed\n"))...)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			_ = json.NewEncoder(w).Encode(map[string]string{"ApiVersion": "1.52", "MinAPIVersion": "1.44"})
		case "/v1.44/containers/json":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"Id": "container-123", "Names": []string{"/api"}, "State": "running", "Labels": map[string]string{"com.docker.compose.service": "api"}}})
		case "/v1.44/containers/container-123/json":
			_, _ = io.WriteString(w, `{"Config":{"Tty":false}}`)
		case "/v1.44/containers/container-123/logs":
			_, _ = w.Write(frames)
		default:
			http.NotFound(w, r)
		}
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	defer func() {
		_ = server.Close()
		<-done
	}()

	collector := newDockerLogCollector(socket, t.TempDir())
	ctx := context.Background()
	first, err := collector.Collect(ctx)
	if err != nil || len(first) != 0 {
		t.Fatalf("initial collector pass = %d records, err=%v", len(first), err)
	}
	if err = collector.Commit(); err != nil {
		t.Fatal(err)
	}
	second, err := collector.Collect(ctx)
	if err != nil || len(second) != 2 {
		t.Fatalf("incremental collector pass = %+v, err=%v", second, err)
	}
	if second[0].Service != "api" || second[1].Source != "docker://container-123" {
		t.Fatalf("Docker metadata = %+v", second)
	}
	if err = collector.Commit(); err != nil {
		t.Fatal(err)
	}
	replay, err := collector.Collect(ctx)
	if err != nil || len(replay) != 0 {
		t.Fatalf("replayed records = %+v, err=%v", replay, err)
	}
	if err = collector.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(collector.state); err != nil {
		t.Fatalf("Docker log cursors were not persisted: %v", err)
	}
}

func TestDockerDiscoveryCanDisableLogCollection(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	defer func() {
		_ = server.Close()
		<-done
	}()

	dataDir := t.TempDir()
	c := &Client{
		cfg: Config{
			DockerSocket: socket, DockerLogs: false,
			PM2Snapshot: filepath.Join(t.TempDir(), "missing-pm2.json"), PM2Logs: false,
			UploadBatchSize: 128,
		},
		log:        slog.Default(),
		logQueue:   newLogQueue(dataDir, 8<<20),
		dockerLogs: newDockerLogCollector(socket, dataDir),
	}
	c.collectLogsOnce(context.Background())
	if got := requests.Load(); got != 0 {
		t.Fatalf("Docker API received %d requests while Docker log collection was disabled", got)
	}
}

func dockerLogFrame(stream byte, payload []byte) []byte {
	frame := make([]byte, 8+len(payload))
	frame[0] = stream
	binary.BigEndian.PutUint32(frame[4:8], uint32(len(payload)))
	copy(frame[8:], payload)
	return frame
}

func TestDockerLogParserRejectsOversizedFrame(t *testing.T) {
	frame := make([]byte, 8)
	frame[0] = 1
	binary.BigEndian.PutUint32(frame[4:], dockerLogMaxFrame+1)
	if _, _, err := parseDockerLogStream(strings.NewReader(string(frame)), false, "container", "api", 1); err == nil {
		t.Fatal("oversized Docker frame was accepted")
	}
}
