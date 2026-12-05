package storage

import (
	"bufio"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Nigh/HomeLabDock/internal/auth"
	"github.com/Nigh/HomeLabDock/internal/discovery"
	"github.com/Nigh/HomeLabDock/internal/healthcheck"
	"github.com/Nigh/HomeLabDock/internal/logs"
	"github.com/Nigh/HomeLabDock/internal/metrics"
	"github.com/klauspost/compress/zstd"
)

type Node struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	Connected         bool      `json:"connected"`
	Features          []string  `json:"features,omitempty"`
	LastSeen          time.Time `json:"last_seen"`
	RotationRequested bool      `json:"rotation_requested,omitempty"`
}

type AuditEvent struct {
	ID      int64     `json:"id"`
	At      time.Time `json:"at"`
	Actor   string    `json:"actor"`
	Action  string    `json:"action"`
	Target  string    `json:"target"`
	Outcome string    `json:"outcome"`
}

type Store struct {
	db              *sql.DB
	logDir          string
	logQuota        int64
	logRetention    time.Duration
	metricRetention time.Duration
	logsMu          sync.RWMutex
}

var ErrLogQuota = errors.New("log storage quota reached")

const maxDiscoveryHistoryPerNode = 10_000

func Open(path string) (*Store, error) {
	return OpenWithRetention(path, 10<<30, 30*24*time.Hour, 30*24*time.Hour)
}

func OpenWithLogQuota(path string, logQuota int64) (*Store, error) {
	return OpenWithRetention(path, logQuota, 30*24*time.Hour, 30*24*time.Hour)
}

func OpenWithRetention(path string, logQuota int64, logRetention, metricRetention time.Duration) (*Store, error) {
	if logQuota < 1<<20 {
		return nil, errors.New("log quota must be at least 1 MiB")
	}
	if logRetention < time.Hour || metricRetention < time.Hour || logRetention > 3650*24*time.Hour || metricRetention > 3650*24*time.Hour {
		return nil, errors.New("log and metric retention must be between one hour and ten years")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{`PRAGMA journal_mode=WAL`, `PRAGMA synchronous=FULL`, `PRAGMA foreign_keys=ON`, `CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY)`} {
		if _, err := db.Exec(q); err != nil {
			db.Close()
			return nil, fmt.Errorf("initialize database: %w", err)
		}
	}
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS nodes (id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, token_hash TEXT NOT NULL UNIQUE, last_seen TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS enrollment_tokens (token_hash TEXT PRIMARY KEY, node_name TEXT NOT NULL, created_at TEXT NOT NULL, expires_at TEXT NOT NULL, used_at TEXT)`,
		`CREATE TABLE IF NOT EXISTS metrics (node_id TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, collected_at TEXT NOT NULL, payload TEXT NOT NULL, PRIMARY KEY(node_id,collected_at))`,
		`CREATE TABLE IF NOT EXISTS log_records (node_id TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, record_id TEXT NOT NULL, collected_at TEXT NOT NULL, service TEXT NOT NULL, source TEXT NOT NULL, severity TEXT NOT NULL, segment TEXT NOT NULL, offset INTEGER NOT NULL, length INTEGER NOT NULL, PRIMARY KEY(node_id,record_id))`,
		`CREATE TABLE IF NOT EXISTS docker_discoveries (node_id TEXT PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE, collected_at TEXT NOT NULL, last_attempt_at TEXT NOT NULL, collector_status TEXT NOT NULL, collector_error TEXT NOT NULL, payload TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS service_health (node_id TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, service_id TEXT NOT NULL, checked_at TEXT NOT NULL, payload TEXT NOT NULL, PRIMARY KEY(node_id,service_id))`,
	}
	for i, migration := range migrations {
		version := i + 1
		var exists int
		if err := db.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version=?`, version).Scan(&exists); err != nil {
			db.Close()
			return nil, err
		}
		if exists != 0 {
			continue
		}
		tx, err := db.Begin()
		if err != nil {
			db.Close()
			return nil, err
		}
		if _, err = tx.Exec(migration); err == nil {
			_, err = tx.Exec(`INSERT INTO schema_migrations(version) VALUES (?)`, version)
		}
		if err != nil {
			_ = tx.Rollback()
			db.Close()
			return nil, fmt.Errorf("migration %d: %w", version, err)
		}
		if err = tx.Commit(); err != nil {
			db.Close()
			return nil, err
		}
	}
	if err = normalizeLogTimestampKeys(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("normalize log timestamps: %w", err)
	}
	if err = ensureAuditSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	if err = ensureDiscoveryServiceHistorySchema(db); err != nil {
		db.Close()
		return nil, err
	}
	if err = ensureServiceMetricsSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	if err = ensureDiscoveryServiceEventSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	if err = ensureNodeCredentialRotationSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS metrics_by_time ON metrics(collected_at)`); err != nil {
		db.Close()
		return nil, err
	}
	logDir := filepath.Join(filepath.Dir(path), "logs")
	if err := os.MkdirAll(logDir, 0700); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS logs_by_time ON log_records(collected_at)`); err != nil {
		db.Close()
		return nil, err
	}
	for _, index := range []string{`CREATE INDEX IF NOT EXISTS logs_by_node_time ON log_records(node_id,collected_at DESC)`, `CREATE INDEX IF NOT EXISTS logs_by_service_time ON log_records(service,collected_at DESC)`} {
		if _, err := db.Exec(index); err != nil {
			db.Close()
			return nil, err
		}
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS logs_by_segment_offset ON log_records(segment,offset)`); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, logDir: logDir, logQuota: logQuota, logRetention: logRetention, metricRetention: metricRetention}, nil
}

func ensureNodeCredentialRotationSchema(db *sql.DB) error {
	var exists int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version=12`).Scan(&exists); err != nil || exists != 0 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	for _, q := range []string{
		`ALTER TABLE nodes ADD COLUMN previous_token_hash TEXT`,
		`ALTER TABLE nodes ADD COLUMN rotation_requested INTEGER NOT NULL DEFAULT 0`,
		`INSERT INTO schema_migrations(version) VALUES(12)`,
	} {
		if _, err = tx.Exec(q); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("node credential rotation migration: %w", err)
		}
	}
	return tx.Commit()
}

func ensureAuditSchema(db *sql.DB) error {
	var exists int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version=8`).Scan(&exists); err != nil || exists != 0 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	for _, q := range []string{
		`CREATE TABLE audit_events (id INTEGER PRIMARY KEY AUTOINCREMENT, occurred_at TEXT NOT NULL, actor TEXT NOT NULL, action TEXT NOT NULL, target TEXT NOT NULL, outcome TEXT NOT NULL)`,
		`CREATE INDEX audit_events_recent ON audit_events(id DESC)`,
		`INSERT INTO schema_migrations(version) VALUES(8)`,
	} {
		if _, err = tx.Exec(q); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("audit migration: %w", err)
		}
	}
	return tx.Commit()
}

func ensureDiscoveryServiceHistorySchema(db *sql.DB) error {
	var exists int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version=9`).Scan(&exists); err != nil || exists != 0 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	for _, q := range []string{
		`CREATE TABLE discovery_service_history (id INTEGER PRIMARY KEY AUTOINCREMENT, node_id TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, service_id TEXT NOT NULL, observed_at TEXT NOT NULL, payload TEXT NOT NULL)`,
		`CREATE INDEX discovery_service_history_recent ON discovery_service_history(node_id,observed_at DESC,id DESC)`,
		`CREATE UNIQUE INDEX discovery_service_history_dedupe ON discovery_service_history(node_id,service_id,observed_at)`,
		`CREATE TABLE discovery_service_current (node_id TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, service_id TEXT NOT NULL, observed_at TEXT NOT NULL, payload TEXT NOT NULL, PRIMARY KEY(node_id,service_id))`,
		`INSERT INTO schema_migrations(version) VALUES(9)`,
	} {
		if _, err = tx.Exec(q); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("discovery service history migration: %w", err)
		}
	}
	return tx.Commit()
}

func ensureServiceMetricsSchema(db *sql.DB) error {
	var exists int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version=10`).Scan(&exists); err != nil || exists != 0 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	for _, q := range []string{
		`CREATE TABLE service_metrics (node_id TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, service_id TEXT NOT NULL, collected_at TEXT NOT NULL, payload TEXT NOT NULL, PRIMARY KEY(node_id,service_id,collected_at))`,
		`CREATE INDEX service_metrics_history ON service_metrics(node_id,service_id,collected_at)`,
		`INSERT INTO schema_migrations(version) VALUES(10)`,
	} {
		if _, err = tx.Exec(q); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("service metrics migration: %w", err)
		}
	}
	return tx.Commit()
}

func ensureDiscoveryServiceEventSchema(db *sql.DB) error {
	var exists int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version=11`).Scan(&exists); err != nil || exists != 0 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`ALTER TABLE discovery_service_history ADD COLUMN event_type TEXT NOT NULL DEFAULT 'changed'`); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("discovery service event migration: %w", err)
	}
	if _, err = tx.Exec(`INSERT INTO schema_migrations(version) VALUES(11)`); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func normalizeLogTimestampKeys(db *sql.DB) error {
	var exists int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version=7`).Scan(&exists); err != nil || exists != 0 {
		return err
	}
	var cursor int64
	for {
		rows, err := db.Query(`SELECT rowid,collected_at FROM log_records WHERE rowid>? ORDER BY rowid LIMIT 500`, cursor)
		if err != nil {
			return err
		}
		type timestampRow struct {
			rowid int64
			value string
		}
		batch := make([]timestampRow, 0, 500)
		for rows.Next() {
			var record timestampRow
			if err = rows.Scan(&record.rowid, &record.value); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, record)
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err = rows.Close(); err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		for _, record := range batch {
			parsed, parseErr := time.Parse(time.RFC3339Nano, record.value)
			if parseErr != nil {
				_ = tx.Rollback()
				return fmt.Errorf("invalid indexed timestamp at row %d: %w", record.rowid, parseErr)
			}
			if _, err = tx.Exec(`UPDATE log_records SET collected_at=? WHERE rowid=?`, logTimeKey(parsed), record.rowid); err != nil {
				_ = tx.Rollback()
				return err
			}
			cursor = record.rowid
		}
		if err = tx.Commit(); err != nil {
			return err
		}
	}
	_, err := db.Exec(`INSERT INTO schema_migrations(version) VALUES(7)`)
	return err
}

func logTimeKey(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) RecordAudit(actor, action, target, outcome string) error {
	if len(actor) == 0 || len(actor) > 128 || len(action) == 0 || len(action) > 128 || len(target) > 256 || len(outcome) == 0 || len(outcome) > 64 {
		return errors.New("invalid audit event")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO audit_events(occurred_at,actor,action,target,outcome) VALUES(?,?,?,?,?)`, time.Now().UTC().Format(time.RFC3339Nano), actor, action, target, outcome); err == nil {
		_, err = tx.Exec(`DELETE FROM audit_events WHERE id NOT IN (SELECT id FROM audit_events ORDER BY id DESC LIMIT 10000)`)
	}
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *Store) AuditEvents(limit int) ([]AuditEvent, error) {
	if limit < 1 || limit > 200 {
		limit = 100
	}
	rows, err := s.db.Query(`SELECT id,occurred_at,actor,action,target,outcome FROM audit_events ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]AuditEvent, 0, limit)
	for rows.Next() {
		var event AuditEvent
		var at string
		if err = rows.Scan(&event.ID, &at, &event.Actor, &event.Action, &event.Target, &event.Outcome); err != nil {
			return nil, err
		}
		if event.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func (s *Store) Authenticate(token string) (Node, error) {
	var n Node
	var last string
	err := s.db.QueryRow(`SELECT id,name,last_seen FROM nodes WHERE token_hash=?`, auth.Hash(token)).Scan(&n.ID, &n.Name, &last)
	if err != nil {
		return Node{}, errors.New("invalid node credential")
	}
	n.LastSeen, _ = time.Parse(time.RFC3339Nano, last)
	return n, nil
}

func (s *Store) RequestCredentialRotation(id string) error {
	result, err := s.db.Exec(`UPDATE nodes SET rotation_requested=1 WHERE id=?`, id)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return errors.New("node not found")
	}
	return nil
}

func (s *Store) CredentialRotationRequested(token string) (bool, error) {
	var requested bool
	var hash = auth.Hash(token)
	err := s.db.QueryRow(`SELECT rotation_requested FROM nodes WHERE token_hash=? OR previous_token_hash=?`, hash, hash).Scan(&requested)
	if err != nil {
		return false, errors.New("invalid node credential")
	}
	return requested, nil
}

func (s *Store) CredentialRotationNode(token string) (Node, bool, error) {
	var n Node
	var last string
	var active bool
	err := s.db.QueryRow(`SELECT id,name,last_seen,rotation_requested,token_hash=? FROM nodes WHERE token_hash=? OR previous_token_hash=?`, auth.Hash(token), auth.Hash(token), auth.Hash(token)).Scan(&n.ID, &n.Name, &last, &n.RotationRequested, &active)
	if err != nil {
		return Node{}, false, errors.New("invalid node credential")
	}
	n.LastSeen, _ = time.Parse(time.RFC3339Nano, last)
	return n, active, nil
}

// RotateCredential also accepts the exact same pending token after a lost HTTP response.
func (s *Store) RotateCredential(token, next string) error {
	if len(next) != 64 {
		return errors.New("invalid replacement credential")
	}
	for _, c := range next {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return errors.New("invalid replacement credential")
		}
	}
	oldHash, newHash := auth.Hash(token), auth.Hash(next)
	if oldHash == newHash {
		return errors.New("replacement credential must differ")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current, previous sql.NullString
	var requested bool
	if err = tx.QueryRow(`SELECT token_hash,previous_token_hash,rotation_requested FROM nodes WHERE token_hash=? OR previous_token_hash=?`, oldHash, oldHash).Scan(&current, &previous, &requested); err != nil {
		return errors.New("invalid node credential")
	}
	if current.String == oldHash && requested {
		if _, err = tx.Exec(`UPDATE nodes SET token_hash=?,previous_token_hash=?,rotation_requested=0 WHERE token_hash=? AND rotation_requested=1`, newHash, oldHash, oldHash); err != nil {
			return err
		}
	} else if !(previous.Valid && previous.String == oldHash && current.String == newHash) {
		return errors.New("credential rotation is not pending")
	}
	return tx.Commit()
}

func validNodeName(name string) bool {
	if len(name) == 0 || len(name) > 128 {
		return false
	}
	for i, c := range []byte(name) {
		valid := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !valid || (i == 0 && !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'))) {
			return false
		}
	}
	return true
}

func (s *Store) CreateEnrollment(name string) (string, error) {
	if !validNodeName(name) {
		return "", errors.New("node name must use letters, numbers, dot, underscore, or dash")
	}
	var found string
	if err := s.db.QueryRow(`SELECT id FROM nodes WHERE name=?`, name).Scan(&found); err == nil {
		return "", errors.New("node name is already enrolled")
	} else if err != sql.ErrNoRows {
		return "", err
	}
	token, err := auth.NewToken()
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	_, err = s.db.Exec(`INSERT INTO enrollment_tokens(token_hash,node_name,created_at,expires_at) VALUES(?,?,?,?)`, auth.Hash(token), name, now.Format(time.RFC3339Nano), now.Add(30*time.Minute).Format(time.RFC3339Nano))
	return token, err
}

func (s *Store) ValidEnrollment(token string) bool {
	var found int
	err := s.db.QueryRow(`SELECT count(*) FROM enrollment_tokens WHERE token_hash=? AND used_at IS NULL AND expires_at>?`, auth.Hash(token), time.Now().UTC().Format(time.RFC3339Nano)).Scan(&found)
	return err == nil && found == 1
}

func (s *Store) EnrollWithToken(token, name string) (Node, string, error) {
	if !validNodeName(name) {
		return Node{}, "", errors.New("invalid node name")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return Node{}, "", err
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	result, err := tx.Exec(`UPDATE enrollment_tokens SET used_at=? WHERE token_hash=? AND node_name=? AND used_at IS NULL AND expires_at>?`, now.Format(time.RFC3339Nano), auth.Hash(token), name, now.Format(time.RFC3339Nano))
	if err != nil {
		return Node{}, "", err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return Node{}, "", err
	}
	if count != 1 {
		return Node{}, "", errors.New("invalid, expired, or already used enrollment token")
	}
	idBytes := make([]byte, 16)
	if _, err = rand.Read(idBytes); err != nil {
		return Node{}, "", err
	}
	nodeToken, err := auth.NewToken()
	if err != nil {
		return Node{}, "", err
	}
	n := Node{ID: hex.EncodeToString(idBytes), Name: name, Connected: true, LastSeen: now}
	if _, err = tx.Exec(`INSERT INTO nodes(id,name,token_hash,last_seen) VALUES(?,?,?,?)`, n.ID, n.Name, auth.Hash(nodeToken), now.Format(time.RFC3339Nano)); err != nil {
		return Node{}, "", errors.New("node name is already enrolled")
	}
	if err = tx.Commit(); err != nil {
		return Node{}, "", err
	}
	return n, nodeToken, nil
}

func (s *Store) RevokeNode(id string) error {
	_, err := s.db.Exec(`DELETE FROM nodes WHERE id=?`, id)
	return err
}
func (s *Store) Touch(id string) error {
	_, err := s.db.Exec(`UPDATE nodes SET last_seen=? WHERE id=?`, time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

func (s *Store) Nodes(online map[string]bool) ([]Node, error) {
	rows, err := s.db.Query(`SELECT id,name,last_seen,rotation_requested FROM nodes ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Node{}
	for rows.Next() {
		var n Node
		var t string
		if err := rows.Scan(&n.ID, &n.Name, &t, &n.RotationRequested); err != nil {
			return nil, err
		}
		n.LastSeen, _ = time.Parse(time.RFC3339Nano, t)
		n.Connected = online[n.ID]
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) RecordMetrics(nodeID string, sample metrics.Snapshot) error {
	return s.RecordMetricBatch(nodeID, metrics.SnapshotBatch{Metrics: []metrics.Snapshot{sample}})
}

func (s *Store) RecordMetricBatch(nodeID string, batch metrics.SnapshotBatch) error {
	if err := batch.Validate(); err != nil {
		return err
	}
	now := time.Now().UTC()
	cutoff := now.Add(-s.metricRetention)
	for _, sample := range batch.Metrics {
		if sample.CollectedAt.IsZero() || sample.CollectedAt.After(now.Add(time.Minute)) {
			return errors.New("observation timestamp is outside the accepted window")
		}
		values := []float64{sample.MemoryUsedPercent, sample.Load1, sample.Load5, sample.Load15, sample.UptimeSeconds}
		if sample.DiskUsedPercent != nil {
			values = append(values, *sample.DiskUsedPercent)
		}
		if sample.CPUPercent != nil {
			values = append(values, *sample.CPUPercent)
		}
		for _, value := range values {
			if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
				return errors.New("observation contains an invalid value")
			}
		}
		if sample.CPUPercent != nil && *sample.CPUPercent > 100 {
			return errors.New("CPU percentage exceeds 100")
		}
		if sample.DiskUsedPercent != nil && *sample.DiskUsedPercent > 100 {
			return errors.New("disk percentage exceeds 100")
		}
		if sample.MemoryUsedPercent > 100 || sample.MemoryAvailableBytes > sample.MemoryTotalBytes || sample.DiskAvailableBytes > sample.DiskTotalBytes {
			return errors.New("memory observation is invalid")
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, sample := range batch.Metrics {
		sample.CollectedAt = sample.CollectedAt.UTC()
		if sample.CollectedAt.Before(cutoff) {
			// Acknowledge points outside retention so an offline Client can drain its queue.
			continue
		}
		payload, marshalErr := json.Marshal(sample)
		if marshalErr != nil {
			return marshalErr
		}
		bucket := sample.CollectedAt.Truncate(time.Minute).Format(time.RFC3339)
		if _, err = tx.Exec(`INSERT OR IGNORE INTO metrics(node_id,collected_at,payload) VALUES(?,?,?)`, nodeID, bucket, string(payload)); err != nil {
			return err
		}
	}
	for _, table := range []struct {
		name, timestamp, cutoff string
	}{{"metrics", "collected_at", cutoff.Format(time.RFC3339)}, {"service_metrics", "collected_at", logTimeKey(cutoff)}, {"discovery_service_history", "observed_at", logTimeKey(cutoff)}, {"discovery_service_current", "observed_at", logTimeKey(cutoff)}} {
		if _, err = tx.Exec(`DELETE FROM `+table.name+` WHERE `+table.timestamp+` < ?`, table.cutoff); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Metrics(nodeID string, limit int) ([]metrics.Snapshot, error) {
	if limit < 1 || limit > 500 {
		limit = 120
	}
	rows, err := s.db.Query(`SELECT collected_at,payload FROM metrics WHERE node_id=? ORDER BY collected_at DESC LIMIT ?`, nodeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []metrics.Snapshot{}
	for rows.Next() {
		var at, payload string
		var sample metrics.Snapshot
		if err = rows.Scan(&at, &payload); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(payload), &sample); err != nil {
			return nil, err
		}
		if bucket, parseErr := time.Parse(time.RFC3339, at); parseErr == nil {
			sample.CollectedAt = bucket
		}
		out = append(out, sample)
	}
	return out, rows.Err()
}
func (s *Store) LatestMetrics() (map[string]metrics.Snapshot, error) {
	rows, err := s.db.Query(`SELECT m.node_id,m.payload FROM metrics m
		JOIN (SELECT node_id,MAX(collected_at) AS collected_at FROM metrics GROUP BY node_id) latest
		ON latest.node_id=m.node_id AND latest.collected_at=m.collected_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]metrics.Snapshot)
	for rows.Next() {
		var nodeID, payload string
		var sample metrics.Snapshot
		if err = rows.Scan(&nodeID, &payload); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(payload), &sample); err != nil {
			return nil, err
		}
		out[nodeID] = sample
	}
	return out, rows.Err()
}

func (s *Store) MetricHistory(nodeID string, since, until time.Time, maxPoints int) ([]metrics.Snapshot, error) {
	if maxPoints < 1 || maxPoints > 1000 || !since.Before(until) {
		return nil, errors.New("invalid metric history range")
	}
	interval := int64(math.Ceil(until.Sub(since).Seconds() / float64(maxPoints)))
	if interval < 60 {
		interval = 60
	}
	rows, err := s.db.Query(`SELECT ((CAST(strftime('%s',collected_at) AS INTEGER)-?)/?)*?+?,
		AVG(json_extract(payload,'$.cpu_percent')),
		MAX(json_extract(payload,'$.memory_total_bytes')),
		AVG(json_extract(payload,'$.memory_available_bytes')),
		AVG(json_extract(payload,'$.memory_used_percent')),
		AVG(json_extract(payload,'$.load_1')),
		AVG(json_extract(payload,'$.load_5')),
		AVG(json_extract(payload,'$.load_15')),
		MAX(json_extract(payload,'$.uptime_seconds')),
		MAX(json_extract(payload,'$.network_received_bytes')),
		MAX(json_extract(payload,'$.network_sent_bytes')),
	MAX(json_extract(payload,'$.disk_read_bytes')),
	MAX(json_extract(payload,'$.disk_write_bytes')),
		MAX(json_extract(payload,'$.disk_total_bytes')),
		AVG(json_extract(payload,'$.disk_available_bytes')),
		AVG(json_extract(payload,'$.disk_used_percent'))
		FROM metrics WHERE node_id=? AND CAST(strftime('%s',collected_at) AS INTEGER)>=? AND CAST(strftime('%s',collected_at) AS INTEGER)<=?
		GROUP BY ((CAST(strftime('%s',collected_at) AS INTEGER)-?)/?)*?+? ORDER BY 1 ASC LIMIT ?`,
		since.Unix(), interval, interval, since.Unix(), nodeID, since.Unix(), until.Unix(), since.Unix(), interval, interval, since.Unix(), maxPoints)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]metrics.Snapshot, 0, maxPoints)
	for rows.Next() {
		var bucket int64
		var cpu, memoryAvailable, memoryPercent, load1, load5, load15, uptime, diskAvailable, diskPercent sql.NullFloat64
		var memoryTotal, networkReceived, networkSent, diskRead, diskWrite, diskTotal sql.NullInt64
		if err = rows.Scan(&bucket, &cpu, &memoryTotal, &memoryAvailable, &memoryPercent, &load1, &load5, &load15, &uptime, &networkReceived, &networkSent, &diskRead, &diskWrite, &diskTotal, &diskAvailable, &diskPercent); err != nil {
			return nil, err
		}
		sample := metrics.Snapshot{CollectedAt: time.Unix(bucket, 0).UTC()}
		if cpu.Valid {
			sample.CPUPercent = &cpu.Float64
		}
		if memoryTotal.Valid {
			sample.MemoryTotalBytes = uint64(memoryTotal.Int64)
		}
		if memoryAvailable.Valid {
			sample.MemoryAvailableBytes = uint64(memoryAvailable.Float64)
		}
		if memoryPercent.Valid {
			sample.MemoryUsedPercent = memoryPercent.Float64
		}
		if load1.Valid {
			sample.Load1 = load1.Float64
		}
		if load5.Valid {
			sample.Load5 = load5.Float64
		}
		if load15.Valid {
			sample.Load15 = load15.Float64
		}
		if uptime.Valid {
			sample.UptimeSeconds = uptime.Float64
		}
		if networkReceived.Valid {
			sample.NetworkReceivedBytes = uint64(networkReceived.Int64)
		}
		if networkSent.Valid {
			sample.NetworkSentBytes = uint64(networkSent.Int64)
		}
		if diskRead.Valid {
			sample.DiskReadBytes = uint64(diskRead.Int64)
		}
		if diskWrite.Valid {
			sample.DiskWriteBytes = uint64(diskWrite.Int64)
		}
		if diskTotal.Valid {
			sample.DiskTotalBytes = uint64(diskTotal.Int64)
		}
		if diskAvailable.Valid {
			sample.DiskAvailableBytes = uint64(diskAvailable.Float64)
		}
		if diskPercent.Valid {
			sample.DiskUsedPercent = &diskPercent.Float64
		}
		out = append(out, sample)
	}
	return out, rows.Err()
}

func (s *Store) AddLogs(node Node, records []logs.Record) error {
	if len(records) == 0 || len(records) > 128 {
		return errors.New("log batch must contain 1 to 128 records")
	}
	s.logsMu.Lock()
	defer s.logsMu.Unlock()
	now := time.Now().UTC()
	if err := s.expireLogs(now.Add(-s.logRetention)); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	bySegment := map[string][]logs.Entry{}
	seen := map[string]bool{}
	for _, record := range records {
		if record.ID == "" || len(record.ID) > 128 || len(record.Message) > 64<<10 || len(record.Service) > 256 || len(record.Source) > 256 || len(record.Severity) > 32 {
			return errors.New("invalid log record size or identity")
		}
		if record.Timestamp.IsZero() || record.Timestamp.After(time.Now().Add(time.Minute)) {
			return errors.New("log timestamp is outside the accepted retention window")
		}
		if record.Timestamp.Before(now.Add(-s.logRetention)) {
			continue
		}
		if seen[record.ID] {
			continue
		}
		seen[record.ID] = true
		var exists int
		if err := tx.QueryRow(`SELECT count(*) FROM log_records WHERE node_id=? AND record_id=?`, node.ID, record.ID).Scan(&exists); err != nil {
			return err
		}
		if exists != 0 {
			continue
		}
		day := record.Timestamp.UTC().Format("2006-01-02")
		bySegment[day] = append(bySegment[day], logs.Entry{Record: record, Host: node.Name})
	}
	newBytes := int64(0)
	for _, entries := range bySegment {
		for _, entry := range entries {
			line, err := json.Marshal(entry)
			if err != nil {
				return err
			}
			newBytes += int64(len(line) + 1)
		}
	}
	used, err := dirSize(s.logDir)
	if err != nil {
		return err
	}
	if used+newBytes > s.logQuota {
		return ErrLogQuota
	}
	for day, entries := range bySegment {
		path := filepath.Join(s.logDir, day+".jsonl")
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return err
		}
		if err = f.Chmod(0600); err != nil {
			f.Close()
			return err
		}
		stat, statErr := f.Stat()
		if statErr != nil {
			f.Close()
			return statErr
		}
		position := stat.Size()
		for _, entry := range entries {
			line, marshalErr := json.Marshal(entry)
			if marshalErr != nil {
				err = marshalErr
				break
			}
			line = append(line, '\n')
			if _, err = f.Write(line); err != nil {
				break
			}
			if _, err = tx.Exec(`INSERT INTO log_records(node_id,record_id,collected_at,service,source,severity,segment,offset,length) VALUES(?,?,?,?,?,?,?,?,?)`, node.ID, entry.ID, logTimeKey(entry.Timestamp), entry.Service, entry.Source, entry.Severity, day+".jsonl", position, len(line)); err != nil {
				break
			}
			position += int64(len(line))
		}
		if err == nil {
			err = f.Sync()
		}
		closeErr := f.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return s.expireLogs(time.Now().UTC().Add(-s.logRetention))
}

func dirSize(dir string) (int64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var size int64
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return 0, err
		}
		size += info.Size()
	}
	return size, nil
}

func (s *Store) QueryLogs(nodeName, service, query string, since time.Time, limit, offset int) ([]logs.Entry, error) {
	return s.QueryLogsBetween(nodeName, service, query, since, time.Time{}, limit, offset)
}

func (s *Store) QueryLogsBetween(nodeName, service, query string, since, until time.Time, limit, offset int) ([]logs.Entry, error) {
	s.logsMu.RLock()
	defer s.logsMu.RUnlock()
	if limit < 1 || limit > 500 {
		limit = 100
	}
	if offset < 0 || offset > 100000 {
		return nil, errors.New("invalid log offset")
	}
	sinceAt, untilAt := "", ""
	if !since.IsZero() {
		sinceAt = logTimeKey(since)
	}
	if !until.IsZero() {
		untilAt = logTimeKey(until)
	}
	rows, err := s.db.Query(`SELECT l.segment,l.offset,l.length FROM log_records l JOIN nodes n ON n.id=l.node_id WHERE (?='' OR n.name=?) AND (?='' OR l.service=?) AND (?='' OR l.collected_at>=?) AND (?='' OR l.collected_at<=?) ORDER BY l.collected_at DESC,l.node_id,l.record_id`, nodeName, nodeName, service, service, sinceAt, sinceAt, untilAt, untilAt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []logs.Entry
	matched := 0
	for rows.Next() {
		var segment string
		var position, length int64
		if err = rows.Scan(&segment, &position, &length); err != nil {
			return nil, err
		}
		line, readErr := s.readLogLine(segment, position, length)
		if readErr != nil {
			return nil, readErr
		}
		var entry logs.Entry
		if err = json.Unmarshal(line, &entry); err != nil {
			return nil, err
		}
		if query != "" && !strings.Contains(strings.ToLower(entry.Message), strings.ToLower(query)) && !strings.Contains(strings.ToLower(entry.Source), strings.ToLower(query)) {
			continue
		}
		if matched < offset {
			matched++
			continue
		}
		out = append(out, entry)
		if len(out) == limit {
			break
		}
	}
	return out, rows.Err()
}

type TailLog struct {
	Cursor int64
	Entry  logs.Entry
}

func (s *Store) LatestLogCursor() (int64, error) {
	s.logsMu.RLock()
	defer s.logsMu.RUnlock()
	var cursor int64
	err := s.db.QueryRow(`SELECT COALESCE(MAX(rowid),0) FROM log_records`).Scan(&cursor)
	return cursor, err
}

func (s *Store) TailLogs(after int64, host, service, query string) ([]TailLog, int64, int, error) {
	s.logsMu.RLock()
	defer s.logsMu.RUnlock()
	var latest int64
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(rowid),0) FROM log_records`).Scan(&latest); err != nil {
		return nil, after, 0, err
	}
	if after > latest {
		after = latest
	}
	rows, err := s.db.Query(`SELECT l.rowid,l.segment,l.offset,l.length FROM log_records l JOIN nodes n ON n.id=l.node_id WHERE l.rowid>? AND (?='' OR n.name=?) AND (?='' OR l.service=?) ORDER BY l.rowid LIMIT 500`, after, host, host, service, service)
	if err != nil {
		return nil, after, 0, err
	}
	defer rows.Close()
	needle := strings.ToLower(query)
	var out []TailLog
	cursor, scanned := after, 0
	for rows.Next() {
		var item TailLog
		var segment string
		var position, length int64
		if err = rows.Scan(&item.Cursor, &segment, &position, &length); err != nil {
			return nil, cursor, scanned, err
		}
		line, readErr := s.readLogLine(segment, position, length)
		if readErr != nil {
			return nil, cursor, scanned, readErr
		}
		if err = json.Unmarshal(line, &item.Entry); err != nil {
			return nil, cursor, scanned, err
		}
		cursor, scanned = item.Cursor, scanned+1
		if needle == "" || strings.Contains(strings.ToLower(item.Entry.Message), needle) || strings.Contains(strings.ToLower(item.Entry.Source), needle) {
			out = append(out, item)
		}
	}
	return out, cursor, scanned, rows.Err()
}

func (s *Store) StreamLogs(nodeName, service, query string, since, until time.Time, write func(logs.Entry) error) error {
	if write == nil {
		return errors.New("log export writer is required")
	}
	sinceAt, untilAt := "", ""
	if !since.IsZero() {
		sinceAt = logTimeKey(since)
	}
	if !until.IsZero() {
		untilAt = logTimeKey(until)
	}
	needle := strings.ToLower(query)
	var cursor logCursor
	for {
		entries, next, count, err := s.streamLogBatch(nodeName, service, needle, sinceAt, untilAt, cursor)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err = write(entry); err != nil {
				return err
			}
		}
		if count < 500 {
			return nil
		}
		cursor = next
	}
}

type logCursor struct {
	collectedAt string
	nodeID      string
	recordID    string
}

func (s *Store) streamLogBatch(nodeName, service, query, since, until string, cursor logCursor) ([]logs.Entry, logCursor, int, error) {
	s.logsMu.RLock()
	defer s.logsMu.RUnlock()
	rows, err := s.db.Query(`SELECT l.node_id,l.record_id,l.collected_at,l.segment,l.offset,l.length FROM log_records l JOIN nodes n ON n.id=l.node_id WHERE (?='' OR n.name=?) AND (?='' OR l.service=?) AND (?='' OR l.collected_at>=?) AND (?='' OR l.collected_at<=?) AND (?='' OR l.collected_at<? OR (l.collected_at=? AND (l.node_id>? OR (l.node_id=? AND l.record_id>?)))) ORDER BY l.collected_at DESC,l.node_id,l.record_id LIMIT 500`, nodeName, nodeName, service, service, since, since, until, until, cursor.collectedAt, cursor.collectedAt, cursor.collectedAt, cursor.nodeID, cursor.nodeID, cursor.recordID)
	if err != nil {
		return nil, cursor, 0, err
	}
	type row struct {
		nodeID, recordID, collectedAt, segment string
		offset, length                         int64
	}
	var records []row
	for rows.Next() {
		var record row
		if err = rows.Scan(&record.nodeID, &record.recordID, &record.collectedAt, &record.segment, &record.offset, &record.length); err != nil {
			rows.Close()
			return nil, cursor, 0, err
		}
		records = append(records, record)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, cursor, 0, err
	}
	if err = rows.Close(); err != nil {
		return nil, cursor, 0, err
	}
	if len(records) == 0 {
		return nil, cursor, 0, nil
	}
	next := cursor
	for _, record := range records {
		next = logCursor{collectedAt: record.collectedAt, nodeID: record.nodeID, recordID: record.recordID}
	}
	entries := make([]logs.Entry, 0, len(records))
	for _, record := range records {
		line, readErr := s.readLogLine(record.segment, record.offset, record.length)
		if readErr != nil {
			return nil, cursor, 0, readErr
		}
		var entry logs.Entry
		if err = json.Unmarshal(line, &entry); err != nil {
			return nil, cursor, 0, err
		}
		if query == "" || strings.Contains(strings.ToLower(entry.Message), query) || strings.Contains(strings.ToLower(entry.Source), query) {
			entries = append(entries, entry)
		}
	}
	return entries, next, len(records), nil
}

func (s *Store) readLogLine(segment string, position, length int64) ([]byte, error) {
	if length < 1 || length > 2<<20 || position < 0 {
		return nil, errors.New("invalid log segment index")
	}
	f, err := os.Open(filepath.Join(s.logDir, filepath.Base(segment)))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data := make([]byte, length)
	if _, err = f.ReadAt(data, position); err != nil {
		return nil, err
	}
	if !strings.HasSuffix(segment, ".zst") {
		return data, nil
	}
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderMaxMemory(2<<20))
	if err != nil {
		return nil, err
	}
	defer decoder.Close()
	decoded, err := decoder.DecodeAll(data, nil)
	if err != nil {
		return nil, err
	}
	if len(decoded) > 1<<20 {
		return nil, errors.New("compressed log record exceeds the record limit")
	}
	return decoded, nil
}

func (s *Store) expireLogs(before time.Time) error {
	if _, err := s.db.Exec(`DELETE FROM log_records WHERE collected_at < ?`, logTimeKey(before)); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.logDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || len(name) < len("2006-01-02.jsonl") || name[10] != '.' || !strings.HasPrefix(name[11:], "jsonl") {
			continue
		}
		var references int
		if err = s.db.QueryRow(`SELECT count(*) FROM log_records WHERE segment=?`, name).Scan(&references); err != nil {
			return err
		}
		if references == 0 {
			if err = os.Remove(filepath.Join(s.logDir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func (s *Store) MaintainLogs() error {
	s.logsMu.Lock()
	defer s.logsMu.Unlock()
	now := time.Now().UTC()
	if err := s.expireLogs(now.Add(-s.logRetention)); err != nil {
		return err
	}
	return s.compressClosedLogs(now)
}

func (s *Store) compressClosedLogs(now time.Time) error {
	entries, err := os.ReadDir(s.logDir)
	if err != nil {
		return err
	}
	day := now.UTC().Format("2006-01-02")
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || len(name) != len("2006-01-02.jsonl") || !strings.HasSuffix(name, ".jsonl") || name[:10] >= day {
			continue
		}
		if _, err = time.Parse("2006-01-02", name[:10]); err != nil {
			continue
		}
		if err = s.compressSegment(filepath.Join(s.logDir, name), name); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) compressSegment(sourcePath, sourceName string) error {
	info, err := os.Lstat(sourcePath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("log segment is not a regular file")
	}
	var indexed int
	if err = s.db.QueryRow(`SELECT count(*) FROM log_records WHERE segment=?`, sourceName).Scan(&indexed); err != nil {
		return err
	}
	if indexed == 0 {
		return os.Remove(sourcePath)
	}
	targetName, err := s.compressedTarget(sourceName)
	if err != nil {
		return err
	}
	source, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.logDir, ".logs-zstd-*")
	if err != nil {
		source.Close()
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		tmp.Close()
		source.Close()
		return err
	}
	scanner := bufio.NewScanner(source)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	tx, err := s.db.Begin()
	if err != nil {
		tmp.Close()
		source.Close()
		return err
	}
	defer tx.Rollback()
	var originalOffset, compressedOffset int64
	var lineCount int
	for scanner.Scan() {
		line := append(append([]byte(nil), scanner.Bytes()...), '\n')
		frame := encoder.EncodeAll(line, nil)
		if _, err = tmp.Write(frame); err != nil {
			break
		}
		var updated sql.Result
		if updated, err = tx.Exec(`UPDATE log_records SET segment=?,offset=?,length=? WHERE segment=? AND offset=?`, targetName, compressedOffset, len(frame), sourceName, originalOffset); err != nil {
			break
		}
		if affected, affectedErr := updated.RowsAffected(); affectedErr != nil || affected != 1 {
			if affectedErr != nil {
				err = affectedErr
			} else {
				err = errors.New("log segment and index are inconsistent")
			}
			break
		}
		lineCount++
		originalOffset += int64(len(line))
		compressedOffset += int64(len(frame))
	}
	if err == nil {
		err = scanner.Err()
	}
	if err == nil && lineCount != indexed {
		err = errors.New("log segment and index are inconsistent")
	}
	if err == nil {
		err = source.Close()
	} else {
		_ = source.Close()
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
	if err = os.Rename(tmpPath, filepath.Join(s.logDir, targetName)); err != nil {
		return err
	}
	if err = syncDirectory(s.logDir); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return os.Remove(sourcePath)
}

func (s *Store) compressedTarget(sourceName string) (string, error) {
	for suffix := 0; suffix < 1000; suffix++ {
		name := sourceName + ".zst"
		if suffix > 0 {
			name = fmt.Sprintf("%s.%d.zst", sourceName, suffix)
		}
		var references int
		if err := s.db.QueryRow(`SELECT count(*) FROM log_records WHERE segment=?`, name).Scan(&references); err != nil {
			return "", err
		}
		if references != 0 {
			continue
		}
		if info, err := os.Lstat(filepath.Join(s.logDir, name)); err == nil {
			if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
				return "", errors.New("unsafe compressed log segment target")
			}
			if err = os.Remove(filepath.Join(s.logDir, name)); err != nil {
				return "", err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		return name, nil
	}
	return "", errors.New("could not allocate compressed log segment name")
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

type ObservedDiscovery struct {
	NodeID           string                        `json:"node_id"`
	Host             string                        `json:"host"`
	CollectedAt      time.Time                     `json:"collected_at"`
	LastAttemptAt    time.Time                     `json:"last_attempt_at"`
	CollectorStatus  string                        `json:"collector_status"`
	CollectorError   string                        `json:"collector_error,omitempty"`
	Collectors       map[string]string             `json:"collectors,omitempty"`
	Services         []discovery.Service           `json:"services"`
	ServiceMetrics   []discovery.ServiceMetric     `json:"service_metrics,omitempty"`
	MetricsTruncated bool                          `json:"service_metrics_truncated,omitempty"`
	DetailsTruncated bool                          `json:"service_details_truncated,omitempty"`
	Connections      []discovery.NetworkConnection `json:"connections,omitempty"`
	NetworkTruncated bool                          `json:"network_truncated,omitempty"`
}

type DiscoveryServiceObservation struct {
	NodeID     string            `json:"node_id"`
	Host       string            `json:"host"`
	ObservedAt time.Time         `json:"observed_at"`
	EventType  string            `json:"event_type"`
	Service    discovery.Service `json:"service"`
}

type ObservedHealth struct {
	Host string `json:"host"`
	healthcheck.Result
}

func (s *Store) RecordHealthCheck(nodeID string, result healthcheck.Result) error {
	payload, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO service_health(node_id,service_id,checked_at,payload) VALUES(?,?,?,?) ON CONFLICT(node_id,service_id) DO UPDATE SET checked_at=excluded.checked_at,payload=excluded.payload WHERE excluded.checked_at>=service_health.checked_at`, nodeID, result.ServiceID, result.CheckedAt.UTC().Format(time.RFC3339Nano), string(payload))
	return err
}

func (s *Store) RecordServiceMetrics(nodeID string, batch discovery.ServiceMetricBatch) error {
	now := time.Now().UTC()
	if err := batch.Validate(now); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, sample := range batch.Metrics {
		sample.CollectedAt = sample.CollectedAt.UTC()
		payload, marshalErr := json.Marshal(sample)
		if marshalErr != nil {
			return marshalErr
		}
		if _, err = tx.Exec(`INSERT INTO service_metrics(node_id,service_id,collected_at,payload) VALUES(?,?,?,?) ON CONFLICT(node_id,service_id,collected_at) DO UPDATE SET payload=excluded.payload WHERE julianday(json_extract(excluded.payload,'$.collected_at'))>=julianday(json_extract(service_metrics.payload,'$.collected_at'))`, nodeID, sample.ServiceID, logTimeKey(sample.CollectedAt.Truncate(time.Minute)), string(payload)); err != nil {
			return err
		}
	}
	cutoff := logTimeKey(now.Add(-s.metricRetention))
	if _, err = tx.Exec(`DELETE FROM service_metrics WHERE collected_at < ?`, cutoff); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) HealthChecks(serviceID string) ([]ObservedHealth, error) {
	query := `SELECT n.name,h.payload FROM service_health h JOIN nodes n ON n.id=h.node_id`
	args := []any{}
	if serviceID != "" {
		query += ` WHERE h.service_id=?`
		args = append(args, serviceID)
	}
	query += ` ORDER BY h.service_id,n.name`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ObservedHealth
	for rows.Next() {
		var item ObservedHealth
		var payload string
		if err = rows.Scan(&item.Host, &payload); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(payload), &item.Result); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) RecordDiscovery(nodeID string, snapshot discovery.Snapshot) error {
	payload, err := json.Marshal(struct {
		CollectedAt      time.Time                     `json:"collected_at"`
		Collectors       map[string]string             `json:"collectors,omitempty"`
		Services         []discovery.Service           `json:"services"`
		ServiceMetrics   []discovery.ServiceMetric     `json:"service_metrics,omitempty"`
		MetricsTruncated bool                          `json:"service_metrics_truncated,omitempty"`
		DetailsTruncated bool                          `json:"service_details_truncated,omitempty"`
		Connections      []discovery.NetworkConnection `json:"connections,omitempty"`
		NetworkTruncated bool                          `json:"network_truncated,omitempty"`
	}{snapshot.CollectedAt, snapshot.Collectors, snapshot.Services, snapshot.ServiceMetrics, snapshot.MetricsTruncated, snapshot.DetailsTruncated, snapshot.Connections, snapshot.NetworkTruncated})
	if err != nil {
		return err
	}
	status := snapshot.CollectorStatus
	if status == "" {
		status = "ok"
	}
	now := snapshot.CollectedAt.UTC().Format(time.RFC3339Nano)
	historyAt := logTimeKey(snapshot.CollectedAt)
	if status == "disabled" || status == "error" && len(snapshot.Services) == 0 && len(snapshot.Connections) == 0 && !snapshot.NetworkTruncated {
		_, err = s.db.Exec(`INSERT INTO docker_discoveries(node_id,collected_at,last_attempt_at,collector_status,collector_error,payload) VALUES(?,?,?,?,?,?) ON CONFLICT(node_id) DO UPDATE SET last_attempt_at=excluded.last_attempt_at,collector_status=excluded.collector_status,collector_error=excluded.collector_error`, nodeID, "", now, status, snapshot.CollectorError, `{"collected_at":"0001-01-01T00:00:00Z","services":[]}`)
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	baselineRows, err := tx.Query(`SELECT service_id,payload FROM discovery_service_current WHERE node_id=?`, nodeID)
	if err != nil {
		return err
	}
	previousByID := make(map[string]discovery.Service)
	for baselineRows.Next() {
		var id, baselinePayload string
		var service discovery.Service
		if err = baselineRows.Scan(&id, &baselinePayload); err != nil {
			_ = baselineRows.Close()
			return err
		}
		if err = json.Unmarshal([]byte(baselinePayload), &service); err != nil {
			_ = baselineRows.Close()
			return fmt.Errorf("decode service observation baseline: %w", err)
		}
		previousByID[id] = service
	}
	if err = baselineRows.Close(); err != nil {
		return err
	}
	for _, service := range snapshot.Services {
		old, exists := previousByID[service.ID]
		old.ObservedAt, service.ObservedAt = time.Time{}, time.Time{}
		oldState, marshalErr := json.Marshal(old)
		if marshalErr != nil {
			return marshalErr
		}
		newState, marshalErr := json.Marshal(service)
		if marshalErr != nil {
			return marshalErr
		}
		service.ObservedAt = snapshot.CollectedAt.UTC()
		servicePayload, marshalErr := json.Marshal(service)
		if marshalErr != nil {
			return marshalErr
		}
		eventType := "changed"
		if !exists {
			eventType = "added"
		}
		if !exists || string(oldState) != string(newState) {
			if _, err = tx.Exec(`INSERT OR IGNORE INTO discovery_service_history(node_id,service_id,observed_at,payload,event_type) VALUES(?,?,?,?,?)`, nodeID, service.ID, historyAt, string(servicePayload), eventType); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(`INSERT INTO discovery_service_current(node_id,service_id,observed_at,payload) VALUES(?,?,?,?) ON CONFLICT(node_id,service_id) DO UPDATE SET observed_at=excluded.observed_at,payload=excluded.payload`, nodeID, service.ID, historyAt, string(servicePayload)); err != nil {
			return err
		}
	}
	currentIDs := make(map[string]bool, len(snapshot.Services))
	for _, service := range snapshot.Services {
		currentIDs[service.ID] = true
	}
	for id, old := range previousByID {
		if currentIDs[id] || snapshot.Collectors[old.Runtime] != "ok" {
			continue
		}
		old.ObservedAt = snapshot.CollectedAt.UTC()
		servicePayload, marshalErr := json.Marshal(old)
		if marshalErr != nil {
			return marshalErr
		}
		if _, err = tx.Exec(`INSERT OR IGNORE INTO discovery_service_history(node_id,service_id,observed_at,payload,event_type) VALUES(?,?,?,?,?)`, nodeID, id, historyAt, string(servicePayload), "removed"); err != nil {
			return err
		}
		if _, err = tx.Exec(`DELETE FROM discovery_service_current WHERE node_id=? AND service_id=?`, nodeID, id); err != nil {
			return err
		}
	}
	for _, sample := range snapshot.ServiceMetrics {
		sample.CollectedAt = sample.CollectedAt.UTC()
		metricPayload, marshalErr := json.Marshal(sample)
		if marshalErr != nil {
			return marshalErr
		}
		bucket := logTimeKey(sample.CollectedAt.Truncate(time.Minute))
		if _, err = tx.Exec(`INSERT INTO service_metrics(node_id,service_id,collected_at,payload) VALUES(?,?,?,?) ON CONFLICT(node_id,service_id,collected_at) DO UPDATE SET payload=excluded.payload WHERE julianday(json_extract(excluded.payload,'$.collected_at'))>=julianday(json_extract(service_metrics.payload,'$.collected_at'))`, nodeID, sample.ServiceID, bucket, string(metricPayload)); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`INSERT INTO docker_discoveries(node_id,collected_at,last_attempt_at,collector_status,collector_error,payload) VALUES(?,?,?,?,?,?) ON CONFLICT(node_id) DO UPDATE SET collected_at=excluded.collected_at,last_attempt_at=excluded.last_attempt_at,collector_status=excluded.collector_status,collector_error=excluded.collector_error,payload=excluded.payload`, nodeID, now, now, status, snapshot.CollectorError, string(payload)); err != nil {
		return err
	}
	cutoff := logTimeKey(time.Now().UTC().Add(-s.metricRetention))
	if _, err = tx.Exec(`DELETE FROM service_metrics WHERE collected_at < ?`, cutoff); err != nil {
		return err
	}
	if _, err = tx.Exec(`DELETE FROM discovery_service_history WHERE observed_at < ?`, cutoff); err != nil {
		return err
	}
	if _, err = tx.Exec(`DELETE FROM discovery_service_current WHERE observed_at < ?`, cutoff); err != nil {
		return err
	}
	var historyRows int
	if err = tx.QueryRow(`SELECT count(*) FROM discovery_service_history WHERE node_id=?`, nodeID).Scan(&historyRows); err != nil {
		return err
	}
	if historyRows > maxDiscoveryHistoryPerNode {
		if _, err = tx.Exec(`DELETE FROM discovery_service_history WHERE node_id=? AND id NOT IN (SELECT id FROM discovery_service_history WHERE node_id=? ORDER BY id DESC LIMIT ?)`, nodeID, nodeID, maxDiscoveryHistoryPerNode); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) DiscoveryServiceHistory(nodeID string, limit int) ([]DiscoveryServiceObservation, error) {
	if nodeID == "" {
		return nil, errors.New("node ID is required")
	}
	if limit < 1 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.Query(`SELECT h.node_id,n.name,h.observed_at,h.event_type,h.payload FROM discovery_service_history h JOIN nodes n ON n.id=h.node_id WHERE h.node_id=? ORDER BY h.observed_at DESC,h.id DESC LIMIT ?`, nodeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	observations := make([]DiscoveryServiceObservation, 0, limit)
	for rows.Next() {
		var observation DiscoveryServiceObservation
		var observedAt, payload string
		if err = rows.Scan(&observation.NodeID, &observation.Host, &observedAt, &observation.EventType, &payload); err != nil {
			return nil, err
		}
		if observation.ObservedAt, err = time.Parse(time.RFC3339Nano, observedAt); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(payload), &observation.Service); err != nil {
			return nil, err
		}
		observations = append(observations, observation)
	}
	return observations, rows.Err()
}

func (s *Store) ServiceMetricHistory(nodeID, serviceID string, since, until time.Time, maxPoints int) ([]discovery.ServiceMetric, error) {
	if nodeID == "" || serviceID == "" || !safeStorageID(serviceID) || maxPoints < 1 || maxPoints > 1000 || !since.Before(until) {
		return nil, errors.New("invalid service metric query")
	}
	interval := int64(math.Ceil(until.Sub(since).Seconds() / float64(maxPoints)))
	if interval < 60 {
		interval = 60
	}
	rows, err := s.db.Query(`SELECT ((CAST(strftime('%s',collected_at) AS INTEGER)-?)/?)*?+?,
		AVG(json_extract(payload,'$.cpu_percent')),
		AVG(json_extract(payload,'$.memory_used_bytes')),
		MAX(json_extract(payload,'$.memory_limit_bytes'))
		FROM service_metrics WHERE node_id=? AND service_id=? AND CAST(strftime('%s',collected_at) AS INTEGER)>=? AND CAST(strftime('%s',collected_at) AS INTEGER)<=?
		GROUP BY ((CAST(strftime('%s',collected_at) AS INTEGER)-?)/?)*?+? ORDER BY 1 ASC LIMIT ?`,
		since.Unix(), interval, interval, since.Unix(), nodeID, serviceID, since.Unix(), until.Unix(), since.Unix(), interval, interval, since.Unix(), maxPoints)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]discovery.ServiceMetric, 0, maxPoints)
	for rows.Next() {
		var bucket int64
		var cpu sql.NullFloat64
		var used, limit sql.NullFloat64
		if err = rows.Scan(&bucket, &cpu, &used, &limit); err != nil {
			return nil, err
		}
		sample := discovery.ServiceMetric{ServiceID: serviceID, CollectedAt: time.Unix(bucket, 0).UTC()}
		if cpu.Valid {
			sample.CPUPercent = &cpu.Float64
		}
		if used.Valid && used.Float64 > 0 {
			sample.MemoryUsedBytes = uint64(used.Float64)
		}
		if limit.Valid && limit.Float64 > 0 {
			sample.MemoryLimitBytes = uint64(limit.Float64)
		}
		out = append(out, sample)
	}
	return out, rows.Err()
}

func safeStorageID(value string) bool {
	return len(value) <= 256 && !strings.ContainsAny(value, "\x00\r\n")
}

func (s *Store) Discoveries(nodeID string) ([]ObservedDiscovery, error) {
	query := `SELECT d.node_id,n.name,d.collected_at,d.last_attempt_at,d.collector_status,d.collector_error,d.payload FROM docker_discoveries d JOIN nodes n ON n.id=d.node_id`
	args := []any{}
	if nodeID != "" {
		query += ` WHERE d.node_id=?`
		args = append(args, nodeID)
	}
	query += ` ORDER BY n.name`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ObservedDiscovery{}
	for rows.Next() {
		var item ObservedDiscovery
		var collected, attempted, payload string
		if err = rows.Scan(&item.NodeID, &item.Host, &collected, &attempted, &item.CollectorStatus, &item.CollectorError, &payload); err != nil {
			return nil, err
		}
		if item.CollectedAt, _ = time.Parse(time.RFC3339Nano, collected); item.CollectedAt.IsZero() {
			item.CollectedAt, _ = time.Parse(time.RFC3339, collected)
		}
		item.LastAttemptAt, _ = time.Parse(time.RFC3339Nano, attempted)
		var snapshot struct {
			Collectors       map[string]string             `json:"collectors"`
			Services         []discovery.Service           `json:"services"`
			ServiceMetrics   []discovery.ServiceMetric     `json:"service_metrics"`
			MetricsTruncated bool                          `json:"service_metrics_truncated"`
			DetailsTruncated bool                          `json:"service_details_truncated"`
			Connections      []discovery.NetworkConnection `json:"connections"`
			NetworkTruncated bool                          `json:"network_truncated"`
		}
		if err = json.Unmarshal([]byte(payload), &snapshot); err != nil {
			return nil, err
		}
		item.Services = snapshot.Services
		item.Collectors = snapshot.Collectors
		item.ServiceMetrics = snapshot.ServiceMetrics
		item.MetricsTruncated = snapshot.MetricsTruncated
		item.DetailsTruncated = snapshot.DetailsTruncated
		item.Connections = snapshot.Connections
		item.NetworkTruncated = snapshot.NetworkTruncated
		out = append(out, item)
	}
	return out, rows.Err()
}
