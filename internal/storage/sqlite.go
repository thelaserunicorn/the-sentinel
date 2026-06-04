// Package storage implements the SQLite persistence layer for monitors
// and their latest probe result. It exposes a small, idiomatic surface so
// the rest of the application can stay free of SQL details.
//
// Schema (kept intentionally minimal):
//
//	monitors  - one row per watched endpoint
//	probes    - exactly one row per monitor, UPSERTed on every probe
//
// There is intentionally no check history table: the dashboard only ever
// needs the most recent probe per monitor, and the user asked for SQL to
// hold nothing but the monitored sites.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, registers "sqlite" driver
)

// Status represents a monitor probe outcome.
type Status string

const (
	StatusUp   Status = "UP"
	StatusDown Status = "DOWN"
)

// Monitor is a single endpoint being watched.
type Monitor struct {
	ID        int64
	Name      string
	URL       string
	CreatedAt time.Time
}

// Probe is the most recent probe result for a monitor. A row in the
// `probes` table exists only after the scheduler has probed the monitor
// at least once.
type Probe struct {
	MonitorID int64
	Status    Status
	LatencyMs int64
	Timestamp time.Time
}

// Store is the application-facing storage handle.
type Store struct {
	db *sql.DB
}

// Open initializes a new SQLite database at the given path and applies
// the schema. It is safe to call on every program start; the schema
// statements use IF NOT EXISTS.
func Open(path string) (*Store, error) {
	// _pragma options tune SQLite for our workload: WAL for concurrent
	// reads, short busy timeout so the polling goroutines don't stall,
	// and foreign keys so cascading deletes stay honest.
	dsn := fmt.Sprintf(
		"file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)",
		path,
	)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("storage: open: %w", err)
	}
	if err := db.PingContext(context.Background()); err != nil {
		return nil, fmt.Errorf("storage: ping: %w", err)
	}
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		return nil, err
	}
	return s, nil
}

// Close releases the underlying database handle.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS monitors (
id         INTEGER PRIMARY KEY AUTOINCREMENT,
name       TEXT    NOT NULL,
url        TEXT    NOT NULL,
created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
)`,
		// One row per monitor; PRIMARY KEY + ON CONFLICT do the UPSERT.
		// Foreign key cascade keeps the row in sync when a monitor is
		// deleted from the web UI.
		`CREATE TABLE IF NOT EXISTS probes (
monitor_id INTEGER PRIMARY KEY,
status     TEXT    NOT NULL CHECK (status IN ('UP','DOWN')),
latency_ms INTEGER NOT NULL DEFAULT 0,
timestamp  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
FOREIGN KEY(monitor_id) REFERENCES monitors(id) ON DELETE CASCADE
)`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("storage: migrate: %w", err)
		}
	}
	return nil
}

// CreateMonitor inserts a new monitor and returns it with ID + CreatedAt set.
func (s *Store) CreateMonitor(ctx context.Context, name, url string) (Monitor, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO monitors(name, url) VALUES (?, ?)`, name, url)
	if err != nil {
		return Monitor{}, fmt.Errorf("storage: create monitor: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Monitor{}, err
	}
	return s.GetMonitor(ctx, id)
}

// GetMonitor fetches a single monitor by ID.
func (s *Store) GetMonitor(ctx context.Context, id int64) (Monitor, error) {
	var m Monitor
	err := s.db.QueryRowContext(ctx,
		`SELECT id, name, url, created_at FROM monitors WHERE id = ?`, id,
	).Scan(&m.ID, &m.Name, &m.URL, &m.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Monitor{}, ErrNotFound
	}
	if err != nil {
		return Monitor{}, fmt.Errorf("storage: get monitor: %w", err)
	}
	return m, nil
}

// ListMonitors returns every monitor ordered by creation time (oldest first)
// so the dashboard order is stable across refreshes.
func (s *Store) ListMonitors(ctx context.Context) ([]Monitor, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, name, url, created_at FROM monitors ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("storage: list monitors: %w", err)
	}
	defer rows.Close()
	var out []Monitor
	for rows.Next() {
		var m Monitor
		if err := rows.Scan(&m.ID, &m.Name, &m.URL, &m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// UpdateMonitor changes the name and URL of an existing monitor.
func (s *Store) UpdateMonitor(ctx context.Context, id int64, name, url string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE monitors SET name = ?, url = ? WHERE id = ?`, name, url, id)
	if err != nil {
		return fmt.Errorf("storage: update monitor: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteMonitor removes a monitor and (via FK cascade) its probe row.
func (s *Store) DeleteMonitor(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM monitors WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("storage: delete monitor: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// RecordProbe stores the latest probe result for a monitor. The row is
// UPSERTed on monitor_id, so the `probes` table always holds at most one
// row per monitor - no history, by design.
func (s *Store) RecordProbe(ctx context.Context, monitorID int64, status Status, latencyMs int64) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO probes (monitor_id, status, latency_ms, timestamp)
VALUES (?, ?, ?, CURRENT_TIMESTAMP)
ON CONFLICT(monitor_id) DO UPDATE SET
status     = excluded.status,
latency_ms = excluded.latency_ms,
timestamp  = excluded.timestamp`,
		monitorID, string(status), latencyMs,
	)
	if err != nil {
		return fmt.Errorf("storage: upsert probe: %w", err)
	}
	return nil
}

// LatestProbe returns the most recent probe for a monitor, or
// (zero, false, nil) if no probe has been recorded yet.
func (s *Store) LatestProbe(ctx context.Context, monitorID int64) (Probe, bool, error) {
	var p Probe
	err := s.db.QueryRowContext(ctx, `
SELECT monitor_id, status, latency_ms, timestamp
FROM probes
WHERE monitor_id = ?`, monitorID,
	).Scan(&p.MonitorID, &p.Status, &p.LatencyMs, &p.Timestamp)
	if errors.Is(err, sql.ErrNoRows) {
		return Probe{}, false, nil
	}
	if err != nil {
		return Probe{}, false, fmt.Errorf("storage: latest probe: %w", err)
	}
	return p, true, nil
}

// ErrNotFound is returned when a requested row does not exist.
var ErrNotFound = errors.New("storage: not found")
