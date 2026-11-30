package client

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Nigh/HomeLabDock/internal/logs"
)

type fileCursor struct {
	Offset int64  `json:"offset"`
	FileID string `json:"file_id"`
}

type fileCollector struct {
	paths        []string
	dir          string
	pendingState map[string]fileCursor
}

func newFileCollector(paths []string, dir string) *fileCollector {
	return &fileCollector{paths: paths, dir: dir}
}

func (c *fileCollector) Collect() ([]logs.Record, error) {
	state := map[string]fileCursor{}
	statePath := filepath.Join(c.dir, "log-cursors.json")
	if data, err := os.ReadFile(statePath); err == nil {
		if err = json.Unmarshal(data, &state); err != nil {
			return nil, err
		} else if state == nil {
			state = map[string]fileCursor{}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var records []logs.Record
	changed := false
	for _, path := range c.paths {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		info, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		cursor := state[path]
		fileID := ""
		if stat, ok := info.Sys().(*syscall.Stat_t); ok {
			fileID = fmt.Sprintf("%d:%d", stat.Dev, stat.Ino)
		}
		if _, exists := state[path]; !exists {
			cursor.Offset = info.Size()
			cursor.FileID = fileID
			state[path] = cursor
			changed = true
			f.Close()
			continue
		}
		if info.Size() < cursor.Offset || (fileID != "" && cursor.FileID != "" && fileID != cursor.FileID) {
			cursor.Offset = 0
			changed = true
		}
		cursor.FileID = fileID
		previousOffset := cursor.Offset
		if _, err = f.Seek(cursor.Offset, io.SeekStart); err != nil {
			f.Close()
			return nil, err
		}
		reader := bufio.NewReaderSize(f, 16<<10)
		for len(records) < 128 {
			start := cursor.Offset
			line, complete, consumed, readErr := readBoundedLine(reader, 64<<10)
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				f.Close()
				return nil, readErr
			}
			if !complete {
				break
			}
			cursor.Offset += int64(consumed)
			if len(line) == 0 {
				continue
			}
			line = []byte(strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r"))
			digest := sha256.Sum256(append([]byte(fmt.Sprintf("%s\x00%d\x00", path, start)), line...))
			timestamp, message := parseLogTimestamp(string(line))
			if timestamp.IsZero() {
				timestamp = time.Now().UTC()
			}
			records = append(records, logs.Record{ID: hex.EncodeToString(digest[:16]), Timestamp: timestamp, Service: filepath.Base(path), Source: path, Stream: "file", Severity: severityOf(message), Message: message})
		}
		f.Close()
		state[path] = cursor
		changed = changed || cursor.Offset != previousOffset
	}
	if changed {
		c.pendingState = state
	}
	return records, nil
}

func (c *fileCollector) Commit() error {
	if c.pendingState == nil {
		return nil
	}
	if err := writeJSONAtomic(filepath.Join(c.dir, "log-cursors.json"), c.pendingState); err != nil {
		return err
	}
	c.pendingState = nil
	return nil
}

func readBoundedLine(reader *bufio.Reader, max int) ([]byte, bool, int, error) {
	line := make([]byte, 0, min(max, 4096))
	consumed := 0
	truncated := false
	for {
		part, err := reader.ReadSlice('\n')
		consumed += len(part)
		if len(line)+len(part) <= max {
			line = append(line, part...)
		} else {
			room := max - len(line)
			if room > 0 {
				line = append(line, part[:room]...)
			}
			truncated = true
		}
		if err == nil {
			if truncated {
				marker := []byte("…[truncated]")
				line = append(line[:max-len(marker)], marker...)
			}
			return line, true, consumed, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return nil, false, 0, io.EOF
		}
		return nil, false, 0, err
	}
}

func parseLogTimestamp(line string) (time.Time, string) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return time.Time{}, line
	}
	if stamp, err := time.Parse(time.RFC3339Nano, fields[0]); err == nil {
		return stamp.UTC(), strings.TrimSpace(strings.TrimPrefix(line, fields[0]))
	}
	return time.Time{}, line
}

func severityOf(message string) string {
	fields := strings.Fields(strings.ToUpper(message))
	for _, field := range fields[:min(3, len(fields))] {
		field = strings.Trim(field, "[]{}():;,_")
		if i := strings.LastIndexByte(field, '='); i >= 0 {
			field = field[i+1:]
		}
		for _, severity := range []string{"EMERGENCY", "ALERT", "CRITICAL", "ERROR", "WARN", "NOTICE", "INFO", "DEBUG"} {
			if field == severity {
				return severity
			}
		}
	}
	return ""
}
