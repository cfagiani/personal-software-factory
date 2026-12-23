// Publication and impact tools live here: docs-only change set proposals
// with compare-and-swap publication, graph and lexical impact discovery
// with the run impact register, and the manifest refresh that keeps runs
// aligned with accepted canonical changes.
package foreman

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/google/uuid"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/catalog"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/impact"
	"github.com/cfagiani/personal-software-factory/internal/publication"
	"github.com/cfagiani/personal-software-factory/internal/runstore"
	"github.com/cfagiani/personal-software-factory/internal/validate"
)

// ProposeChange prepares a docs-only change set as a commit in the dedicated
// publication worktree, based on the canonical ref. Every record is checked
// against the current canonical content (compare-and-swap), and the ledger
// entry records the proposal ref, paths and expected digests under the
// caller's operation ID.
func (f *Foreman) ProposeChange(ctx context.Context, in v1.ProposeChangeInput) (v1.ProposeChangeOutput, error) {
	changeSetID := strings.TrimSpace(in.ChangeSetID)
	opID := strings.TrimSpace(in.OperationID)
	if changeSetID == "" || opID == "" || strings.TrimSpace(in.RequestID) == "" {
		return v1.ProposeChangeOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"change_set_id, operation_id and request_id are required")
	}
	cfg := f.cat.Config()
	if cfg == nil {
		return v1.ProposeChangeOutput{}, notConfiguredError()
	}
	if strings.TrimSpace(in.ExpectedBaseSHA) == "" {
		return v1.ProposeChangeOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"expected_base_sha is required; read the canonical commit before proposing")
	}
	if verr := publication.ValidateRecords(in.Records); verr != nil {
		return v1.ProposeChangeOutput{}, verr
	}

	// All Git and catalog work happens outside the database transaction.
	baseSHA, err := f.repo.ResolveCommit(ctx, cfg.CanonicalBranch)
	if err != nil {
		return v1.ProposeChangeOutput{}, err
	}
	if in.ExpectedBaseSHA != baseSHA {
		return v1.ProposeChangeOutput{}, v1.NewError(v1.CodeStaleSpec,
			"expected_base_sha %s is not the canonical head %s",
			shortSHA(in.ExpectedBaseSHA), shortSHA(baseSHA)).
			WithDetails(map[string]any{
				"expected_base": in.ExpectedBaseSHA,
				"current":       baseSHA,
				"ref":           cfg.CanonicalBranch,
			})
	}
	snapshot, err := f.cat.Load(ctx, v1.ViewCanonical)
	if err != nil {
		return v1.ProposeChangeOutput{}, err
	}
	if err := snapshot.Strict(); err != nil {
		return v1.ProposeChangeOutput{}, err
	}
	for _, rec := range in.Records {
		current := snapshot.FileDigest(rec.Path)
		switch {
		case rec.ExpectedDigest == "" && current != "":
			return v1.ProposeChangeOutput{}, v1.NewError(v1.CodeStaleSpec,
				"record %q already exists at %s; pass its digest as expected_digest to update it",
				rec.Path, shortSHA(baseSHA))
		case rec.ExpectedDigest != "" && current == "":
			return v1.ProposeChangeOutput{}, v1.NewError(v1.CodeStaleSpec,
				"record %q does not exist at canonical %s", rec.Path, shortSHA(baseSHA))
		case rec.ExpectedDigest != "" && current != rec.ExpectedDigest:
			return v1.ProposeChangeOutput{}, v1.NewError(v1.CodeStaleSpec,
				"record %q changed since expected_digest was read", rec.Path).
				WithDetails(map[string]any{
					"path":     rec.Path,
					"expected": rec.ExpectedDigest,
					"actual":   current,
				})
		}
	}

	if in.RunID != "" {
		if _, rerr := f.readRun(ctx, in.RunID); rerr != nil {
			return v1.ProposeChangeOutput{}, rerr
		}
	}

	kind := strings.TrimSpace(in.Kind)
	if kind == "" {
		kind = "docs"
	}
	hash := payloadHash(proposePayload{
		ChangeSetID: changeSetID,
		OperationID: opID,
		RunID:       in.RunID,
		Kind:        kind,
		BaseSHA:     in.ExpectedBaseSHA,
		Records:     in.Records,
	})

	// A retry of this very request is answered from the receipt; any other
	// request under a recorded operation ID conflicts. Both checks run
	// before Git is touched so a rejected proposal leaves no artifacts.
	var out v1.ProposeChangeOutput
	cached := false
	store, err := f.Store()
	if err != nil {
		return v1.ProposeChangeOutput{}, err
	}
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		receipt, rerr := tx.GetReceipt(in.RequestID)
		if rerr == nil {
			if receipt.PayloadHash != hash {
				return v1.NewError(v1.CodeConflict,
					"request_id %q was already used with different content", in.RequestID)
			}
			if uerr := json.Unmarshal([]byte(receipt.Result), &out); uerr != nil {
				return uerr
			}
			cached = true
			return nil
		}
		if !errors.Is(rerr, runstore.ErrNotFound) {
			return rerr
		}
		existing, gerr := tx.GetPendingWrite(opID)
		if gerr != nil {
			if errors.Is(gerr, runstore.ErrNotFound) {
				return nil
			}
			return gerr
		}
		cs, _ := publication.ChangeSetIDFor(existing.ProposalRef)
		return v1.NewError(v1.CodeConflict,
			"operation_id %s is already recorded for change set %s", opID, cs).
			WithDetails(map[string]any{"operation_id": opID, "change_set_id": cs})
	})
	if err != nil {
		return v1.ProposeChangeOutput{}, err
	}
	if cached {
		markReused(&out)
		return out, nil
	}

	// Staged records are read here, after the receipt check, so a replay
	// answers from the receipt even when the source file drifted since the
	// original proposal. The idempotency hash covers the request as sent:
	// the content_path string, never the resolved bytes.
	records, sources, rerr := f.resolveRecordContent(ctx, in.RunID, in.Records)
	if rerr != nil {
		return v1.ProposeChangeOutput{}, rerr
	}

	// Staged catalog records are parse-checked before any proposal artifact
	// exists: a malformed delivery or feature record on canonical would brick
	// every later catalog load, so the door rejects it here. Rejections leave
	// no proposal ref and no ledger entry behind.
	if verr := f.validateStagedRecords(ctx, snapshot, records); verr != nil {
		return v1.ProposeChangeOutput{}, verr
	}

	proposalSHA, digests, actions, err := f.pub.Prepare(ctx, changeSetID, opID, baseSHA, records)
	if err != nil {
		return v1.ProposeChangeOutput{}, err
	}

	paths := make([]string, 0, len(in.Records))
	for _, rec := range in.Records {
		paths = append(paths, rec.Path)
	}
	pathsJSON, _ := json.Marshal(paths)
	changeDigest := changeSetDigest(changeSetID, baseSHA, digests)

	err = mutate(f, ctx, in.RequestID, hash, &out, func(tx *runstore.Tx) error {
		if err := tx.InsertPendingWrite(runstore.PendingWrite{
			ID: opID, RunID: in.RunID, ProjectID: cfg.ProjectID, Kind: kind,
			ProposalRef:     publication.ProposalRefFor(changeSetID),
			Paths:           string(pathsJSON),
			ExpectedDigests: marshalOrEmpty(digests),
			ChangeDigest:    changeDigest,
			Status:          "pending",
			CreatedAt:       v1.NowUTC(),
		}); err != nil {
			if isUniqueViolation(err) {
				return v1.NewError(v1.CodeConflict, "operation_id %s is already recorded", opID)
			}
			return err
		}
		proposed := make([]v1.ProposedRecord, 0, len(records))
		for _, rec := range records {
			proposed = append(proposed, v1.ProposedRecord{
				Path: rec.Path, Action: actions[rec.Path], Digest: digests[rec.Path],
				SourcePath: sources[rec.Path],
			})
		}
		result := v1.ProposeChangeOutput{
			OperationID:    opID,
			ChangeSetID:    changeSetID,
			ProposalCommit: proposalSHA,
			ProposalRef:    publication.ProposalRefFor(changeSetID),
			ChangeDigest:   changeDigest,
			BaseSHA:        baseSHA,
			Records:        proposed,
			Status:         "proposed",
		}
		return storeResult(tx, in.RequestID, in.RunID, hash, &out, result)
	})
	if err != nil {
		return v1.ProposeChangeOutput{}, err
	}
	return out, nil
}

// ConfirmPublication publishes a proposed change set after the owner
// confirmed the exact change content. Local-only repositories publish by
// fast-forward merge or compare-and-swap ref update; a repository with a
// remote publishes a proposal branch and stays PUBLICATION_PENDING until
// the canonical branch carries the change. When the canonical branch
// already carries the operation — for example after a lost acknowledgment —
// the replay recognizes the accepted commit instead of publishing twice.
func (f *Foreman) ConfirmPublication(ctx context.Context, in v1.ConfirmPublicationInput) (v1.ConfirmPublicationOutput, error) {
	opID := strings.TrimSpace(in.OperationID)
	if opID == "" || strings.TrimSpace(in.ChangeDigest) == "" || strings.TrimSpace(in.RequestID) == "" {
		return v1.ConfirmPublicationOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"operation_id, change_digest and request_id are required")
	}
	cfg := f.cat.Config()
	if cfg == nil {
		return v1.ConfirmPublicationOutput{}, notConfiguredError()
	}

	write, err := f.readPendingWrite(ctx, opID)
	if err != nil {
		return v1.ConfirmPublicationOutput{}, err
	}
	if write.Status == "acknowledged" {
		commit, _, _ := f.pub.CanonicalCommitFor(ctx, opID)
		return v1.ConfirmPublicationOutput{
			OperationID: opID, Status: "acknowledged",
			CanonicalCommit: commit, Reconciled: true,
		}, nil
	}

	changeSetID, ok := publication.ChangeSetIDFor(write.ProposalRef)
	if !ok {
		return v1.ConfirmPublicationOutput{}, v1.NewError(v1.CodeInternal,
			"ledger entry %s has no factory proposal ref", opID)
	}
	proposalSHA, perr := f.repo.HeadOfRef(ctx, write.ProposalRef)
	if perr != nil {
		return v1.ConfirmPublicationOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"proposal ref %s no longer exists; re-propose the change set", write.ProposalRef)
	}
	baseSHA, perr := f.parentOf(ctx, proposalSHA)
	if perr != nil {
		return v1.ConfirmPublicationOutput{}, perr
	}

	// The confirmation is recorded against the exact change content. The
	// ledger carries the proposed change digest; entries recorded before
	// the migration fall back to recomputation.
	digests := unmarshalStringMap(write.ExpectedDigests)
	expected := write.ChangeDigest
	if expected == "" {
		expected = changeSetDigest(changeSetID, baseSHA, digests)
	}
	if in.ChangeDigest != expected {
		details := map[string]any{
			"operation_id": opID,
			"expected":     expected,
		}
		if len(digests) > 0 {
			details["expected_records"] = digests
		}
		if differing := differingRecords(digests, in.RecordDigests); len(differing) > 0 {
			details["differing_records"] = differing
		}
		return v1.ConfirmPublicationOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"change_digest does not match the proposed change set").
			WithDetails(details)
	}

	// A replay after a lost acknowledgment recognizes the accepted commit.
	commit, found, cerr := f.pub.CanonicalCommitFor(ctx, opID)
	if cerr != nil {
		return v1.ConfirmPublicationOutput{}, cerr
	}
	// The diagnostic record digests never enter the idempotency hash: the
	// confirmation content is the operation and the change digest.
	hash := payloadHash(confirmPayload{OperationID: opID, ChangeDigest: in.ChangeDigest})
	if found {
		return f.confirmResult(ctx, in.RequestID, write.RunID, hash, v1.ConfirmPublicationOutput{
			OperationID: opID, Status: "published",
			CanonicalCommit: commit, Reconciled: true, ProposalCommit: proposalSHA,
		})
	}

	// The direct-edit contract guards the door: a change set that breaks
	// feature transitions, revision bumps or delivery evidence is rejected
	// before it reaches canonical. The proposal artifacts stay intact for
	// repair or re-propose.
	if verr := f.validateProposal(ctx, write, proposalSHA); verr != nil {
		return v1.ConfirmPublicationOutput{}, verr
	}

	published, pending, perr := f.pub.Publish(ctx, changeSetID, proposalSHA, baseSHA)
	if perr != nil {
		return v1.ConfirmPublicationOutput{}, perr
	}
	result := v1.ConfirmPublicationOutput{
		OperationID: opID, Status: "published",
		CanonicalCommit: published, ProposalCommit: proposalSHA,
	}
	if pending {
		result.Status = "pending"
		result.CanonicalCommit = ""
	}
	return f.confirmResult(ctx, in.RequestID, write.RunID, hash, result)
}

// confirmResult stores the confirmation result under the request receipt.
func (f *Foreman) confirmResult(ctx context.Context, requestID, runID, hash string,
	result v1.ConfirmPublicationOutput) (v1.ConfirmPublicationOutput, error) {
	var out v1.ConfirmPublicationOutput
	err := mutate(f, ctx, requestID, hash, &out, func(tx *runstore.Tx) error {
		return storeResult(tx, requestID, runID, hash, &out, result)
	})
	if err != nil {
		return v1.ConfirmPublicationOutput{}, err
	}
	return out, nil
}

// validateProposal runs the direct-edit contract (validate.Compare) against
// the proposal commit for change sets that touch feature or delivery
// records — the records whose contract breaches can brick the catalog or
// strand implemented features without delivery evidence. Only the
// violations the change set itself introduces reject the confirmation:
// pre-existing inconsistencies elsewhere in the canonical tree belong to
// the factory-validate audit, not to this call, and must never hold a
// confirmation hostage. On rejection the proposal ref stays intact for
// repair or re-propose.
func (f *Foreman) validateProposal(ctx context.Context, write *runstore.PendingWrite, proposalSHA string) error {
	var paths []string
	if err := json.Unmarshal([]byte(write.Paths), &paths); err != nil {
		return nil // no parsable paths; the parse-level checks ran at propose
	}
	touched := false
	for _, p := range paths {
		if strings.HasPrefix(p, "factory/features/") || strings.HasPrefix(p, "factory/deliveries/") {
			touched = true
			break
		}
	}
	if !touched {
		return nil
	}
	res, err := validate.Compare(ctx, f.repo, validate.Options{Proposed: proposalSHA})
	if err != nil {
		return err
	}
	inSet := make(map[string]bool, len(paths))
	for _, p := range paths {
		inSet[p] = true
	}
	var rejected []validate.Violation
	for _, vio := range res.Violations {
		if inSet[vio.Path] {
			rejected = append(rejected, vio)
		}
	}
	if len(rejected) == 0 {
		return nil
	}
	msgs := make([]string, 0, len(rejected))
	for _, vio := range rejected {
		msgs = append(msgs, vio.Path+": "+vio.Message)
	}
	return v1.NewError(v1.CodeInvalidRequest,
		"the proposed change set violates the catalog contract: %s",
		strings.Join(msgs, "; ")).
		WithDetails(map[string]any{
			"operation_id": write.ID,
			"violations":   rejected,
		})
}

// IntegratePublication closes the publication loop of a confirmed change
// set: it fast-forwards the canonical branch onto the confirmed proposal,
// pushes the canonical branch when a remote is configured and push is not
// false, and acknowledges the ledger entry in the same call, so one call
// finishes the publication. The merge is fast-forward only — nothing is
// forced, no merge commit is created and the canonical branch is never
// switched under the operator. A call whose request_id replays answers from
// the receipt; an operation the canonical branch already carries — merged by
// hand, by an earlier call whose acknowledgment was lost, or published
// directly in a local-only repository — is acknowledged as a no-op success.
func (f *Foreman) IntegratePublication(ctx context.Context, in v1.IntegratePublicationInput) (v1.IntegratePublicationOutput, error) {
	opID := strings.TrimSpace(in.OperationID)
	if opID == "" || strings.TrimSpace(in.RequestID) == "" {
		return v1.IntegratePublicationOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"operation_id and request_id are required")
	}
	cfg := f.cat.Config()
	if cfg == nil {
		return v1.IntegratePublicationOutput{}, notConfiguredError()
	}
	write, err := f.readPendingWrite(ctx, opID)
	if err != nil {
		return v1.IntegratePublicationOutput{}, err
	}
	if write.Status == "acknowledged" {
		commit, _, _ := f.pub.CanonicalCommitFor(ctx, opID)
		return v1.IntegratePublicationOutput{
			OperationID: opID, Status: "acknowledged",
			CanonicalCommit: commit, Reconciled: true,
		}, nil
	}

	changeSetID, ok := publication.ChangeSetIDFor(write.ProposalRef)
	if !ok {
		return v1.IntegratePublicationOutput{}, v1.NewError(v1.CodeInternal,
			"ledger entry %s has no factory proposal ref", opID)
	}
	proposalSHA, perr := f.repo.HeadOfRef(ctx, write.ProposalRef)
	if perr != nil {
		return v1.IntegratePublicationOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"proposal ref %s no longer exists; re-propose the change set", write.ProposalRef)
	}

	// A canonical branch that already carries the operation ends the call
	// as a no-op success: it was integrated by hand, by an earlier call
	// whose acknowledgment was lost, or published directly in a local-only
	// repository.
	commit, found, cerr := f.pub.CanonicalCommitFor(ctx, opID)
	if cerr != nil {
		return v1.IntegratePublicationOutput{}, cerr
	}

	remote := ""
	if out, gerr := f.repo.GitOutput(ctx, "remote"); gerr == nil {
		remote = strings.TrimSpace(strings.SplitN(strings.TrimSpace(out), "\n", 2)[0])
	}
	push := in.Push == nil || *in.Push
	if !found && remote == "" {
		// A local-only repository publishes directly on confirmation, so a
		// pending entry means the confirmation never ran.
		return v1.IntegratePublicationOutput{}, v1.NewError(v1.CodePublicationPending,
			"operation %s is not confirmed yet; confirm_publication publishes a local-only repository directly", opID).
			WithDetails(map[string]any{"operation_id": opID, "proposal_ref": write.ProposalRef})
	}
	if !found {
		// Confirming a remote-backed repository pushes the proposal commit
		// as refs/heads/factory-proposal/<change-set>; its presence on the
		// remote at exactly this proposal commit is the confirmation signal.
		out, lerr := f.repo.GitOutput(ctx, "ls-remote", "--heads", remote,
			"refs/heads/factory-proposal/"+changeSetID)
		if lerr != nil {
			return v1.IntegratePublicationOutput{},
				fmt.Errorf("inspect remote %s: %w", remote, lerr)
		}
		remoteSHA := strings.Fields(strings.SplitN(strings.TrimSpace(out), "\n", 2)[0])
		if len(remoteSHA) == 0 {
			return v1.IntegratePublicationOutput{}, v1.NewError(v1.CodePublicationPending,
				"operation %s is not confirmed yet; run confirm_publication before integrating", opID).
				WithDetails(map[string]any{"operation_id": opID, "proposal_ref": write.ProposalRef})
		}
		if remoteSHA[0] != proposalSHA {
			return v1.IntegratePublicationOutput{}, v1.NewError(v1.CodePublicationPending,
				"operation %s is not confirmed at the current proposal commit; run confirm_publication before integrating", opID).
				WithDetails(map[string]any{
					"operation_id": opID, "proposal_ref": write.ProposalRef,
					"remote_commit": remoteSHA[0], "proposal_commit": proposalSHA,
				})
		}
	}

	status := "integrated"
	if found {
		status = "acknowledged"
	}
	pushed := false
	if found {
		// The operation reached canonical outside this call; push only syncs
		// the canonical branch with the remote when asked.
		if push && remote != "" {
			if out, perr := f.repo.GitOutput(ctx, "push", remote, cfg.CanonicalBranch); perr != nil {
				return v1.IntegratePublicationOutput{},
					fmt.Errorf("push %s to %s: %w: %s", cfg.CanonicalBranch, remote, perr, out)
			}
			pushed = true
		}
	} else {
		var p bool
		commit, p, perr = f.pub.Integrate(ctx, proposalSHA, push)
		if perr != nil {
			return v1.IntegratePublicationOutput{}, perr
		}
		pushed = p
	}

	// Re-pin preparation mirrors ack_write: the canonical snapshot loads
	// after the integration — it must reflect the merged state — and before
	// the transaction so no catalog read holds the database open. A failed
	// snapshot load skips the re-pin without failing the acknowledgment.
	var snapshot *catalog.CatalogSnapshot
	if write.RunID != "" {
		if snap, lerr := f.cat.Load(ctx, v1.ViewCanonical); lerr == nil {
			snapshot = snap
		} else {
			f.log("re-pin skipped: catalog load failed", lerr.Error())
		}
	}

	// The acknowledgment runs in the same call so one request finishes the
	// publication: ledger entry, proposal artifacts and run directory.
	hash := payloadHash(in)
	var out v1.IntegratePublicationOutput
	runID := write.RunID
	err = mutate(f, ctx, in.RequestID, hash, &out, func(tx *runstore.Tx) error {
		fresh, gerr := tx.GetPendingWrite(opID)
		if gerr != nil {
			if errors.Is(gerr, runstore.ErrNotFound) {
				return v1.NewError(v1.CodeNotFound, "pending write %s does not exist", opID)
			}
			return gerr
		}
		if fresh.Status == "acknowledged" {
			// A concurrent call acknowledged first; report the same result.
			result := v1.IntegratePublicationOutput{
				OperationID: opID, Status: "acknowledged", Reconciled: true,
				CanonicalCommit: commit, ProposalCommit: proposalSHA,
			}
			return storeResult(tx, in.RequestID, fresh.RunID, hash, &out, result)
		}
		if err := f.acknowledgeWrite(tx, fresh, snapshot); err != nil {
			return err
		}
		result := v1.IntegratePublicationOutput{
			OperationID: opID, Status: status, Reconciled: found,
			CanonicalCommit: commit, Pushed: pushed, ProposalCommit: proposalSHA,
		}
		return storeResult(tx, in.RequestID, fresh.RunID, hash, &out, result)
	})
	if err != nil {
		return v1.IntegratePublicationOutput{}, err
	}
	// The proposal artifacts are released once the ledger acknowledges.
	if derr := f.pub.DropProposal(ctx, changeSetID); derr != nil {
		f.log("proposal cleanup failed", derr.Error())
	}
	if runID != "" {
		f.cleanupRunDirIfIdle(runID)
	}
	return out, nil
}

// AnalyzeImpact discovers the features an accepted change may affect and
// registers the candidates in the run's impact register. Register entries
// are keyed by content digest: re-visiting a feature under a new proposed
// digest opens a fresh unresolved entry, while an unchanged visit keeps any
// earlier disposition. The run manifest is refreshed against the current
// canonical content in the same transaction.
func (f *Foreman) AnalyzeImpact(ctx context.Context, in v1.AnalyzeImpactInput) (v1.AnalyzeImpactOutput, error) {
	if strings.TrimSpace(in.RequestID) == "" {
		return v1.AnalyzeImpactOutput{}, v1.NewError(v1.CodeInvalidRequest, "request_id is required")
	}
	cfg := f.cat.Config()
	if cfg == nil {
		return v1.AnalyzeImpactOutput{}, notConfiguredError()
	}
	if in.ProjectID != "" && in.ProjectID != cfg.ProjectID {
		return v1.AnalyzeImpactOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"project_id %q does not match the configured project %q", in.ProjectID, cfg.ProjectID)
	}
	snapshot, err := f.cat.Load(ctx, v1.ViewCanonical)
	if err != nil {
		return v1.AnalyzeImpactOutput{}, err
	}
	if err := snapshot.Strict(); err != nil {
		return v1.AnalyzeImpactOutput{}, err
	}
	canonicalSHA := snapshot.Commit

	roots := normalizeIDs(in.FeatureIDs)
	baseSHA := in.AcceptedSince
	if in.RunID != "" {
		run, rerr := f.readRun(ctx, in.RunID)
		if rerr != nil {
			return v1.AnalyzeImpactOutput{}, rerr
		}
		if baseSHA == "" {
			baseSHA = run.BaseSHA
		}
		if len(roots) == 0 {
			feats, ferr := f.readRunFeatures(ctx, in.RunID)
			if ferr != nil {
				return v1.AnalyzeImpactOutput{}, ferr
			}
			for _, feat := range feats {
				roots = append(roots, feat.FeatureID)
			}
		}
	}

	var newCommits []string
	var changed []v1.ChangedRecord
	var seedComponents, seedInterfaces []string
	var keywordDocs []string
	if baseSHA != "" && baseSHA != canonicalSHA {
		newCommits, err = f.repo.CommitsTouchingFactory(ctx, cfg.CanonicalBranch, baseSHA, canonicalSHA)
		if err != nil {
			return v1.AnalyzeImpactOutput{}, err
		}
		changes, derr := f.repo.DiffFactoryDocs(ctx, cfg.CanonicalBranch, baseSHA, canonicalSHA)
		if derr != nil {
			return v1.AnalyzeImpactOutput{}, derr
		}
		for _, ch := range changes {
			changed = append(changed, describeChangedRecord(snapshot, ch))
			if ch.Status == "D" {
				continue
			}
			data, rerr := f.repo.ShowFile(ctx, canonicalSHA, ch.Path)
			if rerr != nil {
				continue
			}
			keywordDocs = append(keywordDocs, string(data))
			// A changed document seeds the graph through its own references.
			if feat := featureByPath(snapshot, ch.Path); feat != nil {
				roots = append(roots, feat.ID)
				seedComponents = append(seedComponents, feat.Components...)
				seedInterfaces = append(seedInterfaces, feat.Interfaces...)
				continue
			}
			if art := artifactByPath(snapshot, ch.Path); art != nil {
				roots = append(roots, art.Features...)
				seedComponents = append(seedComponents, art.Components...)
				seedInterfaces = append(seedInterfaces, art.Interfaces...)
			}
		}
	}

	candidates := impact.Discover(snapshot, impact.Seeds{
		FeatureIDs: roots, Components: seedComponents,
		Interfaces: seedInterfaces, Keywords: keywordDocs,
	})
	for i := range candidates {
		if d, ok := in.ProposedDigests[candidates[i].FeatureID]; ok && d != "" {
			candidates[i].Digest = d
		}
	}

	if in.RunID == "" {
		// Stateless discovery: no register, no receipt.
		out := v1.AnalyzeImpactOutput{
			CanonicalCommit: canonicalSHA,
			SourceRef:       cfg.CanonicalBranch,
			NewCommits:      newCommits,
			ChangedRecords:  changed,
			Candidates:      discoveryViews(candidates),
		}
		return out, nil
	}

	hash := payloadHash(analyzePayload{
		RunID: in.RunID, FeatureIDs: roots, Components: seedComponents,
		Interfaces: seedInterfaces, AcceptedSince: baseSHA,
		ProposedDigests: in.ProposedDigests,
	})
	var out v1.AnalyzeImpactOutput
	err = mutate(f, ctx, in.RequestID, hash, &out, func(tx *runstore.Tx) error {
		refreshed, rerr := f.refreshManifest(tx, in.RunID, snapshot)
		if rerr != nil {
			return rerr
		}
		views := make([]v1.ImpactCandidateView, 0, len(candidates))
		now := v1.NowUTC()
		for _, c := range candidates {
			row, gerr := tx.GetImpactCandidateByKey(in.RunID, c.FeatureID, c.Digest)
			if gerr != nil {
				if !errors.Is(gerr, runstore.ErrNotFound) {
					return gerr
				}
				row = &runstore.ImpactCandidate{
					ID: uuid.NewString(), RunID: in.RunID, FeatureID: c.FeatureID,
					ContentDigest: c.Digest, FoundVia: c.FoundVia, InspectedAt: now,
				}
				if _, ierr := tx.InsertImpactCandidateNew(*row); ierr != nil {
					return ierr
				}
			}
			candidate := c
			views = append(views, candidateView(row, &candidate, snapshot))
		}
		unresolved, uerr := tx.CountUnresolvedImpact(in.RunID)
		if uerr != nil {
			return uerr
		}
		result := v1.AnalyzeImpactOutput{
			RunID: in.RunID, CanonicalCommit: canonicalSHA,
			SourceRef: cfg.CanonicalBranch, NewCommits: newCommits,
			ChangedRecords: changed, Candidates: views, Unresolved: unresolved,
			RefreshedManifest: refreshed,
		}
		return storeResult(tx, in.RequestID, in.RunID, hash, &out, result)
	})
	if err != nil {
		return v1.AnalyzeImpactOutput{}, err
	}
	return out, nil
}

// RecordImpactDisposition records the review decision for one register
// candidate and appends it to the run's disposition history.
func (f *Foreman) RecordImpactDisposition(ctx context.Context, in v1.RecordImpactDispositionInput) (v1.RecordImpactDispositionOutput, error) {
	if strings.TrimSpace(in.RunID) == "" || strings.TrimSpace(in.CandidateID) == "" ||
		strings.TrimSpace(in.RequestID) == "" {
		return v1.RecordImpactDispositionOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"run_id, candidate_id and request_id are required")
	}
	if !v1.ValidImpactDisposition(in.Disposition) {
		return v1.RecordImpactDispositionOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"unknown disposition %q", in.Disposition)
	}
	if strings.TrimSpace(in.Reason) == "" {
		return v1.RecordImpactDispositionOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"reason is required; explain the classification")
	}

	// Catalog reads happen outside the database transaction.
	var snapshot *catalog.CatalogSnapshot
	if snap, lerr := f.cat.Load(ctx, v1.ViewCanonical); lerr == nil {
		snapshot = snap
	}

	hash := payloadHash(in)
	var out v1.RecordImpactDispositionOutput
	err := mutate(f, ctx, in.RequestID, hash, &out, func(tx *runstore.Tx) error {
		row, gerr := tx.GetImpactCandidate(in.CandidateID)
		if gerr != nil {
			if errors.Is(gerr, runstore.ErrNotFound) {
				return v1.NewError(v1.CodeNotFound, "impact candidate %s does not exist", in.CandidateID)
			}
			return gerr
		}
		if row.RunID != in.RunID {
			return v1.NewError(v1.CodeInvalidRequest,
				"impact candidate %s belongs to run %s, not %s",
				in.CandidateID, row.RunID, in.RunID)
		}
		if err := tx.UpdateImpactDisposition(row.ID, string(in.Disposition), in.Reason); err != nil {
			return err
		}
		if err := tx.InsertImpactDispositionEntry(runstore.ImpactDispositionEntry{
			ID: uuid.NewString(), RunID: in.RunID, CandidateID: row.ID,
			Disposition: string(in.Disposition), Reason: in.Reason, DecidedAt: v1.NowUTC(),
		}); err != nil {
			return err
		}
		updated, gerr := tx.GetImpactCandidate(row.ID)
		if gerr != nil {
			return gerr
		}
		unresolved, uerr := tx.CountUnresolvedImpact(in.RunID)
		if uerr != nil {
			return uerr
		}
		view := v1.ImpactCandidateView{
			ID: updated.ID, FeatureID: updated.FeatureID,
			ContentDigest: updated.ContentDigest, FoundVia: updated.FoundVia,
			Disposition:       updated.Disposition,
			DispositionReason: updated.DispositionReason, DecidedAt: updated.DecidedAt,
		}
		if snapshot != nil {
			if rec := snapshot.FeatureByID(updated.FeatureID); rec != nil {
				view.PinnedRevision = rec.SpecRevision
				view.Status = string(rec.Status)
			}
		}
		result := v1.RecordImpactDispositionOutput{Candidate: view, Unresolved: unresolved}
		return storeResult(tx, in.RequestID, in.RunID, hash, &out, result)
	})
	if err != nil {
		return v1.RecordImpactDispositionOutput{}, err
	}
	return out, nil
}

// refreshManifest updates manifest entries whose canonical content changed
// and reports the observed changes. Entries pinned without a digest are
// seeded silently so later refreshes can detect drift.
func (f *Foreman) refreshManifest(tx *runstore.Tx, runID string,
	snapshot *catalog.CatalogSnapshot) ([]v1.ManifestRefresh, error) {
	manifest, err := tx.ListManifest(runID)
	if err != nil {
		return nil, err
	}
	var refreshed []v1.ManifestRefresh
	for _, m := range manifest {
		path, revision, ok := recordIdentity(snapshot, m.Kind, m.RefID)
		if !ok {
			continue
		}
		current := snapshot.FileDigest(path)
		if current == "" || m.Digest == current {
			continue
		}
		if m.Digest != "" {
			refreshed = append(refreshed, v1.ManifestRefresh{
				Kind: m.Kind, RefID: m.RefID,
				OldDigest: m.Digest, NewDigest: current, Revision: revision,
			})
		}
		if err := tx.UpdateManifestItem(runID, m.Kind, m.RefID, revision, current); err != nil {
			return nil, err
		}
	}
	return refreshed, nil
}

// readRun loads one run with its pinned workflow definition.
func (f *Foreman) readRun(ctx context.Context, runID string) (*runstore.Run, error) {
	store, err := f.Store()
	if err != nil {
		return nil, err
	}
	var run *runstore.Run
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		r, _, rerr := f.loadAnyRun(tx, runID)
		if rerr != nil {
			return rerr
		}
		run = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return run, nil
}

// readRunFeatures lists the features pinned by a run.
func (f *Foreman) readRunFeatures(ctx context.Context, runID string) ([]runstore.RunFeature, error) {
	store, err := f.Store()
	if err != nil {
		return nil, err
	}
	var feats []runstore.RunFeature
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		var rerr error
		feats, rerr = tx.RunFeatures(runID)
		return rerr
	})
	if err != nil {
		return nil, err
	}
	return feats, nil
}

// readPendingWrite loads one ledger entry.
func (f *Foreman) readPendingWrite(ctx context.Context, opID string) (*runstore.PendingWrite, error) {
	store, err := f.Store()
	if err != nil {
		return nil, err
	}
	var write *runstore.PendingWrite
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		w, gerr := tx.GetPendingWrite(opID)
		if gerr != nil {
			if errors.Is(gerr, runstore.ErrNotFound) {
				return v1.NewError(v1.CodeNotFound, "pending write %s does not exist", opID)
			}
			return gerr
		}
		write = w
		return nil
	})
	if err != nil {
		return nil, err
	}
	return write, nil
}

// parentOf resolves the parent commit of a proposal commit.
func (f *Foreman) parentOf(ctx context.Context, sha string) (string, error) {
	out, err := f.repo.GitOutput(ctx, "rev-parse", sha+"^")
	if err != nil {
		return "", v1.NewError(v1.CodeInternal,
			"cannot resolve the base commit of proposal %s", shortSHA(sha))
	}
	return strings.TrimSpace(out), nil
}

// notConfiguredError builds the shared not-configured error.
func notConfiguredError() error {
	return v1.NewError(v1.CodeInvalidRequest,
		"project is not configured; commit factory/project.yaml first")
}

// changeSetDigest covers the whole change set: identity, base and the new
// digest of every record path. Confirmations must carry it so the owner
// confirms exactly this content.
func changeSetDigest(changeSetID, baseSHA string, pathDigests map[string]string) string {
	type rec struct {
		Path   string `json:"path"`
		Digest string `json:"digest"`
	}
	records := make([]rec, 0, len(pathDigests))
	for p, d := range pathDigests {
		records = append(records, rec{Path: p, Digest: d})
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Path < records[j].Path })
	data, _ := json.Marshal(struct {
		ChangeSetID string `json:"change_set_id"`
		BaseSHA     string `json:"base_sha"`
		Records     []rec  `json:"records"`
	}{ChangeSetID: changeSetID, BaseSHA: baseSHA, Records: records})
	return payloadHash(string(data))
}

// discoveryViews renders discovered candidates without register state.
func discoveryViews(candidates []impact.Candidate) []v1.ImpactCandidateView {
	views := make([]v1.ImpactCandidateView, 0, len(candidates))
	for _, c := range candidates {
		views = append(views, v1.ImpactCandidateView{
			FeatureID: c.FeatureID, ContentDigest: c.Digest,
			FoundVia: c.FoundVia, Reason: c.Reason,
			PinnedRevision: c.PinnedRevision, Status: c.Status,
		})
	}
	return views
}

// candidateView merges a register row with fresh discovery information.
func candidateView(row *runstore.ImpactCandidate, c *impact.Candidate,
	snapshot *catalog.CatalogSnapshot) v1.ImpactCandidateView {
	view := v1.ImpactCandidateView{
		ID: row.ID, FeatureID: row.FeatureID, ContentDigest: row.ContentDigest,
		FoundVia: c.FoundVia, Reason: c.Reason,
		Disposition: row.Disposition, DispositionReason: row.DispositionReason,
		DecidedAt: row.DecidedAt,
	}
	if rec := snapshot.FeatureByID(row.FeatureID); rec != nil {
		view.PinnedRevision = rec.SpecRevision
		view.Status = string(rec.Status)
	}
	return view
}

// recordIdentity resolves a manifest entry to its canonical path and
// current revision.
func recordIdentity(snapshot *catalog.CatalogSnapshot, kind, refID string) (string, int, bool) {
	switch kind {
	case "feature":
		if rec := snapshot.FeatureByID(refID); rec != nil {
			return rec.Path, rec.SpecRevision, true
		}
	default:
		if art := snapshot.ArtifactByID(refID); art != nil {
			return art.Path, art.Revision, true
		}
	}
	return "", 0, false
}

// describeChangedRecord maps a changed factory path to its catalog record.
func describeChangedRecord(snapshot *catalog.CatalogSnapshot, ch gitstore.DocChange) v1.ChangedRecord {
	status := "modified"
	switch ch.Status {
	case "A":
		status = "added"
	case "D":
		status = "removed"
	}
	out := v1.ChangedRecord{Path: ch.Path, Status: status}
	if feat := featureByPath(snapshot, ch.Path); feat != nil {
		out.ID, out.Kind = feat.ID, "feature"
		return out
	}
	if art := artifactByPath(snapshot, ch.Path); art != nil {
		out.ID, out.Kind = art.ID, art.Kind
		return out
	}
	if kind, ok := catalog.KindForPath(ch.Path); ok {
		out.Kind = kind
	}
	return out
}

func featureByPath(snapshot *catalog.CatalogSnapshot, path string) *v1.FeatureRecord {
	for _, rec := range snapshot.Features {
		if rec.Path == path {
			return rec
		}
	}
	return nil
}

func artifactByPath(snapshot *catalog.CatalogSnapshot, path string) *v1.ArtifactRecord {
	for _, rec := range snapshot.Artifacts {
		if rec.Path == path {
			return rec
		}
	}
	return nil
}

// resolveRecordContent reads the bytes of every record staged with
// content_path, replacing the record content with the file's exact bytes.
// Relative paths resolve under the run directory of a run-linked proposal
// or under the worktree root otherwise; absolute paths are used as given.
// Inline records pass through untouched, and the staged path is cleared so
// the resolved records carry content only.
func (f *Foreman) resolveRecordContent(ctx context.Context, runID string,
	records []v1.RecordChange) ([]v1.RecordChange, map[string]string, error) {
	resolved := make([]v1.RecordChange, len(records))
	sources := map[string]string{}
	base := f.repo.WorktreeRoot
	if runID != "" {
		base = f.repo.RunDir(runID)
	}
	for i, rec := range records {
		contentPath := strings.TrimSpace(rec.ContentPath)
		if contentPath == "" {
			resolved[i] = rec
			continue
		}
		if rec.Content != "" {
			return nil, nil, v1.NewError(v1.CodeInvalidRequest,
				"record %q carries both content and content_path; pass one", rec.Path)
		}
		if strings.Contains(contentPath, "..") {
			return nil, nil, v1.NewError(v1.CodeInvalidRequest,
				"record %q: content_path %q must not contain ..", rec.Path, contentPath)
		}
		abs := contentPath
		if !filepath.IsAbs(abs) {
			abs = filepath.Join(base, contentPath)
		}
		data, rerr := os.ReadFile(abs)
		if rerr != nil {
			// A run-linked relative path whose run directory is gone gets a
			// targeted diagnosis: finished runs discard their directory once
			// the last publication is acknowledged.
			if runID != "" && !filepath.IsAbs(contentPath) {
				if stale := f.staleRunDirError(ctx, runID, base, contentPath, rec.Path); stale != nil {
					return nil, nil, stale
				}
			}
			return nil, nil, v1.NewError(v1.CodeInvalidRequest,
				"record %q: read content_path %s: %v", rec.Path, contentPath, rerr)
		}
		staged := rec
		staged.Content = string(data)
		staged.ContentPath = ""
		resolved[i] = staged
		sources[rec.Path] = abs
	}
	return resolved, sources, nil
}

// staleRunDirError diagnoses a relative content_path whose run directory is
// gone. A completed or cancelled run discards its directory once the last
// publication is acknowledged; an active run's directory only disappears by
// hand. Returns nil when the run directory still exists — then the file
// itself is simply missing and the caller reports the raw read error.
func (f *Foreman) staleRunDirError(ctx context.Context, runID, base, contentPath, recordPath string) error {
	if _, serr := os.Stat(base); serr == nil {
		return nil // the run directory exists; the file itself is missing
	}
	const remedy = "re-stage the file under an active run directory, pass an absolute content_path, or carry the content inline"
	status := ""
	if run, rerr := f.readRun(ctx, runID); rerr == nil {
		status = run.Status
	}
	switch status {
	case string(v1.RunCompleted), string(v1.RunCancelled):
		return v1.NewError(v1.CodeInvalidRequest,
			"record %q: content_path %q resolves under the run directory of run %s, which was discarded after the run finished and its publications were acknowledged; %s",
			recordPath, contentPath, runID, remedy)
	}
	return v1.NewError(v1.CodeInvalidRequest,
		"record %q: content_path %q resolves under the run directory of run %s, which does not exist; %s",
		recordPath, contentPath, runID, remedy)
}

// validateStagedRecords applies parse-level catalog checks to the staged
// records of a proposal before any proposal artifact is created. Every
// staged catalog record must parse with its kind's catalog parser; delivery
// records additionally must reference features that exist (in canonical or
// staged in the same change set) and a verified commit that resolves in this
// repository. A record that fails here would brick every later catalog load
// once it reached canonical, so the proposal rejects it with the record path
// and reason instead.
func (f *Foreman) validateStagedRecords(ctx context.Context,
	snapshot *catalog.CatalogSnapshot, records []v1.RecordChange) error {
	// Pass one parses every staged record. Feature IDs staged in this change
	// set count as existing, so one change set may add a feature and its
	// delivery record together.
	stagedFeatures := map[string]bool{}
	for _, rec := range records {
		kind, ok := catalog.KindForPath(rec.Path)
		if !ok {
			continue
		}
		switch kind {
		case "feature":
			feat, perr := catalog.ParseFeature(rec.Path, []byte(rec.Content))
			if perr != nil {
				return stageError(rec.Path, perr)
			}
			stagedFeatures[feat.ID] = true
		case "delivery":
			// Checked in pass two: it needs the staged feature set.
		default:
			if _, perr := catalog.ParseArtifact(rec.Path, kind, []byte(rec.Content)); perr != nil {
				return stageError(rec.Path, perr)
			}
		}
	}
	for _, rec := range records {
		if kind, _ := catalog.KindForPath(rec.Path); kind != "delivery" {
			continue
		}
		del, perr := catalog.ParseDelivery(rec.Path, []byte(rec.Content))
		if perr != nil {
			return stageError(rec.Path, perr)
		}
		for _, feat := range del.Features {
			if snapshot.FeatureByID(feat.FeatureID) == nil && !stagedFeatures[feat.FeatureID] {
				return v1.NewError(v1.CodeInvalidRequest,
					"record %q: delivery references unknown feature %q", rec.Path, feat.FeatureID).
					WithDetails(map[string]any{"path": rec.Path, "feature_id": feat.FeatureID})
			}
		}
		if _, cerr := f.repo.ResolveCommit(ctx, del.VerifiedCommit); cerr != nil {
			return v1.NewError(v1.CodeInvalidRequest,
				"record %q: verified_commit %s does not resolve in this repository",
				rec.Path, del.VerifiedCommit).
				WithDetails(map[string]any{
					"path": rec.Path, "verified_commit": del.VerifiedCommit,
				})
		}
	}
	return nil
}

// stageError rewrites a catalog parse failure as an invalid staged record:
// the request is rejected, not the repository.
func stageError(path string, perr *v1.Error) error {
	return v1.NewError(v1.CodeInvalidRequest,
		"staged record %q is not a valid catalog record: %s", path, perr.Message).
		WithDetails(map[string]any{"path": path, "reason": perr.Message})
}

// differingRecords lists the record paths whose digests disagree between
// the ledger and the digests the caller supplied, so a confirm mismatch
// names the records to diff instead of leaving the owner to guess.
func differingRecords(expected, supplied map[string]string) []map[string]any {
	paths := make([]string, 0, len(expected)+len(supplied))
	seen := map[string]bool{}
	for p := range expected {
		paths = append(paths, p)
		seen[p] = true
	}
	for p := range supplied {
		if !seen[p] {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	out := make([]map[string]any, 0, len(paths))
	for _, p := range paths {
		e, hasE := expected[p]
		a, hasA := supplied[p]
		if hasE && hasA && e == a {
			continue
		}
		entry := map[string]any{"path": p}
		if hasE {
			entry["expected"] = e
		}
		if hasA {
			entry["actual"] = a
		}
		out = append(out, entry)
	}
	return out
}

// proposePayload and analyzePayload fix the idempotency hash shapes of the
// publication and impact tools. confirmPayload keeps the diagnostic record
// digests of ConfirmPublicationInput out of the confirmation hash.
type proposePayload struct {
	ChangeSetID string            `json:"change_set_id"`
	OperationID string            `json:"operation_id"`
	RunID       string            `json:"run_id"`
	Kind        string            `json:"kind"`
	BaseSHA     string            `json:"base_sha"`
	Records     []v1.RecordChange `json:"records"`
}

type confirmPayload struct {
	OperationID  string `json:"operation_id"`
	ChangeDigest string `json:"change_digest"`
}

type analyzePayload struct {
	RunID           string            `json:"run_id"`
	FeatureIDs      []string          `json:"feature_ids"`
	Components      []string          `json:"components"`
	Interfaces      []string          `json:"interfaces"`
	AcceptedSince   string            `json:"accepted_since"`
	ProposedDigests map[string]string `json:"proposed_digests"`
}
