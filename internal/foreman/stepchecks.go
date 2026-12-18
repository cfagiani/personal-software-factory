// Semantic step validation for the assembly lines. The foreman kernel only
// checks that required output keys exist; this file enforces what the
// workflows mean: a buildable definition, a plan covering every acceptance
// criterion, a checkpointed implementation, criterion evidence and a close
// that can only advance a feature whose verified commit reached the
// canonical branch without a newer specification appearing. The revision
// line adds baseline capture, a closed impact queue, atomic feature
// ownership, batched spec publication and a closeout whose stale evidence
// can never advance a feature. The project-definition interview steps add
// two gates of their own: discovery material must be registered with a
// checkpoint (path and digest only, never content), and a review step may
// only advance on the recorded approval of a resolved question blocker.
//
// All Git, catalog and run-file reads happen before the submission
// transaction starts, never inside it.
package foreman

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/catalog"
	"github.com/cfagiani/personal-software-factory/internal/runstore"
	"github.com/cfagiani/personal-software-factory/workflows"
)

// submitPreflight runs the read-only gates of one submission: the run must
// be active, the caller must hold the live generation, the required outputs
// must be present and the workflow's semantic checks must pass. All of it
// happens outside the write transaction: the checks read the catalog, Git
// objects and run files. When a receipt already exists for this request the
// mutate helper replays the cached result, so the preflight stands aside and
// lets mutate own the receipt logic.
func (f *Foreman) submitPreflight(ctx context.Context, in v1.SubmitResultInput) error {
	store, err := f.Store()
	if err != nil {
		return err
	}
	var (
		run *runstore.Run
		def workflows.Definition
	)
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		_, rerr := tx.GetReceipt(in.RequestID)
		switch {
		case rerr == nil:
			return nil // replay or conflict: mutate owns the receipt logic
		case !errors.Is(rerr, runstore.ErrNotFound):
			return rerr
		}
		r, d, lerr := f.loadActiveRun(tx, in.RunID)
		if lerr != nil {
			return lerr
		}
		step := d.Step(in.StepID)
		if step == nil {
			return v1.NewError(v1.CodeNotFound, "workflow %s has no step %q", r.WorkflowKey, in.StepID)
		}
		if r.CurrentStep != step.ID {
			return v1.NewError(v1.CodeInvalidRequest,
				"step %q is not the current step of run %s (%q)", step.ID, r.ID, r.CurrentStep)
		}
		if ferr := f.fenceGeneration(tx, r, in.Generation); ferr != nil {
			return ferr
		}
		if in.Blocker == nil {
			var missing []string
			for _, name := range step.RequiredOutputs {
				if _, ok := in.Outputs[name]; !ok {
					missing = append(missing, name)
				}
			}
			if len(missing) > 0 {
				return v1.NewError(v1.CodeInvalidRequest,
					"step %q is missing required outputs: %s", step.ID, strings.Join(missing, ", ")).
					WithDetails(map[string]any{"missing_outputs": missing})
			}
		}
		run, def = r, *d
		return nil
	})
	if err != nil {
		return err
	}
	if run == nil {
		return nil // a receipt exists; mutate replays or conflicts
	}
	if in.Blocker != nil {
		return nil // a blocked submission carries no meaningful outputs
	}
	return f.validateStepSemantics(ctx, store, run, def, def.Step(in.StepID), in)
}

// validateStepSemantics runs the workflow-specific checks of one step result
// with the run state resolved by the preflight.
func (f *Foreman) validateStepSemantics(ctx context.Context, store *runstore.Store,
	run *runstore.Run, def workflows.Definition, step *workflows.Step, in v1.SubmitResultInput) error {
	snapshot, err := f.cat.Load(ctx, v1.ViewCanonical)
	if err != nil {
		return err
	}

	switch def.Key {
	case "project-definition":
		return f.checkProjectDefinitionStep(ctx, store, run, snapshot, step.ID, in.Outputs)
	case "feature-implementation":
		return f.checkFeatureImplementationStep(ctx, store, run, snapshot, step.ID, in.Outputs)
	case "feature-revision":
		return f.checkFeatureRevisionStep(ctx, store, run, snapshot, step.ID, in.Outputs)
	default:
		return nil
	}
}

// --- project definition ---------------------------------------------------

// checkProjectDefinitionStep validates the project-definition steps: the
// interview steps must register their discovery material with a checkpoint,
// the review steps may only advance on the recorded approval of a resolved
// question blocker, and the baseline publication must be read from the
// canonical commit with the baseline complete and every architecture
// reference resolved.
func (f *Foreman) checkProjectDefinitionStep(ctx context.Context, store *runstore.Store,
	run *runstore.Run, snapshot *catalog.CatalogSnapshot, stepID string,
	outputs map[string]any) error {
	switch stepID {
	case "interview-brief":
		return f.checkDiscoveryStep(ctx, store, run.ID, outputs,
			"brief_discovery_path", "brief_discovery_digest")
	case "interview-architecture":
		return f.checkDiscoveryStep(ctx, store, run.ID, outputs,
			"architecture_discovery_path", "architecture_discovery_digest")
	case "review-brief", "review-architecture":
		return checkApprovalBlocker(ctx, store, run.ID, outputs)
	}
	if stepID != "publish-baseline" {
		return nil
	}
	commit, _ := outputs["canonical_commit"].(string)
	if commit != snapshot.Commit {
		return v1.NewError(v1.CodeStaleSpec,
			"canonical_commit %s is not the canonical head %s; read the canonical commit after publishing",
			shortSHA(commit), shortSHA(snapshot.Commit))
	}

	paths := toStringSlice(outputs["architecture_paths"])
	var missing []string
	for _, want := range []string{baselineOverview, baselineInterfaces} {
		if !slices.Contains(paths, want) || snapshot.Files[want] == nil {
			missing = append(missing, want)
		}
	}
	seeds := toStringSlice(outputs["seed_ids"])
	if len(seeds) == 0 {
		return v1.NewError(v1.CodeInvalidRequest, "seed_ids is required to complete the baseline")
	}
	for _, id := range seeds {
		if snapshot.FeatureByID(id) == nil {
			missing = append(missing, "feature seed "+id)
		}
	}
	if len(missing) > 0 {
		return notFoundError("the published baseline is incomplete", missing)
	}
	return validateBaseline(snapshot)
}

// checkDiscoveryStep is the interview gate: the step's discovery material
// must be registered with a checkpoint. The run state pins the file's path
// and content digest — never its content — so an interrupted interview
// resumes from the material and the file stays under the run directory,
// untracked and outside every publication change set.
func (f *Foreman) checkDiscoveryStep(ctx context.Context, store *runstore.Store, runID string,
	outputs map[string]any, pathKey, digestKey string) error {
	claimPath, _ := outputs[pathKey].(string)
	claimDigest, _ := outputs[digestKey].(string)
	if strings.TrimSpace(claimPath) == "" || strings.TrimSpace(claimDigest) == "" {
		return v1.NewError(v1.CodeInvalidRequest, "%s and %s are required", pathKey, digestKey)
	}
	var refs []runstore.FileRef
	err := store.Transaction(ctx, func(tx *runstore.Tx) error {
		list, lerr := tx.ListFileRefs(runID)
		refs = list
		return lerr
	})
	if err != nil {
		return err
	}
	claim := filepath.Clean(claimPath)
	for _, ref := range refs {
		stored := filepath.Clean(ref.Path)
		if stored != claim && !strings.HasSuffix(stored, "/"+claim) {
			continue
		}
		if ref.Digest != claimDigest {
			return v1.NewError(v1.CodeInvalidRequest,
				"%s %s does not match the checkpointed digest; save_checkpoint the current discovery material before submitting",
				pathKey, claimPath)
		}
		return nil
	}
	return v1.NewError(v1.CodeInvalidRequest,
		"%s %s is not registered with a checkpoint; save the discovery material under the run directory and save_checkpoint it before submitting",
		pathKey, claimPath)
}

// checkApprovalBlocker is the explicit approval gate of the review steps:
// the step may only advance with the ID of this run's question blocker,
// resolved with the owner's recorded approval. Continuing the conversation
// is not approval, and the gate never stands in for the publication
// confirmation process.
func checkApprovalBlocker(ctx context.Context, store *runstore.Store, runID string,
	outputs map[string]any) error {
	blockerID, _ := outputs["approval_blocker_id"].(string)
	if strings.TrimSpace(blockerID) == "" {
		return v1.NewError(v1.CodeInvalidRequest,
			"approval_blocker_id is required; pause with a question blocker and resolve it with the owner's explicit approval")
	}
	var blocker *runstore.Blocker
	err := store.Transaction(ctx, func(tx *runstore.Tx) error {
		b, gerr := tx.GetBlocker(blockerID)
		blocker = b
		if errors.Is(gerr, runstore.ErrNotFound) {
			return nil
		}
		return gerr
	})
	if err != nil {
		return err
	}
	if blocker == nil || blocker.RunID != runID {
		return v1.NewError(v1.CodeNotFound, "approval blocker %s does not belong to run %s", blockerID, runID)
	}
	if blocker.Kind != string(v1.BlockerQuestion) {
		return v1.NewError(v1.CodeInvalidRequest,
			"the approval gate pauses with a question blocker; %s is %q", blockerID, blocker.Kind)
	}
	if blocker.Status != "resolved" {
		return v1.NewError(v1.CodeInvalidRequest,
			"approval blocker %s is still open; the owner has not approved the discovery yet", blockerID)
	}
	if strings.TrimSpace(blocker.Resolution) == "" {
		return v1.NewError(v1.CodeInvalidRequest,
			"approval blocker %s carries no recorded resolution", blockerID)
	}
	return nil
}

const (
	baselineOverview   = "factory/architecture/overview.md"
	baselineInterfaces = "factory/architecture/interfaces.md"
	baselineBrief      = "factory/brief.md"
)

// validateBaseline enforces the required documents of a project baseline and
// resolves every catalog reference used by the architecture documents.
func validateBaseline(snapshot *catalog.CatalogSnapshot) error {
	var missing []string
	for _, path := range []string{baselineBrief, baselineOverview, baselineInterfaces} {
		if snapshot.Files[path] == nil {
			missing = append(missing, path)
		}
	}
	if countArtifacts(snapshot, "component") == 0 {
		missing = append(missing, "factory/components/ (at least one component)")
	}
	if len(snapshot.Features) == 0 {
		missing = append(missing, "factory/features/ (at least one seed)")
	}
	if len(missing) > 0 {
		return notFoundError("the baseline is incomplete", missing)
	}

	known := collectBaselineReferences(snapshot)
	var unresolved []string
	for _, art := range snapshot.Artifacts {
		if art.Kind != "architecture" {
			continue
		}
		for _, token := range idTokenRE.FindAllString(art.Body, -1) {
			if !resolvesReference(token, known) {
				unresolved = append(unresolved, token+" in "+art.Path)
			}
		}
	}
	slices.Sort(unresolved)
	if len(unresolved) > 0 {
		return notFoundError("the architecture documents reference records that do not exist",
			dedupeSorted(unresolved))
	}
	return nil
}

// baselineReferences collects every resolvable catalog identity.
type baselineReferences struct {
	components   map[string]bool
	interfaces   map[string]bool
	decisions    map[string]bool
	standards    map[string]bool
	exceptions   map[string]bool
	architecture map[string]bool
	changes      map[string]bool
	features     map[string]bool
	facts        map[string]bool
}

func collectBaselineReferences(snapshot *catalog.CatalogSnapshot) baselineReferences {
	known := baselineReferences{
		components: map[string]bool{}, interfaces: map[string]bool{},
		decisions: map[string]bool{}, standards: map[string]bool{},
		exceptions: map[string]bool{}, architecture: map[string]bool{},
		changes: map[string]bool{}, features: map[string]bool{}, facts: map[string]bool{},
	}
	for _, rec := range snapshot.Features {
		known.features[rec.ID] = true
		for _, iface := range rec.Interfaces {
			known.interfaces[iface] = true
		}
	}
	for _, art := range snapshot.Artifacts {
		switch art.Kind {
		case "component":
			known.components[art.ID] = true
		case "decision":
			known.decisions[art.ID] = true
		case "standard":
			known.standards[art.ID] = true
		case "exception":
			known.exceptions[art.ID] = true
		case "architecture":
			known.architecture[art.ID] = true
		case "change":
			known.changes[art.ID] = true
		}
		for _, iface := range art.Interfaces {
			known.interfaces[iface] = true
		}
		if art.Kind == "fact" {
			known.facts[art.ID] = true
		}
	}
	for _, del := range snapshot.Deliveries {
		known.changes[del.ChangeID] = true
	}
	return known
}

// resolvesReference reports whether one ID token exists in the baseline.
// Prefixes outside the catalog vocabulary are ignored.
func resolvesReference(token string, known baselineReferences) bool {
	prefix, id, ok := strings.Cut(token, "-")
	if !ok {
		return true
	}
	switch prefix {
	case "C":
		return known.components[id] || known.components[token]
	case "I":
		return known.interfaces[id] || known.interfaces[token]
	case "D":
		return known.decisions[id] || known.decisions[token]
	case "S":
		return known.standards[id] || known.standards[token]
	case "E":
		return known.exceptions[id] || known.exceptions[token]
	case "A":
		return known.architecture[id] || known.architecture[token]
	case "CH":
		return known.changes[id] || known.changes[token]
	case "F":
		return known.features[id] || known.features[token] || known.facts[id] || known.facts[token]
	}
	return true
}

var idTokenRE = regexp.MustCompile(`\b([A-Za-z]{1,3}-[A-Za-z0-9][A-Za-z0-9-]*)\b`)

func countArtifacts(snapshot *catalog.CatalogSnapshot, kind string) int {
	n := 0
	for _, art := range snapshot.Artifacts {
		if art.Kind == kind {
			n++
		}
	}
	return n
}

// --- feature implementation ------------------------------------------------

// checkFeatureImplementationStep enforces the readiness, plan coverage,
// checkpoint and delivery evidence checks of the feature line.
func (f *Foreman) checkFeatureImplementationStep(ctx context.Context, store *runstore.Store,
	run *runstore.Run, snapshot *catalog.CatalogSnapshot, stepID string,
	outputs map[string]any) error {
	feats, err := f.readRunFeatures(ctx, run.ID)
	if err != nil {
		return err
	}
	if len(feats) == 0 {
		return v1.NewError(v1.CodeInternal, "run %s pins no features", run.ID)
	}
	featureID := feats[0].FeatureID
	if claimed, _ := outputs["feature_id"].(string); claimed != "" {
		featureID = claimed
	}
	rec := snapshot.FeatureByID(featureID)

	switch stepID {
	case "define":
		return f.checkDefine(rec, outputs)
	case "plan":
		return f.checkPlan(ctx, store, run, rec, outputs)
	case "implement":
		return f.checkImplement(ctx, store, run, outputs)
	case "verify":
		return f.checkVerify(ctx, rec, outputs)
	case "close":
		return f.checkClose(ctx, store, run, rec, feats, outputs)
	}
	return nil
}

// checkDefine is the readiness gate: the feature must be buildable at the
// canonical branch, with criterion IDs, at the revision the step claims.
func (f *Foreman) checkDefine(rec *v1.FeatureRecord, outputs map[string]any) error {
	if rec == nil {
		id, _ := outputs["feature_id"].(string)
		return v1.NewError(v1.CodeNotFound, "feature %s does not exist in the canonical catalog", id)
	}
	claimStatus, _ := outputs["status"].(string)
	if claimStatus != string(v1.FeatureFullySpecified) {
		return v1.NewError(v1.CodeInvalidRequest,
			"define can only advance with status %q; route changes to accepted behavior through the revision line",
			v1.FeatureFullySpecified)
	}
	switch rec.Status {
	case v1.FeatureFullySpecified, v1.FeatureRevised:
	default:
		return v1.NewError(v1.CodeStaleSpec,
			"feature %s is %s at the canonical branch; publish the fully-specified revision first",
			rec.ID, rec.Status)
	}
	claimRev := toInt(outputs["spec_revision"])
	if rec.SpecRevision != claimRev {
		return v1.NewError(v1.CodeStaleSpec,
			"spec_revision %d does not match the published revision %d of %s",
			claimRev, rec.SpecRevision, rec.ID)
	}
	if len(extractCriteria(rec.Body)) == 0 {
		return v1.NewError(v1.CodeInvalidRequest,
			"feature %s has no acceptance criteria with stable IDs; a buildable definition needs them",
			rec.ID)
	}
	return nil
}

// checkPlan verifies the plan is pinned to the published revision and covers
// every acceptance criterion of the feature.
func (f *Foreman) checkPlan(ctx context.Context, store *runstore.Store, run *runstore.Run,
	rec *v1.FeatureRecord, outputs map[string]any) error {
	if rec == nil {
		return v1.NewError(v1.CodeNotFound, "the planned feature does not exist in the canonical catalog")
	}
	claimRev := toInt(outputs["spec_revision"])
	if rec.SpecRevision != claimRev {
		return v1.NewError(v1.CodeStaleSpec,
			"the plan is pinned to spec_revision %d but the canonical revision is %d; replan",
			claimRev, rec.SpecRevision)
	}
	commit, _ := outputs["canonical_commit"].(string)
	if _, err := f.repo.ResolveCommit(ctx, commit); err != nil {
		return v1.NewError(v1.CodeInvalidRequest,
			"canonical_commit %q does not resolve to a commit", commit)
	}

	planPath, err := f.planFilePath(ctx, store, run.ID)
	if err != nil {
		return err
	}
	data, rerr := os.ReadFile(planPath)
	if rerr != nil {
		return v1.NewError(v1.CodeInvalidRequest,
			"the registered plan file %s is missing; checkpoint the plan before submitting", planPath)
	}
	covered := map[string]bool{}
	for _, token := range idTokenRE.FindAllString(string(data), -1) {
		covered[token] = true
	}
	var uncovered []string
	for _, ac := range extractCriteria(rec.Body) {
		if !covered[ac] {
			uncovered = append(uncovered, ac)
		}
	}
	if len(uncovered) > 0 {
		return v1.NewError(v1.CodeInvalidRequest,
			"the plan does not cover acceptance criteria: %s", strings.Join(uncovered, ", ")).
			WithDetails(map[string]any{"uncovered": uncovered})
	}
	return nil
}

// planFilePath returns the plan file registered with the latest checkpoint.
func (f *Foreman) planFilePath(ctx context.Context, store *runstore.Store, runID string) (string, error) {
	ref, err := f.planFileRef(ctx, store, runID)
	return ref.Path, err
}

// planFileRef returns the plan file reference registered with a checkpoint,
// preferring the explicit plan kind.
func (f *Foreman) planFileRef(ctx context.Context, store *runstore.Store, runID string) (runstore.FileRef, error) {
	var (
		ref      runstore.FileRef
		fallback runstore.FileRef
	)
	err := store.Transaction(ctx, func(tx *runstore.Tx) error {
		refs, rerr := tx.ListFileRefs(runID)
		if rerr != nil {
			return rerr
		}
		for _, item := range refs {
			if item.Kind == "plan" && ref.Path == "" {
				ref = item
			}
			if strings.HasSuffix(item.Path, ".md") && fallback.Path == "" {
				fallback = item
			}
		}
		return nil
	})
	if err != nil {
		return runstore.FileRef{}, err
	}
	if ref.Path == "" {
		ref = fallback
	}
	if ref.Path == "" {
		return runstore.FileRef{}, v1.NewError(v1.CodeInvalidRequest,
			"no plan file is registered with a checkpoint; save the plan under the run directory and checkpoint it")
	}
	return ref, nil
}

// checkImplement requires the implementation to be checkpointed with the
// claimed working SHA before the step can advance.
func (f *Foreman) checkImplement(ctx context.Context, store *runstore.Store, run *runstore.Run,
	outputs map[string]any) error {
	claimSHA, _ := outputs["working_sha"].(string)
	var cp *runstore.Checkpoint
	err := store.Transaction(ctx, func(tx *runstore.Tx) error {
		var rerr error
		cp, rerr = tx.GetCheckpoint(run.ID)
		return rerr
	})
	if err != nil {
		return err
	}
	if cp == nil || cp.WorkingSHA == "" {
		return v1.NewError(v1.CodeInvalidRequest,
			"checkpoint the implementation before submitting the implement step")
	}
	if cp.WorkingSHA != claimSHA {
		return v1.NewError(v1.CodeInvalidRequest,
			"working_sha %s does not match the checkpointed working SHA %s",
			shortSHA(claimSHA), shortSHA(cp.WorkingSHA))
	}
	return nil
}

// checkVerify requires evidence for every acceptance criterion of the
// feature at a real commit.
func (f *Foreman) checkVerify(ctx context.Context, rec *v1.FeatureRecord, outputs map[string]any) error {
	if rec == nil {
		return v1.NewError(v1.CodeNotFound, "the verified feature does not exist in the canonical catalog")
	}
	verified, _ := outputs["verified_commit"].(string)
	if _, err := f.repo.ResolveCommit(ctx, verified); err != nil {
		return v1.NewError(v1.CodeInvalidRequest,
			"verified_commit %q does not resolve to a commit", verified)
	}
	results, perr := parseCriteriaResults(outputs["criteria_results"])
	if perr != nil {
		return perr
	}
	var missing []string
	for _, ac := range extractCriteria(rec.Body) {
		if _, ok := results[ac]; !ok {
			missing = append(missing, ac)
		}
	}
	if len(missing) > 0 {
		return v1.NewError(v1.CodeInvalidRequest,
			"criteria_results does not record an outcome for %s", strings.Join(missing, ", ")).
			WithDetails(map[string]any{"missing_criteria": missing})
	}
	return nil
}

// checkClose is the delivery evidence gate: the pinned specification must
// still be current, the verified commit must be on the canonical branch and
// the delivery publication must be recorded under the claimed operation.
func (f *Foreman) checkClose(ctx context.Context, store *runstore.Store, run *runstore.Run,
	rec *v1.FeatureRecord, feats []runstore.RunFeature, outputs map[string]any) error {
	if rec == nil {
		return v1.NewError(v1.CodeNotFound, "the closing feature does not exist in the canonical catalog")
	}
	var pinned int
	for _, feat := range feats {
		if feat.FeatureID == rec.ID {
			pinned = feat.SpecRevision
		}
	}
	if pinned == 0 {
		return v1.NewError(v1.CodeInternal, "feature %s is not pinned by run %s", rec.ID, run.ID)
	}
	if rec.SpecRevision != pinned {
		return v1.NewError(v1.CodeStaleSpec,
			"a newer specification was accepted (canonical %d, pinned %d); reject the closeout and replan",
			rec.SpecRevision, pinned)
	}
	implRev := toInt(outputs["implemented_revision"])
	if implRev != pinned {
		return v1.NewError(v1.CodeInvalidRequest,
			"implemented_revision %d must equal the pinned spec revision %d", implRev, pinned)
	}

	verifyOut, err := f.attemptOutputs(store, ctx, run.ID, "verify")
	if err != nil {
		return err
	}
	verified, _ := verifyOut["verified_commit"].(string)
	if verified == "" {
		return v1.NewError(v1.CodeInvalidRequest, "the verify step recorded no verified_commit")
	}
	// Reachability is judged against the canonical branch, never the HEAD
	// of the calling worktree: a feature worktree may hold the verified
	// commit while canonical has not integrated it yet.
	cfg := f.cat.Config()
	if cfg == nil {
		return notConfiguredError()
	}
	canonicalSHA, cerr := f.repo.ResolveCommit(ctx, cfg.CanonicalBranch)
	if cerr != nil {
		return cerr
	}
	reachable, rerr := f.repo.IsAncestor(ctx, verified, canonicalSHA)
	if rerr != nil {
		return rerr
	}
	if !reachable {
		return v1.NewError(v1.CodeInvalidRequest,
			"the verified commit %s is not on the canonical branch; integrate before closing",
			shortSHA(verified))
	}

	changeID, _ := outputs["delivery_change_id"].(string)
	deliveryPath := "factory/deliveries/" + changeID + ".json"
	opID, _ := outputs["publication_operation_id"].(string)
	var write *runstore.PendingWrite
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		var rerr error
		write, rerr = tx.GetPendingWrite(opID)
		return rerr
	})
	if err != nil {
		if errors.Is(err, runstore.ErrNotFound) {
			return v1.NewError(v1.CodeInvalidRequest,
				"publication operation %s is not recorded; propose and confirm the delivery publication first", opID)
		}
		return err
	}
	var paths []string
	if uerr := json.Unmarshal([]byte(write.Paths), &paths); uerr != nil {
		return v1.NewError(v1.CodeInternal, "ledger entry %s has malformed paths", opID)
	}
	if !slices.Contains(paths, deliveryPath) {
		return v1.NewError(v1.CodeInvalidRequest,
			"the publication of operation %s does not include the delivery record %s", opID, deliveryPath)
	}
	return nil
}

// attemptOutputs loads the stored outputs of one completed step.
func (f *Foreman) attemptOutputs(store *runstore.Store, ctx context.Context, runID, stepID string) (map[string]any, error) {
	var attempt *runstore.Attempt
	err := store.Transaction(ctx, func(tx *runstore.Tx) error {
		var rerr error
		attempt, rerr = tx.LatestAttempt(runID, stepID)
		return rerr
	})
	if err != nil {
		return nil, err
	}
	if attempt == nil || attempt.ResultSummary == "" {
		return nil, v1.NewError(v1.CodeInvalidRequest,
			"step %s of run %s has not submitted a result yet", stepID, runID)
	}
	var summary struct {
		Outputs map[string]any `json:"outputs"`
	}
	if err := json.Unmarshal([]byte(attempt.ResultSummary), &summary); err != nil {
		return nil, v1.NewError(v1.CodeInternal,
			"the result of step %s is malformed", stepID)
	}
	if summary.Outputs == nil {
		return map[string]any{}, nil
	}
	return summary.Outputs, nil
}

// --- feature revision --------------------------------------------------------

// checkFeatureRevisionStep enforces the revision line: the baseline is
// captured at the current canonical revision, the root spec is revised
// first, the impact queue closes with a disposition for every candidate,
// every affected feature is owned by the run, the revised specs publish
// together before the coordinated plan, and the closeout can only advance
// features whose delivered revision is still current.
func (f *Foreman) checkFeatureRevisionStep(ctx context.Context, store *runstore.Store,
	run *runstore.Run, snapshot *catalog.CatalogSnapshot, stepID string,
	outputs map[string]any) error {
	feats, err := f.readRunFeatures(ctx, run.ID)
	if err != nil {
		return err
	}
	if len(feats) == 0 {
		return v1.NewError(v1.CodeInternal, "run %s pins no features", run.ID)
	}
	rootID := feats[0].FeatureID
	if claimed, _ := outputs["root_feature_id"].(string); claimed != "" {
		rootID = claimed
	}
	rec := snapshot.FeatureByID(rootID)

	switch stepID {
	case "select-baseline":
		return checkSelectBaseline(rec, snapshot, outputs)
	case "revise-root-spec":
		return checkReviseRootSpec(rec, outputs)
	case "impact-search":
		return checkImpactSearch(snapshot, outputs)
	case "disposition":
		return checkDispositions(snapshot, outputs)
	case "impact-closure":
		return f.checkImpactClosure(ctx, store, run, outputs)
	case "resolve-ownership":
		return f.checkResolveOwnership(ctx, store, run, rootID, outputs)
	case "publish-specs":
		return f.checkPublishSpecs(ctx, store, run, snapshot, rootID, outputs)
	case "coordinated-plan":
		return f.checkCoordinatedPlan(ctx, store, run, snapshot, rootID, outputs)
	case "implement":
		return f.checkImplement(ctx, store, run, outputs)
	case "verify-closeout":
		return f.checkRevisionCloseout(ctx, store, run, snapshot, rootID, outputs)
	}
	return nil
}

// checkSelectBaseline captures the baseline at the current canonical
// revision: an implemented root must carry its delivery evidence, and the
// claimed revisions must match what the canonical branch shows.
func checkSelectBaseline(rec *v1.FeatureRecord, snapshot *catalog.CatalogSnapshot,
	outputs map[string]any) error {
	if rec == nil {
		id, _ := outputs["root_feature_id"].(string)
		return v1.NewError(v1.CodeNotFound, "root feature %s does not exist in the canonical catalog", id)
	}
	if rec.Status == v1.FeatureDraft {
		return v1.NewError(v1.CodeInvalidRequest,
			"feature %s is a draft; route draft elaboration through the feature definition line", rec.ID)
	}
	claimRev := toInt(outputs["baseline_spec_revision"])
	if rec.SpecRevision != claimRev {
		return v1.NewError(v1.CodeStaleSpec,
			"baseline_spec_revision %d does not match the canonical revision %d of %s; recapture the baseline",
			claimRev, rec.SpecRevision, rec.ID)
	}
	canonicalImpl := 0
	if rec.ImplementedRevision != nil {
		canonicalImpl = *rec.ImplementedRevision
	}
	claimImpl := toInt(outputs["implemented_revision"])
	if claimImpl != canonicalImpl {
		return v1.NewError(v1.CodeStaleSpec,
			"implemented_revision %d does not match the canonical implemented revision %d of %s",
			claimImpl, canonicalImpl, rec.ID)
	}
	evidence := toStringSlice(outputs["delivery_evidence"])
	if canonicalImpl > 0 && len(evidence) == 0 {
		return v1.NewError(v1.CodeInvalidRequest,
			"the implemented root feature %s needs its delivery evidence", rec.ID)
	}
	known := map[string]bool{}
	for _, del := range snapshot.Deliveries {
		known[del.ChangeID] = true
	}
	var unresolved []string
	for _, id := range evidence {
		if !known[id] {
			unresolved = append(unresolved, "delivery evidence "+id)
		}
	}
	if len(unresolved) > 0 {
		return notFoundError("the baseline evidence does not resolve", unresolved)
	}
	return nil
}

// checkReviseRootSpec requires the root revision to increment the canonical
// revision and the behavioral diff to be shown.
func checkReviseRootSpec(rec *v1.FeatureRecord, outputs map[string]any) error {
	if rec == nil {
		return v1.NewError(v1.CodeNotFound, "the root feature does not exist in the canonical catalog")
	}
	rev := toInt(outputs["root_spec_revision"])
	if rev != rec.SpecRevision+1 {
		return v1.NewError(v1.CodeStaleSpec,
			"the revised root spec must increment the canonical revision %d of %s (got %d); rebaseline if the canonical moved",
			rec.SpecRevision, rec.ID, rev)
	}
	if diff, _ := outputs["behavioral_diff"].(string); strings.TrimSpace(diff) == "" {
		return v1.NewError(v1.CodeInvalidRequest,
			"behavioral_diff must show the behavioral change of the root spec")
	}
	return nil
}

// checkImpactSearch requires the search to have examined real catalog
// features.
func checkImpactSearch(snapshot *catalog.CatalogSnapshot, outputs map[string]any) error {
	examined := toStringSlice(outputs["candidates_examined"])
	if len(examined) == 0 {
		return v1.NewError(v1.CodeInvalidRequest,
			"candidates_examined is required; search the reference graph from the root diff")
	}
	var unknown []string
	for _, id := range examined {
		if snapshot.FeatureByID(id) == nil {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		return notFoundError("examined candidates are not catalog features", unknown)
	}
	return nil
}

// dispositionEntry is one recorded review decision of the disposition step.
type dispositionEntry struct {
	FeatureID   string
	Disposition string
	Reason      string
}

// parseDispositions accepts the list of disposition records of the step.
func parseDispositions(value any) ([]dispositionEntry, error) {
	list, ok := value.([]any)
	if !ok {
		return nil, v1.NewError(v1.CodeInvalidRequest,
			"dispositions_recorded must be a list of {feature_id, disposition, reason} objects")
	}
	var out []dispositionEntry
	for _, item := range list {
		obj, ok := item.(map[string]any)
		if !ok {
			return nil, v1.NewError(v1.CodeInvalidRequest,
				"dispositions_recorded entries must be objects with feature_id, disposition and reason")
		}
		id, _ := obj["feature_id"].(string)
		disp, _ := obj["disposition"].(string)
		reason, _ := obj["reason"].(string)
		if id == "" || disp == "" {
			return nil, v1.NewError(v1.CodeInvalidRequest,
				"dispositions_recorded entries need feature_id and disposition")
		}
		out = append(out, dispositionEntry{FeatureID: id, Disposition: disp, Reason: reason})
	}
	return out, nil
}

// checkDispositions validates the recorded review decisions: every
// classification is known, and no-impact and blocked decisions carry the
// reason tied to the behavior under review.
func checkDispositions(snapshot *catalog.CatalogSnapshot, outputs map[string]any) error {
	entries, err := parseDispositions(outputs["dispositions_recorded"])
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return v1.NewError(v1.CodeInvalidRequest, "dispositions_recorded is empty")
	}
	for _, e := range entries {
		if snapshot.FeatureByID(e.FeatureID) == nil {
			return v1.NewError(v1.CodeNotFound,
				"dispositioned feature %s does not exist in the canonical catalog", e.FeatureID)
		}
		switch e.Disposition {
		case string(v1.DispositionSpecChangeRequired), string(v1.DispositionImplementationOnly):
		case string(v1.DispositionNoImpact):
			if strings.TrimSpace(e.Reason) == "" {
				return v1.NewError(v1.CodeInvalidRequest,
					"the no_impact disposition of %s needs a reason tied to the behavior under review", e.FeatureID)
			}
		case string(v1.DispositionBlocked):
			if strings.TrimSpace(e.Reason) == "" {
				return v1.NewError(v1.CodeInvalidRequest,
					"the blocked disposition of %s must record the explicit question or conflicting run", e.FeatureID)
			}
		default:
			return v1.NewError(v1.CodeInvalidRequest,
				"disposition %q of %s is not one of %s, %s, %s, %s",
				e.Disposition, e.FeatureID,
				v1.DispositionSpecChangeRequired, v1.DispositionImplementationOnly,
				v1.DispositionNoImpact, v1.DispositionBlocked)
		}
	}
	return nil
}

// checkImpactClosure requires the queue to be empty, every register
// candidate to carry a disposition and no candidate to remain blocked.
func (f *Foreman) checkImpactClosure(ctx context.Context, store *runstore.Store,
	run *runstore.Run, outputs map[string]any) error {
	if queue, _ := outputs["queue_empty"].(bool); !queue {
		return v1.NewError(v1.CodeInvalidRequest,
			"the impact queue is not empty; keep searching and dispositioning until closure")
	}
	if all, _ := outputs["all_candidates_disposed"].(bool); !all {
		return v1.NewError(v1.CodeInvalidRequest,
			"every impact candidate needs a disposition before closure")
	}
	var (
		unresolved int
		candidates []runstore.ImpactCandidate
	)
	err := store.Transaction(ctx, func(tx *runstore.Tx) error {
		n, nerr := tx.CountUnresolvedImpact(run.ID)
		if nerr != nil {
			return nerr
		}
		list, lerr := tx.ListImpactCandidates(run.ID)
		if lerr != nil {
			return lerr
		}
		unresolved, candidates = n, list
		return nil
	})
	if err != nil {
		return err
	}
	if unresolved > 0 {
		return v1.NewError(v1.CodeInvalidRequest,
			"%d impact candidates still await a disposition", unresolved).
			WithDetails(map[string]any{"unresolved": unresolved})
	}
	for _, c := range candidates {
		if c.Disposition == string(v1.DispositionBlocked) {
			return v1.NewError(v1.CodeBlockedByRun,
				"impact candidate %s is blocked (%s); resolve it before closure",
				c.FeatureID, c.DispositionReason).
				WithDetails(map[string]any{"feature_id": c.FeatureID})
		}
	}
	return nil
}

// latestDispositions returns the most recent disposition per feature of the
// run's impact register.
func latestDispositions(ctx context.Context, store *runstore.Store, runID string) (map[string]string, error) {
	var candidates []runstore.ImpactCandidate
	err := store.Transaction(ctx, func(tx *runstore.Tx) error {
		list, lerr := tx.ListImpactCandidates(runID)
		if lerr != nil {
			return lerr
		}
		candidates = list
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, c := range candidates { // ordered by inspection time; last wins
		out[c.FeatureID] = c.Disposition
	}
	return out, nil
}

// affectedFeatures returns the root plus every feature whose latest
// disposition is a spec change or an implementation-only repair.
func affectedFeatures(rootID string, dispositions map[string]string) []string {
	seen := map[string]bool{rootID: true}
	out := []string{rootID}
	for _, id := range sortedMapKeys(dispositions) {
		if seen[id] {
			continue
		}
		switch dispositions[id] {
		case string(v1.DispositionSpecChangeRequired), string(v1.DispositionImplementationOnly):
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

// checkResolveOwnership requires every affected implementation feature to
// be claimed by this run; a claim of another run blocks until that run is
// finished or the claim is transferred explicitly.
func (f *Foreman) checkResolveOwnership(ctx context.Context, store *runstore.Store,
	run *runstore.Run, rootID string, outputs map[string]any) error {
	collected := toStringSlice(outputs["claims_collected"])
	if len(collected) == 0 {
		return v1.NewError(v1.CodeInvalidRequest, "claims_collected is required")
	}
	for _, t := range toStringSlice(outputs["transfers"]) {
		if !slices.Contains(collected, t) {
			return v1.NewError(v1.CodeInvalidRequest,
				"transferred feature %s was not collected", t)
		}
	}
	dispositions, err := latestDispositions(ctx, store, run.ID)
	if err != nil {
		return err
	}
	affected := affectedFeatures(rootID, dispositions)
	claims := map[string]*runstore.Claim{}
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		for _, id := range affected {
			claim, gerr := tx.GetClaim(id)
			if gerr != nil && !errors.Is(gerr, runstore.ErrNotFound) {
				return gerr
			}
			claims[id] = claim
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, id := range affected {
		claim := claims[id]
		if claim == nil {
			return v1.NewError(v1.CodeInvalidRequest,
				"affected feature %s is not claimed; collect its claim with claim_features", id).
				WithDetails(map[string]any{"feature_id": id})
		}
		if claim.RunID != run.ID {
			return v1.NewError(v1.CodeBlockedByRun,
				"feature %s is claimed by run %s; finish that run or transfer the claim explicitly",
				id, claim.RunID).
				WithDetails(map[string]any{"feature_id": id, "owner_run": claim.RunID})
		}
		if !slices.Contains(collected, id) {
			return v1.NewError(v1.CodeInvalidRequest,
				"claims_collected omits the affected feature %s", id).
				WithDetails(map[string]any{"feature_id": id})
		}
	}
	return nil
}

// checkPublishSpecs requires the revised specs to have published together
// before the step completes: the change set carries every revised feature
// document and the catalog lists every revised feature as revised.
func (f *Foreman) checkPublishSpecs(ctx context.Context, store *runstore.Store,
	run *runstore.Run, snapshot *catalog.CatalogSnapshot, rootID string, outputs map[string]any) error {
	opID, _ := outputs["publication_operation_id"].(string)
	revised := toStringSlice(outputs["revised_feature_ids"])
	if opID == "" || len(revised) == 0 {
		return v1.NewError(v1.CodeInvalidRequest,
			"publication_operation_id and revised_feature_ids are required")
	}
	var write *runstore.PendingWrite
	err := store.Transaction(ctx, func(tx *runstore.Tx) error {
		w, gerr := tx.GetPendingWrite(opID)
		if gerr != nil {
			if errors.Is(gerr, runstore.ErrNotFound) {
				return v1.NewError(v1.CodeInvalidRequest,
					"publication operation %s is not recorded; propose and confirm the spec publication first", opID)
			}
			return gerr
		}
		write = w
		return nil
	})
	if err != nil {
		return err
	}
	var paths []string
	if uerr := json.Unmarshal([]byte(write.Paths), &paths); uerr != nil {
		return v1.NewError(v1.CodeInternal, "ledger entry %s has malformed paths", opID)
	}
	dispositions, derr := latestDispositions(ctx, store, run.ID)
	if derr != nil {
		return derr
	}
	if !slices.Contains(revised, rootID) {
		return v1.NewError(v1.CodeInvalidRequest,
			"the root spec %s must publish together with the dependent specs", rootID)
	}
	for _, id := range revised {
		rec := snapshot.FeatureByID(id)
		if rec == nil {
			return v1.NewError(v1.CodeNotFound,
				"revised feature %s does not exist in the canonical catalog", id)
		}
		if id != rootID && dispositions[id] != string(v1.DispositionSpecChangeRequired) {
			return v1.NewError(v1.CodeInvalidRequest,
				"feature %s was not dispositioned needs-spec-change; revise its spec or drop it from the change set", id)
		}
		if !slices.Contains(paths, rec.Path) {
			return v1.NewError(v1.CodeInvalidRequest,
				"the publication of operation %s does not include the spec of %s", opID, id)
		}
		if rec.Status != v1.FeatureRevised {
			return v1.NewError(v1.CodePublicationPending,
				"the catalog does not list %s as revised yet; confirm the publication on the canonical branch", id).
				WithDetails(map[string]any{"feature_id": id, "status": string(rec.Status)})
		}
	}
	return nil
}

// checkCoordinatedPlan requires the plan to cover every affected feature
// and its acceptance criteria, pinned to the checkpointed plan digest.
func (f *Foreman) checkCoordinatedPlan(ctx context.Context, store *runstore.Store,
	run *runstore.Run, snapshot *catalog.CatalogSnapshot, rootID string, outputs map[string]any) error {
	affected := toStringSlice(outputs["affected_feature_ids"])
	if len(affected) == 0 {
		return v1.NewError(v1.CodeInvalidRequest, "affected_feature_ids is required")
	}
	dispositions, err := latestDispositions(ctx, store, run.ID)
	if err != nil {
		return err
	}
	allowed := map[string]bool{}
	for _, id := range affectedFeatures(rootID, dispositions) {
		allowed[id] = true
	}
	var unknown, outside []string
	for _, id := range affected {
		if snapshot.FeatureByID(id) == nil {
			unknown = append(unknown, id)
			continue
		}
		if !allowed[id] {
			outside = append(outside, id)
		}
	}
	if len(unknown) > 0 {
		return notFoundError("affected features do not exist in the canonical catalog", unknown)
	}
	if len(outside) > 0 {
		return v1.NewError(v1.CodeInvalidRequest,
			"features outside the accepted change set cannot join the coordinated plan: %s",
			strings.Join(outside, ", ")).WithDetails(map[string]any{"outside": outside})
	}

	ref, rerr := f.planFileRef(ctx, store, run.ID)
	if rerr != nil {
		return rerr
	}
	if claim, _ := outputs["plan_digest"].(string); claim != "" && claim != ref.Digest {
		return v1.NewError(v1.CodeInvalidRequest,
			"plan_digest does not match the checkpointed plan file")
	}
	data, rerr := os.ReadFile(ref.Path)
	if rerr != nil {
		return v1.NewError(v1.CodeInvalidRequest,
			"the registered plan file %s is missing; checkpoint the plan before submitting", ref.Path)
	}
	covered := map[string]bool{}
	for _, token := range idTokenRE.FindAllString(string(data), -1) {
		covered[token] = true
	}
	var uncovered []string
	for _, id := range affected {
		if !covered[id] {
			uncovered = append(uncovered, id)
		}
		rec := snapshot.FeatureByID(id)
		if rec == nil {
			continue
		}
		for _, ac := range extractCriteria(rec.Body) {
			if !covered[ac] {
				uncovered = append(uncovered, ac+" of "+id)
			}
		}
	}
	if len(uncovered) > 0 {
		return v1.NewError(v1.CodeInvalidRequest,
			"the coordinated plan does not cover: %s", strings.Join(uncovered, ", ")).
			WithDetails(map[string]any{"uncovered": uncovered})
	}
	return nil
}

// checkRevisionCloseout is the delivery evidence gate of the revision line:
// the integration commit must be on the canonical branch and the delivery
// record may only advance features whose delivered revision is still the
// current canonical one — stale evidence can never mark a feature
// implemented.
func (f *Foreman) checkRevisionCloseout(ctx context.Context, store *runstore.Store,
	run *runstore.Run, snapshot *catalog.CatalogSnapshot, rootID string, outputs map[string]any) error {
	verified, _ := outputs["verified_commit"].(string)
	integrated, _ := outputs["integrated_sha"].(string)
	if _, verr := f.repo.ResolveCommit(ctx, verified); verr != nil {
		return v1.NewError(v1.CodeInvalidRequest,
			"verified_commit %q does not resolve to a commit", verified)
	}
	if _, ierr := f.repo.ResolveCommit(ctx, integrated); ierr != nil {
		return v1.NewError(v1.CodeInvalidRequest,
			"integrated_sha %q does not resolve to a commit", integrated)
	}
	cfg := f.cat.Config()
	if cfg == nil {
		return notConfiguredError()
	}
	canonicalSHA, cerr := f.repo.ResolveCommit(ctx, cfg.CanonicalBranch)
	if cerr != nil {
		return cerr
	}
	reachable, rerr := f.repo.IsAncestor(ctx, integrated, canonicalSHA)
	if rerr != nil {
		return rerr
	}
	if !reachable {
		return v1.NewError(v1.CodeInvalidRequest,
			"the integration commit %s is not on the canonical branch; integrate before closing",
			shortSHA(integrated))
	}

	changeID, _ := outputs["delivery_change_id"].(string)
	deliveryPath := "factory/deliveries/" + changeID + ".json"
	write, err := f.writeForDelivery(ctx, store, run.ID, deliveryPath)
	if err != nil {
		return err
	}
	record, err := f.deliveryRecord(ctx, snapshot, write, changeID, deliveryPath)
	if err != nil {
		return err
	}
	if record.VerifiedCommit != integrated {
		return v1.NewError(v1.CodeInvalidRequest,
			"the delivery record was verified at %s, not at the integration commit %s",
			shortSHA(record.VerifiedCommit), shortSHA(integrated))
	}

	pubOut, perr := f.attemptOutputs(store, ctx, run.ID, "publish-specs")
	if perr != nil {
		return perr
	}
	revised := toStringSlice(pubOut["revised_feature_ids"])
	var paths []string
	if uerr := json.Unmarshal([]byte(write.Paths), &paths); uerr != nil {
		return v1.NewError(v1.CodeInternal, "ledger entry %s has malformed paths", write.ID)
	}
	delivered := map[string]bool{}
	for _, df := range record.Features {
		delivered[df.FeatureID] = true
		rec := snapshot.FeatureByID(df.FeatureID)
		if rec == nil {
			return v1.NewError(v1.CodeNotFound,
				"delivered feature %s does not exist in the canonical catalog", df.FeatureID)
		}
		if rec.SpecRevision != df.SpecRevision {
			return v1.NewError(v1.CodeStaleSpec,
				"a newer specification was accepted for %s (canonical %d, delivery %d); stale evidence cannot advance the feature",
				df.FeatureID, rec.SpecRevision, df.SpecRevision).
				WithDetails(map[string]any{
					"feature_id": df.FeatureID, "canonical": rec.SpecRevision, "delivery": df.SpecRevision,
				})
		}
		if df.ImplementedRevision != df.SpecRevision {
			return v1.NewError(v1.CodeInvalidRequest,
				"the delivery advances %s to implemented_revision %d but delivers spec revision %d",
				df.FeatureID, df.ImplementedRevision, df.SpecRevision)
		}
		if df.FeatureID != rootID && !slices.Contains(revised, df.FeatureID) {
			return v1.NewError(v1.CodeInvalidRequest,
				"feature %s was not part of this revision", df.FeatureID)
		}
		if !slices.Contains(paths, rec.Path) {
			return v1.NewError(v1.CodeInvalidRequest,
				"the closeout publication does not include the status update of %s", df.FeatureID)
		}
	}
	var omitted []string
	for _, id := range revised {
		if !delivered[id] {
			omitted = append(omitted, id)
		}
	}
	if len(omitted) > 0 {
		return v1.NewError(v1.CodeInvalidRequest,
			"the delivery record omits revised features: %s; a failed feature keeps the whole change set open",
			strings.Join(omitted, ", ")).WithDetails(map[string]any{"omitted": omitted})
	}
	return nil
}

// writeForDelivery finds the ledger entry of the run carrying one delivery
// record path.
func (f *Foreman) writeForDelivery(ctx context.Context, store *runstore.Store,
	runID, deliveryPath string) (*runstore.PendingWrite, error) {
	var writes []runstore.PendingWrite
	err := store.Transaction(ctx, func(tx *runstore.Tx) error {
		list, lerr := tx.ListPendingWrites(runID, "", false)
		if lerr != nil {
			return lerr
		}
		writes = list
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i := range writes {
		var paths []string
		if uerr := json.Unmarshal([]byte(writes[i].Paths), &paths); uerr != nil {
			continue
		}
		if slices.Contains(paths, deliveryPath) {
			return &writes[i], nil
		}
	}
	return nil, v1.NewError(v1.CodeInvalidRequest,
		"the delivery publication for %s is not recorded; propose and confirm it first", deliveryPath)
}

// deliveryRecord loads one delivery record from the canonical catalog or,
// while its publication is still pending, from the proposal commit.
func (f *Foreman) deliveryRecord(ctx context.Context, snapshot *catalog.CatalogSnapshot,
	write *runstore.PendingWrite, changeID, deliveryPath string) (*v1.DeliveryRecord, error) {
	for _, del := range snapshot.Deliveries {
		if del.ChangeID == changeID {
			return del, nil
		}
	}
	data, err := f.repo.ShowFile(ctx, write.ProposalRef, deliveryPath)
	if err != nil {
		return nil, v1.NewError(v1.CodeInvalidRequest,
			"the delivery record %s is not published and its proposal is unreadable: %v", deliveryPath, err)
	}
	var record v1.DeliveryRecord
	if uerr := json.Unmarshal(data, &record); uerr != nil {
		return nil, v1.NewError(v1.CodeInternal, "the delivery record %s is malformed", deliveryPath)
	}
	if record.ChangeID != changeID || record.VerifiedCommit == "" {
		return nil, v1.NewError(v1.CodeInternal, "the delivery record %s is malformed", deliveryPath)
	}
	return &record, nil
}

// sortedMapKeys returns the keys of a map in lexical order.
func sortedMapKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// --- helpers ---------------------------------------------------------------

var criterionRE = regexp.MustCompile(`(AC-[A-Za-z0-9]+)\s*:`)

// extractCriteria returns the stable acceptance criterion IDs of a spec body.
func extractCriteria(body string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range criterionRE.FindAllStringSubmatch(body, -1) {
		id := m[1]
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// parseCriteriaResults accepts a list of {criterion_id, outcome} objects or
// a criterion→outcome map and validates the outcomes.
func parseCriteriaResults(value any) (map[string]string, error) {
	out := map[string]string{}
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			obj, ok := item.(map[string]any)
			if !ok {
				return nil, v1.NewError(v1.CodeInvalidRequest,
					"criteria_results entries must be objects with criterion_id and outcome")
			}
			id, _ := obj["criterion_id"].(string)
			outcome, _ := obj["outcome"].(string)
			if id == "" || outcome == "" {
				return nil, v1.NewError(v1.CodeInvalidRequest,
					"criteria_results entries need criterion_id and outcome")
			}
			if err := validOutcome(id, outcome); err != nil {
				return nil, err
			}
			out[id] = outcome
		}
	case map[string]any:
		for id, outcome := range v {
			str, ok := outcome.(string)
			if !ok {
				return nil, v1.NewError(v1.CodeInvalidRequest,
					"criteria_results for %s must be an outcome string", id)
			}
			if err := validOutcome(id, str); err != nil {
				return nil, err
			}
			out[id] = str
		}
	default:
		return nil, v1.NewError(v1.CodeInvalidRequest,
			"criteria_results must be a list of criterion outcomes or a criterion→outcome map")
	}
	if len(out) == 0 {
		return nil, v1.NewError(v1.CodeInvalidRequest, "criteria_results is empty")
	}
	return out, nil
}

func validOutcome(id, outcome string) error {
	switch outcome {
	case "pass", "fail", "manual":
		return nil
	}
	return v1.NewError(v1.CodeInvalidRequest,
		"outcome %q of %s must be pass, fail or manual", outcome, id)
}

// toStringSlice converts a decoded JSON array (or single string) to []string.
func toStringSlice(value any) []string {
	var out []string
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
	case string:
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// toInt converts a decoded JSON number to int.
func toInt(value any) int {
	switch v := value.(type) {
	case float64:
		return int(v)
	case int:
		return v
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	}
	return 0
}

func notFoundError(what string, missing []string) error {
	return v1.NewError(v1.CodeNotFound, "%s: %s", what, strings.Join(missing, ", ")).
		WithDetails(map[string]any{"missing": missing})
}

func dedupeSorted(values []string) []string {
	slices.Sort(values)
	return slices.Compact(values)
}
