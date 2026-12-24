package runstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"
)

// OpenReadOnly opens an existing state database strictly for reading.
//
// Unlike Open it never creates parent directories, never creates the
// database file, never runs migrations and never enforces WAL: the driver
// receives a SQLite read-only URI (mode=ro), so SQLite itself refuses every
// write attempt with SQLITE_READONLY. Opening a missing database fails with
// a wrapped fs.ErrNotExist; callers that want an empty/unknown run-state
// model for a missing database must handle that at their own boundary
// instead of creating one.
//
// The database file itself is never modified. Like every connection to a
// WAL-mode database (including a plain sqlite3 CLI read), SQLite maintains
// its transient -wal/-shm sidecar files next to it; those are SQLite
// infrastructure, not database content, and hold no factory state.
//
// The returned Store supports only the read query methods through Read;
// every write method on Tx fails at the driver layer.
func OpenReadOnly(path string) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("state database %s does not exist: %w", path, err)
		}
		return nil, fmt.Errorf("stat state database: %w", err)
	}
	dsn := "file:" + uriEscapePath(path) + "?mode=ro"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open state database read-only: %w", err)
	}
	// A single connection keeps concurrent reads deterministic.
	db.SetMaxOpenConns(1)
	db.SetConnMaxLifetime(time.Hour)
	store := &Store{db: db}
	// Force one connection now so a corrupt or unreadable file fails here
	// instead of on the first view query. Ping opens the connection; with
	// mode=ro it can never create or modify the file.
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open state database read-only: %w", err)
	}
	return store, nil
}

// Read runs fn inside one read-only transaction, so every query fn issues
// observes the same database snapshot. The transaction is committed (never
// written) when fn returns.
func (s *Store) Read(ctx context.Context, fn func(tx *Tx) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("begin read transaction: %w", err)
	}
	if err := fn(&Tx{tx: tx}); err != nil {
		_ = tx.Rollback() //nolint:errcheck // rollback after commit is a no-op
		return err
	}
	return tx.Commit()
}

// uriEscapePath percent-encodes a filesystem path for use as the path
// component of a SQLite file: URI. SQLite URI filenames allow only unreserved
// characters (letters, digits, '-', '.', '_', '~') plus the '/' separator
// unencoded; everything else — spaces, '#', '?', '%' — must be escaped or
// SQLite would misparse the URI.
func uriEscapePath(path string) string {
	const hexDigits = "0123456789abcdef"
	out := make([]byte, 0, len(path))
	for i := 0; i < len(path); i++ {
		c := path[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '/', c == '.', c == '-', c == '_', c == '~':
			out = append(out, c)
		default:
			out = append(out, '%', hexDigits[c>>4], hexDigits[c&0x0f])
		}
	}
	return string(out)
}
