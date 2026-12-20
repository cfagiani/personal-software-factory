package runstore

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestConcurrentTransactionRace reproduces the cross-process race behind
// the TestConcurrentStartProducesOneRun CI failure: several connections
// open transactions, all read the same missing row, then all write. With a
// deferred BEGIN in WAL mode the losers' read→write upgrades fail with an
// immediate SQLITE_BUSY that the busy handler never sees. With BEGIN
// IMMEDIATE plus the busy retry, every attempt succeeds: the losers wait
// for the winner and then observe its committed state.
func TestConcurrentTransactionRace(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.sqlite")

	const workers = 8
	ready := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			store, err := Open(dbPath)
			if err != nil {
				errs <- fmt.Errorf("worker %d: open: %w", i, err)
				return
			}
			defer store.Close()
			<-ready
			err = store.Transaction(context.Background(), func(tx *Tx) error {
				// Read first so the transaction carries a snapshot…
				var count int
				if err := tx.tx.QueryRow(`SELECT COUNT(*) FROM counter`).Scan(&count); err != nil {
					return err
				}
				// …then write. On a loaded CI runner another worker's
				// commit lands inside this window.
				time.Sleep(30 * time.Millisecond)
				_, err := tx.tx.Exec(`INSERT INTO counter (name, value) VALUES (?, 1)`,
					fmt.Sprintf("worker-%d", i))
				return err
			})
			if err != nil {
				errs <- fmt.Errorf("worker %d: %w", i, err)
			}
		}(i)
	}
	close(ready)
	wg.Wait()
	close(errs)

	for err := range errs {
		if isBusy(err) {
			t.Fatalf("busy contention surfaced to caller: %v", err)
		}
		if err != nil {
			t.Fatalf("worker failed: %v", err)
		}
	}
}
