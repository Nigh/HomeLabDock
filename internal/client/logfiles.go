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
	cursorName   string
	noFollow     bool
	pendingState map[string]fileCursor
}

func newFileCollector(paths []string, dir string) *fileCollector {
	return newFileCollectorWithCursor(paths, dir, "log-cursors.json")
}

func newFileCollectorWithCursor(paths []string, dir, cursorName string) *fileCollector {
	return &fileCollector{paths: paths, dir: dir, cursorName: cursorName}
}

func (c *fileCollector) Collect() ([]logs.Record, error) {
	return c.CollectPaths(c.paths, nil)
}

func (c *fileCollector) CollectPaths(paths []string, serviceByPath map[string]string) ([]logs.Record, error) {
	if len(paths) > 4096 {
		return nil, errors.New("more than 4096 log files")
	}
	state := map[string]fileCursor{}
	statePath := filepath.Join(c.dir, c.cursorName)
	if f, err := os.Open(statePath); err == nil {
		data, readErr := io.ReadAll(io.LimitReader(f, (1<<20)+1))
		closeErr := f.Close()
		if readErr != nil {
			return nil, readErr
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if len(data) > 1<<20 {
			return nil, errors.New("log cursor file exceeds 1 MiB")
		}
		if err = json.Unmarshal(data, &state); err != nil {
			return nil, err
		} else if state == nil {
			state = map[string]fileCursor{}
		}
		if len(state) > 4096 {
			return nil, errors.New("log cursor file contains more than 4096 sources")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var records []logs.Record
	changed := false
	for _, path := range paths {
		flags := os.O_RDONLY
		if c.noFollow {
			flags |= syscall.O_NOFOLLOW
		}
		f, err := os.OpenFile(path, flags, 0)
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
			service := serviceByPath[path]
			if service == "" {
				service = filepath.Base(path)
			}
			records = append(records, logs.Record{ID: hex.EncodeToString(digest[:16]), Timestamp: timestamp, Service: service, Source: path, Stream: "file", Severity: severityOf(message), Message: message})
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
	if err := writeJSONAtomic(filepath.Join(c.dir, c.cursorName), c.pendingState); err != nil {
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
