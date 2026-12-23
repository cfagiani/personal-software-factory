package foreman_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/catalog"
	"github.com/cfagiani/personal-software-factory/internal/foreman"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/runstore"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

const projectYAML = `schema_version: 1
project_id: 3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d
canonical_branch: main
`

// fixtureProjectID matches the project_id of projectYAML.
const fixtureProjectID = "3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d"

// newForemanRepo builds a temporary repository with the catalog fixture and
// a Foreman over it.
func newForemanRepo(t *testing.T) (string, *foreman.Foreman) {
	t.Helper()
	root := testutil.NewRepo(t)
	copyTree(t, filepath.Join("..", "catalog", "testdata", "good", "factory"), filepath.Join(root, "factory"))
	testutil.WriteFile(t, root, "factory/project.yaml", projectYAML)
	testutil.CommitAll(t, root, "seed catalog")

	repo, err := gitstore.Discover(context.Background(), root)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	cfg, _, err := repo.LoadProjectConfig(context.Background())
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	fm := foreman.New(repo, catalog.New(repo, cfg), nil)
	t.Cleanup(func() { fm.Close() })
	return root, fm
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(src, path)
		if relErr != nil {
			return relErr
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copy tree %s: %v", src, err)
	}
}

func startFeatureRun(t *testing.T, fm *foreman.Foreman, requestID string, features ...string) v1.StartRunOutput {
	t.Helper()
	out, err := fm.StartRun(context.Background(), v1.StartRunInput{
		WorkflowKey: "feature-implementation",
		FeatureIDs:  features,
		RequestID:   requestID,
	})
	if err != nil {
		t.Fatalf("start run: %v", err)
	}
	return out
}

// specifyFeature publishes a fully-specified revision of a draft fixture
// feature with one acceptance criterion, so the feature line can advance it.
func specifyFeature(t *testing.T, root, featureID string) {
	t.Helper()
	rel := filepath.Join("factory", "features", featureID+".md")
	data, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatalf("read fixture %s: %v", featureID, err)
	}
	body := strings.Replace(string(data), "status: draft", "status: fully-specified", 1)
	body += "\n## Acceptance criteria\n\nAC-1: " + featureID + " behaves as specified.\n"
	testutil.WriteFile(t, root, rel, body)
	testutil.CommitAll(t, root, "specify "+featureID)
}

// implOutputs returns the required outputs for one feature-implementation
// step, filled with plausible values.
func implOutputs(stepID string) map[string]any {
	switch stepID {
	case "define":
		return map[string]any{"feature_id": "F-new-seed", "spec_revision": 1, "status": "fully-specified"}
	case "plan":
		return map[string]any{"plan_digest": "abc123", "spec_revision": 1, "canonical_commit": "def456"}
	case "implement":
		return map[string]any{"working_sha": "1111111", "test_summary": "all green"}
	case "verify":
		return map[string]any{"verified_commit": "2222222", "criteria_results": "AC-1 pass"}
	case "close":
		return map[string]any{"delivery_change_id": "CH-999", "implemented_revision": 1, "publication_operation_id": "op-1"}
	}
	return nil
}

func TestStartRunPinsRevisionsAndManifest(t *testing.T) {
	_, fm := newForemanRepo(t)
	out := startFeatureRun(t, fm, "req-1", "F-export-cancel")

	if out.WorkflowKey != "feature-implementation" || out.WorkflowVersion != 1 {
		t.Errorf("workflow pin wrong: %+v", out)
	}
	if len(out.WorkflowDigest) != 64 {
		t.Errorf("digest missing: %q", out.WorkflowDigest)
	}
	if out.PinnedRevisions["F-export-cancel"] != 3 {
		t.Errorf("pinned revision = %d, want 3", out.PinnedRevisions["F-export-cancel"])
	}
	if out.CurrentStep == nil || out.CurrentStep.StepID != "define" {
		t.Fatalf("current step wrong: %+v", out.CurrentStep)
	}
	if out.CurrentStep.Instructions == "" {
		t.Error("current step must carry its instructions")
	}
	if out.Status != v1.RunActive {
		t.Errorf("status = %q", out.Status)
	}

	full, err := fm.GetRun(context.Background(), v1.GetRunInput{RunID: out.RunID})
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Steps) != 5 {
		t.Errorf("steps = %d, want 5", len(full.Steps))
	}
	if full.Steps[0].Status != "current" || full.Steps[1].Status != "pending" {
		t.Errorf("step states wrong: %+v", full.Steps)
	}
	// The manifest pins the feature and its component.
	store, err := fm.Store()
	if err != nil {
		t.Fatal(err)
	}
	var manifest []runstore.ManifestItem
	if err := store.Transaction(context.Background(), func(tx *runstore.Tx) error {
		var merr error
		manifest, merr = tx.ListManifest(out.RunID)
		return merr
	}); err != nil {
		t.Fatal(err)
	}
	kinds := map[string][]string{}
	for _, m := range manifest {
		kinds[m.Kind] = append(kinds[m.Kind], m.RefID)
	}
	if len(kinds["feature"]) != 1 || kinds["feature"][0] != "F-export-cancel" {
		t.Errorf("manifest features = %v", kinds["feature"])
	}
	if len(kinds["component"]) != 1 || kinds["component"][0] != "C-export-worker" {
		t.Errorf("manifest components = %v", kinds["component"])
	}
}

func TestStartRunUnknownFeature(t *testing.T) {
	_, fm := newForemanRepo(t)
	_, err := fm.StartRun(context.Background(), v1.StartRunInput{
		WorkflowKey: "feature-implementation",
		FeatureIDs:  []string{"F-ghost"},
		RequestID:   "req-ghost",
	})
	var de *v1.Error
	if !errors.As(err, &de) || de.Code != v1.CodeNotFound {
		t.Errorf("expected NOT_FOUND, got %v", err)
	}
}

func TestStartRunProjectMismatch(t *testing.T) {
	_, fm := newForemanRepo(t)
	_, err := fm.StartRun(context.Background(), v1.StartRunInput{
		WorkflowKey: "feature-implementation",
		ProjectID:   "00000000-0000-0000-0000-000000000000",
		RequestID:   "req-bad-project",
	})
	var de *v1.Error
	if !errors.As(err, &de) || de.Code != v1.CodeInvalidRequest {
		t.Errorf("expected INVALID_REQUEST, got %v", err)
	}
}

func TestStartRunIdempotencyAndConflict(t *testing.T) {
	_, fm := newForemanRepo(t)
	first := startFeatureRun(t, fm, "req-idem", "F-new-seed")
	retry := startFeatureRun(t, fm, "req-idem", "F-new-seed")

	if retry.RunID != first.RunID {
		t.Errorf("retry run %q != first %q", retry.RunID, first.RunID)
	}
	if !retry.RequestReused {
		t.Error("retry must report RequestReused")
	}

	// Same request key with different content is a conflict.
	_, err := fm.StartRun(context.Background(), v1.StartRunInput{
		WorkflowKey: "feature-implementation",
		FeatureIDs:  []string{"F-export-cancel"},
		RequestID:   "req-idem",
	})
	var de *v1.Error
	if !errors.As(err, &de) || de.Code != v1.CodeConflict {
		t.Errorf("expected CONFLICT, got %v", err)
	}
}

func TestStartRunBlockedByOtherRun(t *testing.T) {
	_, fm := newForemanRepo(t)
	startFeatureRun(t, fm, "req-owner", "F-new-seed")

	_, err := fm.StartRun(context.Background(), v1.StartRunInput{
		WorkflowKey: "feature-implementation",
		FeatureIDs:  []string{"F-new-seed"},
		RequestID:   "req-challenger",
	})
	var de *v1.Error
	if !errors.As(err, &de) || de.Code != v1.CodeBlockedByRun {
		t.Fatalf("expected BLOCKED_BY_RUN, got %v", err)
	}
	owner, _ := de.Details["blocking_run_id"].(string)
	if owner == "" {
		t.Errorf("error must name the blocking run: %+v", de.Details)
	}

	// A run over a different feature is unaffected.
	other := startFeatureRun(t, fm, "req-other", "F-import-retries")
	if other.RunID == "" {
		t.Error("unrelated run failed to start")
	}
}

func TestClaimStepGenerationFencing(t *testing.T) {
	_, fm := newForemanRepo(t)
	ctx := context.Background()
	run := startFeatureRun(t, fm, "req-claim", "F-new-seed")

	first, err := fm.ClaimStep(ctx, v1.ClaimStepInput{RunID: run.RunID, StepID: "define", RequestID: "claim-1"})
	if err != nil {
		t.Fatalf("first claim: %v", err)
	}
	if first.Generation != 1 || first.AttemptID == "" {
		t.Fatalf("first claim wrong: %+v", first)
	}
	if len(first.FeatureClaims) != 1 || first.FeatureClaims[0] != "F-new-seed" {
		t.Errorf("feature claims wrong: %v", first.FeatureClaims)
	}

	// Renewing with the live generation keeps the same attempt.
	renewed, err := fm.ClaimStep(ctx, v1.ClaimStepInput{RunID: run.RunID, StepID: "define", Generation: 1, RequestID: "claim-2"})
	if err != nil {
		t.Fatalf("renew: %v", err)
	}
	if renewed.AttemptID != first.AttemptID || renewed.Generation != 1 {
		t.Errorf("renew changed the attempt: %+v vs %+v", renewed, first)
	}

	// Claiming afresh supersedes and advances the generation.
	fresh, err := fm.ClaimStep(ctx, v1.ClaimStepInput{RunID: run.RunID, StepID: "define", RequestID: "claim-3"})
	if err != nil {
		t.Fatalf("fresh claim: %v", err)
	}
	if fresh.Generation != 2 || fresh.AttemptID == first.AttemptID {
		t.Errorf("fresh claim wrong: %+v", fresh)
	}

	// The old generation is now stale.
	_, err = fm.ClaimStep(ctx, v1.ClaimStepInput{RunID: run.RunID, StepID: "define", Generation: 1, RequestID: "claim-4"})
	var de *v1.Error
	if !errors.As(err, &de) || de.Code != v1.CodeStaleClaim {
		t.Errorf("expected STALE_CLAIM, got %v", err)
	}

	// Claiming a non-current step fails.
	_, err = fm.ClaimStep(ctx, v1.ClaimStepInput{RunID: run.RunID, StepID: "plan", RequestID: "claim-5"})
	if !errors.As(err, &de) || de.Code != v1.CodeInvalidRequest {
		t.Errorf("expected INVALID_REQUEST for non-current step, got %v", err)
	}
}

func TestSubmitResultValidatesOutputsAndAdvances(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	specifyFeature(t, root, "F-new-seed")
	run := startFeatureRun(t, fm, "req-submit", "F-new-seed")
	if _, err := fm.ClaimStep(ctx, v1.ClaimStepInput{RunID: run.RunID, StepID: "define", RequestID: "claim-1"}); err != nil {
		t.Fatal(err)
	}

	// Missing required outputs are refused.
	_, err := fm.SubmitResult(ctx, v1.SubmitResultInput{
		RunID: run.RunID, StepID: "define", Generation: 1,
		Outputs:   map[string]any{"feature_id": "F-new-seed"},
		RequestID: "submit-1",
	})
	var de *v1.Error
	if !errors.As(err, &de) || de.Code != v1.CodeInvalidRequest {
		t.Fatalf("expected INVALID_REQUEST, got %v", err)
	}
	missing, _ := de.Details["missing_outputs"].([]string)
	if len(missing) != 2 {
		t.Errorf("missing outputs = %v, want spec_revision and status", missing)
	}

	// A stale generation cannot submit.
	_, err = fm.SubmitResult(ctx, v1.SubmitResultInput{
		RunID: run.RunID, StepID: "define", Generation: 99,
		Outputs: implOutputs("define"), RequestID: "submit-2",
	})
	if !errors.As(err, &de) || de.Code != v1.CodeStaleClaim {
		t.Errorf("expected STALE_CLAIM, got %v", err)
	}

	out, err := fm.SubmitResult(ctx, v1.SubmitResultInput{
		RunID: run.RunID, StepID: "define", Generation: 1,
		Outputs:   implOutputs("define"),
		CodeRefs:  []string{"factory/features/F-new-seed.md"},
		RequestID: "submit-3",
	})
	if err != nil {
		t.Fatalf("submit: %v", err)
	}
	if out.StepCompleted != "define" || out.NextStep == nil || out.NextStep.StepID != "plan" {
		t.Errorf("advance wrong: %+v", out)
	}
}

func TestBlockerPausesAndResumes(t *testing.T) {
	_, fm := newForemanRepo(t)
	ctx := context.Background()
	run := startFeatureRun(t, fm, "req-block", "F-new-seed")
	if _, err := fm.ClaimStep(ctx, v1.ClaimStepInput{RunID: run.RunID, StepID: "define", RequestID: "claim-1"}); err != nil {
		t.Fatal(err)
	}

	out, err := fm.SubmitResult(ctx, v1.SubmitResultInput{
		RunID: run.RunID, StepID: "define", Generation: 1,
		Outputs:   implOutputs("define"),
		Blocker:   &v1.BlockerInput{Kind: v1.BlockerQuestion, Message: "Which retention window applies?"},
		RequestID: "submit-block",
	})
	if err != nil {
		t.Fatalf("block: %v", err)
	}
	if out.RunStatus != v1.RunPaused || len(out.Blockers) != 1 {
		t.Fatalf("pause wrong: %+v", out)
	}
	blockerID := out.Blockers[0].ID

	// While paused, claiming fails.
	_, err = fm.ClaimStep(ctx, v1.ClaimStepInput{RunID: run.RunID, StepID: "define", RequestID: "claim-paused"})
	var de *v1.Error
	if !errors.As(err, &de) || de.Code != v1.CodeBlockedByRun {
		t.Errorf("expected BLOCKED_BY_RUN while paused, got %v", err)
	}

	// Resolving resumes the run at the same step.
	resolved, err := fm.ResolveBlocker(ctx, v1.ResolveBlockerInput{
		RunID: run.RunID, BlockerID: blockerID, Resolution: "30 days", RequestID: "resolve-1",
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if resolved.RunStatus != v1.RunActive || resolved.CurrentStep == nil || resolved.CurrentStep.StepID != "define" {
		t.Errorf("resume wrong: %+v", resolved)
	}

	// The paused attempt is closed; the step must be claimed again.
	_, err = fm.SubmitResult(ctx, v1.SubmitResultInput{
		RunID: run.RunID, StepID: "define", Generation: 1,
		Outputs: implOutputs("define"), RequestID: "submit-after",
	})
	if !errors.As(err, &de) || de.Code != v1.CodeStaleClaim {
		t.Errorf("expected STALE_CLAIM after blocker, got %v", err)
	}
}

func TestCheckpointStoresStateAndFiles(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	run := startFeatureRun(t, fm, "req-cp", "F-new-seed")
	claim, err := fm.ClaimStep(ctx, v1.ClaimStepInput{RunID: run.RunID, StepID: "define", RequestID: "claim-1"})
	if err != nil {
		t.Fatal(err)
	}

	// Register a temporary plan file under the run directory.
	repo, err := gitstore.Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	runDir := repo.RunDir(run.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(runDir, "plan.md")
	testutil.WriteFile(t, runDir, "plan.md", "# Plan\n- criterion AC-1 → queue test\n")

	out, err := fm.SaveCheckpoint(ctx, v1.SaveCheckpointInput{
		RunID: run.RunID, Generation: claim.Generation,
		Branch: "feature/seed", BaseSHA: "base123", WorkingSHA: "work456",
		LastAcceptedInputs: map[string]any{"feature_id": "F-new-seed"},
		TestProgress:       map[string]string{"AC-1": "pass"},
		NextAction:         "write the plan",
		Files:              []v1.CheckpointFile{{Path: planPath, Kind: "plan"}},
		RequestID:          "cp-1",
	})
	if err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	if out.NextStep == nil || out.NextStep.StepID != "define" {
		t.Errorf("checkpoint must keep the current step: %+v", out)
	}

	full, err := fm.GetRun(ctx, v1.GetRunInput{RunID: run.RunID})
	if err != nil {
		t.Fatal(err)
	}
	if full.Checkpoint == nil || full.Checkpoint.WorkingSHA != "work456" || full.Checkpoint.Dirty {
		t.Fatalf("checkpoint missing: %+v", full.Checkpoint)
	}
	if full.Checkpoint.TestProgress["AC-1"] != "pass" {
		t.Errorf("test progress lost: %+v", full.Checkpoint.TestProgress)
	}
	if full.Checkpoint.LastAcceptedInputs["feature_id"] != "F-new-seed" {
		t.Errorf("inputs lost: %+v", full.Checkpoint.LastAcceptedInputs)
	}

	// A file outside the run directory is refused.
	_, err = fm.SaveCheckpoint(ctx, v1.SaveCheckpointInput{
		RunID: run.RunID, Generation: claim.Generation,
		Files:     []v1.CheckpointFile{{Path: filepath.Join(root, "outside.md"), Kind: "plan"}},
		RequestID: "cp-bad",
	})
	var de *v1.Error
	if !errors.As(err, &de) || de.Code != v1.CodeInvalidRequest {
		t.Errorf("expected INVALID_REQUEST for foreign file, got %v", err)
	}
}

func TestRunCompletesReleasesClaimsAndCleans(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	specifyFeature(t, root, "F-new-seed")
	run := startFeatureRun(t, fm, "req-full", "F-new-seed")

	// Create the run directory so cleanup has something to remove.
	repo, err := gitstore.Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	runDir := repo.RunDir(run.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// One real commit anchors the plan, the checkpoint and the verification.
	sha := testutil.HeadSHA(t, root)

	claimAndSubmit := func(stepID string, outputs map[string]any) v1.SubmitResultOutput {
		t.Helper()
		claim, err := fm.ClaimStep(ctx, v1.ClaimStepInput{
			RunID: run.RunID, StepID: stepID, RequestID: "claim-" + stepID,
		})
		if err != nil {
			t.Fatalf("claim %s: %v", stepID, err)
		}
		out, err := fm.SubmitResult(ctx, v1.SubmitResultInput{
			RunID: run.RunID, StepID: stepID, Generation: claim.Generation,
			Outputs: outputs, RequestID: "submit-" + stepID,
		})
		if err != nil {
			t.Fatalf("submit %s: %v", stepID, err)
		}
		return out
	}

	out := claimAndSubmit("define", implOutputs("define"))
	if out.NextStep == nil || out.NextStep.StepID != "plan" {
		t.Fatalf("define did not advance: %+v", out)
	}

	// The plan is registered with a checkpoint pinned to the real commit.
	testutil.WriteFile(t, runDir, "plan.md", "# Plan\n- AC-1 → export usage dashboard test\n")
	claim, err := fm.ClaimStep(ctx, v1.ClaimStepInput{
		RunID: run.RunID, StepID: "plan", RequestID: "claim-plan",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fm.SaveCheckpoint(ctx, v1.SaveCheckpointInput{
		RunID: run.RunID, Generation: claim.Generation,
		Branch: "feature/seed", BaseSHA: sha, WorkingSHA: sha,
		NextAction: "implement the plan",
		Files:      []v1.CheckpointFile{{Path: filepath.Join(runDir, "plan.md"), Kind: "plan"}},
		RequestID:  "cp-plan",
	}); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	out, err = fm.SubmitResult(ctx, v1.SubmitResultInput{
		RunID: run.RunID, StepID: "plan", Generation: claim.Generation,
		Outputs: map[string]any{
			"plan_digest": "abc123", "spec_revision": 1, "canonical_commit": sha,
		},
		RequestID: "submit-plan",
	})
	if err != nil {
		t.Fatalf("submit plan: %v", err)
	}
	if out.NextStep == nil || out.NextStep.StepID != "implement" {
		t.Fatalf("plan did not advance: %+v", out)
	}

	out = claimAndSubmit("implement", map[string]any{"working_sha": sha, "test_summary": "all green"})
	if out.NextStep == nil || out.NextStep.StepID != "verify" {
		t.Fatalf("implement did not advance: %+v", out)
	}

	out = claimAndSubmit("verify", map[string]any{
		"verified_commit": sha,
		"criteria_results": []any{
			map[string]any{"criterion_id": "AC-1", "outcome": "pass"},
		},
	})
	if out.NextStep == nil || out.NextStep.StepID != "close" {
		t.Fatalf("verify did not advance: %+v", out)
	}

	// The delivery publication is recorded before the closeout submits.
	opID, err := fm.RecordPendingWrite(ctx, run.RunID, fixtureProjectID, "delivery",
		"refs/factory/proposal/CH-999", []string{"factory/deliveries/CH-999.json"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	out = claimAndSubmit("close", map[string]any{
		"delivery_change_id": "CH-999", "implemented_revision": 1,
		"publication_operation_id": opID,
	})
	if out.RunStatus != v1.RunCompleted {
		t.Fatalf("close did not complete the run: %+v", out)
	}

	full, err := fm.GetRun(ctx, v1.GetRunInput{RunID: run.RunID})
	if err != nil {
		t.Fatal(err)
	}
	if full.Status != v1.RunCompleted {
		t.Errorf("status = %q, want completed", full.Status)
	}
	if full.CurrentStep != "" {
		t.Errorf("current step = %q, want empty", full.CurrentStep)
	}
	for _, s := range full.Steps {
		if s.Status != "done" {
			t.Errorf("step %s = %q, want done", s.StepID, s.Status)
		}
	}

	// Claims are released: another run may start on the same feature.
	other := startFeatureRun(t, fm, "req-after", "F-new-seed")
	if other.RunID == run.RunID {
		t.Error("expected a new run after completion")
	}

	// The run directory survives while the delivery publication is pending.
	if _, err := os.Stat(runDir); err != nil {
		t.Errorf("run directory removed while a publication is pending: %v", err)
	}

	// The delivery lands on the canonical branch carrying the operation id;
	// the acknowledgment then releases the temporary files.
	testutil.WriteFile(t, root, filepath.Join("factory", "deliveries", "CH-999.json"),
		`{"schema_version":1,"change_id":"CH-999"}`)
	testutil.CommitAll(t, root, "deliver CH-999\n\noperation-id: "+opID)
	if _, err := fm.AckWrite(ctx, v1.AckWriteInput{OperationID: opID, RequestID: "ack-1"}); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Errorf("run directory survived the acknowledgment: %v", err)
	}
}

func TestPendingWriteLedgerAndAck(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	run := startFeatureRun(t, fm, "req-ledger", "F-new-seed")
	projectID := "3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d"

	opID, err := fm.RecordPendingWrite(ctx, run.RunID, projectID, "docs", "refs/heads/proposal/x",
		[]string{"factory/features/F-new-seed.md"},
		map[string]string{"factory/features/F-new-seed.md": "digest-1"})
	if err != nil {
		t.Fatal(err)
	}

	list, err := fm.ListPendingWrites(ctx, v1.ListPendingWritesInput{RunID: run.RunID})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Writes) != 1 || list.Writes[0].OperationID != opID || list.Writes[0].Status != "pending" {
		t.Fatalf("ledger wrong: %+v", list.Writes)
	}

	// Acknowledging before Git confirms fails with PUBLICATION_PENDING.
	_, err = fm.AckWrite(ctx, v1.AckWriteInput{OperationID: opID, RequestID: "ack-early"})
	var de *v1.Error
	if !errors.As(err, &de) || de.Code != v1.CodePublicationPending {
		t.Fatalf("expected PUBLICATION_PENDING, got %v", err)
	}

	// The entry survives the failed acknowledgment.
	list, err = fm.ListPendingWrites(ctx, v1.ListPendingWritesInput{RunID: run.RunID})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Writes) != 1 {
		t.Errorf("failed ack must keep the entry pending: %+v", list.Writes)
	}

	// Publish a commit on main carrying the operation ID.
	testutil.WriteFile(t, root, "publication-note.txt", "docs publication "+opID+"\n")
	testutil.CommitAll(t, root, "publish docs change "+opID)

	ack, err := fm.AckWrite(ctx, v1.AckWriteInput{OperationID: opID, RequestID: "ack-late"})
	if err != nil {
		t.Fatalf("ack: %v", err)
	}
	if !ack.Reconciled || ack.Status != "acknowledged" || ack.CanonicalCommit == "" {
		t.Errorf("ack wrong: %+v", ack)
	}
	if ack.CanonicalCommit != testutil.HeadSHA(t, root) {
		t.Errorf("canonical commit = %q, want %q", ack.CanonicalCommit, testutil.HeadSHA(t, root))
	}

	// The ledger no longer reports it as pending.
	list, err = fm.ListPendingWrites(ctx, v1.ListPendingWritesInput{RunID: run.RunID})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Writes) != 0 {
		t.Errorf("acknowledged entry still pending: %+v", list.Writes)
	}
}

func TestGetContextAssemblesRunContext(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()

	// Whole-catalog context: every feature plus the grouped artifacts.
	out, err := fm.GetContext(ctx, v1.GetContextInput{})
	if err != nil {
		t.Fatal(err)
	}
	if out.ProjectID != fixtureProjectID || out.View != string(v1.ViewCanonical) {
		t.Errorf("context header wrong: %+v", out)
	}
	if out.Commit == "" || out.SourceRef != "main" {
		t.Errorf("context source wrong: %+v", out)
	}
	if len(out.Features) != 4 {
		t.Errorf("features = %d, want 4", len(out.Features))
	}
	if len(out.Architecture) != 2 || len(out.Components) != 2 || len(out.Standards) != 1 ||
		len(out.Decisions) != 1 || len(out.Changes) != 1 {
		t.Errorf("documents missing: %+v", out)
	}
	for _, doc := range append(out.Architecture, out.Components...) {
		if doc.Digest == "" {
			t.Errorf("document %s has no digest", doc.Path)
		}
	}
	if len(out.Candidates) == 0 {
		t.Error("no candidates discovered")
	}

	// Narrowing to one feature keeps only that feature and its neighbours.
	narrow, err := fm.GetContext(ctx, v1.GetContextInput{FeatureIDs: []string{"F-job-queue"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(narrow.Features) != 1 || narrow.Features[0].ID != "F-job-queue" {
		t.Errorf("feature scope wrong: %+v", narrow.Features)
	}

	// Run-scoped context pins the spec revision and narrows to the run.
	specifyFeature(t, root, "F-new-seed")
	run := startFeatureRun(t, fm, "req-ctx", "F-export-cancel")
	runCtx, err := fm.GetContext(ctx, v1.GetContextInput{RunID: run.RunID})
	if err != nil {
		t.Fatal(err)
	}
	if runCtx.RunID != run.RunID {
		t.Errorf("run id lost: %+v", runCtx)
	}
	if runCtx.PinnedRevisions["F-export-cancel"] != 3 {
		t.Errorf("pinned revision lost: %+v", runCtx.PinnedRevisions)
	}
	if len(runCtx.Features) != 1 || runCtx.Features[0].ID != "F-export-cancel" {
		t.Errorf("run feature scope wrong: %+v", runCtx.Features)
	}
	if runCtx.UnresolvedClassifications != 0 {
		t.Errorf("fresh run has unresolved classifications: %d", runCtx.UnresolvedClassifications)
	}

	// A mismatched project is rejected.
	_, err = fm.GetContext(ctx, v1.GetContextInput{ProjectID: "other-project"})
	var de *v1.Error
	if !errors.As(err, &de) || de.Code != v1.CodeInvalidRequest {
		t.Errorf("expected INVALID_REQUEST for foreign project, got %v", err)
	}
}

func TestFindRunsFilters(t *testing.T) {
	_, fm := newForemanRepo(t)
	ctx := context.Background()
	run := startFeatureRun(t, fm, "req-find", "F-import-retries")

	out, err := fm.FindRuns(ctx, v1.FindRunsInput{FeatureID: "F-import-retries"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Runs) != 1 || out.Runs[0].RunID != run.RunID {
		t.Fatalf("feature filter wrong: %+v", out.Runs)
	}

	byComponent, err := fm.FindRuns(ctx, v1.FindRunsInput{Component: "C-import-worker"})
	if err != nil {
		t.Fatal(err)
	}
	if len(byComponent.Runs) != 1 {
		t.Errorf("component filter wrong: %+v", byComponent.Runs)
	}

	completed, err := fm.FindRuns(ctx, v1.FindRunsInput{Status: v1.RunCompleted})
	if err != nil {
		t.Fatal(err)
	}
	if len(completed.Runs) != 0 {
		t.Errorf("no completed runs expected, got %+v", completed.Runs)
	}

	if _, err := fm.FindRuns(ctx, v1.FindRunsInput{Status: "bogus"}); err == nil {
		t.Error("expected error for unknown status")
	}
}

func TestCancelRunReleasesClaims(t *testing.T) {
	_, fm := newForemanRepo(t)
	ctx := context.Background()
	run := startFeatureRun(t, fm, "req-cancel-1", "F-new-seed")

	out, err := fm.CancelRun(ctx, v1.CancelRunInput{
		RunID: run.RunID, Reason: "unrecoverable", RequestID: "cancel-1",
	})
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if out.Status != string(v1.RunCancelled) || !out.ClaimsReleased {
		t.Errorf("cancel result wrong: %+v", out)
	}

	// A repeated request replays from the receipt.
	replay, err := fm.CancelRun(ctx, v1.CancelRunInput{
		RunID: run.RunID, Reason: "unrecoverable", RequestID: "cancel-1",
	})
	if err != nil {
		t.Fatalf("cancel replay: %v", err)
	}
	if !replay.RequestReused || replay.RunID != run.RunID {
		t.Errorf("cancel replay not reused: %+v", replay)
	}

	// A second cancel with a new request id is a clean error.
	if _, err := fm.CancelRun(ctx, v1.CancelRunInput{RunID: run.RunID, RequestID: "cancel-2"}); errorCode(t, err) != v1.CodeInvalidRequest {
		t.Errorf("second cancel: expected INVALID_REQUEST, got %v", err)
	}

	// The run reads as cancelled and still lists under the status filter.
	view, err := fm.GetRun(ctx, v1.GetRunInput{RunID: run.RunID})
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	if view.Status != v1.RunCancelled {
		t.Errorf("run status = %q, want cancelled", view.Status)
	}
	cancelled, err := fm.FindRuns(ctx, v1.FindRunsInput{Status: v1.RunCancelled})
	if err != nil {
		t.Fatalf("find runs: %v", err)
	}
	if len(cancelled.Runs) != 1 || cancelled.Runs[0].RunID != run.RunID {
		t.Errorf("cancelled run does not list: %+v", cancelled.Runs)
	}

	// Mutating a cancelled run fails.
	if _, err := fm.ClaimStep(ctx, v1.ClaimStepInput{
		RunID: run.RunID, StepID: "define", RequestID: "claim-after-cancel",
	}); errorCode(t, err) != v1.CodeInvalidRequest {
		t.Errorf("claim after cancel: expected INVALID_REQUEST, got %v", err)
	}

	// The feature is claimable again without waiting out the claim lease.
	fresh := startFeatureRun(t, fm, "req-cancel-3", "F-new-seed")
	if fresh.RunID == run.RunID {
		t.Fatal("a fresh run did not start after the cancel")
	}
}

func TestFindRunsAnyStatus(t *testing.T) {
	_, fm := newForemanRepo(t)
	ctx := context.Background()
	run := startFeatureRun(t, fm, "req-any", "F-new-seed")
	if _, err := fm.CancelRun(ctx, v1.CancelRunInput{RunID: run.RunID, RequestID: "cancel-any"}); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	// The default filter covers active and paused runs only: the cancelled
	// run does not appear.
	active, err := fm.FindRuns(ctx, v1.FindRunsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(active.Runs) != 0 {
		t.Errorf("cancelled run listed by the default filter: %+v", active.Runs)
	}

	// "any" disables the status filter.
	all, err := fm.FindRuns(ctx, v1.FindRunsInput{Status: v1.RunStatus("any")})
	if err != nil {
		t.Fatalf("find runs any: %v", err)
	}
	if len(all.Runs) != 1 || all.Runs[0].RunID != run.RunID {
		t.Errorf("status any did not list the cancelled run: %+v", all.Runs)
	}
}
