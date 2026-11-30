package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Nigh/HomeLabDock/internal/logs"
)

const journalBatch = 128

type journalState struct {
	Cursor string `json:"cursor"`
	Set    bool   `json:"set"`
}

type journalLogCollector struct {
	statePath string
	pending   *journalState
}

func newJournalLogCollector(dataDir string) *journalLogCollector {
	return &journalLogCollector{statePath: filepath.Join(dataDir, "journal-log-cursor.json")}
}

func (c *journalLogCollector) Collect(ctx context.Context) ([]logs.Record, error) {
	c.pending = nil
	state := journalState{}
	data, err := os.ReadFile(c.statePath)
	if err == nil {
		if err = json.Unmarshal(data, &state); err != nil {
			return nil, fmt.Errorf("decode journal cursor: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if !state.Set {
		output, err := runJournalctl(ctx, "--lines=0", "--show-cursor")
		if err != nil {
			return nil, err
		}
		state.Cursor = journalCursor(output)
		if state.Cursor == "" {
			return nil, nil
		}
		state.Set = true
		c.pending = &state
		return nil, nil
	}
	if state.Cursor == "" || len(state.Cursor) > 4096 || strings.ContainsAny(state.Cursor, "\r\n\x00") {
		return nil, errors.New("invalid persisted journal cursor")
	}
	output, err := runJournalctl(ctx, "--after-cursor="+state.Cursor, "--lines=+128", "--show-cursor")
	if err != nil {
		return nil, err
	}
	next := journalCursor(output)
	if next == "" {
		return nil, errors.New("journalctl did not return a cursor")
	}
	records, err := parseJournalRecords(output)
	if err != nil {
		return nil, err
	}
	if len(records) > journalBatch {
		return nil, errors.New("journalctl returned too many entries")
	}
	state.Cursor = next
	c.pending = &state
	return records, nil
}

func (c *journalLogCollector) Commit() error {
	if c.pending == nil {
		return nil
	}
	if err := writeJSONAtomic(c.statePath, c.pending); err != nil {
		return err
	}
	c.pending = nil
	return nil
}

const journalOutputLimit = 4 << 20

type cappedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		return 0, errors.New("journalctl output exceeds 4 MiB limit")
	}
	return b.Buffer.Write(p)
}

func runJournalctl(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	allArgs := append([]string{"--no-pager", "--output=json", "--utc"}, args...)
	cmd := exec.CommandContext(ctx, "journalctl", allArgs...)
	stdout, stderr := &cappedBuffer{limit: journalOutputLimit}, &cappedBuffer{limit: 4096}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if len(message) > 512 {
			message = message[:512]
		}
		return nil, fmt.Errorf("journalctl failed: %w: %s", err, message)
	}
	return stdout.Bytes(), nil
}

func journalCursor(output []byte) string {
	for _, line := range bytes.Split(output, []byte{'\n'}) {
		if bytes.HasPrefix(line, []byte("-- cursor: ")) {
			return string(bytes.TrimPrefix(line, []byte("-- cursor: ")))
		}
	}
	return ""
}

func parseJournalRecords(output []byte) ([]logs.Record, error) {
	var records []logs.Record
	for _, line := range bytes.Split(output, []byte{'\n'}) {
		if len(line) == 0 || bytes.HasPrefix(line, []byte("-- cursor: ")) {
			continue
		}
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(line, &entry); err != nil {
			return nil, fmt.Errorf("decode journal entry: %w", err)
		}
		var cursor, message, unit, identifier, comm, timestamp, priority string
		for key, target := range map[string]*string{"_CURSOR": &cursor, "MESSAGE": &message, "_SYSTEMD_UNIT": &unit, "SYSLOG_IDENTIFIER": &identifier, "_COMM": &comm, "__REALTIME_TIMESTAMP": &timestamp, "PRIORITY": &priority} {
			if raw := entry[key]; raw != nil {
				if err := json.Unmarshal(raw, target); err != nil {
					return nil, fmt.Errorf("decode journal field %s: %w", key, err)
				}
			}
		}
		if cursor == "" || len(cursor) > 4096 {
			return nil, errors.New("journal entry is missing its cursor")
		}
		micros, err := strconv.ParseInt(timestamp, 10, 64)
		if err != nil || micros <= 0 {
			return nil, errors.New("journal entry has an invalid timestamp")
		}
		at := time.UnixMicro(micros).UTC()
		service := unit
		if service == "" {
			service = identifier
		}
		if service == "" {
			service = comm
		}
		if service == "" {
			service = "system"
		}
		digest := sha256.Sum256([]byte(cursor))
		records = append(records, logs.Record{ID: hex.EncodeToString(digest[:16]), Timestamp: at, Service: service, Source: "journald", Stream: "journal", Severity: journalSeverity(priority), Message: message})
	}
	return records, nil
}

func journalSeverity(priority string) string {
	switch priority {
	case "0":
		return "EMERGENCY"
	case "1":
		return "ALERT"
	case "2":
		return "CRITICAL"
	case "3":
		return "ERROR"
	case "4":
		return "WARN"
	case "5":
		return "NOTICE"
	case "6":
		return "INFO"
	case "7":
		return "DEBUG"
	default:
		return ""
	}
}
