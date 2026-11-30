package client

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJournalCollectorDurableCursorAndParsing(t *testing.T) {
	bin := t.TempDir()
	command := `#!/bin/sh
case "$*" in
  *--lines=0*) printf '%s\n' '-- cursor: cursor-1' ;;
  *--after-cursor=cursor-1*) printf '%s\n' '{"_CURSOR":"cursor-2","__REALTIME_TIMESTAMP":"1796000523000000","_SYSTEMD_UNIT":"api.service","MESSAGE":"ready","PRIORITY":"6"}' '-- cursor: cursor-2' ;;
  *) exit 7 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "journalctl"), []byte(command), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	c := newJournalLogCollector(t.TempDir())
	if records, err := c.Collect(context.Background()); err != nil || len(records) != 0 {
		t.Fatalf("initial cursor read = %v, %v", records, err)
	}
	if err := c.Commit(); err != nil {
		t.Fatal(err)
	}
	var first journalState
	data, err := os.ReadFile(c.statePath)
	if err != nil || json.Unmarshal(data, &first) != nil || first.Cursor != "cursor-1" || !first.Set {
		t.Fatalf("initial state = %+v, err=%v", first, err)
	}
	records, err := c.Collect(context.Background())
	if err != nil || len(records) != 1 {
		t.Fatalf("incremental collect = %+v, %v", records, err)
	}
	if records[0].Service != "api.service" || records[0].Severity != "INFO" || records[0].Message != "ready" || records[0].ID == "" {
		t.Fatalf("journal record = %+v", records[0])
	}
	data, err = os.ReadFile(c.statePath)
	if err != nil || json.Unmarshal(data, &first) != nil || first.Cursor != "cursor-1" {
		t.Fatalf("cursor advanced before durable queue acceptance: %+v, err=%v", first, err)
	}
	if err = newLogQueue(filepath.Dir(c.statePath), defaultOfflineQueueLimit).Enqueue(records); err != nil {
		t.Fatal(err)
	}
	if err = c.Commit(); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(c.statePath)
	var latest journalState
	if err != nil || json.Unmarshal(data, &latest) != nil || latest.Cursor != "cursor-2" {
		t.Fatalf("incremental cursor = %+v, err=%v", latest, err)
	}
}

func TestParseJournalRecordsRejectsMalformedAndMapsSeverity(t *testing.T) {
	line := `{"_CURSOR":"opaque","__REALTIME_TIMESTAMP":"1796000523000000","SYSLOG_IDENTIFIER":"worker","MESSAGE":"","PRIORITY":"3"}`
	records, err := parseJournalRecords([]byte(line + "\n-- cursor: opaque\n"))
	if err != nil || len(records) != 1 || records[0].Service != "worker" || records[0].Severity != "ERROR" || records[0].Message != "" {
		t.Fatalf("parsed journal record = %+v, %v", records, err)
	}
	if _, err = parseJournalRecords([]byte(strings.TrimSuffix(line, "}") + ",")); err == nil {
		t.Fatal("malformed journal entry was accepted")
	}
}

func TestJournalCollectorWaitsForFirstJournalEntry(t *testing.T) {
	bin, stateDir := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "journalctl"), []byte("#!/bin/sh\nprintf 'No journal files were found.\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	c := newJournalLogCollector(stateDir)
	if records, err := c.Collect(context.Background()); err != nil || len(records) != 0 || c.pending != nil {
		t.Fatalf("empty journal should wait for its first cursor: records=%v pending=%+v err=%v", records, c.pending, err)
	}
	if _, err := os.Stat(c.statePath); !os.IsNotExist(err) {
		t.Fatalf("empty journal created an unusable cursor state: %v", err)
	}
}
