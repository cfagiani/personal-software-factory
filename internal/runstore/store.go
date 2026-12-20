// Package runstore persists foreman workflow progress in the SQLite file
// that lives in the Git common directory, so linked worktrees share one
// database even when their MCP subprocesses restart.
//
// SQLite owns workflow progress only: runs, steps, checkpoints, claims,
// blockers, impact registers, manifests, events, the pending publication
// ledger and idempotency receipts. Artifact bodies, current-revision
// pointers and artifact lifecycle columns never live here.
package runstore

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// schemaVersion is the current database schema version.
const schemaVersion = 2

// Lease durations for feature claims.
const (
	// ClaimLease is how long a claim stays valid without a heartbeat.
	ClaimLease = 15 * time.Minute
	// ClaimHeartbeatInterval is the expected cadence while a run is active.
	ClaimHeartbeatInterval = 5 * time.Minute
)

// Store is the foreman state database for one clone.
type Store struct {
	db *sql.DB
}

// Open opens the state database at path, creating parent directories, and
// migrates it to the current schema. WAL, a ten-second busy timeout,
// immediate transactions and foreign keys are configured per connection.
//
// Transactions begin with BEGIN IMMEDIATE so the write lock is taken when
// the transaction opens, not on the first write. In WAL mode a deferred
// transaction that has already read cannot upgrade to a write after another
// writer committed: SQLite fails it with an immediate SQLITE_BUSY and never
// invokes the busy handler, so two processes racing on the same request
// would surface a lock error instead of waiting. With the write lock held
// from the start, the loser waits out the busy timeout, then observes the
// winner's committed state.
//
// Concurrent processes may also race on first creation: one holds the write
// lock while migrating, another tries to connect. Open therefore retries on
// SQLITE_BUSY with backoff and enforces WAL mode explicitly, because the
// DSN pragmas alone do not survive every driver path.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create state directory: %w", err)
	}
	dsn := path + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)" +
		"&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open state database: %w", err)
	}
	// A single connection keeps in-process transactions deterministic;
	// cross-process contention is covered by the busy timeout and retries.
	db.SetMaxOpenConns(1)
	db.SetConnMaxLifetime(time.Hour)

	store := &Store{db: db}
	deadline := time.Now().Add(20 * time.Second)
	backoff := 10 * time.Millisecond
	for {
		err := store.initialize()
		if err == nil {
			return store, nil
		}
		if !isBusy(err) || time.Now().After(deadline) {
			db.Close()
			return nil, err
		}
		time.Sleep(backoff)
		if backoff < 500*time.Millisecond {
			backoff *= 2
		}
	}
}

// initialize pings the database, enforces WAL and foreign keys, and applies
// pending migrations.
func (s *Store) initialize() error {
	ctx := context.Background()
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping state database: %w", err)
	}
	// WAL must be confirmed on the live connection: it is persistent per
	// database file, but the first creator has to establish it.
	var mode string
	if err := s.db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		return fmt.Errorf("read journal mode: %w", err)
	}
	if !strings.EqualFold(mode, "wal") {
		if _, err := s.db.ExecContext(ctx, `PRAGMA journal_mode=WAL`); err != nil {
			return fmt.Errorf("enable WAL: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `PRAGMA foreign_keys=ON`); err != nil {
		return fmt.Errorf("enable foreign keys: %w", err)
	}
	return s.migrate(ctx)
}

// isBusy reports whether an error is a SQLite lock contention failure that
// a retry can resolve.
func isBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "SQLITE_BUSY") ||
		strings.Contains(msg, "database table is locked")
}

// Close releases the database handle.
func (s *Store) Close() error { return s.db.Close() }

// migrate applies schema migrations in order, tracking the version in the
// schema_version table.
func (s *Store) migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // rollback after commit is a no-op

	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS schema_version (
		version INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("create schema_version: %w", err)
	}
	var current int
	err = tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&current)
	if err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if current > schemaVersion {
		return fmt.Errorf("state database schema %d is newer than this server (%d)", current, schemaVersion)
	}
	for version := current + 1; version <= schemaVersion; version++ {
		if err := applyMigration(tx, version); err != nil {
			return fmt.Errorf("migration %d: %w", version, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_version (version) VALUES (?)`, version); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func applyMigration(tx *sql.Tx, version int) error {
	switch version {
	case 1:
		return applyV1(tx)
	case 2:
		return applyV2(tx)
	default:
		return fmt.Errorf("no migration %d", version)
	}
}

// applyV2 records the change-set digest on pending ledger entries so a lost
// propose response never forces a client-side recomputation. Entries created
// before the migration keep an empty digest and fall back to recomputation.
func applyV2(tx *sql.Tx) error {
	_, err := tx.Exec(`ALTER TABLE pending_write ADD COLUMN change_digest TEXT NOT NULL DEFAULT ''`)
	return err
}

func applyV1(tx *sql.Tx) error {
	statements := []string{
		`CREATE TABLE run (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL,
			workflow_key TEXT NOT NULL,
			version INTEGER NOT NULL,
			digest TEXT NOT NULL,
			status TEXT NOT NULL,
			current_step TEXT NOT NULL,
			worktree TEXT NOT NULL,
			base_ref TEXT NOT NULL DEFAULT '',
			base_sha TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			completed_at TEXT
		)`,
		`CREATE INDEX idx_run_status ON run (status)`,
		`CREATE INDEX idx_run_worktree ON run (worktree)`,
		`CREATE TABLE run_feature (
			run_id TEXT NOT NULL REFERENCES run (id) ON DELETE CASCADE,
			feature_id TEXT NOT NULL,
			spec_revision INTEGER NOT NULL,
			PRIMARY KEY (run_id, feature_id)
		)`,
		`CREATE INDEX idx_run_feature_feature ON run_feature (feature_id)`,
		`CREATE TABLE attempt (
			id TEXT PRIMARY KEY,
			run_id TEXT NOT NULL REFERENCES run (id) ON DELETE CASCADE,
			step_id TEXT NOT NULL,
			generation INTEGER NOT NULL,
			started_at TEXT NOT NULL,
			ended_at TEXT,
			result_summary TEXT,
			UNIQUE (run_id, step_id, generation)
		)`,
		`CREATE TABLE active_feature_claim (
			feature_id TEXT PRIMARY KEY,
			run_id TEXT NOT NULL REFERENCES run (id) ON DELETE CASCADE,
			generation INTEGER NOT NULL,
			lease_expires_at TEXT NOT NULL,
			heartbeat_at TEXT NOT NULL,
			worktree TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE checkpoint (
			run_id TEXT PRIMARY KEY REFERENCES run (id) ON DELETE CASCADE,
			generation INTEGER NOT NULL,
			remote TEXT NOT NULL DEFAULT '',
			branch TEXT NOT NULL DEFAULT '',
			base_sha TEXT NOT NULL DEFAULT '',
			working_sha TEXT NOT NULL DEFAULT '',
			dirty INTEGER NOT NULL DEFAULT 0,
			last_accepted_inputs TEXT NOT NULL DEFAULT '',
			test_progress TEXT NOT NULL DEFAULT '',
			next_action TEXT NOT NULL DEFAULT '',
			saved_at TEXT NOT NULL
		)`,
		`CREATE TABLE run_file_ref (
			run_id TEXT NOT NULL REFERENCES run (id) ON DELETE CASCADE,
			path TEXT NOT NULL,
			digest TEXT NOT NULL,
			kind TEXT NOT NULL,
			PRIMARY KEY (run_id, path)
		)`,
		`CREATE TABLE impact_candidate (
			id TEXT PRIMARY KEY,
			run_id TEXT NOT NULL REFERENCES run (id) ON DELETE CASCADE,
			feature_id TEXT NOT NULL,
			content_digest TEXT NOT NULL,
			found_via TEXT NOT NULL,
			inspected_at TEXT NOT NULL,
			disposition TEXT NOT NULL DEFAULT '',
			disposition_reason TEXT NOT NULL DEFAULT '',
			decided_at TEXT NOT NULL DEFAULT '',
			UNIQUE (run_id, feature_id, content_digest)
		)`,
		`CREATE TABLE impact_disposition (
			id TEXT PRIMARY KEY,
			run_id TEXT NOT NULL REFERENCES run (id) ON DELETE CASCADE,
			candidate_id TEXT NOT NULL REFERENCES impact_candidate (id),
			disposition TEXT NOT NULL,
			reason TEXT NOT NULL,
			decided_at TEXT NOT NULL
		)`,
		`CREATE TABLE manifest_item (
			run_id TEXT NOT NULL REFERENCES run (id) ON DELETE CASCADE,
			kind TEXT NOT NULL,
			ref_id TEXT NOT NULL,
			revision INTEGER NOT NULL,
			digest TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (run_id, kind, ref_id)
		)`,
		`CREATE INDEX idx_manifest_component ON manifest_item (kind, ref_id)`,
		`CREATE TABLE event (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			run_id TEXT NOT NULL REFERENCES run (id) ON DELETE CASCADE,
			kind TEXT NOT NULL,
			payload TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX idx_event_run ON event (run_id, id)`,
		`CREATE TABLE blocker (
			id TEXT PRIMARY KEY,
			run_id TEXT NOT NULL REFERENCES run (id) ON DELETE CASCADE,
			kind TEXT NOT NULL,
			message TEXT NOT NULL,
			status TEXT NOT NULL,
			resolution TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			resolved_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX idx_blocker_run ON blocker (run_id, status)`,
		`CREATE TABLE pending_write (
			id TEXT PRIMARY KEY,
			run_id TEXT REFERENCES run (id) ON DELETE SET NULL,
			project_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			proposal_ref TEXT NOT NULL,
			paths TEXT NOT NULL DEFAULT '[]',
			expected_digests TEXT NOT NULL DEFAULT '{}',
			status TEXT NOT NULL,
			created_at TEXT NOT NULL,
			acknowledged_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX idx_pending_write_run ON pending_write (run_id, status)`,
		`CREATE TABLE request_receipt (
			request_id TEXT PRIMARY KEY,
			run_id TEXT NOT NULL DEFAULT '',
			payload_hash TEXT NOT NULL,
			result TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE TABLE counter (
			name TEXT PRIMARY KEY,
			value INTEGER NOT NULL
		)`,
	}
	for _, stmt := range statements {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// maxBusyRetries bounds how many times a transaction retries after a
// SQLITE_BUSY contention failure.
const maxBusyRetries = 10

// Transaction runs fn inside one short write transaction. Cross-process
// contention retries with a bounded backoff: every transaction is short, so
// a competing writer releases the write lock within milliseconds and the
// retry simply observes its committed state. fn bodies only touch the
// database — Git and filesystem work always happens before or after — so
// re-running fn after a rollback is safe.
func (s *Store) Transaction(ctx context.Context, fn func(tx *Tx) error) error {
	var lastErr error
	for attempt := 0; attempt < maxBusyRetries; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*5) * time.Millisecond)
		}
		lastErr = s.transactionOnce(ctx, fn)
		if lastErr == nil || !isBusy(lastErr) {
			return lastErr
		}
	}
	return lastErr
}

// transactionOnce runs one attempt of Transaction.
func (s *Store) transactionOnce(ctx context.Context, fn func(tx *Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	if err := fn(&Tx{tx: tx}); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit transaction: %w", err)
	}
	return nil
}

// Tx is one database transaction. All foreman mutations run inside it.
type Tx struct {
	tx *sql.Tx
}
