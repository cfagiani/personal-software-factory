package foreman_test

import (
	"context"
	"errors"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/foreman"
	"github.com/cfagiani/personal-software-factory/internal/runstore"
)

// claimOf reads one feature claim through the shared state database.
func claimOf(t *testing.T, fm *foreman.Foreman, featureID string) *runstore.Claim {
	t.Helper()
	store, err := fm.Store()
	if err != nil {
		t.Fatal(err)
	}
	var claim *runstore.Claim
	err = store.Transaction(context.Background(), func(tx *runstore.Tx) error {
		c, gerr := tx.GetClaim(featureID)
		if gerr != nil && !errors.Is(gerr, runstore.ErrNotFound) {
			return gerr
		}
		claim = c
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return claim
}

// TestClaimFeaturesBlocksAndTransfers covers multi-feature ownership: a
// live claim of another run blocks the whole collection, an explicit
// transfer moves the claim while the original run keeps its history, and
// replays and unknown features behave.
func TestClaimFeaturesBlocksAndTransfers(t *testing.T) {
	_, fm := newForemanRepo(t)
	ctx := context.Background()

	runA := startFeatureRun(t, fm, "req-owner", "F-export-cancel")
	runB := startFeatureRun(t, fm, "req-rev", "F-job-queue")

	// F-export-cancel is live in run A and F-new-seed is unclaimed: the
	// collection blocks on A and must leave the unclaimed feature alone.
	_, err := fm.ClaimFeatures(ctx, v1.ClaimFeaturesInput{
		RunID: runB.RunID, FeatureIDs: []string{"F-job-queue", "F-new-seed", "F-export-cancel"},
		RequestID: "claim-1",
	})
	var de *v1.Error
	if !errors.As(err, &de) || de.Code != v1.CodeBlockedByRun {
		t.Fatalf("expected BLOCKED_BY_RUN, got %v", err)
	}
	if claim := claimOf(t, fm, "F-new-seed"); claim != nil {
		t.Errorf("blocked collection was not atomic: F-new-seed is claimed by %s", claim.RunID)
	}
	if claim := claimOf(t, fm, "F-export-cancel"); claim == nil || claim.RunID != runA.RunID {
		t.Errorf("the blocking claim moved: %+v", claim)
	}

	// The explicit transfer moves the claim to run B and claims the rest.
	out, err := fm.ClaimFeatures(ctx, v1.ClaimFeaturesInput{
		RunID: runB.RunID, FeatureIDs: []string{"F-job-queue", "F-new-seed", "F-export-cancel"},
		Transfer:  []string{"F-export-cancel"},
		RequestID: "claim-2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Claims) != 3 {
		t.Fatalf("claims = %+v", out.Claims)
	}
	for _, c := range out.Claims {
		if c.RunID != runB.RunID {
			t.Errorf("claim of %s went to %s, want the revision run", c.FeatureID, c.RunID)
		}
	}
	if len(out.Transferred) != 1 || out.Transferred[0] != "F-export-cancel" {
		t.Errorf("transferred = %v", out.Transferred)
	}
	if claim := claimOf(t, fm, "F-export-cancel"); claim == nil || claim.Generation < 2 {
		t.Errorf("the transferred claim was not fenced: %+v", claim)
	}

	// The original run keeps its history and stays active.
	viewA, err := fm.GetRun(ctx, v1.GetRunInput{RunID: runA.RunID})
	if err != nil {
		t.Fatal(err)
	}
	if viewA.Status != v1.RunActive {
		t.Errorf("run A after the transfer: %+v", viewA)
	}

	// Replaying the transfer request returns the cached result.
	replay, err := fm.ClaimFeatures(ctx, v1.ClaimFeaturesInput{
		RunID: runB.RunID, FeatureIDs: []string{"F-job-queue", "F-new-seed", "F-export-cancel"},
		Transfer:  []string{"F-export-cancel"},
		RequestID: "claim-2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !replay.RequestReused {
		t.Error("the transfer replay was not recognized")
	}

	// Unknown features are rejected before any claim is touched.
	_, err = fm.ClaimFeatures(ctx, v1.ClaimFeaturesInput{
		RunID: runB.RunID, FeatureIDs: []string{"F-ghost"}, RequestID: "claim-3",
	})
	if !errors.As(err, &de) || de.Code != v1.CodeNotFound {
		t.Errorf("expected NOT_FOUND for the unknown feature, got %v", err)
	}
}
