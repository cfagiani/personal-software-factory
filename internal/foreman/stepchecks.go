// Semantic step validation for the assembly lines. The foreman kernel only
// checks that required output keys exist; this file enforces what the
// workflows mean: a buildable definition, a plan covering every acceptance
// criterion, a checkpointed implementation, criterion evidence and a close
// that can only advance a feature whose verified commit reached the
// canonical branch without a newer specification appearing.
//
// All Git, catalog and run-file reads happen before the submission
// transaction starts, never inside it.
package foreman

import (
	"context"
	"encoding/json"
	"errors"
	"os"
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
		return f.checkProjectDefinitionStep(snapshot, step.ID, in.Outputs)
	case "feature-implementation":
		return f.checkFeatureImplementationStep(ctx, store, run, snapshot, step.ID, in.Outputs)
	default:
		return nil // the revision line grows its own checks with phase 6
	}
}

// --- project definition ---------------------------------------------------

// checkProjectDefinitionStep validates the baseline publication: the caller
// must read the canonical commit after publishing, and the baseline must be
// complete with every architecture reference resolved.
func (f *Foreman) checkProjectDefinitionStep(snapshot *catalog.CatalogSnapshot,
	stepID string, outputs map[string]any) error {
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
	var (
		planPath string
		fallback string
	)
	err := store.Transaction(ctx, func(tx *runstore.Tx) error {
		refs, rerr := tx.ListFileRefs(runID)
		if rerr != nil {
			return rerr
		}
		for _, ref := range refs {
			if ref.Kind == "plan" && planPath == "" {
				planPath = ref.Path
			}
			if strings.HasSuffix(ref.Path, ".md") && fallback == "" {
				fallback = ref.Path
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if planPath == "" {
		planPath = fallback
	}
	if planPath == "" {
		return "", v1.NewError(v1.CodeInvalidRequest,
			"no plan file is registered with a checkpoint; save the plan under the run directory and checkpoint it")
	}
	return planPath, nil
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
