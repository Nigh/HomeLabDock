package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/healthcheck"
	"github.com/Nigh/HomeLabDock/internal/logs"
	"github.com/Nigh/HomeLabDock/internal/metrics"
	"github.com/klauspost/compress/zstd"
)

func TestMetricHistoryDownsamplesToRequestedBucketCount(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	enrollment, err := s.CreateEnrollment("history-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(enrollment, "history-node")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Hour).Add(-24*time.Hour + 25*time.Minute)
	for i, minute := range []int{2, 12, 32, 42} {
		cpu := float64((i + 1) * 10)
		at := start.Add(time.Duration(minute) * time.Minute)
		sample := metrics.Snapshot{CollectedAt: at, CPUPercent: &cpu, MemoryTotalBytes: 1000, MemoryAvailableBytes: 500, MemoryUsedPercent: cpu, Load1: cpu / 10, UptimeSeconds: float64(i + 1), NetworkReceivedBytes: uint64(i + 10), DiskReadBytes: uint64(i+1) * 512, DiskWriteBytes: uint64(i+1) * 1024}
		payload, marshalErr := json.Marshal(sample)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if _, err = s.db.Exec(`INSERT INTO metrics(node_id,collected_at,payload) VALUES(?,?,?)`, node.ID, at.Format(time.RFC3339), payload); err != nil {
			t.Fatal(err)
		}
	}

	points, err := s.MetricHistory(node.ID, start, start.Add(time.Hour), 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 2 || points[0].CPUPercent == nil || *points[0].CPUPercent != 15 || points[0].MemoryUsedPercent != 15 || points[1].CPUPercent == nil || *points[1].CPUPercent != 35 || points[1].MemoryUsedPercent != 35 {
		t.Fatalf("downsampled points = %+v", points)
	}
	if points[0].CollectedAt.Before(start) || points[1].CollectedAt.Sub(points[0].CollectedAt) != 30*time.Minute {
		t.Fatalf("bucket timestamps = %s, %s", points[0].CollectedAt, points[1].CollectedAt)
	}
	if points[0].DiskReadBytes != 2*512 || points[1].DiskWriteBytes != 4*1024 {
		t.Fatalf("disk I/O counters lost during downsampling: %+v", points)
	}
	if _, err = s.MetricHistory(node.ID, start, start, 2); err == nil {
		t.Fatal("empty metric range was accepted")
	}
}

func TestHostMetricBatchReplaysOfflineHistoryAndExpiresOldSamples(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "metric-batch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := s.CreateEnrollment("metric-batch-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "metric-batch-node")
	if err != nil {
		t.Fatal(err)
	}
	s.metricRetention = time.Hour
	now := time.Now().UTC()
	if err = s.RecordMetricBatch(node.ID, metrics.SnapshotBatch{Metrics: []metrics.Snapshot{
		{CollectedAt: now.Add(-10 * time.Minute), MemoryTotalBytes: 100, MemoryAvailableBytes: 40, MemoryUsedPercent: 60},
		{CollectedAt: now, MemoryTotalBytes: 200, MemoryAvailableBytes: 50, MemoryUsedPercent: 75},
	}}); err != nil {
		t.Fatalf("replay metric batch: %v", err)
	}
	points, err := s.Metrics(node.ID, 10)
	if err != nil || len(points) != 2 || points[0].MemoryTotalBytes != 200 || points[1].MemoryTotalBytes != 100 {
		t.Fatalf("retained host metrics = %+v err=%v", points, err)
	}
	if err = s.RecordMetricBatch(node.ID, metrics.SnapshotBatch{Metrics: []metrics.Snapshot{{CollectedAt: now.Add(-2 * time.Hour), MemoryTotalBytes: 300}}}); err != nil {
		t.Fatalf("expired replay should be acknowledged and discarded: %v", err)
	}
	points, err = s.Metrics(node.ID, 10)
	if err != nil || len(points) != 2 {
		t.Fatalf("expired replay changed retained metrics: points=%+v err=%v", points, err)
	}
	invalid := metrics.Snapshot{CollectedAt: now.Add(time.Minute * 2), MemoryTotalBytes: 400}
	if err = s.RecordMetricBatch(node.ID, metrics.SnapshotBatch{Metrics: []metrics.Snapshot{{CollectedAt: now, MemoryTotalBytes: 500}, invalid}}); err == nil {
		t.Fatal("batch with a future sample was accepted")
	}
	points, err = s.Metrics(node.ID, 10)
	if err != nil || len(points) != 2 {
		t.Fatalf("invalid batch partially committed: points=%+v err=%v", points, err)
	}
}
func TestLatestMetricsBatchPreservesOriginalCollectionTime(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "latest-metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	enroll := func(name string) Node {
		token, createErr := s.CreateEnrollment(name)
		if createErr != nil {
			t.Fatal(createErr)
		}
		node, _, enrollErr := s.EnrollWithToken(token, name)
		if enrollErr != nil {
			t.Fatal(enrollErr)
		}
		return node
	}
	withMetrics, withoutMetrics := enroll("with-metrics"), enroll("without-metrics")
	at := time.Now().UTC().Truncate(time.Minute).Add(23*time.Second + 456*time.Millisecond)
	if err = s.RecordMetrics(withMetrics.ID, metrics.Snapshot{CollectedAt: at, MemoryTotalBytes: 100, MemoryAvailableBytes: 25, MemoryUsedPercent: 75}); err != nil {
		t.Fatal(err)
	}
	latest, err := s.LatestMetrics()
	if err != nil {
		t.Fatal(err)
	}
	if len(latest) != 1 || !latest[withMetrics.ID].CollectedAt.Equal(at) {
		t.Fatalf("latest metrics = %+v, want original timestamp %s", latest, at)
	}
	if _, ok := latest[withoutMetrics.ID]; ok {
		t.Fatalf("node without a sample received a metric: %+v", latest[withoutMetrics.ID])
	}
}

func TestServiceMetricHistoryStoresRetentionSamplesAndDownsamples(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "service-metrics.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := s.CreateEnrollment("service-metric-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "service-metric-node")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	service := discovery.Service{ID: "docker-compose/site/web", Name: "web", Runtime: "docker", RuntimeID: "container-1", State: "running"}
	for i, minute := range []int{2, 12, 32, 42} {
		at := start.Add(time.Duration(minute) * time.Minute)
		cpu := float64((i + 1) * 10)
		service.ObservedAt = at
		sample := discovery.ServiceMetric{ServiceID: service.ID, CollectedAt: at, CPUPercent: &cpu, MemoryUsedBytes: uint64((i + 1) * 100), MemoryLimitBytes: 1000}
		if err = s.RecordDiscovery(node.ID, discovery.Snapshot{CollectedAt: at, CollectorStatus: "ok", Services: []discovery.Service{service}, ServiceMetrics: []discovery.ServiceMetric{sample}, DetailsTruncated: true}); err != nil {
			t.Fatal(err)
		}
	}
	points, err := s.ServiceMetricHistory(node.ID, service.ID, start, start.Add(time.Hour), 2)
	if err != nil || len(points) != 2 || points[0].CPUPercent == nil || *points[0].CPUPercent != 15 || points[0].MemoryUsedBytes != 150 || points[1].CPUPercent == nil || *points[1].CPUPercent != 35 || points[1].MemoryUsedBytes != 350 {
		t.Fatalf("downsampled service metrics = %+v, err=%v", points, err)
	}
	latest, err := s.Discoveries(node.ID)
	if err != nil || len(latest) != 1 || len(latest[0].ServiceMetrics) != 1 || latest[0].ServiceMetrics[0].MemoryUsedBytes != 400 || !latest[0].DetailsTruncated {
		t.Fatalf("latest discovery omitted current service metrics: %+v, err=%v", latest, err)
	}
	if _, err = s.ServiceMetricHistory(node.ID, service.ID, start, start, 2); err == nil {
		t.Fatal("empty service metric range was accepted")
	}
}

func TestServiceMetricBatchPersistsHistoricalSamplesIdempotently(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "service-metric-replay.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := s.CreateEnrollment("service-metric-replay")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "service-metric-replay")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Minute).Add(-2 * time.Hour)
	cpu, staleCPU := 20.0, 10.0
	batch := discovery.ServiceMetricBatch{Metrics: []discovery.ServiceMetric{
		{ServiceID: "docker-web", CollectedAt: at.Add(30 * time.Second), CPUPercent: &cpu, MemoryUsedBytes: 20},
		{ServiceID: "docker-web", CollectedAt: at.Add(10 * time.Second), CPUPercent: &staleCPU, MemoryUsedBytes: 10},
	}}
	if err = s.RecordServiceMetrics(node.ID, batch); err != nil {
		t.Fatal(err)
	}
	points, err := s.ServiceMetricHistory(node.ID, "docker-web", at.Add(-time.Minute), at.Add(time.Minute), 10)
	if err != nil || len(points) != 1 || points[0].CPUPercent == nil || *points[0].CPUPercent != 20 {
		t.Fatalf("replayed service metric was not durably deduplicated: points=%+v err=%v", points, err)
	}
}

func TestHostMetricUploadPrunesExpiredServiceMetricAndObservationRows(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "service-retention.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.metricRetention = time.Hour
	token, err := s.CreateEnrollment("service-prune-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "service-prune-node")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-2 * time.Hour)
	service := discovery.Service{ID: "docker-web", Name: "web", Runtime: "docker", RuntimeID: "container-1", State: "running", ObservedAt: old}
	if err = s.RecordDiscovery(node.ID, discovery.Snapshot{CollectedAt: old, CollectorStatus: "ok", Services: []discovery.Service{service}, ServiceMetrics: []discovery.ServiceMetric{{ServiceID: service.ID, CollectedAt: old, MemoryUsedBytes: 10, MemoryLimitBytes: 100}}}); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordMetrics(node.ID, metrics.Snapshot{CollectedAt: time.Now().UTC(), MemoryTotalBytes: 100, MemoryAvailableBytes: 50, MemoryUsedPercent: 50}); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"service_metrics", "discovery_service_history", "discovery_service_current"} {
		var count int
		if err = s.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("expired rows remain in %s: count=%d err=%v", table, count, err)
		}
	}
}

func TestDiscoveryServiceHistoryRecordsChangesAndIgnoresPartialAbsence(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "service-history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := s.CreateEnrollment("service-history-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "service-history-node")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Second)
	service := discovery.Service{ID: "docker-compose/photos/web", Name: "web", Runtime: "docker", RuntimeID: "container-1", State: "running", Image: "nginx:1.27", ObservedAt: at}
	record := func(at time.Time, status string, services ...discovery.Service) {
		t.Helper()
		for i := range services {
			services[i].ObservedAt = at
		}
		if recordErr := s.RecordDiscovery(node.ID, discovery.Snapshot{CollectedAt: at, CollectorStatus: status, Services: services}); recordErr != nil {
			t.Fatal(recordErr)
		}
	}
	record(at, "ok", service)
	record(at.Add(time.Minute), "ok", service)
	record(at.Add(2*time.Minute), "error")
	service.State = "exited"
	service.RuntimeID = "container-2"
	record(at.Add(3*time.Minute), "ok", service)
	other := discovery.Service{ID: "pm2/api", Name: "api", Runtime: "pm2", RuntimeID: "pm2-1", State: "running"}
	record(at.Add(4*time.Minute), "error", other)
	observations, err := s.DiscoveryServiceHistory(node.ID, 10)
	if err != nil || len(observations) != 3 {
		t.Fatalf("service history has %d entries, err=%v: %+v", len(observations), err, observations)
	}
	if observations[0].Service.ID != other.ID || observations[0].EventType != "added" || observations[1].Service.State != "exited" || observations[1].EventType != "changed" || observations[2].Service.State != "running" || observations[2].EventType != "added" || observations[0].ObservedAt.Before(observations[1].ObservedAt) {
		t.Fatalf("unexpected service history order/content: %+v", observations)
	}
	limited, err := s.DiscoveryServiceHistory(node.ID, 1)
	if err != nil || len(limited) != 1 || limited[0].Service.ID != other.ID {
		t.Fatalf("bounded service history query = %+v, err=%v", limited, err)
	}
}

func TestDiscoveryServiceRemovalRequiresSuccessfulMatchingCollector(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "service-removal.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := s.CreateEnrollment("service-removal-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "service-removal-node")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Second)
	service := discovery.Service{ID: "docker-web", Name: "web", Runtime: "docker", RuntimeID: "container-1", State: "running"}
	service.ObservedAt = at
	if err = s.RecordDiscovery(node.ID, discovery.Snapshot{CollectedAt: at, CollectorStatus: "ok", Collectors: map[string]string{"docker": "ok"}, Services: []discovery.Service{service}}); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordDiscovery(node.ID, discovery.Snapshot{CollectedAt: at.Add(time.Minute), CollectorStatus: "error", Collectors: map[string]string{"docker": "error"}}); err != nil {
		t.Fatal(err)
	}
	var current int
	if err = s.db.QueryRow(`SELECT count(*) FROM discovery_service_current WHERE node_id=? AND service_id=?`, node.ID, service.ID).Scan(&current); err != nil || current != 1 {
		t.Fatalf("failed collector removed current service: count=%d err=%v", current, err)
	}
	if err = s.RecordDiscovery(node.ID, discovery.Snapshot{CollectedAt: at.Add(2 * time.Minute), CollectorStatus: "ok", Collectors: map[string]string{"docker": "ok"}}); err != nil {
		t.Fatal(err)
	}
	observations, err := s.DiscoveryServiceHistory(node.ID, 10)
	if err != nil || len(observations) != 2 || observations[0].EventType != "removed" || observations[0].Service.ID != service.ID || observations[0].ObservedAt.Before(at.Add(2*time.Minute)) {
		t.Fatalf("successful empty scan did not record removal: events=%+v err=%v", observations, err)
	}
	if err = s.db.QueryRow(`SELECT count(*) FROM discovery_service_current WHERE node_id=? AND service_id=?`, node.ID, service.ID).Scan(&current); err != nil || current != 0 {
		t.Fatalf("removed service remains current: count=%d err=%v", current, err)
	}
}

func TestDiscoveryServiceHistoryUsesMetricRetention(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "service-history-retention.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.metricRetention = 3 * time.Hour
	token, err := s.CreateEnrollment("service-retention-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "service-retention-node")
	if err != nil {
		t.Fatal(err)
	}
	service := discovery.Service{ID: "systemd/nginx.service", Name: "nginx.service", Runtime: "systemd", RuntimeID: "nginx.service", State: "running"}
	old := time.Now().UTC().Add(-2 * time.Hour)
	service.ObservedAt = old
	if err = s.RecordDiscovery(node.ID, discovery.Snapshot{CollectedAt: old, CollectorStatus: "ok", Services: []discovery.Service{service}}); err != nil {
		t.Fatal(err)
	}
	s.metricRetention = time.Hour
	now := time.Now().UTC()
	service.State = "exited"
	service.ObservedAt = now
	if err = s.RecordDiscovery(node.ID, discovery.Snapshot{CollectedAt: now, CollectorStatus: "ok", Services: []discovery.Service{service}}); err != nil {
		t.Fatal(err)
	}
	observations, err := s.DiscoveryServiceHistory(node.ID, 10)
	if err != nil || len(observations) != 1 || observations[0].Service.State != "exited" {
		t.Fatalf("retained service history = %+v, err=%v", observations, err)
	}
}

func TestDiscoveryServiceHistoryCapsRowsPerNode(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "service-history-cap.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := s.CreateEnrollment("service-cap-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "service-cap-node")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	statement, err := tx.Prepare(`INSERT INTO discovery_service_history(node_id,service_id,observed_at,payload) VALUES(?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Minute)
	for i := 0; i <= maxDiscoveryHistoryPerNode; i++ {
		if _, err = statement.Exec(node.ID, fmt.Sprintf("service-%05d", i), logTimeKey(at.Add(time.Duration(i)*time.Millisecond)), `{}`); err != nil {
			t.Fatal(err)
		}
	}
	if err = statement.Close(); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordDiscovery(node.ID, discovery.Snapshot{CollectedAt: time.Now().UTC(), CollectorStatus: "ok"}); err != nil {
		t.Fatal(err)
	}
	var count int
	var oldest string
	if err = s.db.QueryRow(`SELECT count(*) FROM discovery_service_history WHERE node_id=?`, node.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRow(`SELECT service_id FROM discovery_service_history WHERE node_id=? ORDER BY id LIMIT 1`, node.ID).Scan(&oldest); err != nil {
		t.Fatal(err)
	}
	if count != maxDiscoveryHistoryPerNode || oldest != "service-00001" {
		t.Fatalf("service history cap kept %d rows starting with %q", count, oldest)
	}
}

func TestAuditEventsAreBoundedAndNewestFirst(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "audit.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.RecordAudit("admin", "auth.login", "admin", "success"); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordAudit("admin", "node.credential.revoked", "node-123", "success"); err != nil {
		t.Fatal(err)
	}
	events, err := s.AuditEvents(1)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Action != "node.credential.revoked" || events[0].Target != "node-123" || events[0].At.IsZero() {
		t.Fatalf("recent audit event = %+v", events)
	}
	if err = s.RecordAudit("", "auth.login", "admin", "success"); err == nil {
		t.Fatal("audit event without an actor was accepted")
	}
}

func TestAuditRetentionKeepsNewestTenThousandEvents(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "audit-retention.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10005; i++ {
		if _, err = tx.Exec(`INSERT INTO audit_events(occurred_at,actor,action,target,outcome) VALUES(?,?,?,?,?)`, time.Now().UTC().Format(time.RFC3339Nano), "test", "test", "", "success"); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordAudit("test", "test", "", "success"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.db.QueryRow(`SELECT count(*) FROM audit_events`).Scan(&count); err != nil || count != 10000 {
		t.Fatalf("audit event count = %d, err = %v", count, err)
	}
}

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

func TestNodeCredentialRotationIsRetryableAndRejectsOldCredential(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "rotation.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	enrollment, err := s.CreateEnrollment("rotate-node")
	if err != nil {
		t.Fatal(err)
	}
	node, old, err := s.EnrollWithToken(enrollment, "rotate-node")
	if err != nil {
		t.Fatal(err)
	}
	next := strings.Repeat("a", 64)
	if err = s.RequestCredentialRotation(node.ID); err != nil {
		t.Fatal(err)
	}
	requested, err := s.CredentialRotationRequested(old)
	if err != nil || !requested {
		t.Fatalf("rotation request = %v, %v", requested, err)
	}
	if err = s.RotateCredential(old, next); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Authenticate(old); err == nil {
		t.Fatal("old credential remained authorized")
	}
	if requested, err = s.CredentialRotationRequested(old); err != nil || requested {
		t.Fatalf("old credential rotation status = %v, %v", requested, err)
	}
	if got, err := s.Authenticate(next); err != nil || got.ID != node.ID {
		t.Fatalf("new credential: node=%+v err=%v", got, err)
	}
	if err = s.RotateCredential(old, next); err != nil {
		t.Fatalf("identical retry after lost response: %v", err)
	}
	if err = s.RotateCredential(old, strings.Repeat("b", 64)); err == nil {
		t.Fatal("old credential selected a different replacement")
	}
	if err = s.RotateCredential(next, strings.Repeat("b", 64)); err == nil {
		t.Fatal("unrequested rotation was accepted")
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

func TestTailLogsUsesDurableAppendCursorAndFilters(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "tail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := s.CreateEnrollment("tail-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "tail-node")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	if err = s.AddLogs(node, []logs.Record{{ID: "before", Timestamp: at, Service: "api", Message: "existing"}}); err != nil {
		t.Fatal(err)
	}
	cursor, err := s.LatestLogCursor()
	if err != nil {
		t.Fatal(err)
	}
	if err = s.AddLogs(node, []logs.Record{{ID: "after-1", Timestamp: at, Service: "api", Message: "new request"}, {ID: "after-2", Timestamp: at, Service: "worker", Message: "other request"}}); err != nil {
		t.Fatal(err)
	}
	entries, next, scanned, err := s.TailLogs(cursor, "tail-node", "api", "request")
	if err != nil || scanned != 1 || len(entries) != 1 || entries[0].Entry.ID != "after-1" || next <= cursor {
		t.Fatalf("tail query: entries=%+v cursor=%d scanned=%d err=%v", entries, next, scanned, err)
	}
	entries, replayCursor, scanned, err := s.TailLogs(next, "", "", "")
	if err != nil || scanned != 1 || len(entries) != 1 || entries[0].Entry.ID != "after-2" || replayCursor <= next {
		t.Fatalf("next tail batch: entries=%+v cursor=%d scanned=%d err=%v", entries, replayCursor, scanned, err)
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

func TestClosedLogSegmentsCompressAndKeepRandomAccessForLateRecords(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := s.CreateEnrollment("archive-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "archive-node")
	if err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().Add(-24 * time.Hour).Truncate(24 * time.Hour)
	add := func(id, message string, at time.Time) {
		t.Helper()
		if addErr := s.AddLogs(node, []logs.Record{{ID: id, Timestamp: at, Service: "web", Source: "/var/log/web.log", Severity: "INFO", Message: message}}); addErr != nil {
			t.Fatal(addErr)
		}
	}
	add("first", "first record", day.Add(time.Hour))
	add("late", "late record", day.Add(2*time.Hour))
	if err = s.MaintainLogs(); err != nil {
		t.Fatal(err)
	}
	entries, err := s.QueryLogs(node.Name, "web", "record", day, 10, 0)
	if err != nil || len(entries) != 2 || entries[0].ID != "late" || entries[1].ID != "first" {
		t.Fatalf("compressed log query = %+v err=%v", entries, err)
	}
	files, err := os.ReadDir(s.logDir)
	if err != nil {
		t.Fatal(err)
	}
	compressed := 0
	for _, file := range files {
		if strings.HasSuffix(file.Name(), ".jsonl") {
			t.Fatalf("closed uncompressed log segment remains: %s", file.Name())
		}
		if strings.HasSuffix(file.Name(), ".zst") {
			compressed++
			f, openErr := os.Open(filepath.Join(s.logDir, file.Name()))
			if openErr != nil {
				t.Fatal(openErr)
			}
			decoder, decodeErr := zstd.NewReader(f)
			if decodeErr != nil {
				f.Close()
				t.Fatal(decodeErr)
			}
			plain, readErr := io.ReadAll(decoder)
			decoder.Close()
			f.Close()
			if readErr != nil || strings.Count(string(plain), "\n") != 2 {
				t.Fatalf("compressed segment does not contain both records: lines=%d err=%v", strings.Count(string(plain), "\n"), readErr)
			}
		}
	}
	if compressed != 1 {
		t.Fatalf("expected one compressed segment after late records were grouped, found %d", compressed)
	}
}

func TestLogRetentionRemovesExpiredCompressedSegments(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := s.CreateEnrollment("retention-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "retention-node")
	if err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().Add(-24 * time.Hour).Truncate(24 * time.Hour)
	if err = s.AddLogs(node, []logs.Record{{ID: "expire-me", Timestamp: day.Add(time.Hour), Message: "old record"}}); err != nil {
		t.Fatal(err)
	}
	if err = s.MaintainLogs(); err != nil {
		t.Fatal(err)
	}
	var segment string
	if err = s.db.QueryRow(`SELECT segment FROM log_records WHERE record_id='expire-me'`).Scan(&segment); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`UPDATE log_records SET collected_at=? WHERE record_id='expire-me'`, logTimeKey(time.Now().UTC().Add(-31*24*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err = s.MaintainLogs(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.db.QueryRow(`SELECT count(*) FROM log_records WHERE record_id='expire-me'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expired log index remains: count=%d err=%v", count, err)
	}
	if _, err = os.Stat(filepath.Join(s.logDir, segment)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired compressed segment remains: err=%v", err)
	}
}

func TestLogCompressionRejectsIndexMismatchWithoutRemovingSource(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := s.CreateEnrollment("index-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "index-node")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.AddLogs(node, []logs.Record{{ID: "indexed", Timestamp: time.Now().UTC(), Message: "keep source"}}); err != nil {
		t.Fatal(err)
	}
	var segment string
	if err = s.db.QueryRow(`SELECT segment FROM log_records WHERE record_id='indexed'`).Scan(&segment); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`UPDATE log_records SET offset=offset+1000 WHERE record_id='indexed'`); err != nil {
		t.Fatal(err)
	}
	if err = s.compressClosedLogs(time.Now().UTC().Add(24 * time.Hour)); err == nil {
		t.Fatal("compression accepted an index that did not match the segment")
	}
	if _, err = os.Stat(filepath.Join(s.logDir, segment)); err != nil {
		t.Fatalf("source segment was removed after index mismatch: %v", err)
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

func TestConfiguredMetricAndLogRetention(t *testing.T) {
	s, err := OpenWithRetention(filepath.Join(t.TempDir(), "state.db"), 1<<20, time.Hour, 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := s.CreateEnrollment("retained-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "retained-node")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.AddLogs(node, []logs.Record{{ID: "too-old", Timestamp: time.Now().Add(-2 * time.Hour), Message: "expired"}}); err != nil {
		t.Fatal(err)
	}
	entries, err := s.QueryLogs(node.Name, "", "", time.Time{}, 10, 0)
	if err != nil || len(entries) != 0 {
		t.Fatalf("log older than configured retention was kept: %+v err=%v", entries, err)
	}
	if _, err = s.db.Exec(`INSERT INTO metrics(node_id,collected_at,payload) VALUES(?,?,?)`, node.ID, time.Now().UTC().Add(-3*time.Hour).Format(time.RFC3339), `{}`); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordMetrics(node.ID, metrics.Snapshot{CollectedAt: time.Now().UTC(), MemoryTotalBytes: 100, MemoryAvailableBytes: 50, MemoryUsedPercent: 50}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.db.QueryRow(`SELECT count(*) FROM metrics WHERE node_id=?`, node.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("metric older than configured retention was kept: count=%d err=%v", count, err)
	}
}

func TestStreamLogsPagesAndAppliesTimeServiceAndTextFilters(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	token, err := s.CreateEnrollment("stream-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "stream-node")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Add(-25 * time.Hour).Truncate(time.Millisecond)
	for batch := 0; batch < 5; batch++ {
		records := make([]logs.Record, 0, 128)
		for i := batch * 128; i < (batch+1)*128 && i < 520; i++ {
			message := "skip"
			if i%2 == 0 {
				message = "find this"
			}
			records = append(records, logs.Record{ID: fmt.Sprintf("stream-%04d", i), Timestamp: start.Add(time.Duration(i) * time.Millisecond), Service: "api", Message: message})
		}
		if err = s.AddLogs(node, records); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.MaintainLogs(); err != nil {
		t.Fatal(err)
	}
	var ids []string
	err = s.StreamLogs(node.Name, "api", "find", start, start.Add(time.Second), func(entry logs.Entry) error {
		ids = append(ids, entry.ID)
		return nil
	})
	if err != nil || len(ids) != 260 {
		t.Fatalf("streamed matching logs = %d, err=%v", len(ids), err)
	}
	if ids[0] != "stream-0518" || ids[len(ids)-1] != "stream-0000" {
		t.Fatalf("stream order/cursor = first %q last %q", ids[0], ids[len(ids)-1])
	}
}

func TestLogTimestampKeyMigrationNormalizesLegacyPrecision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.CreateEnrollment("timestamp-node")
	if err != nil {
		t.Fatal(err)
	}
	node, _, err := s.EnrollWithToken(token, "timestamp-node")
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(time.Second)
	records := []logs.Record{{ID: "whole-second", Timestamp: base, Message: "first"}, {ID: "fraction", Timestamp: base.Add(100 * time.Millisecond), Message: "second"}}
	if err = s.AddLogs(node, records); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`UPDATE log_records SET collected_at=? WHERE record_id='whole-second'`, base.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`UPDATE log_records SET collected_at=? WHERE record_id='fraction'`, base.Add(100*time.Millisecond).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`DELETE FROM schema_migrations WHERE version=7`); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	entries, err := s.QueryLogsBetween(node.Name, "", "", base, base.Add(time.Second), 10, 0)
	if err != nil || len(entries) != 2 || entries[0].ID != "fraction" || entries[1].ID != "whole-second" {
		t.Fatalf("legacy timestamps were not normalized for range ordering: %+v err=%v", entries, err)
	}
	var key string
	if err = s.db.QueryRow(`SELECT collected_at FROM log_records WHERE record_id='whole-second'`).Scan(&key); err != nil || key != logTimeKey(base) {
		t.Fatalf("normalized timestamp key = %q err=%v", key, err)
	}
}
