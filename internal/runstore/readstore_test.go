package runstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// seedStore creates a migrated, populated state database and returns its
// open read-write store.
func seedStore(t *testing.T, path string) *Store {
	t.Helper()
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	err = store.Transaction(context.Background(), func(tx *Tx) error {
		if err := tx.InsertRun(Run{
			ID: "run-1", ProjectID: "proj-1", WorkflowKey: "feature-implementation",
			Version: 1, Digest: "d", Status: "active", CurrentStep: "specify",
			Worktree: "/wt", CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z",
		}, []RunFeature{{RunID: "run-1", FeatureID: "feat-1", SpecRevision: 2}}, nil); err != nil {
			return err
		}
		if err := tx.LogEvent("run-1", "run_started", "feature-implementation@1"); err != nil {
			return err
		}
		if err := tx.LogEvent("run-1", "step_completed", "specify → build"); err != nil {
			return err
		}
		if err := tx.InsertAttempt(Attempt{ID: "att-1", RunID: "run-1", StepID: "specify", Generation: 1, StartedAt: "2026-01-01T00:00:01Z"}); err != nil {
			return err
		}
		if err := tx.EndAttempt("att-1", `{"outputs":{}}`); err != nil {
			return err
		}
		return tx.InsertClaim(Claim{FeatureID: "feat-1", RunID: "run-1", Generation: 1,
			LeaseExpires: "2026-01-01T00:15:00Z", HeartbeatAt: "2026-01-01T00:00:00Z", Worktree: "/wt"})
	})
	if err != nil {
		t.Fatalf("seed transaction: %v", err)
	}
	return store
}

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// TestOpenReadOnlyMissingDatabase proves a read-only open never creates the
// database file (or any sidecar) when the state database does not exist.
func TestOpenReadOnlyMissingDatabase(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "factory", "state.sqlite")

	_, err := OpenReadOnly(missing)
	if err == nil {
		t.Fatal("OpenReadOnly on a missing database succeeded; want error")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error does not wrap fs.ErrNotExist: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("read-only open created files: %v", names)
	}
}

// TestOpenReadOnlyWhileWriterOpen verifies reads succeed, writes are
// rejected by the driver, and the database file stays byte-identical.
func TestOpenReadOnlyWhileWriterOpen(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.sqlite")
	seedStore(t, dbPath)

	before := fileSHA(t, dbPath)
	ro, err := OpenReadOnly(dbPath)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer ro.Close()

	var runID string
	var featureIDs []string
	var events []Event
	var attempts []Attempt
	var claims []Claim
	err = ro.Read(context.Background(), func(tx *Tx) error {
		run, err := tx.GetRun("run-1")
		if err != nil {
			return err
		}
		runID = run.ID
		features, err := tx.RunFeatures("run-1")
		if err != nil {
			return err
		}
		for _, f := range features {
			featureIDs = append(featureIDs, f.FeatureID)
		}
		events, err = tx.ListEvents("run-1", 0)
		if err != nil {
			return err
		}
		attempts, err = tx.ListAttempts("run-1")
		if err != nil {
			return err
		}
		claims, err = tx.ListClaims()
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if runID != "run-1" || len(featureIDs) != 1 || featureIDs[0] != "feat-1" {
		t.Errorf("unexpected read result: run=%q features=%v", runID, featureIDs)
	}
	if len(events) != 2 {
		t.Errorf("ListEvents: got %d events, want 2", len(events))
	}
	if len(attempts) != 1 || attempts[0].ResultSummary == "" {
		t.Errorf("ListAttempts: got %+v, want one attempt with a result summary", attempts)
	}
	if len(claims) != 1 || claims[0].FeatureID != "feat-1" {
		t.Errorf("ListClaims: got %+v", claims)
	}

	// Every write path must be rejected by SQLite itself.
	err = ro.Transaction(context.Background(), func(tx *Tx) error {
		return tx.LogEvent("run-1", "view_wrote", "should never land")
	})
	if err == nil || !strings.Contains(err.Error(), "readonly") {
		t.Errorf("write through read-only store: err = %v, want a readonly failure", err)
	}

	if after := fileSHA(t, dbPath); after != before {
		t.Errorf("database file changed during read-only access: %s -> %s", before, after)
	}
}

// TestOpenReadOnlyAfterWriterClose covers the common case where no process
// holds the database open: the WAL was checkpointed and the read-only
// connection must still observe the committed state.
func TestOpenReadOnlyAfterWriterClose(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.sqlite")
	writer := seedStore(t, dbPath)
	if err := writer.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	before := fileSHA(t, dbPath)
	ro, err := OpenReadOnly(dbPath)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer ro.Close()

	var count int
	err = ro.Read(context.Background(), func(tx *Tx) error {
		runs, err := tx.ListRuns(RunFilter{})
		count = len(runs)
		return err
	})
	if err != nil {
		t.Fatalf("read after writer close: %v", err)
	}
	if count != 1 {
		t.Errorf("got %d runs after writer close, want 1", count)
	}
	if after := fileSHA(t, dbPath); after != before {
		t.Errorf("database file changed: %s -> %s", before, after)
	}
}

// TestOpenReadOnlySpecialCharacters proves the URI escaping handles paths
// with spaces and URI-significant characters.
func TestOpenReadOnlySpecialCharacters(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "with space & #hash.sqlite")
	seedStore(t, dbPath)

	ro, err := OpenReadOnly(dbPath)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer ro.Close()

	var runID string
	err = ro.Read(context.Background(), func(tx *Tx) error {
		run, err := tx.GetRun("run-1")
		runID = run.ID
		return err
	})
	if err != nil {
		t.Fatalf("read from spaced path: %v", err)
	}
	if runID != "run-1" {
		t.Errorf("run ID = %q, want run-1", runID)
	}
}

// TestUriEscapePath pins the percent-encoding rules of the SQLite URI path.
func TestUriEscapePath(t *testing.T) {
	cases := map[string]string{
		"/repo/.git/factory/state.sqlite": "/repo/.git/factory/state.sqlite",
		"/tmp/a b.sqlite":                 "/tmp/a%20b.sqlite",
		"/tmp/a#b.sqlite":                 "/tmp/a%23b.sqlite",
		"/tmp/a?b.sqlite":                 "/tmp/a%3fb.sqlite",
		"/tmp/100%.sqlite":                "/tmp/100%25.sqlite",
		"/tmp/a~b-c_d.e":                  "/tmp/a~b-c_d.e",
	}
	for in, want := range cases {
		if got := uriEscapePath(in); got != want {
			t.Errorf("uriEscapePath(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestReadOnlyQueriesOrderAndLimit pins the ordering and limit behaviour of
// the new read queries.
func TestReadOnlyQueriesOrderAndLimit(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.sqlite")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	err = store.Transaction(context.Background(), func(tx *Tx) error {
		if err := tx.InsertRun(Run{ID: "run-a", ProjectID: "p", WorkflowKey: "w", Version: 1,
			Digest: "d", Status: "active", CurrentStep: "s", Worktree: "/wt",
			CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:00Z"}, nil, nil); err != nil {
			return err
		}
		for _, kind := range []string{"e1", "e2", "e3"} {
			if err := tx.LogEvent("run-a", kind, ""); err != nil {
				return err
			}
		}
		if err := tx.InsertAttempt(Attempt{ID: "a1", RunID: "run-a", StepID: "s2", Generation: 1, StartedAt: "t"}); err != nil {
			return err
		}
		return tx.InsertAttempt(Attempt{ID: "a2", RunID: "run-a", StepID: "s1", Generation: 1, StartedAt: "t"})
	})
	if err != nil {
		t.Fatalf("seed: %v", err)
	}

	var events []Event
	var attempts []Attempt
	err = store.Read(context.Background(), func(tx *Tx) error {
		var err error
		events, err = tx.ListEvents("run-a", 2)
		if err != nil {
			return err
		}
		attempts, err = tx.ListAttempts("run-a")
		return err
	})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(events) != 2 || events[0].Kind != "e3" || events[1].Kind != "e2" {
		t.Errorf("ListEvents newest-first with limit: got %v", events)
	}
	if len(attempts) != 2 || attempts[0].StepID != "s1" || attempts[1].StepID != "s2" {
		t.Errorf("ListAttempts step order: got %v", attempts)
	}
}

// TestOpenReadOnlyRejectsPlainWrites pins that sql.Exec on the raw handle is
// also refused, so no code path can bypass the transaction wrapper.
func TestOpenReadOnlyRejectsPlainWrites(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.sqlite")
	seedStore(t, dbPath)
	ro, err := OpenReadOnly(dbPath)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer ro.Close()

	if _, err := ro.db.Exec(`INSERT INTO event (run_id, kind, payload, created_at) VALUES ('run-1','x','','t')`); err == nil {
		t.Error("plain Exec through read-only store succeeded; want failure")
	} else if !strings.Contains(err.Error(), "readonly") {
		t.Errorf("plain Exec error is not a readonly failure: %v", err)
	}
}
