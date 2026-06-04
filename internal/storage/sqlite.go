// Package storage implements the SQLite persistence layer for monitors
// and their check history. It exposes a small, idiomatic surface so the
// rest of the application can stay free of SQL details.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, registers "sqlite" driver
)

// Status represents a monitor check outcome.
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

// Check is one health probe result for a monitor.
type Check struct {
	ID        int64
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
		`CREATE TABLE IF NOT EXISTS checks (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			monitor_id INTEGER NOT NULL,
			status     TEXT    NOT NULL CHECK (status IN ('UP','DOWN')),
			latency_ms INTEGER NOT NULL DEFAULT 0,
			timestamp  DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY(monitor_id) REFERENCES monitors(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_checks_monitor_time
			ON checks(monitor_id, timestamp DESC)`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("storage: migrate: %w", err)
		}
	}

	// Lightweight, idempotent column-level migration: if an older database
	// predates the latency_ms column, add it now. CREATE TABLE IF NOT EXISTS
	// won't touch a table that already exists, so this is the upgrade path.
	if has, err := s.columnExists("checks", "latency_ms"); err != nil {
		return err
	} else if !has {
		if _, err := s.db.Exec(
			`ALTER TABLE checks ADD COLUMN latency_ms INTEGER NOT NULL DEFAULT 0`,
		); err != nil {
			return fmt.Errorf("storage: alter checks add latency_ms: %w", err)
		}
	}
	return nil
}

// columnExists reports whether the named column is present on the table.
func (s *Store) columnExists(table, column string) (bool, error) {
	rows, err := s.db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return false, fmt.Errorf("storage: pragma table_info: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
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

// DeleteMonitor removes a monitor and (via FK cascade) all its checks.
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

// RecordCheck stores a new check and trims history to the most recent 10
// entries per monitor so the table can't grow unboundedly.
func (s *Store) RecordCheck(ctx context.Context, monitorID int64, status Status, latencyMs int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO checks(monitor_id, status, latency_ms) VALUES (?, ?, ?)`,
		monitorID, string(status), latencyMs,
	); err != nil {
		return fmt.Errorf("storage: insert check: %w", err)
	}
	// Keep only the 10 most recent checks for this monitor.
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM checks
		WHERE monitor_id = ?
		  AND id NOT IN (
		    SELECT id FROM checks
		    WHERE monitor_id = ?
		    ORDER BY timestamp DESC, id DESC
		    LIMIT 10
		  )`, monitorID, monitorID,
	); err != nil {
		return fmt.Errorf("storage: trim checks: %w", err)
	}
	return tx.Commit()
}

// LastCheck returns the most recent check for a monitor, or (zero, false, nil)
// if no check has been recorded yet.
func (s *Store) LastCheck(ctx context.Context, monitorID int64) (Check, bool, error) {
	var c Check
	err := s.db.QueryRowContext(ctx, `
		SELECT id, monitor_id, status, latency_ms, timestamp
		FROM checks
		WHERE monitor_id = ?
		ORDER BY timestamp DESC, id DESC
		LIMIT 1`, monitorID,
	).Scan(&c.ID, &c.MonitorID, &c.Status, &c.LatencyMs, &c.Timestamp)
	if errors.Is(err, sql.ErrNoRows) {
		return Check{}, false, nil
	}
	if err != nil {
		return Check{}, false, err
	}
	return c, true, nil
}

// History returns the most recent `limit` checks for a monitor, oldest first,
// so the UI can render them as a left-to-right strip.
func (s *Store) History(ctx context.Context, monitorID int64, limit int) ([]Check, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, monitor_id, status, latency_ms, timestamp
		FROM (
		  SELECT id, monitor_id, status, latency_ms, timestamp
		  FROM checks
		  WHERE monitor_id = ?
		  ORDER BY timestamp DESC, id DESC
		  LIMIT ?
		) ORDER BY timestamp ASC, id ASC`, monitorID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Check
	for rows.Next() {
		var c Check
		if err := rows.Scan(&c.ID, &c.MonitorID, &c.Status, &c.LatencyMs, &c.Timestamp); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ErrNotFound is returned when a requested row does not exist.
var ErrNotFound = errors.New("storage: not found")
