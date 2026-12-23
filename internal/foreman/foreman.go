// Package foreman implements the run kernel: workflow runs, step claims
// with generation fencing, checkpoints, blockers, idempotency receipts and
// the pending publication ledger.
//
// SQLite owns workflow progress only. All Git and filesystem reads happen
// before or after database transactions, never inside them. Feature claims
// carry a 15-minute lease renewed on every claim (the host is expected to
// heartbeat every five minutes while a run is active); stale workers are
// fenced by a monotonically increasing attempt generation.
package foreman

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/catalog"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/publication"
	"github.com/cfagiani/personal-software-factory/internal/runstore"
	"github.com/cfagiani/personal-software-factory/workflows"
)

// Foreman answers run lifecycle requests for one clone. Linked worktrees
// share the state database, so a run started in one worktree is visible
// from another.
type Foreman struct {
	repo *gitstore.Repo
	cat  *catalog.Catalog
	pub  *publication.Service
	log  func(msg, detail string)

	once     sync.Once
	store    *runstore.Store
	storeErr error
}

// New builds a Foreman for the resolved repository. The state database is
// opened lazily so read-only catalog sessions never create it.
func New(repo *gitstore.Repo, cat *catalog.Catalog, log func(msg, detail string)) *Foreman {
	if log == nil {
		log = func(string, string) {}
	}
	cfg := cat.Config()
	return &Foreman{repo: repo, cat: cat, pub: publication.New(repo, cfg), log: log}
}

// Store opens (once) the shared state database.
func (f *Foreman) Store() (*runstore.Store, error) {
	f.once.Do(func() {
		f.store, f.storeErr = runstore.Open(f.repo.StateDBPath())
	})
	return f.store, f.storeErr
}

// Close releases the state database handle when it was opened.
func (f *Foreman) Close() error {
	if f.store == nil {
		return nil
	}
	return f.store.Close()
}

const (
	// defaultRunLimit bounds unfiltered run searches.
	defaultRunLimit = 50
	// maxRunLimit caps run searches.
	maxRunLimit = 200
)

// errReceiptRace signals that a concurrent transaction won the receipt
// insert; the mutation must retry so it observes the winner's result.
var errReceiptRace = errors.New("receipt insert raced")

// StartRun starts (or idempotently resumes) one workflow run. The run pins
// the shipped workflow definition and digest, the canonical base commit
// and, for every named feature, its current spec revision. Feature claims
// are acquired together in stable ID order.
func (f *Foreman) StartRun(ctx context.Context, in v1.StartRunInput) (v1.StartRunOutput, error) {
	if strings.TrimSpace(in.WorkflowKey) == "" {
		return v1.StartRunOutput{}, v1.NewError(v1.CodeInvalidRequest, "workflow_key is required")
	}
	if strings.TrimSpace(in.RequestID) == "" {
		return v1.StartRunOutput{}, v1.NewError(v1.CodeInvalidRequest, "request_id is required")
	}
	cfg := f.cat.Config()
	if cfg == nil {
		return v1.StartRunOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"project is not configured; commit factory/project.yaml first")
	}
	if in.ProjectID != "" && in.ProjectID != cfg.ProjectID {
		return v1.StartRunOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"project_id %q does not match the configured project %q", in.ProjectID, cfg.ProjectID)
	}

	def, raw, err := workflows.Load(in.WorkflowKey, in.WorkflowVersion)
	if err != nil {
		return v1.StartRunOutput{}, v1.NewError(v1.CodeInvalidRequest, "%s", err)
	}
	digest := workflows.Digest(raw)

	// Resolve the canonical base and pin feature revisions outside the
	// database transaction: catalog reads go through Git.
	baseSHA, err := f.repo.ResolveCommit(ctx, cfg.CanonicalBranch)
	if err != nil {
		return v1.StartRunOutput{}, err
	}
	snapshot, err := f.cat.Load(ctx, v1.ViewCanonical)
	if err != nil {
		return v1.StartRunOutput{}, err
	}
	featureIDs := normalizeIDs(in.FeatureIDs)
	pinned := map[string]int{}
	var runFeatures []runstore.RunFeature
	var manifest []runstore.ManifestItem
	for _, id := range featureIDs {
		rec := snapshot.FeatureByID(id)
		if rec == nil {
			return v1.StartRunOutput{}, v1.NewError(v1.CodeNotFound,
				"feature %s does not exist in the catalog at %s", id, shortSHA(baseSHA))
		}
		pinned[id] = rec.SpecRevision
		runFeatures = append(runFeatures, runstore.RunFeature{FeatureID: id, SpecRevision: rec.SpecRevision})
		manifest = append(manifest, runstore.ManifestItem{
			Kind: "feature", RefID: id, Revision: rec.SpecRevision,
			Digest: snapshot.FileDigest(rec.Path),
		})
		for _, comp := range rec.Components {
			compDigest := ""
			if art := snapshot.ArtifactByID(comp); art != nil {
				compDigest = snapshot.FileDigest(art.Path)
			}
			manifest = append(manifest, runstore.ManifestItem{Kind: "component", RefID: comp, Digest: compDigest})
		}
	}

	worktree := in.Worktree
	if worktree == "" {
		worktree = f.repo.WorktreeRoot
	}
	worktree = filepath.Clean(worktree)

	// The worktree is the launch context, not request content: the same
	// request ID from a different worktree reuses the run rather than
	// conflicting, so the hash deliberately excludes it.
	hash := payloadHash(startPayload{
		WorkflowKey:    in.WorkflowKey,
		WorkflowVer:    in.WorkflowVersion,
		ProjectID:      in.ProjectID,
		FeatureIDs:     featureIDs,
		NewRequest:     in.NewRequest,
		WorkflowDigest: digest,
	})

	var out v1.StartRunOutput
	err = mutate(f, ctx, in.RequestID, hash, &out, func(tx *runstore.Tx) error {
		runID := uuid.NewString()
		now := v1.NowUTC()
		leaseExpiry := v1.FormatUTC(time.Now().UTC().Add(runstore.ClaimLease))

		firstStep := ""
		if len(def.Steps) > 0 {
			firstStep = def.Steps[0].ID
		}
		run := runstore.Run{
			ID: runID, ProjectID: cfg.ProjectID,
			WorkflowKey: def.Key, Version: def.Version, Digest: digest,
			Status: string(v1.RunActive), CurrentStep: firstStep,
			Worktree: worktree, BaseRef: cfg.CanonicalBranch, BaseSHA: baseSHA,
			CreatedAt: now, UpdatedAt: now,
		}
		if err := tx.InsertRun(run, runFeatures, manifest); err != nil {
			return err
		}
		if err := tx.LogEvent(runID, "run_started", def.Key+"@"+fmt.Sprint(def.Version)); err != nil {
			return err
		}

		// Acquire claims together in stable ID order. A failure rolls the
		// whole transaction back, so no partial run survives.
		for _, feat := range runFeatures {
			if err := f.acquireClaim(tx, feat.FeatureID, runID, worktree, leaseExpiry, now); err != nil {
				return err
			}
		}

		result := v1.StartRunOutput{
			RunID:           runID,
			WorkflowKey:     def.Key,
			WorkflowVersion: def.Version,
			WorkflowDigest:  digest,
			ProjectID:       cfg.ProjectID,
			FeatureIDs:      featureIDs,
			PinnedRevisions: pinned,
			Status:          v1.RunActive,
			CurrentStep:     assignment(def, run.CurrentStep, 0, leaseExpiry),
			Blockers:        []v1.Blocker{},
		}
		return storeResult(tx, in.RequestID, runID, hash, &out, result)
	})
	if err != nil {
		return v1.StartRunOutput{}, err
	}
	return out, nil
}

// acquireClaim takes ownership of one feature claim. Expired or orphaned
// claims are taken over; live claims of another active run block with
// BLOCKED_BY_RUN.
func (f *Foreman) acquireClaim(tx *runstore.Tx, featureID, runID, worktree, leaseExpiry, now string) error {
	existing, err := tx.GetClaim(featureID)
	if err != nil {
		if !errors.Is(err, runstore.ErrNotFound) {
			return err
		}
		err = tx.InsertClaim(runstore.Claim{
			FeatureID: featureID, RunID: runID, Generation: 1,
			LeaseExpires: leaseExpiry, HeartbeatAt: now, Worktree: worktree,
		})
		if err != nil && isUniqueViolation(err) {
			return v1.NewError(v1.CodeBlockedByRun,
				"feature %s was claimed concurrently", featureID).
				WithDetails(map[string]any{"feature_id": featureID})
		}
		return err
	}
	if existing.RunID == runID {
		return nil
	}
	ownerActive := false
	if owner, oerr := tx.GetRun(existing.RunID); oerr == nil {
		ownerActive = owner.Status == string(v1.RunActive) || owner.Status == string(v1.RunPaused)
	}
	expired := false
	if exp, perr := time.Parse(time.RFC3339Nano, existing.LeaseExpires); perr == nil {
		expired = time.Now().UTC().After(exp)
	}
	if ownerActive && !expired {
		return v1.NewError(v1.CodeBlockedByRun,
			"feature %s is claimed by active run %s", featureID, existing.RunID).
			WithDetails(map[string]any{
				"feature_id":      featureID,
				"blocking_run_id": existing.RunID,
				"lease_expires":   existing.LeaseExpires,
			})
	}
	return tx.TakeoverClaim(featureID, runID, worktree, 1, leaseExpiry, now)
}

type startPayload struct {
	WorkflowKey    string   `json:"workflow_key"`
	WorkflowVer    int      `json:"workflow_version"`
	ProjectID      string   `json:"project_id"`
	FeatureIDs     []string `json:"feature_ids"`
	NewRequest     string   `json:"new_request"`
	WorkflowDigest string   `json:"workflow_digest"`
}

// ClaimStep claims (or renews) the current step of a run. A generation of
// 0 claims afresh, superseding any live attempt; a positive generation
// renews the matching live attempt and fails with STALE_CLAIM when that
// attempt no longer exists.
func (f *Foreman) ClaimStep(ctx context.Context, in v1.ClaimStepInput) (v1.ClaimStepOutput, error) {
	if strings.TrimSpace(in.RunID) == "" || strings.TrimSpace(in.RequestID) == "" {
		return v1.ClaimStepOutput{}, v1.NewError(v1.CodeInvalidRequest, "run_id and request_id are required")
	}
	hash := payloadHash(in)

	var out v1.ClaimStepOutput
	err := mutate(f, ctx, in.RequestID, hash, &out, func(tx *runstore.Tx) error {
		run, def, err := f.loadActiveRun(tx, in.RunID)
		if err != nil {
			return err
		}
		step := def.Step(in.StepID)
		if step == nil {
			return v1.NewError(v1.CodeNotFound, "workflow %s has no step %q", run.WorkflowKey, in.StepID)
		}
		if run.CurrentStep != step.ID {
			return v1.NewError(v1.CodeInvalidRequest,
				"step %q is not the current step of run %s (%q)", step.ID, run.ID, run.CurrentStep)
		}

		now := v1.NowUTC()
		leaseExpiry := v1.FormatUTC(time.Now().UTC().Add(runstore.ClaimLease))
		generation := in.Generation
		var attemptID string
		if in.Generation > 0 {
			live, aerr := tx.LiveAttempt(run.ID, step.ID)
			if aerr != nil {
				if errors.Is(aerr, runstore.ErrNotFound) {
					return v1.NewError(v1.CodeStaleClaim,
						"claim generation %d is stale for step %q of run %s; claim afresh with generation 0",
						in.Generation, step.ID, run.ID)
				}
				return aerr
			}
			if live.Generation != in.Generation {
				return v1.NewError(v1.CodeStaleClaim,
					"claim generation %d is stale for step %q (live generation %d); claim afresh with generation 0",
					in.Generation, step.ID, live.Generation)
			}
			attemptID = live.ID
		} else {
			next, err := tx.NextAttemptGeneration(run.ID, step.ID)
			if err != nil {
				return err
			}
			if _, err := tx.EndLiveAttempts(run.ID, step.ID); err != nil {
				return err
			}
			attemptID = uuid.NewString()
			if err := tx.InsertAttempt(runstore.Attempt{
				ID: attemptID, RunID: run.ID, StepID: step.ID,
				Generation: next, StartedAt: now,
			}); err != nil {
				return err
			}
			generation = next
		}

		// Renew the run's feature claim leases (heartbeat).
		if err := tx.HeartbeatClaims(run.ID, leaseExpiry); err != nil {
			return err
		}
		claims, err := tx.ClaimsForRun(run.ID)
		if err != nil {
			return err
		}
		featureClaims := make([]string, 0, len(claims))
		for _, c := range claims {
			featureClaims = append(featureClaims, c.FeatureID)
		}

		result := v1.ClaimStepOutput{
			RunID: run.ID, StepID: step.ID, Generation: generation,
			AttemptID: attemptID, LeaseExpiresAt: leaseExpiry,
			FeatureClaims: featureClaims,
		}
		return storeResult(tx, in.RequestID, run.ID, hash, &out, result)
	})
	if err != nil {
		return v1.ClaimStepOutput{}, err
	}
	return out, nil
}

// SaveCheckpoint records recoverable run state and registers temporary run
// files (plans, notes) by path and digest.
func (f *Foreman) SaveCheckpoint(ctx context.Context, in v1.SaveCheckpointInput) (v1.SaveCheckpointOutput, error) {
	if strings.TrimSpace(in.RunID) == "" || strings.TrimSpace(in.RequestID) == "" {
		return v1.SaveCheckpointOutput{}, v1.NewError(v1.CodeInvalidRequest, "run_id and request_id are required")
	}
	hash := payloadHash(in)

	// Digest temporary files outside the transaction (filesystem reads).
	type fileEntry struct{ ref runstore.FileRef }
	var entries []fileEntry
	runsDir := filepath.Clean(f.repo.RunsDir())
	for _, file := range in.Files {
		abs, aerr := filepath.Abs(file.Path)
		if aerr != nil {
			return v1.SaveCheckpointOutput{}, v1.NewError(v1.CodeInvalidRequest,
				"invalid file path %q: %v", file.Path, aerr)
		}
		if !strings.HasPrefix(abs, runsDir+string(os.PathSeparator)) {
			return v1.SaveCheckpointOutput{}, v1.NewError(v1.CodeInvalidRequest,
				"checkpoint file %q must live under %s", file.Path, runsDir)
		}
		data, rerr := os.ReadFile(abs)
		if rerr != nil {
			return v1.SaveCheckpointOutput{}, v1.NewError(v1.CodeInvalidRequest,
				"checkpoint file %q is not readable: %v", file.Path, rerr)
		}
		sum := sha256.Sum256(data)
		entries = append(entries, fileEntry{ref: runstore.FileRef{
			Path: abs, Digest: hex.EncodeToString(sum[:]), Kind: file.Kind,
		}})
	}

	var out v1.SaveCheckpointOutput
	err := mutate(f, ctx, in.RequestID, hash, &out, func(tx *runstore.Tx) error {
		run, def, err := f.loadActiveRun(tx, in.RunID)
		if err != nil {
			return err
		}
		if err := f.fenceGeneration(tx, run, in.Generation); err != nil {
			return err
		}
		now := v1.NowUTC()
		cp := runstore.Checkpoint{
			RunID: run.ID, Generation: in.Generation,
			Remote: in.Remote, Branch: in.Branch, BaseSHA: in.BaseSHA, WorkingSHA: in.WorkingSHA,
			Dirty: in.Dirty, LastAcceptedInputs: marshalOrEmpty(in.LastAcceptedInputs),
			TestProgress: marshalOrEmpty(in.TestProgress), NextAction: in.NextAction, SavedAt: now,
		}
		if err := tx.UpsertCheckpoint(cp); err != nil {
			return err
		}
		for _, e := range entries {
			ref := e.ref
			ref.RunID = run.ID
			if err := tx.AddFileRef(ref); err != nil {
				return err
			}
		}
		if err := tx.UpdateRunProgress(run.ID, run.Status, run.CurrentStep, ""); err != nil {
			return err
		}

		result := v1.SaveCheckpointOutput{
			RunID: run.ID, Generation: in.Generation, SavedAt: now,
			NextStep: assignment(def, run.CurrentStep, in.Generation, ""),
		}
		return storeResult(tx, in.RequestID, run.ID, hash, &out, result)
	})
	if err != nil {
		return v1.SaveCheckpointOutput{}, err
	}
	return out, nil
}

// SubmitResult completes the current step or pauses the run with a blocker.
// Required outputs are validated against the pinned workflow definition; a
// result can never skip them.
func (f *Foreman) SubmitResult(ctx context.Context, in v1.SubmitResultInput) (v1.SubmitResultOutput, error) {
	if strings.TrimSpace(in.RunID) == "" || strings.TrimSpace(in.StepID) == "" ||
		strings.TrimSpace(in.RequestID) == "" {
		return v1.SubmitResultOutput{}, v1.NewError(v1.CodeInvalidRequest, "run_id, step_id and request_id are required")
	}
	hash := payloadHash(in)

	// The generation fence, the required outputs and the workflow's
	// semantic checks run before the write transaction: they read the
	// catalog, Git objects and run files, which must never happen inside a
	// SQLite transaction.
	if err := f.submitPreflight(ctx, in); err != nil {
		return v1.SubmitResultOutput{}, err
	}

	var out v1.SubmitResultOutput
	err := mutate(f, ctx, in.RequestID, hash, &out, func(tx *runstore.Tx) error {
		run, def, err := f.loadActiveRun(tx, in.RunID)
		if err != nil {
			return err
		}
		step := def.Step(in.StepID)
		if step == nil {
			return v1.NewError(v1.CodeNotFound, "workflow %s has no step %q", run.WorkflowKey, in.StepID)
		}
		if run.CurrentStep != step.ID {
			return v1.NewError(v1.CodeInvalidRequest,
				"step %q is not the current step of run %s (%q)", step.ID, run.ID, run.CurrentStep)
		}
		if err := f.fenceGeneration(tx, run, in.Generation); err != nil {
			return err
		}

		// Validate required outputs before any side effect. A blocked
		// submission carries no meaningful outputs, so the step's outputs
		// are not demanded while it pauses.
		if in.Blocker == nil {
			var missing []string
			for _, name := range step.RequiredOutputs {
				if value, ok := in.Outputs[name]; !ok || value == nil || value == "" {
					missing = append(missing, name)
				}
			}
			if len(missing) > 0 {
				return v1.NewError(v1.CodeInvalidRequest,
					"step %q is missing required outputs: %s", step.ID, strings.Join(missing, ", ")).
					WithDetails(map[string]any{"missing_outputs": missing})
			}
		}

		now := v1.NowUTC()
		live, err := tx.LiveAttempt(run.ID, step.ID)
		if err != nil {
			return err
		}

		result := v1.SubmitResultOutput{RunID: run.ID, StepCompleted: step.ID}
		if in.Blocker != nil {
			if !validBlockerKind(in.Blocker.Kind) || strings.TrimSpace(in.Blocker.Message) == "" {
				return v1.NewError(v1.CodeInvalidRequest, "blocker needs a valid kind and a message")
			}
			blocker := runstore.Blocker{
				ID: uuid.NewString(), RunID: run.ID, Kind: string(in.Blocker.Kind),
				Message: strings.TrimSpace(in.Blocker.Message), Status: "open", CreatedAt: now,
			}
			if err := tx.InsertBlocker(blocker); err != nil {
				return err
			}
			if err := tx.EndAttempt(live.ID, `{"blocked":true}`); err != nil {
				return err
			}
			if err := tx.UpdateRunProgress(run.ID, string(v1.RunPaused), run.CurrentStep, ""); err != nil {
				return err
			}
			if err := tx.LogEvent(run.ID, "step_blocked", step.ID+": "+blocker.Message); err != nil {
				return err
			}
			result.RunStatus = v1.RunPaused
			result.Blockers, err = blockersFor(tx, run.ID)
			if err != nil {
				return err
			}
			return storeResult(tx, in.RequestID, run.ID, hash, &out, result)
		}

		summary, _ := json.Marshal(map[string]any{"outputs": in.Outputs, "code_refs": in.CodeRefs})
		if err := tx.EndAttempt(live.ID, string(summary)); err != nil {
			return err
		}

		nextIdx := def.Index(step.ID) + 1
		if nextIdx >= len(def.Steps) {
			// The whole workflow finished: release claims. Temporary run
			// file cleanup happens after the transaction commits.
			if err := tx.ReleaseClaims(run.ID); err != nil {
				return err
			}
			if err := tx.UpdateRunProgress(run.ID, string(v1.RunCompleted), "", now); err != nil {
				return err
			}
			if err := tx.LogEvent(run.ID, "run_completed", run.WorkflowKey+"@"+fmt.Sprint(run.Version)); err != nil {
				return err
			}
			result.RunStatus = v1.RunCompleted
		} else {
			next := def.Steps[nextIdx]
			if err := tx.UpdateRunProgress(run.ID, string(v1.RunActive), next.ID, ""); err != nil {
				return err
			}
			if err := tx.LogEvent(run.ID, "step_completed", step.ID+" → "+next.ID); err != nil {
				return err
			}
			result.RunStatus = v1.RunActive
			result.NextStep = assignment(def, next.ID, 0, "")
		}
		result.Blockers, err = blockersFor(tx, run.ID)
		if err != nil {
			return err
		}
		return storeResult(tx, in.RequestID, run.ID, hash, &out, result)
	})
	if err != nil {
		return v1.SubmitResultOutput{}, err
	}
	if out.RunStatus == v1.RunCompleted {
		f.cleanupRunDir(out.RunID)
	}
	return out, nil
}

// ResolveBlocker clears one blocker. When the last blocker is resolved and
// the run was paused, the run resumes at its current step.
func (f *Foreman) ResolveBlocker(ctx context.Context, in v1.ResolveBlockerInput) (v1.ResolveBlockerOutput, error) {
	if strings.TrimSpace(in.RunID) == "" || strings.TrimSpace(in.BlockerID) == "" ||
		strings.TrimSpace(in.RequestID) == "" {
		return v1.ResolveBlockerOutput{}, v1.NewError(v1.CodeInvalidRequest, "run_id, blocker_id and request_id are required")
	}
	hash := payloadHash(in)

	var out v1.ResolveBlockerOutput
	err := mutate(f, ctx, in.RequestID, hash, &out, func(tx *runstore.Tx) error {
		run, def, err := f.loadAnyRun(tx, in.RunID)
		if err != nil {
			return err
		}
		blocker, err := tx.GetBlocker(in.BlockerID)
		if err != nil {
			if errors.Is(err, runstore.ErrNotFound) {
				return v1.NewError(v1.CodeNotFound, "blocker %s does not exist", in.BlockerID)
			}
			return err
		}
		if blocker.RunID != run.ID {
			return v1.NewError(v1.CodeNotFound, "blocker %s does not belong to run %s", in.BlockerID, run.ID)
		}
		if blocker.Status != "open" {
			return v1.NewError(v1.CodeInvalidRequest, "blocker %s is already resolved", in.BlockerID)
		}
		if err := tx.ResolveBlockerRow(in.BlockerID, strings.TrimSpace(in.Resolution)); err != nil {
			return err
		}
		if err := tx.LogEvent(run.ID, "blocker_resolved", in.BlockerID+": "+blocker.Message); err != nil {
			return err
		}

		status := run.Status
		if run.Status == string(v1.RunPaused) {
			open, oerr := tx.OpenBlockers(run.ID)
			if oerr != nil {
				return oerr
			}
			if len(open) == 0 {
				status = string(v1.RunActive)
				if err := tx.UpdateRunProgress(run.ID, status, run.CurrentStep, ""); err != nil {
					return err
				}
			}
		}

		result := v1.ResolveBlockerOutput{RunID: run.ID, RunStatus: v1.RunStatus(status)}
		if status == string(v1.RunActive) {
			result.CurrentStep = assignment(def, run.CurrentStep, 0, "")
		}
		result.Blockers, err = blockersFor(tx, run.ID)
		if err != nil {
			return err
		}
		return storeResult(tx, in.RequestID, run.ID, hash, &out, result)
	})
	if err != nil {
		return v1.ResolveBlockerOutput{}, err
	}
	return out, nil
}

// FindRuns searches runs by feature, component, worktree and status. The
// default returns active and paused runs.
func (f *Foreman) FindRuns(ctx context.Context, in v1.FindRunsInput) (v1.FindRunsOutput, error) {
	store, err := f.Store()
	if err != nil {
		return v1.FindRunsOutput{}, err
	}
	statuses := []string{string(v1.RunActive), string(v1.RunPaused)}
	if in.Status != "" {
		switch v1.RunStatus(in.Status) {
		case v1.RunActive, v1.RunPaused, v1.RunCompleted, v1.RunCancelled:
			statuses = []string{string(in.Status)}
		case "any":
			// "any" disables the status filter: every run is listed.
			statuses = nil
		default:
			return v1.FindRunsOutput{}, v1.NewError(v1.CodeInvalidRequest, "unknown run status %q", in.Status)
		}
	}
	limit := in.Limit
	if limit <= 0 {
		limit = defaultRunLimit
	}
	if limit > maxRunLimit {
		limit = maxRunLimit
	}

	var out v1.FindRunsOutput
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		// filepath.Clean("") is ".", so only clean a non-empty worktree.
		worktree := in.Worktree
		if worktree != "" {
			worktree = filepath.Clean(worktree)
		}
		filter := runstore.RunFilter{
			FeatureID: in.FeatureID, Worktree: worktree,
			Statuses: statuses, Limit: limit,
		}
		runs, err := tx.ListRuns(filter)
		if err != nil {
			return err
		}
		if in.Component != "" {
			ids, err := tx.RunsByComponent(in.Component)
			if err != nil {
				return err
			}
			set := map[string]bool{}
			for _, id := range ids {
				set[id] = true
			}
			filtered := runs[:0:0]
			for _, r := range runs {
				if set[r.ID] {
					filtered = append(filtered, r)
				}
			}
			runs = filtered
		}
		out.Runs = make([]v1.RunSummary, 0, len(runs))
		for _, r := range runs {
			features, err := tx.RunFeatures(r.ID)
			if err != nil {
				return err
			}
			blockers, err := tx.OpenBlockers(r.ID)
			if err != nil {
				return err
			}
			ids := make([]string, 0, len(features))
			for _, feat := range features {
				ids = append(ids, feat.FeatureID)
			}
			out.Runs = append(out.Runs, v1.RunSummary{
				RunID: r.ID, WorkflowKey: r.WorkflowKey, WorkflowVersion: r.Version,
				ProjectID: r.ProjectID, Status: v1.RunStatus(r.Status),
				CurrentStep: r.CurrentStep, Worktree: r.Worktree,
				FeatureIDs: ids, BlockerCount: len(blockers),
				CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
			})
		}
		return nil
	})
	if err != nil {
		return v1.FindRunsOutput{}, err
	}
	return out, nil
}

// GetRun returns the full view of one run: pinned revisions, every step's
// state, the checkpoint, all blockers and the outstanding writes.
func (f *Foreman) GetRun(ctx context.Context, in v1.GetRunInput) (v1.GetRunOutput, error) {
	if strings.TrimSpace(in.RunID) == "" {
		return v1.GetRunOutput{}, v1.NewError(v1.CodeInvalidRequest, "run_id is required")
	}
	store, err := f.Store()
	if err != nil {
		return v1.GetRunOutput{}, err
	}
	var out v1.GetRunOutput
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		run, err := tx.GetRun(in.RunID)
		if err != nil {
			if errors.Is(err, runstore.ErrNotFound) {
				return v1.NewError(v1.CodeNotFound, "run %s does not exist", in.RunID)
			}
			return err
		}
		def, _, derr := workflows.Load(run.WorkflowKey, run.Version)
		if derr != nil {
			return v1.NewError(v1.CodeInternal, "workflow %s is no longer shipped: %v", run.WorkflowKey, derr)
		}
		features, err := tx.RunFeatures(run.ID)
		if err != nil {
			return err
		}
		pinned := map[string]int{}
		ids := make([]string, 0, len(features))
		for _, feat := range features {
			pinned[feat.FeatureID] = feat.SpecRevision
			ids = append(ids, feat.FeatureID)
		}
		completed, err := tx.CompletedSteps(run.ID)
		if err != nil {
			return err
		}
		generations, err := tx.StepGenerations(run.ID)
		if err != nil {
			return err
		}
		steps := make([]v1.StepState, 0, len(def.Steps))
		for _, s := range def.Steps {
			state := v1.StepState{StepID: s.ID, Title: s.Title, Status: "pending"}
			if ended, done := completed[s.ID]; done {
				state.Status = "done"
				state.CompletedAt = ended
			}
			if s.ID == run.CurrentStep && run.Status != string(v1.RunCompleted) {
				state.Status = "current"
				state.Generation = generations[s.ID]
			}
			steps = append(steps, state)
		}

		out = v1.GetRunOutput{
			RunID: run.ID, WorkflowKey: run.WorkflowKey, WorkflowVersion: run.Version,
			WorkflowDigest: run.Digest, ProjectID: run.ProjectID,
			Status: v1.RunStatus(run.Status), CurrentStep: run.CurrentStep,
			Worktree: run.Worktree, FeatureIDs: ids, PinnedRevisions: pinned,
			Steps: steps, CreatedAt: run.CreatedAt, UpdatedAt: run.UpdatedAt,
			Blockers: []v1.Blocker{}, PendingWrites: []v1.PendingWrite{},
		}
		if cp, cerr := tx.GetCheckpoint(run.ID); cerr == nil {
			out.Checkpoint = &v1.CheckpointState{
				Generation:         cp.Generation,
				Remote:             cp.Remote,
				Branch:             cp.Branch,
				BaseSHA:            cp.BaseSHA,
				WorkingSHA:         cp.WorkingSHA,
				Dirty:              cp.Dirty,
				LastAcceptedInputs: unmarshalOrEmpty(cp.LastAcceptedInputs),
				TestProgress:       unmarshalStringMap(cp.TestProgress),
				NextAction:         cp.NextAction,
				SavedAt:            cp.SavedAt,
			}
		} else if !errors.Is(cerr, runstore.ErrNotFound) {
			return cerr
		}
		blockers, err := tx.AllBlockers(run.ID)
		if err != nil {
			return err
		}
		for _, b := range blockers {
			out.Blockers = append(out.Blockers, blockerFor(b))
		}
		writes, err := tx.ListPendingWrites(run.ID, "", true)
		if err != nil {
			return err
		}
		for _, w := range writes {
			out.PendingWrites = append(out.PendingWrites, pendingWriteFor(w))
		}
		return nil
	})
	if err != nil {
		return v1.GetRunOutput{}, err
	}
	return out, nil
}

// ListPendingWrites lists outstanding publication ledger entries.
func (f *Foreman) ListPendingWrites(ctx context.Context, in v1.ListPendingWritesInput) (v1.ListPendingWritesOutput, error) {
	store, err := f.Store()
	if err != nil {
		return v1.ListPendingWritesOutput{}, err
	}
	var out v1.ListPendingWritesOutput
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		writes, err := tx.ListPendingWrites(in.RunID, in.ProjectID, in.IncludeAcknowledged)
		if err != nil {
			return err
		}
		out.Writes = make([]v1.PendingWrite, 0, len(writes))
		for _, w := range writes {
			out.Writes = append(out.Writes, pendingWriteFor(w))
		}
		return nil
	})
	if err != nil {
		return v1.ListPendingWritesOutput{}, err
	}
	return out, nil
}

// RecordPendingWrite adds a publication ledger entry. Publication services
// (and tests) call it after preparing a proposal commit; acknowledgment
// reconciles the entry against the canonical branch.
func (f *Foreman) RecordPendingWrite(ctx context.Context, runID, projectID, kind, proposalRef string,
	paths []string, expectedDigests map[string]string) (string, error) {
	if strings.TrimSpace(proposalRef) == "" {
		return "", v1.NewError(v1.CodeInvalidRequest, "proposal_ref is required")
	}
	store, err := f.Store()
	if err != nil {
		return "", err
	}
	opID := uuid.NewString()
	pathsJSON, _ := json.Marshal(paths)
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		return tx.InsertPendingWrite(runstore.PendingWrite{
			ID: opID, RunID: runID, ProjectID: projectID, Kind: kind,
			ProposalRef: proposalRef, Paths: string(pathsJSON),
			ExpectedDigests: marshalOrEmpty(expectedDigests), Status: "pending",
			CreatedAt: v1.NowUTC(),
		})
	})
	if err != nil {
		return "", err
	}
	return opID, nil
}

// AckWrite acknowledges one publication operation after Git confirms it on
// the canonical branch. When the confirmation is not visible yet, the call
// fails with PUBLICATION_PENDING and the entry stays pending for a later
// resume.
func (f *Foreman) AckWrite(ctx context.Context, in v1.AckWriteInput) (v1.AckWriteOutput, error) {
	if strings.TrimSpace(in.OperationID) == "" || strings.TrimSpace(in.RequestID) == "" {
		return v1.AckWriteOutput{}, v1.NewError(v1.CodeInvalidRequest, "operation_id and request_id are required")
	}

	// Reconcile against Git outside the database transaction.
	cfg := f.cat.Config()
	confirmCommit := ""
	if cfg != nil {
		if out, gerr := f.repo.GitOutput(ctx, "log", "--format=%H",
			"--grep="+in.OperationID, cfg.CanonicalBranch); gerr == nil {
			confirmCommit = strings.TrimSpace(strings.Split(out, "\n")[0])
		}
	}

	// Re-pin preparation: a run-linked acknowledgment can carry a new spec
	// revision of one of the run's own features (most commonly the fully-
	// specified revision its own define step published). The canonical
	// snapshot is loaded before the transaction so no Git or catalog read
	// holds the database open; the pin updates run inside it. A failed
	// snapshot load skips the re-pin without failing the acknowledgment.
	var snapshot *catalog.CatalogSnapshot
	if cfg != nil && confirmCommit != "" {
		if pre, perr := f.readPendingWrite(ctx, in.OperationID); perr == nil &&
			pre.RunID != "" && pre.Status != "acknowledged" {
			if snap, lerr := f.cat.Load(ctx, v1.ViewCanonical); lerr == nil {
				snapshot = snap
			} else {
				f.log("re-pin skipped: catalog load failed", lerr.Error())
			}
		}
	}

	hash := payloadHash(in)
	var out v1.AckWriteOutput
	proposalRef := ""
	runID := ""
	err := mutate(f, ctx, in.RequestID, hash, &out, func(tx *runstore.Tx) error {
		write, werr := tx.GetPendingWrite(in.OperationID)
		if werr != nil {
			if errors.Is(werr, runstore.ErrNotFound) {
				return v1.NewError(v1.CodeNotFound, "pending write %s does not exist", in.OperationID)
			}
			return werr
		}
		if write.Status == "acknowledged" {
			result := v1.AckWriteOutput{
				OperationID: write.ID, Status: write.Status, Reconciled: true,
				CanonicalCommit: confirmCommit, RequestReused: true,
			}
			out = result
			return nil
		}
		if confirmCommit == "" {
			return v1.NewError(v1.CodePublicationPending,
				"operation %s is not confirmed on the canonical branch yet", in.OperationID).
				WithDetails(map[string]any{
					"operation_id": in.OperationID,
					"proposal_ref": write.ProposalRef,
				})
		}
		if err := f.acknowledgeWrite(tx, write, snapshot); err != nil {
			return err
		}
		proposalRef = write.ProposalRef
		runID = write.RunID
		result := v1.AckWriteOutput{
			OperationID: write.ID, Status: "acknowledged", Reconciled: true,
			CanonicalCommit: confirmCommit,
		}
		return storeResult(tx, in.RequestID, write.RunID, hash, &out, result)
	})
	if err != nil {
		return v1.AckWriteOutput{}, err
	}
	// The proposal ref stays reachable until acknowledgment; after the
	// canonical branch carries the change it can be released.
	if proposalRef != "" {
		if changeSetID, ok := publication.ChangeSetIDFor(proposalRef); ok {
			if derr := f.pub.DropProposal(ctx, changeSetID); derr != nil {
				f.log("proposal cleanup failed", derr.Error())
			}
		}
	}
	// A finished run whose publications are all acknowledged no longer owes
	// its temporary files.
	if runID != "" {
		f.cleanupRunDirIfIdle(runID)
	}
	return out, nil
}

// acknowledgeWrite acks one pending ledger entry and, for a run-linked
// write, advances the run's feature pins to the canonical revisions the
// publication delivered and refreshes the run manifest in the same pass.
// Both ack_write and integrate_publication finish a publication through
// this reconciliation so the two paths never diverge. The snapshot may be
// nil when the catalog could not be loaded: the acknowledgment then
// proceeds without the re-pin.
func (f *Foreman) acknowledgeWrite(tx *runstore.Tx, write *runstore.PendingWrite,
	snapshot *catalog.CatalogSnapshot) error {
	if err := tx.AckPendingWrite(write.ID); err != nil {
		return err
	}
	if write.RunID != "" && snapshot != nil {
		if err := repinRunFeatures(tx, snapshot, write); err != nil {
			return err
		}
		// The manifest follows the canonical content in the same pass, so
		// later refreshes never report the acknowledged publication as
		// drift.
		if _, err := f.refreshManifest(tx, write.RunID, snapshot); err != nil {
			return err
		}
	}
	return nil
}

// repinRunFeatures advances a run's feature pins to the canonical revisions
// its own acknowledged publication just delivered. Only pins the run itself
// holds move, only for feature files that were part of the acknowledged
// change set, and only forward: a run never re-pins because of another
// publication, and the pin update is guarded forward-only in the store.
func repinRunFeatures(tx *runstore.Tx, snapshot *catalog.CatalogSnapshot,
	write *runstore.PendingWrite) error {
	var paths []string
	if err := json.Unmarshal([]byte(write.Paths), &paths); err != nil {
		return nil // the ledger carries no parsable paths; nothing to re-pin
	}
	feats, err := tx.RunFeatures(write.RunID)
	if err != nil {
		return err
	}
	pins := make(map[string]int, len(feats))
	for _, ft := range feats {
		pins[ft.FeatureID] = ft.SpecRevision
	}
	for _, p := range paths {
		id, ok := featureIDFromFeaturePath(p)
		if !ok {
			continue
		}
		pin, claimed := pins[id]
		if !claimed {
			continue
		}
		rec := snapshot.FeatureByID(id)
		if rec == nil || rec.SpecRevision <= pin {
			continue
		}
		if err := tx.UpdateRunFeaturePin(write.RunID, id, rec.SpecRevision); err != nil {
			return err
		}
		if err := tx.LogEvent(write.RunID, "repin",
			fmt.Sprintf("%s: %d -> %d", id, pin, rec.SpecRevision)); err != nil {
			return err
		}
	}
	return nil
}

// featureIDFromFeaturePath extracts the feature ID of a canonical feature
// file path (factory/features/<id>.md).
func featureIDFromFeaturePath(path string) (string, bool) {
	const prefix = "factory/features/"
	if !strings.HasPrefix(path, prefix) || !strings.HasSuffix(path, ".md") {
		return "", false
	}
	id := strings.TrimSuffix(strings.TrimPrefix(path, prefix), ".md")
	if id == "" || strings.Contains(id, "/") {
		return "", false
	}
	return id, true
}

// CancelRun cancels one active or paused run: the live attempt ends, every
// feature claim is released immediately and the run directory is cleaned up
// once no publication of the run is pending anymore. This is the escape
// hatch for an unrecoverable run — it never waits out the 15-minute claim
// lease. Cancelling a completed or cancelled run is refused; a repeated
// request replays from the receipt. The run is loaded without its workflow
// definition on purpose: cancelling must work even when the pinned
// definition no longer loads.
func (f *Foreman) CancelRun(ctx context.Context, in v1.CancelRunInput) (v1.CancelRunOutput, error) {
	runID := strings.TrimSpace(in.RunID)
	if runID == "" || strings.TrimSpace(in.RequestID) == "" {
		return v1.CancelRunOutput{}, v1.NewError(v1.CodeInvalidRequest, "run_id and request_id are required")
	}
	hash := payloadHash(in)
	var out v1.CancelRunOutput
	err := mutate(f, ctx, in.RequestID, hash, &out, func(tx *runstore.Tx) error {
		run, gerr := tx.GetRun(runID)
		if gerr != nil {
			if errors.Is(gerr, runstore.ErrNotFound) {
				return v1.NewError(v1.CodeNotFound, "run %s does not exist", runID)
			}
			return gerr
		}
		switch v1.RunStatus(run.Status) {
		case v1.RunCompleted, v1.RunCancelled:
			return v1.NewError(v1.CodeInvalidRequest, "run %s is %s", run.ID, run.Status)
		}
		if _, aerr := tx.EndLiveAttempts(run.ID, run.CurrentStep); aerr != nil {
			return aerr
		}
		claims, cerr := tx.ClaimsForRun(run.ID)
		if cerr != nil {
			return cerr
		}
		if err := tx.ReleaseClaims(run.ID); err != nil {
			return err
		}
		if err := tx.UpdateRunProgress(run.ID, string(v1.RunCancelled), run.CurrentStep, v1.NowUTC()); err != nil {
			return err
		}
		payload, _ := json.Marshal(map[string]any{"reason": strings.TrimSpace(in.Reason)})
		if err := tx.LogEvent(run.ID, "run_cancelled", string(payload)); err != nil {
			return err
		}
		result := v1.CancelRunOutput{
			RunID: run.ID, Status: string(v1.RunCancelled),
			ClaimsReleased: len(claims) > 0,
		}
		return storeResult(tx, in.RequestID, run.ID, hash, &out, result)
	})
	if err != nil {
		return v1.CancelRunOutput{}, err
	}
	f.cleanupRunDirIfIdle(runID)
	return out, nil
}

// mutate runs one idempotent mutation guarded by the request receipt. When
// the receipt already exists with the same payload hash, fn is skipped and
// the cached result is decoded into out with RequestReused set. A reused
// key with different content returns CONFLICT.
func mutate[T any](f *Foreman, ctx context.Context, requestID, hash string, out *T,
	fn func(tx *runstore.Tx) error) error {
	store, err := f.Store()
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		var cached string
		reused := false
		err := store.Transaction(ctx, func(tx *runstore.Tx) error {
			receipt, rerr := tx.GetReceipt(requestID)
			if rerr == nil {
				if receipt.PayloadHash != hash {
					return v1.NewError(v1.CodeConflict,
						"request_id %q was already used with different content", requestID)
				}
				cached, reused = receipt.Result, true
				return nil
			}
			if !errors.Is(rerr, runstore.ErrNotFound) {
				return rerr
			}
			return fn(tx)
		})
		if errors.Is(err, errReceiptRace) && attempt < 8 {
			// A concurrent identical request won; observe its receipt. The
			// winner's transaction commits in milliseconds, so a bounded
			// backoff absorbs contention without changing semantics.
			time.Sleep(time.Duration(10*(attempt+1)) * time.Millisecond)
			continue
		}
		if err != nil {
			return err
		}
		if reused {
			if uerr := json.Unmarshal([]byte(cached), out); uerr != nil {
				return uerr
			}
			markReused(out)
		}
		return nil
	}
}

// storeResult records a tool result into the caller's output slot and
// stores it as the receipt payload. A receipt primary-key collision means
// a concurrent identical request won, which the caller retries into the
// reuse path.
func storeResult[T any](tx *runstore.Tx, requestID, runID, hash string, out *T, result T) error {
	*out = result
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	err = tx.InsertReceipt(runstore.Receipt{
		RequestID: requestID, RunID: runID,
		PayloadHash: hash, Result: string(encoded), CreatedAt: v1.NowUTC(),
	})
	if err != nil && isUniqueViolation(err) {
		return errReceiptRace
	}
	return err
}

// markReused flags the RequestReused field of every output type.
func markReused(out any) {
	switch o := out.(type) {
	case *v1.StartRunOutput:
		o.RequestReused = true
	case *v1.ClaimStepOutput:
		o.RequestReused = true
	case *v1.SaveCheckpointOutput:
		o.RequestReused = true
	case *v1.SubmitResultOutput:
		o.RequestReused = true
	case *v1.ResolveBlockerOutput:
		o.RequestReused = true
	case *v1.AckWriteOutput:
		o.RequestReused = true
	case *v1.ProposeChangeOutput:
		o.RequestReused = true
	case *v1.ConfirmPublicationOutput:
		o.RequestReused = true
	case *v1.IntegratePublicationOutput:
		o.RequestReused = true
	case *v1.CancelRunOutput:
		o.RequestReused = true
	case *v1.AnalyzeImpactOutput:
		o.RequestReused = true
	case *v1.RecordImpactDispositionOutput:
		o.RequestReused = true
	case *v1.ClaimFeaturesOutput:
		o.RequestReused = true
	case *v1.ConfigureProjectOutput:
		o.RequestReused = true
	}
}

// loadActiveRun loads a run that may accept mutations, with its workflow.
func (f *Foreman) loadActiveRun(tx *runstore.Tx, runID string) (*runstore.Run, *workflows.Definition, error) {
	run, def, err := f.loadAnyRun(tx, runID)
	if err != nil {
		return nil, nil, err
	}
	switch v1.RunStatus(run.Status) {
	case v1.RunPaused:
		blockers, _ := tx.OpenBlockers(run.ID)
		messages := make([]string, 0, len(blockers))
		for _, b := range blockers {
			messages = append(messages, b.Message)
		}
		return nil, nil, v1.NewError(v1.CodeBlockedByRun,
			"run %s is paused by an open blocker: %s", run.ID, strings.Join(messages, "; ")).
			WithDetails(map[string]any{"run_id": run.ID, "blockers": messages})
	case v1.RunCompleted, v1.RunCancelled:
		return nil, nil, v1.NewError(v1.CodeInvalidRequest, "run %s is %s", run.ID, run.Status)
	}
	return run, def, nil
}

func (f *Foreman) loadAnyRun(tx *runstore.Tx, runID string) (*runstore.Run, *workflows.Definition, error) {
	run, err := tx.GetRun(runID)
	if err != nil {
		if errors.Is(err, runstore.ErrNotFound) {
			return nil, nil, v1.NewError(v1.CodeNotFound, "run %s does not exist", runID)
		}
		return nil, nil, err
	}
	def, raw, derr := workflows.Load(run.WorkflowKey, run.Version)
	if derr != nil {
		return nil, nil, v1.NewError(v1.CodeInternal,
			"workflow %s@%d pinned by run %s is no longer shipped: %v",
			run.WorkflowKey, run.Version, run.ID, derr)
	}
	if workflows.Digest(raw) != run.Digest {
		// The shipped definition changed underneath a pinned run; refuse to
		// mutate it rather than advance on a different definition.
		return nil, nil, v1.NewError(v1.CodeInternal,
			"workflow %s@%d definition changed; run %s pins a different digest",
			run.WorkflowKey, run.Version, run.ID)
	}
	return run, def, nil
}

// fenceGeneration verifies that the caller still holds the live attempt of
// the run's current step at the given generation.
func (f *Foreman) fenceGeneration(tx *runstore.Tx, run *runstore.Run, generation int64) error {
	live, err := tx.LiveAttempt(run.ID, run.CurrentStep)
	if err != nil {
		if errors.Is(err, runstore.ErrNotFound) {
			return v1.NewError(v1.CodeStaleClaim,
				"no live claim for step %q of run %s; claim the step again with claim_step "+
					"(generation 0 claims afresh and supersedes a stale claim)",
				run.CurrentStep, run.ID)
		}
		return err
	}
	if generation != live.Generation {
		return v1.NewError(v1.CodeStaleClaim,
			"generation %d is stale for step %q (live generation %d); claim the step again",
			generation, run.CurrentStep, live.Generation)
	}
	return nil
}

// cleanupRunDir removes temporary run files once the run finished and no
// pending publication references them.
func (f *Foreman) cleanupRunDir(runID string) {
	store, err := f.Store()
	if err != nil {
		return
	}
	_ = store.Transaction(context.Background(), func(tx *runstore.Tx) error {
		writes, err := tx.ListPendingWrites(runID, "", false)
		if err != nil {
			return err
		}
		if len(writes) > 0 {
			return nil // publication still owes an acknowledgment
		}
		_ = os.RemoveAll(f.repo.RunDir(runID))
		return nil
	})
}

// cleanupRunDirIfIdle removes the temporary files of a finished run once no
// publication of that run is pending anymore. Acknowledgments run it after
// the last pending write of a completed run is confirmed on the canonical
// branch.
func (f *Foreman) cleanupRunDirIfIdle(runID string) {
	store, err := f.Store()
	if err != nil {
		return
	}
	_ = store.Transaction(context.Background(), func(tx *runstore.Tx) error {
		run, rerr := tx.GetRun(runID)
		if rerr != nil {
			return rerr
		}
		if run.Status != string(v1.RunCompleted) && run.Status != string(v1.RunCancelled) {
			return nil
		}
		writes, werr := tx.ListPendingWrites(runID, "", false)
		if werr != nil {
			return werr
		}
		if len(writes) > 0 {
			return nil
		}
		_ = os.RemoveAll(f.repo.RunDir(runID))
		return nil
	})
}

func assignment(def *workflows.Definition, stepID string, generation int64, leaseExpiry string) *v1.StepAssignment {
	step := def.Step(stepID)
	if step == nil {
		return nil
	}
	return &v1.StepAssignment{
		StepID: step.ID, Title: step.Title, Instructions: step.Instructions,
		Generation: generation, LeaseExpiresAt: leaseExpiry,
	}
}

func blockersFor(tx *runstore.Tx, runID string) ([]v1.Blocker, error) {
	blockers, err := tx.OpenBlockers(runID)
	if err != nil {
		return nil, err
	}
	out := make([]v1.Blocker, 0, len(blockers))
	for _, b := range blockers {
		out = append(out, blockerFor(b))
	}
	return out, nil
}

func blockerFor(b runstore.Blocker) v1.Blocker {
	return v1.Blocker{
		ID: b.ID, Kind: v1.BlockerKind(b.Kind), Message: b.Message,
		Status: b.Status, Resolution: b.Resolution,
		CreatedAt: b.CreatedAt, ResolvedAt: b.ResolvedAt,
	}
}

func pendingWriteFor(w runstore.PendingWrite) v1.PendingWrite {
	out := v1.PendingWrite{
		OperationID: w.ID, RunID: w.RunID, ProjectID: w.ProjectID,
		Kind: w.Kind, ProposalRef: w.ProposalRef, ChangeDigest: w.ChangeDigest,
		Status: w.Status, CreatedAt: w.CreatedAt, AcknowledgedAt: w.AcknowledgedAt,
	}
	_ = json.Unmarshal([]byte(w.Paths), &out.Paths)
	if digests := unmarshalStringMap(w.ExpectedDigests); len(digests) > 0 {
		out.ExpectedDigests = digests
	}
	return out
}

func normalizeIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func validBlockerKind(kind v1.BlockerKind) bool {
	switch kind {
	case v1.BlockerQuestion, v1.BlockerConflict, v1.BlockerOwnership,
		v1.BlockerVerification, v1.BlockerPublication:
		return true
	}
	return false
}

func payloadHash(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func marshalOrEmpty(m any) string {
	switch v := m.(type) {
	case nil:
		return ""
	case map[string]any:
		if len(v) == 0 {
			return ""
		}
	case map[string]string:
		if len(v) == 0 {
			return ""
		}
	}
	data, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return string(data)
}

func unmarshalOrEmpty(s string) map[string]any {
	if s == "" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil
	}
	return m
}

func unmarshalStringMap(s string) map[string]string {
	if s == "" {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil
	}
	return m
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
