package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// specifyFeatureFile publishes a fully-specified revision of a seed feature
// with two acceptance criteria and commits it to the canonical branch.
func specifyFeatureFile(t *testing.T, root, featureID string) {
	t.Helper()
	rel := filepath.Join("factory", "features", featureID+".md")
	data, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	body := strings.Replace(string(data), "status: draft", "status: fully-specified", 1)
	body += fmt.Sprintf("\n## Acceptance criteria\n\n- AC-1: %s behaves as specified.\n- AC-2: %s rejects invalid input.\n",
		featureID, featureID)
	testutil.WriteFile(t, root, rel, body)
	testutil.CommitAll(t, root, "specify "+featureID)
}

// TestFeatureImplementationLine: a seeded three-feature project builds one
// seed end to end — the feature vanishes from the unimplemented list only
// after its verified commit is integrated and the delivery is published —
// while a verified but unmerged feature stays on that list.
func TestFeatureImplementationLine(t *testing.T) {
	root := newProjectRepo(t)
	writeBaseline(t, root, baselineOpts{})
	specifyFeatureFile(t, root, "F-alpha")
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	runA := callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-alpha"},
		"request_id":   "req-alpha",
	})

	// Define: the fully-specified revision is already published.
	claim := callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": runA.RunID, "step_id": "define", "request_id": "claim-alpha-define",
	})
	done := callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": runA.RunID, "step_id": "define", "generation": claim.Generation,
		"outputs": map[string]any{
			"feature_id": "F-alpha", "spec_revision": 1, "status": "fully-specified",
		},
		"request_id": "submit-alpha-define",
	})
	if done.NextStep == nil || done.NextStep.StepID != "plan" {
		t.Fatalf("define did not advance: %+v", done)
	}

	// Plan: an ephemeral plan file covering both criteria, checkpointed.
	info := callTyped[v1.FactoryInfoOutput](t, server, "factory_info", map[string]any{})
	runDir := filepath.Join(info.RunsDir, runA.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(runDir, "plan.md")
	testutil.WriteFile(t, runDir, "plan.md",
		"# Alpha plan\n\n- AC-1 → internal/notes store test\n- AC-2 → internal/notes validation test\n")
	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": runA.RunID, "step_id": "plan", "request_id": "claim-alpha-plan",
	})
	callTyped[v1.SaveCheckpointOutput](t, server, "save_checkpoint", map[string]any{
		"run_id": runA.RunID, "generation": claim.Generation,
		"branch": "feature/alpha", "next_action": "implement the plan",
		"files":      []map[string]any{{"path": planPath, "kind": "plan"}},
		"request_id": "cp-alpha-plan",
	})
	done = callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": runA.RunID, "step_id": "plan", "generation": claim.Generation,
		"outputs": map[string]any{
			"plan_digest": "alpha-plan", "spec_revision": 1,
			"canonical_commit": testutil.HeadSHA(t, root),
		},
		"request_id": "submit-alpha-plan",
	})
	if done.NextStep == nil || done.NextStep.StepID != "implement" {
		t.Fatalf("plan did not advance: %+v", done)
	}

	// Implement: real code on a feature branch, then integrated into the
	// canonical branch by an ordinary fast-forward merge.
	testutil.Git(t, root, "checkout", "-b", "feature/alpha")
	testutil.WriteFile(t, root, "internal/notes/store.go", "package notes\n")
	testutil.CommitAll(t, root, "alpha: note store")
	shaA := testutil.HeadSHA(t, root)
	testutil.Git(t, root, "checkout", "main")
	testutil.Git(t, root, "merge", "--ff-only", "feature/alpha")

	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": runA.RunID, "step_id": "implement", "request_id": "claim-alpha-implement",
	})
	callTyped[v1.SaveCheckpointOutput](t, server, "save_checkpoint", map[string]any{
		"run_id": runA.RunID, "generation": claim.Generation,
		"branch": "feature/alpha", "base_sha": testutil.HeadSHA(t, root),
		"working_sha": shaA, "next_action": "verify the criteria",
		"request_id": "cp-alpha-implement",
	})
	done = callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": runA.RunID, "step_id": "implement", "generation": claim.Generation,
		"outputs": map[string]any{
			"working_sha": shaA, "test_summary": "both criterion tests pass",
		},
		"request_id": "submit-alpha-implement",
	})
	if done.NextStep == nil || done.NextStep.StepID != "verify" {
		t.Fatalf("implement did not advance: %+v", done)
	}

	// Verify: criterion evidence at the integrated commit.
	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": runA.RunID, "step_id": "verify", "request_id": "claim-alpha-verify",
	})
	done = callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": runA.RunID, "step_id": "verify", "generation": claim.Generation,
		"outputs": map[string]any{
			"verified_commit": shaA,
			"criteria_results": []any{
				map[string]any{"criterion_id": "AC-1", "outcome": "pass", "evidence": "go test ./internal/notes"},
				map[string]any{"criterion_id": "AC-2", "outcome": "pass", "evidence": "go test ./internal/notes"},
			},
		},
		"request_id": "submit-alpha-verify",
	})
	if done.NextStep == nil || done.NextStep.StepID != "close" {
		t.Fatalf("verify did not advance: %+v", done)
	}

	// Close: the delivery record and the status update publish together,
	// then the closeout submits against the recorded operation.
	alphaRel := filepath.Join("factory", "features", "F-alpha.md")
	alphaData, err := os.ReadFile(filepath.Join(root, alphaRel))
	if err != nil {
		t.Fatal(err)
	}
	implemented := strings.Replace(string(alphaData), "status: fully-specified", "status: implemented", 1)
	implemented = strings.Replace(implemented, "spec_revision: 1\n",
		"spec_revision: 1\nimplemented_revision: 1\n", 1)
	delivery := fmt.Sprintf(`{
  "schema_version": 1,
  "change_id": "CH-101",
  "features": [
    {"feature_id": "F-alpha", "spec_revision": 1, "implemented_revision": 1}
  ],
  "verified_commit": %q,
  "criteria": [
    {"criterion_id": "AC-1", "outcome": "pass", "evidence": "go test ./internal/notes"},
    {"criterion_id": "AC-2", "outcome": "pass", "evidence": "go test ./internal/notes"}
  ],
  "evidence": ["docs/reviews/CH-101.md"],
  "published_at": %q
}
`, shaA, time.Now().UTC().Format(time.RFC3339))

	prop := callTyped[v1.ProposeChangeOutput](t, server, "propose_change", map[string]any{
		"change_set_id":     "cs-close-alpha",
		"operation_id":      "op-close-alpha",
		"expected_base_sha": testutil.HeadSHA(t, root),
		"records": []map[string]any{
			{
				"path":            "factory/features/F-alpha.md",
				"content":         implemented,
				"expected_digest": fileDigest(t, filepath.Join(root, alphaRel)),
			},
			{
				"path":    "factory/deliveries/CH-101.json",
				"content": delivery,
			},
		},
		"request_id": "prop-close-alpha",
	})
	conf := callTyped[v1.ConfirmPublicationOutput](t, server, "confirm_publication", map[string]any{
		"operation_id":  "op-close-alpha",
		"change_digest": prop.ChangeDigest,
		"request_id":    "conf-close-alpha",
	})
	if conf.Status != "published" {
		t.Fatalf("closeout publication failed: %+v", conf)
	}

	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": runA.RunID, "step_id": "close", "request_id": "claim-alpha-close",
	})
	done = callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": runA.RunID, "step_id": "close", "generation": claim.Generation,
		"outputs": map[string]any{
			"delivery_change_id":       "CH-101",
			"implemented_revision":     1,
			"publication_operation_id": "op-close-alpha",
		},
		"request_id": "submit-alpha-close",
	})
	if done.RunStatus != v1.RunCompleted {
		t.Fatalf("closeout did not complete the run: %+v", done)
	}

	ack := callTyped[v1.AckWriteOutput](t, server, "ack_write", map[string]any{
		"operation_id": "op-close-alpha", "request_id": "ack-close-alpha",
	})
	if ack.Status != "acknowledged" {
		t.Fatalf("ack did not complete: %+v", ack)
	}
	// The completed run's temporary files are released after the ack.
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Errorf("run directory survived the acknowledgment: %v", err)
	}

	// The feature vanished from the unimplemented list.
	feats := callTyped[v1.ListFeaturesOutput](t, server, "list_features", map[string]any{
		"preset": "unimplemented",
	})
	ids := map[string]bool{}
	for _, f := range feats.Features {
		ids[f.ID] = true
	}
	if ids["F-alpha"] {
		t.Error("F-alpha still listed as unimplemented after delivery")
	}
	if !ids["F-beta"] || !ids["F-gamma"] {
		t.Errorf("other seeds vanished: %+v", feats.Features)
	}

	// --- F-beta: verified but unmerged stays on the list.
	specifyFeatureFile(t, root, "F-beta")
	wtB := filepath.Join(t.TempDir(), "worktree-beta")
	testutil.AddWorktree(t, root, wtB, "feature/beta")
	serverB := startRawServer(t, bin, wtB)

	runB := callTyped[v1.StartRunOutput](t, serverB, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-beta"},
		"request_id":   "req-beta",
	})

	claimB := callTyped[v1.ClaimStepOutput](t, serverB, "claim_step", map[string]any{
		"run_id": runB.RunID, "step_id": "define", "request_id": "claim-beta-define",
	})
	callTyped[v1.SubmitResultOutput](t, serverB, "submit_result", map[string]any{
		"run_id": runB.RunID, "step_id": "define", "generation": claimB.Generation,
		"outputs": map[string]any{
			"feature_id": "F-beta", "spec_revision": 1, "status": "fully-specified",
		},
		"request_id": "submit-beta-define",
	})

	infoB := callTyped[v1.FactoryInfoOutput](t, serverB, "factory_info", map[string]any{})
	runDirB := filepath.Join(infoB.RunsDir, runB.RunID)
	if err := os.MkdirAll(runDirB, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, runDirB, "plan.md",
		"# Beta plan\n\n- AC-1 → internal/beta store test\n- AC-2 → internal/beta validation test\n")
	claimB = callTyped[v1.ClaimStepOutput](t, serverB, "claim_step", map[string]any{
		"run_id": runB.RunID, "step_id": "plan", "request_id": "claim-beta-plan",
	})
	callTyped[v1.SaveCheckpointOutput](t, serverB, "save_checkpoint", map[string]any{
		"run_id": runB.RunID, "generation": claimB.Generation,
		"branch": "feature/beta", "next_action": "implement the plan",
		"files":      []map[string]any{{"path": filepath.Join(runDirB, "plan.md"), "kind": "plan"}},
		"request_id": "cp-beta-plan",
	})
	callTyped[v1.SubmitResultOutput](t, serverB, "submit_result", map[string]any{
		"run_id": runB.RunID, "step_id": "plan", "generation": claimB.Generation,
		"outputs": map[string]any{
			"plan_digest": "beta-plan", "spec_revision": 1,
			"canonical_commit": testutil.HeadSHA(t, root),
		},
		"request_id": "submit-beta-plan",
	})

	// The code lands on the feature branch only.
	testutil.WriteFile(t, wtB, "internal/beta/store.go", "package beta\n")
	testutil.CommitAll(t, wtB, "beta: note store")
	shaB := testutil.HeadSHA(t, wtB)

	claimB = callTyped[v1.ClaimStepOutput](t, serverB, "claim_step", map[string]any{
		"run_id": runB.RunID, "step_id": "implement", "request_id": "claim-beta-implement",
	})
	callTyped[v1.SaveCheckpointOutput](t, serverB, "save_checkpoint", map[string]any{
		"run_id": runB.RunID, "generation": claimB.Generation,
		"branch": "feature/beta", "working_sha": shaB, "next_action": "verify the criteria",
		"request_id": "cp-beta-implement",
	})
	callTyped[v1.SubmitResultOutput](t, serverB, "submit_result", map[string]any{
		"run_id": runB.RunID, "step_id": "implement", "generation": claimB.Generation,
		"outputs":    map[string]any{"working_sha": shaB, "test_summary": "both criterion tests pass"},
		"request_id": "submit-beta-implement",
	})

	claimB = callTyped[v1.ClaimStepOutput](t, serverB, "claim_step", map[string]any{
		"run_id": runB.RunID, "step_id": "verify", "request_id": "claim-beta-verify",
	})
	callTyped[v1.SubmitResultOutput](t, serverB, "submit_result", map[string]any{
		"run_id": runB.RunID, "step_id": "verify", "generation": claimB.Generation,
		"outputs": map[string]any{
			"verified_commit": shaB,
			"criteria_results": []any{
				map[string]any{"criterion_id": "AC-1", "outcome": "pass", "evidence": "go test ./internal/beta"},
				map[string]any{"criterion_id": "AC-2", "outcome": "pass", "evidence": "go test ./internal/beta"},
			},
		},
		"request_id": "submit-beta-verify",
	})

	// Close is refused: the verified commit never reached the canonical
	// branch, so the feature stays unimplemented.
	claimB = callTyped[v1.ClaimStepOutput](t, serverB, "claim_step", map[string]any{
		"run_id": runB.RunID, "step_id": "close", "request_id": "claim-beta-close",
	})
	failed := serverB.call(t, "submit_result", map[string]any{
		"run_id": runB.RunID, "step_id": "close", "generation": claimB.Generation,
		"outputs": map[string]any{
			"delivery_change_id":       "CH-102",
			"implemented_revision":     1,
			"publication_operation_id": "op-close-beta",
		},
		"request_id": "submit-beta-close",
	})
	if isError, _ := failed["isError"].(bool); !isError {
		t.Fatalf("expected the unmerged closeout to fail: %+v", failed)
	}
	if code := errorCode(t, failed); code != string(v1.CodeInvalidRequest) {
		t.Errorf("error code = %s, want INVALID_REQUEST", code)
	}
	if msg := errorText(t, failed); !strings.Contains(msg, "canonical branch") {
		t.Errorf("error message %q does not mention the canonical branch", msg)
	}

	viewB := callTyped[v1.GetRunOutput](t, serverB, "get_run", map[string]any{"run_id": runB.RunID})
	if viewB.Status != v1.RunActive || viewB.CurrentStep != "close" {
		t.Errorf("F-beta run should wait at close: %+v", viewB)
	}

	feats = callTyped[v1.ListFeaturesOutput](t, serverB, "list_features", map[string]any{
		"preset": "unimplemented",
	})
	ids = map[string]bool{}
	for _, f := range feats.Features {
		ids[f.ID] = true
	}
	if !ids["F-beta"] {
		t.Error("F-beta vanished from the unimplemented list although it is not integrated")
	}
	if ids["F-alpha"] {
		t.Error("F-alpha reappeared on the unimplemented list")
	}
}

// TestRunRepinsOwnPublishedSpec: a run started against a draft seed publishes
// its own fully-specified spec at a bumped revision during define. The
// acknowledgment of that run-linked publication re-pins the run, so it
// proceeds through plan, implement, verify and close without STALE_SPEC —
// without the re-pin the close would find canonical 2 against pin 1.
func TestRunRepinsOwnPublishedSpec(t *testing.T) {
	root := newProjectRepo(t)
	writeBaseline(t, root, baselineOpts{})
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	run := callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-alpha"},
		"request_id":   "req-repin",
	})
	if run.PinnedRevisions["F-alpha"] != 1 {
		t.Fatalf("initial pin wrong: %+v", run.PinnedRevisions)
	}

	// Define: the run publishes the fully-specified spec at a bumped
	// revision through a run-linked change set.
	alphaRel := filepath.Join("factory", "features", "F-alpha.md")
	specified := `---
schema_version: 1
id: F-alpha
title: Alpha notes
status: fully-specified
spec_revision: 2
---

## Outcome

F-alpha delivers its outcome to workspace owners.

## Acceptance criteria

- AC-1: F-alpha behaves as specified.
- AC-2: F-alpha rejects invalid input.
`
	prop := callTyped[v1.ProposeChangeOutput](t, server, "propose_change", map[string]any{
		"change_set_id":     "cs-repin-define",
		"operation_id":      "op-repin-define",
		"run_id":            run.RunID,
		"expected_base_sha": testutil.HeadSHA(t, root),
		"records": []map[string]any{{
			"path":            alphaRel,
			"content":         specified,
			"expected_digest": fileDigest(t, filepath.Join(root, alphaRel)),
		}},
		"request_id": "prop-repin-define",
	})
	conf := callTyped[v1.ConfirmPublicationOutput](t, server, "confirm_publication", map[string]any{
		"operation_id":  "op-repin-define",
		"change_digest": prop.ChangeDigest,
		"request_id":    "conf-repin-define",
	})
	if conf.Status != "published" {
		t.Fatalf("define publication failed: %+v", conf)
	}
	ack := callTyped[v1.AckWriteOutput](t, server, "ack_write", map[string]any{
		"operation_id": "op-repin-define", "request_id": "ack-repin-define",
	})
	if ack.Status != "acknowledged" {
		t.Fatalf("define ack failed: %+v", ack)
	}

	// The acknowledgment of the run's own publication re-pinned it.
	view := callTyped[v1.GetRunOutput](t, server, "get_run", map[string]any{"run_id": run.RunID})
	if view.PinnedRevisions["F-alpha"] != 2 {
		t.Fatalf("pin after ack = %d, want 2: %+v", view.PinnedRevisions["F-alpha"], view.PinnedRevisions)
	}

	// Define submits at the published revision and advances.
	claim := callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "define", "request_id": "claim-repin-define",
	})
	done := callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "define", "generation": claim.Generation,
		"outputs": map[string]any{
			"feature_id": "F-alpha", "spec_revision": 2, "status": "fully-specified",
		},
		"request_id": "submit-repin-define",
	})
	if done.NextStep == nil || done.NextStep.StepID != "plan" {
		t.Fatalf("define did not advance: %+v", done)
	}

	// Plan: pinned at the published revision, covering both criteria.
	info := callTyped[v1.FactoryInfoOutput](t, server, "factory_info", map[string]any{})
	runDir := filepath.Join(info.RunsDir, run.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, runDir, "plan.md",
		"# Alpha plan\n\n- AC-1 → internal/notes store test\n- AC-2 → internal/notes validation test\n")
	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "plan", "request_id": "claim-repin-plan",
	})
	callTyped[v1.SaveCheckpointOutput](t, server, "save_checkpoint", map[string]any{
		"run_id": run.RunID, "generation": claim.Generation,
		"branch": "feature/alpha", "next_action": "implement the plan",
		"files":      []map[string]any{{"path": filepath.Join(runDir, "plan.md"), "kind": "plan"}},
		"request_id": "cp-repin-plan",
	})
	done = callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "plan", "generation": claim.Generation,
		"outputs": map[string]any{
			"plan_digest": "alpha-plan", "spec_revision": 2,
			"canonical_commit": testutil.HeadSHA(t, root),
		},
		"request_id": "submit-repin-plan",
	})
	if done.NextStep == nil || done.NextStep.StepID != "implement" {
		t.Fatalf("plan did not advance: %+v", done)
	}

	// Implement: real code on a feature branch branched from the current
	// canonical head, then integrated by an ordinary fast-forward merge.
	testutil.Git(t, root, "checkout", "-b", "feature/alpha")
	testutil.WriteFile(t, root, "internal/notes/store.go", "package notes\n")
	testutil.CommitAll(t, root, "alpha: note store")
	shaA := testutil.HeadSHA(t, root)
	testutil.Git(t, root, "checkout", "main")
	testutil.Git(t, root, "merge", "--ff-only", "feature/alpha")

	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "implement", "request_id": "claim-repin-implement",
	})
	callTyped[v1.SaveCheckpointOutput](t, server, "save_checkpoint", map[string]any{
		"run_id": run.RunID, "generation": claim.Generation,
		"branch": "feature/alpha", "base_sha": testutil.HeadSHA(t, root),
		"working_sha": shaA, "next_action": "verify the criteria",
		"request_id": "cp-repin-implement",
	})
	done = callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "implement", "generation": claim.Generation,
		"outputs": map[string]any{
			"working_sha": shaA, "test_summary": "both criterion tests pass",
		},
		"request_id": "submit-repin-implement",
	})
	if done.NextStep == nil || done.NextStep.StepID != "verify" {
		t.Fatalf("implement did not advance: %+v", done)
	}

	// Verify: criterion evidence at the integrated commit.
	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "verify", "request_id": "claim-repin-verify",
	})
	done = callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "verify", "generation": claim.Generation,
		"outputs": map[string]any{
			"verified_commit": shaA,
			"criteria_results": []any{
				map[string]any{"criterion_id": "AC-1", "outcome": "pass", "evidence": "go test ./internal/notes"},
				map[string]any{"criterion_id": "AC-2", "outcome": "pass", "evidence": "go test ./internal/notes"},
			},
		},
		"request_id": "submit-repin-verify",
	})
	if done.NextStep == nil || done.NextStep.StepID != "close" {
		t.Fatalf("verify did not advance: %+v", done)
	}

	// Close: the delivery record and the implemented status publish together
	// at the re-pinned revision.
	implemented := strings.Replace(specified, "status: fully-specified", "status: implemented", 1)
	implemented = strings.Replace(implemented, "spec_revision: 2\n",
		"spec_revision: 2\nimplemented_revision: 2\n", 1)
	delivery := fmt.Sprintf(`{
  "schema_version": 1,
  "change_id": "CH-201",
  "features": [
    {"feature_id": "F-alpha", "spec_revision": 2, "implemented_revision": 2}
  ],
  "verified_commit": %q,
  "criteria": [
    {"criterion_id": "AC-1", "outcome": "pass", "evidence": "go test ./internal/notes"},
    {"criterion_id": "AC-2", "outcome": "pass", "evidence": "go test ./internal/notes"}
  ],
  "evidence": ["docs/reviews/CH-201.md"],
  "published_at": %q
}
`, shaA, time.Now().UTC().Format(time.RFC3339))

	prop = callTyped[v1.ProposeChangeOutput](t, server, "propose_change", map[string]any{
		"change_set_id":     "cs-repin-close",
		"operation_id":      "op-repin-close",
		"run_id":            run.RunID,
		"expected_base_sha": testutil.HeadSHA(t, root),
		"records": []map[string]any{
			{
				"path":            alphaRel,
				"content":         implemented,
				"expected_digest": fileDigest(t, filepath.Join(root, alphaRel)),
			},
			{
				"path":    "factory/deliveries/CH-201.json",
				"content": delivery,
			},
		},
		"request_id": "prop-repin-close",
	})
	conf = callTyped[v1.ConfirmPublicationOutput](t, server, "confirm_publication", map[string]any{
		"operation_id":  "op-repin-close",
		"change_digest": prop.ChangeDigest,
		"request_id":    "conf-repin-close",
	})
	if conf.Status != "published" {
		t.Fatalf("closeout publication failed: %+v", conf)
	}

	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "close", "request_id": "claim-repin-close",
	})
	done = callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "close", "generation": claim.Generation,
		"outputs": map[string]any{
			"delivery_change_id":       "CH-201",
			"implemented_revision":     2,
			"publication_operation_id": "op-repin-close",
		},
		"request_id": "submit-repin-close",
	})
	if done.RunStatus != v1.RunCompleted {
		t.Fatalf("closeout did not complete the run: %+v", done)
	}

	ack = callTyped[v1.AckWriteOutput](t, server, "ack_write", map[string]any{
		"operation_id": "op-repin-close", "request_id": "ack-repin-close",
	})
	if ack.Status != "acknowledged" {
		t.Fatalf("closeout ack failed: %+v", ack)
	}
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Errorf("run directory survived the acknowledgment: %v", err)
	}
}

// TestCancelRunReleasesClaims: cancelling an active run releases its feature
// claim immediately, so a fresh run starts without waiting out the lease.
// The cancelled run stays readable and searchable, refuses mutations and a
// repeated request replays from the receipt.
func TestCancelRunReleasesClaims(t *testing.T) {
	root := newProjectRepo(t)
	writeBaseline(t, root, baselineOpts{})
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	run := callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-alpha"},
		"request_id":   "req-cancel-run",
	})

	cancelled := callTyped[v1.CancelRunOutput](t, server, "cancel_run", map[string]any{
		"run_id": run.RunID, "reason": "unrecoverable", "request_id": "cancel-run-1",
	})
	if cancelled.Status != string(v1.RunCancelled) || !cancelled.ClaimsReleased {
		t.Fatalf("cancel result wrong: %+v", cancelled)
	}

	// A fresh run claims the same feature without waiting out the lease.
	fresh := callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-alpha"},
		"request_id":   "req-cancel-fresh",
	})
	if fresh.RunID == run.RunID {
		t.Fatal("the fresh run did not start")
	}

	// The cancelled run reads as cancelled and lists under the filter.
	view := callTyped[v1.GetRunOutput](t, server, "get_run", map[string]any{"run_id": run.RunID})
	if view.Status != v1.RunCancelled {
		t.Errorf("run status = %q, want cancelled", view.Status)
	}
	found := callTyped[v1.FindRunsOutput](t, server, "find_runs", map[string]any{
		"status": "cancelled",
	})
	if len(found.Runs) != 1 || found.Runs[0].RunID != run.RunID {
		t.Errorf("cancelled run does not list: %+v", found.Runs)
	}

	// Mutating a cancelled run fails.
	failed := server.call(t, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "define", "request_id": "claim-cancelled",
	})
	if isError, _ := failed["isError"].(bool); !isError {
		t.Fatalf("expected the mutation to fail: %+v", failed)
	}
	if code := errorCode(t, failed); code != string(v1.CodeInvalidRequest) {
		t.Errorf("error code = %s, want INVALID_REQUEST", code)
	}

	// A repeated cancel replays from the receipt; a new request id is a
	// clean error.
	replay := callTyped[v1.CancelRunOutput](t, server, "cancel_run", map[string]any{
		"run_id": run.RunID, "reason": "unrecoverable", "request_id": "cancel-run-1",
	})
	if !replay.RequestReused {
		t.Errorf("cancel replay not reused: %+v", replay)
	}
	failed = server.call(t, "cancel_run", map[string]any{
		"run_id": run.RunID, "request_id": "cancel-run-2",
	})
	if isError, _ := failed["isError"].(bool); !isError {
		t.Fatalf("expected the second cancel to fail: %+v", failed)
	}
	if code := errorCode(t, failed); code != string(v1.CodeInvalidRequest) {
		t.Errorf("error code = %s, want INVALID_REQUEST", code)
	}
}
