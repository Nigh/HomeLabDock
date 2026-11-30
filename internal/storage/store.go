package storage

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Nigh/HomeLabDock/internal/auth"
	"github.com/Nigh/HomeLabDock/internal/metrics"
)

type Node struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Connected bool      `json:"connected"`
	LastSeen  time.Time `json:"last_seen"`
}

type Store struct{ db *sql.DB }

func Open(path string) (*Store, error) {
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
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS metrics_by_time ON metrics(collected_at)`); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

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
	rows, err := s.db.Query(`SELECT id,name,last_seen FROM nodes ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Node{}
	for rows.Next() {
		var n Node
		var t string
		if err := rows.Scan(&n.ID, &n.Name, &t); err != nil {
			return nil, err
		}
		n.LastSeen, _ = time.Parse(time.RFC3339Nano, t)
		n.Connected = online[n.ID]
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *Store) RecordMetrics(nodeID string, sample metrics.Snapshot) error {
	if sample.CollectedAt.IsZero() || sample.CollectedAt.Before(time.Now().Add(-5*time.Minute)) || sample.CollectedAt.After(time.Now().Add(time.Minute)) {
		return errors.New("observation timestamp is outside the accepted window")
	}
	values := []float64{sample.MemoryUsedPercent, sample.Load1, sample.Load5, sample.Load15, sample.UptimeSeconds}
	if sample.CPUPercent != nil {
		values = append(values, *sample.CPUPercent)
	}
	for _, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return errors.New("observation contains an invalid value")
		}
	}
	if sample.CPUPercent != nil && *sample.CPUPercent > 100 {
		return errors.New("CPU percentage exceeds 100")
	}
	if sample.MemoryUsedPercent > 100 || sample.MemoryAvailableBytes > sample.MemoryTotalBytes {
		return errors.New("memory observation is invalid")
	}
	payload, err := json.Marshal(sample)
	if err != nil {
		return err
	}
	bucket := sample.CollectedAt.UTC().Truncate(time.Minute).Format(time.RFC3339)
	if _, err = s.db.Exec(`INSERT OR IGNORE INTO metrics(node_id,collected_at,payload) VALUES(?,?,?)`, nodeID, bucket, string(payload)); err != nil {
		return err
	}
	_, err = s.db.Exec(`DELETE FROM metrics WHERE collected_at < ?`, time.Now().UTC().Add(-30*24*time.Hour).Format(time.RFC3339))
	return err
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
