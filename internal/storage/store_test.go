package storage

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nigh/HomeLabDock/internal/healthcheck"
	"github.com/Nigh/HomeLabDock/internal/logs"
)

func TestEnrollmentIsScopedSingleUseAndRevocable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CreateEnrollment("../bad\nHost"); err == nil {
		t.Fatal("unsafe SSH alias was accepted")
	}
	enrollment, err := s.CreateEnrollment("edge-vps")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.EnrollWithToken(enrollment, "other-vps"); err == nil {
		t.Fatal("token enrolled a different node name")
	}
	node, credential, err := s.EnrollWithToken(enrollment, "edge-vps")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.EnrollWithToken(enrollment, "edge-vps"); err == nil {
		t.Fatal("single-use enrollment token was accepted twice")
	}
	got, err := s.Authenticate(credential)
	if err != nil || got.ID != node.ID {
		t.Fatalf("persistent credential authentication: node=%+v err=%v", got, err)
	}
	if err = s.RevokeNode(node.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Authenticate(credential); err == nil {
		t.Fatal("revoked node credential still authenticates")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	// Opening an existing database verifies that the numbered migrations are idempotent.
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.Nodes(nil); err != nil {
		t.Fatal(err)
	}
}

func TestLogsAreIndexedDurableAndDeduplicated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateEnrollment("node-a")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "node-a")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	records := []logs.Record{
		{ID: "one", Timestamp: now, Service: "nginx", Source: "/var/log/nginx/access.log", Severity: "INFO", Message: "request accepted"},
		{ID: "one", Timestamp: now, Service: "nginx", Source: "/var/log/nginx/access.log", Severity: "ERROR", Message: "duplicate must be ignored"},
		{ID: "two", Timestamp: now, Service: "nginx", Source: "/var/log/nginx/error.log", Severity: "ERROR", Message: "upstream unavailable"},
	}
	if err = s.AddLogs(node, records); err != nil {
		t.Fatal(err)
	}
	got, err := s.QueryLogs("node-a", "nginx", "upstream", time.Time{}, 10, 0)
	if err != nil || len(got) != 1 || got[0].ID != "two" || got[0].Host != "node-a" {
		t.Fatalf("indexed log query: %#v err=%v", got, err)
	}
	page1, err := s.QueryLogs("node-a", "", "", time.Time{}, 1, 0)
	if err != nil || len(page1) != 1 {
		t.Fatalf("first log page: %#v err=%v", page1, err)
	}
	page2, err := s.QueryLogs("node-a", "", "", time.Time{}, 1, 1)
	if err != nil || len(page2) != 1 || page1[0].ID == page2[0].ID {
		t.Fatalf("log pagination repeated or skipped a row: page1=%#v page2=%#v err=%v", page1, page2, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err = s.QueryLogs("node-a", "", "", time.Time{}, 10, 0)
	if err != nil || len(got) != 2 {
		t.Fatalf("logs did not survive reopen or duplicates leaked: %#v err=%v", got, err)
	}
}

func TestHealthStateKeepsNewestProbe(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := s.CreateEnrollment("health-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "health-node")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	newer := healthcheck.Result{ServiceID: "web", ProbeNode: node.Name, State: "down", CheckedAt: now}
	older := healthcheck.Result{ServiceID: "web", ProbeNode: node.Name, State: "healthy", CheckedAt: now.Add(-time.Second)}
	if err = s.RecordHealthCheck(node.ID, newer); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordHealthCheck(node.ID, older); err != nil {
		t.Fatal(err)
	}
	results, err := s.HealthChecks("web")
	if err != nil || len(results) != 1 || results[0].State != "down" || !results[0].CheckedAt.Equal(now) {
		t.Fatalf("latest health state = %+v err=%v", results, err)
	}
}

func TestLogsRespectConfiguredDiskQuota(t *testing.T) {
	s, err := OpenWithLogQuota(filepath.Join(t.TempDir(), "state.db"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := s.CreateEnrollment("quota-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "quota-node")
	if err != nil {
		t.Fatal(err)
	}
	message := strings.Repeat("x", 64<<10)
	records := make([]logs.Record, 17)
	for i := range records {
		records[i] = logs.Record{ID: fmt.Sprint(i), Timestamp: time.Now().UTC(), Message: message}
	}
	if err = s.AddLogs(node, records); !errors.Is(err, ErrLogQuota) {
		t.Fatalf("expected quota error, got %v", err)
	}
	got, err := s.QueryLogs("quota-node", "", "", time.Time{}, 100, 0)
	if err != nil || len(got) != 0 {
		t.Fatalf("quota-rejected batch was partially indexed: %d %v", len(got), err)
	}
}
