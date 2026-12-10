// Feature ownership for the assembly lines: a revision run discovers the
// features its coordinated plan will change and collects their claims
// atomically. A live claim of another active run blocks the collection with
// BLOCKED_BY_RUN — the run pauses and asks its owner to finish the other run
// or to transfer explicitly — and only the explicit transfer moves a claim,
// preserving the original run's history, branch and SHA.
package foreman

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/runstore"
)

// claimFeaturesPayload fixes the idempotency hash shape of the tool.
type claimFeaturesPayload struct {
	RunID      string   `json:"run_id"`
	FeatureIDs []string `json:"feature_ids"`
	Transfer   []string `json:"transfer"`
}

// ClaimFeatures collects the claims of all listed features for one run in a
// single transaction. Features already claimed by this run are renewed
// views; unclaimed features are inserted; claims of another run block unless
// the feature is listed in Transfer, which takes the claim over explicitly.
func (f *Foreman) ClaimFeatures(ctx context.Context, in v1.ClaimFeaturesInput) (v1.ClaimFeaturesOutput, error) {
	runID := strings.TrimSpace(in.RunID)
	requestID := strings.TrimSpace(in.RequestID)
	if runID == "" || requestID == "" || len(in.FeatureIDs) == 0 {
		return v1.ClaimFeaturesOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"run_id, feature_ids and request_id are required")
	}
	ids := normalizeIDs(in.FeatureIDs)
	if len(ids) == 0 {
		return v1.ClaimFeaturesOutput{}, v1.NewError(v1.CodeInvalidRequest, "feature_ids is empty")
	}
	transfers := normalizeIDs(in.Transfer)
	if f.cat.Config() == nil {
		return v1.ClaimFeaturesOutput{}, notConfiguredError()
	}

	// The features must exist before any claim is taken; the canonical read
	// happens outside the transaction.
	snapshot, err := f.cat.Load(ctx, v1.ViewCanonical)
	if err != nil {
		return v1.ClaimFeaturesOutput{}, err
	}
	if err := snapshot.Strict(); err != nil {
		return v1.ClaimFeaturesOutput{}, err
	}
	var unknown []string
	for _, id := range ids {
		if snapshot.FeatureByID(id) == nil {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		return v1.ClaimFeaturesOutput{}, notFoundError("features do not exist in the canonical catalog", unknown)
	}

	hash := payloadHash(claimFeaturesPayload{
		RunID: runID, FeatureIDs: ids, Transfer: transfers,
	})
	var out v1.ClaimFeaturesOutput
	err = mutate(f, ctx, requestID, hash, &out, func(tx *runstore.Tx) error {
		run, _, lerr := f.loadActiveRun(tx, runID)
		if lerr != nil {
			return lerr
		}
		now := v1.NowUTC()
		leaseExpiry := v1.FormatUTC(time.Now().UTC().Add(runstore.ClaimLease))

		// Inspect every claim first so the collection is all-or-nothing and
		// every blocking run is reported at once.
		type planned struct {
			id       string
			existing *runstore.Claim
			transfer bool
		}
		plan := make([]planned, 0, len(ids))
		var blocked []string
		for _, id := range ids {
			existing, gerr := tx.GetClaim(id)
			if gerr != nil && !errors.Is(gerr, runstore.ErrNotFound) {
				return gerr
			}
			p := planned{id: id, existing: existing, transfer: slices.Contains(transfers, id)}
			if existing != nil && existing.RunID != runID && !p.transfer {
				blocked = append(blocked, id+" is claimed by run "+existing.RunID)
			}
			plan = append(plan, p)
		}
		if len(blocked) > 0 {
			return v1.NewError(v1.CodeBlockedByRun,
				"features are owned by other active runs; finish them or transfer explicitly: %s",
				strings.Join(blocked, "; ")).
				WithDetails(map[string]any{"blocked": blocked})
		}

		// Take the claims in stable ID order.
		for _, p := range plan {
			id := p.id
			switch {
			case p.existing == nil:
				if err := tx.InsertClaim(runstore.Claim{
					FeatureID: id, RunID: runID, Generation: 1,
					LeaseExpires: leaseExpiry, HeartbeatAt: now, Worktree: run.Worktree,
				}); err != nil {
					if isUniqueViolation(err) {
						return v1.NewError(v1.CodeBlockedByRun,
							"feature %s was claimed concurrently", id).
							WithDetails(map[string]any{"feature_id": id})
					}
					return err
				}
			case p.existing.RunID == runID:
				// Already owned; the view below reports it.
			default:
				// Explicit transfer: the claim moves, fencing the previous
				// owner with a higher generation.
				if err := tx.TakeoverClaim(id, runID, run.Worktree,
					p.existing.Generation+1, leaseExpiry, now); err != nil {
					return err
				}
				out.Transferred = append(out.Transferred, id)
			}
			claim, gerr := tx.GetClaim(id)
			if gerr != nil {
				return gerr
			}
			out.Claims = append(out.Claims, v1.FeatureClaim{
				FeatureID: claim.FeatureID, RunID: claim.RunID,
				Generation: claim.Generation, Worktree: claim.Worktree,
			})
		}
		return storeResult(tx, requestID, runID, hash, &out, out)
	})
	if err != nil {
		return v1.ClaimFeaturesOutput{}, err
	}
	return out, nil
}
