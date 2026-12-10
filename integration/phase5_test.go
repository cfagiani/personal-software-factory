package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// --- baseline fixtures shared by the phase 5 gates -------------------------

const coreBrief = `---
schema_version: 1
id: B-core-brief
title: Notes service product brief
lifecycle: accepted
revision: 1
---

## Goals

A small notes service that workspace owners use to keep track of tasks.

## Users

Workspace owners create notes and read them back.

## Scope and constraints

- Notes live on the core component C-core.
- Saving goes through the user interface contract I-core.
`

func coreOverview(ghost bool) string {
	over := `---
schema_version: 1
id: A-core-overview
title: Notes service architecture overview
lifecycle: accepted
revision: 1
---

## System boundary

The notes service accepts note updates from workspace owners and serves
them back.

## External actors

Workspace owners interact through the user interface contract I-core.

## Runtime units

C-core stores and serves notes.

## Data ownership

C-core owns note state end to end.

## End-to-end use case

An owner saves a note through I-core and reads it back from C-core.
`
	if ghost {
		over += "\nThe analytics component C-ghost aggregates usage statistics.\n"
	}
	return over
}

const coreInterfaces = `---
schema_version: 1
id: A-core-interfaces
title: Notes service interface contracts
lifecycle: accepted
revision: 1
---

## I-core

- Producer: C-core
- Consumer: workspace owners
- Contract: SaveNote(text) stores a note and returns its identifier.
- Failure behavior: an empty note is rejected with an error.
- Data owner: C-core.
`

const coreComponent = `---
schema_version: 1
id: C-core
title: Core component
lifecycle: accepted
revision: 1
interfaces: [I-core]
---

Stores and serves notes.

- Path globs: cmd/notes/**, internal/notes/**
- Dependencies: none
`

func seedFile(id, title string) string {
	return fmt.Sprintf(`---
schema_version: 1
id: %s
title: %s
status: draft
spec_revision: 1
---

## Outcome

%s delivers its outcome to workspace owners.
`, id, title, id)
}

// baselineOpts selects which baseline documents a project starts with; each
// omission must make the baseline completion check fail.
type baselineOpts struct {
	omitBrief      bool
	omitOverview   bool
	omitInterfaces bool
	omitComponent  bool
	omitSeeds      bool
	ghostRef       bool
}

// writeBaseline commits the baseline documents of the notes service onto the
// canonical branch.
func writeBaseline(t *testing.T, root string, opts baselineOpts) {
	t.Helper()
	if !opts.omitBrief {
		testutil.WriteFile(t, root, "factory/brief.md", coreBrief)
	}
	if !opts.omitOverview {
		testutil.WriteFile(t, root, "factory/architecture/overview.md", coreOverview(opts.ghostRef))
	}
	if !opts.omitInterfaces {
		testutil.WriteFile(t, root, "factory/architecture/interfaces.md", coreInterfaces)
	}
	if !opts.omitComponent {
		testutil.WriteFile(t, root, "factory/components/C-core.md", coreComponent)
	}
	if !opts.omitSeeds {
		testutil.WriteFile(t, root, "factory/features/F-alpha.md", seedFile("F-alpha", "Alpha notes"))
		testutil.WriteFile(t, root, "factory/features/F-beta.md", seedFile("F-beta", "Beta notes"))
		testutil.WriteFile(t, root, "factory/features/F-gamma.md", seedFile("F-gamma", "Gamma notes"))
	}
	testutil.CommitAll(t, root, "publish baseline documents")
}

// newProjectRepo builds a configured repository without any catalog content.
func newProjectRepo(t *testing.T) string {
	t.Helper()
	root := testutil.NewRepo(t)
	seedProject(t, root)
	return root
}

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

// startProjectRun starts a project-definition run.
func startProjectRun(t *testing.T, server *rawServer, requestID string) v1.StartRunOutput {
	t.Helper()
	return callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key": "project-definition",
		"request_id":   requestID,
	})
}

// advanceProjectRun walks the first four steps of a project-definition run
// with plausible outputs; the phase 5 checks only gate publish-baseline.
func advanceProjectRun(t *testing.T, server *rawServer, runID string) {
	t.Helper()
	steps := []struct {
		id      string
		outputs map[string]any
	}{
		{"write-brief", map[string]any{"brief_id": "B-core-brief", "brief_revision": 1}},
		{"generate-architecture", map[string]any{
			"overview_path":     "factory/architecture/overview.md",
			"overview_digest":   strings.Repeat("a", 64),
			"interfaces_path":   "factory/architecture/interfaces.md",
			"interfaces_digest": strings.Repeat("b", 64),
		}},
		{"reconcile-components", map[string]any{
			"component_ids": []string{"C-core"}, "resolved_references": true,
		}},
		{"enumerate-features", map[string]any{
			"seed_ids": []string{"F-alpha", "F-beta", "F-gamma"},
		}},
	}
	for _, s := range steps {
		claim := callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
			"run_id": runID, "step_id": s.id, "request_id": "claim-" + s.id,
		})
		callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
			"run_id": runID, "step_id": s.id, "generation": claim.Generation,
			"outputs": s.outputs, "request_id": "submit-" + s.id,
		})
	}
}

// publishBaselineOutputs is the fixed output shape of the completion step.
func publishBaselineOutputs(head string) map[string]any {
	return map[string]any{
		"canonical_commit": head,
		"architecture_paths": []string{
			"factory/architecture/overview.md",
			"factory/architecture/interfaces.md",
		},
		"seed_ids": []string{"F-alpha", "F-beta", "F-gamma"},
	}
}

// errorText extracts the domain error message from a failed tool result.
func errorText(t *testing.T, result map[string]any) string {
	t.Helper()
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("error result has no content: %+v", result)
	}
	item, _ := content[0].(map[string]any)
	text, _ := item["text"].(string)
	var payload struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("decode error payload %q: %v", text, err)
	}
	return payload.Error.Message
}

// TestPhase5Gate_BaselineCompletion is the phase 5 gate for the project
// definition line: the baseline completes only when every required document
// is published on the canonical branch and every architecture reference
// resolves. Removing each required document in turn must fail completion.
func TestPhase5Gate_BaselineCompletion(t *testing.T) {
	bin := testutil.BuildFactoryMCP(t)

	t.Run("complete baseline", func(t *testing.T) {
		root := newProjectRepo(t)
		writeBaseline(t, root, baselineOpts{})
		server := startRawServer(t, bin, root)
		run := startProjectRun(t, server, "req-baseline")
		advanceProjectRun(t, server, run.RunID)

		head := testutil.HeadSHA(t, root)
		claim := callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
			"run_id": run.RunID, "step_id": "publish-baseline", "request_id": "claim-baseline",
		})
		done := callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
			"run_id": run.RunID, "step_id": "publish-baseline", "generation": claim.Generation,
			"outputs": publishBaselineOutputs(head), "request_id": "submit-baseline",
		})
		if done.RunStatus != v1.RunCompleted {
			t.Fatalf("baseline did not complete: %+v", done)
		}
	})

	failures := []struct {
		name        string
		opts        baselineOpts
		wantMissing string
	}{
		{"brief removed", baselineOpts{omitBrief: true}, "factory/brief.md"},
		{"overview removed", baselineOpts{omitOverview: true}, "overview.md"},
		{"interfaces removed", baselineOpts{omitInterfaces: true}, "interfaces.md"},
		{"components removed", baselineOpts{omitComponent: true}, "component"},
		{"seeds removed", baselineOpts{omitSeeds: true}, "seed"},
		{"unresolved reference", baselineOpts{ghostRef: true}, "C-ghost"},
	}
	for _, tc := range failures {
		t.Run(tc.name, func(t *testing.T) {
			root := newProjectRepo(t)
			writeBaseline(t, root, tc.opts)
			server := startRawServer(t, bin, root)
			run := startProjectRun(t, server, "req-baseline-"+strings.ReplaceAll(tc.name, " ", "-"))
			advanceProjectRun(t, server, run.RunID)

			head := testutil.HeadSHA(t, root)
			claim := callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
				"run_id": run.RunID, "step_id": "publish-baseline", "request_id": "claim-baseline",
			})
			failed := server.call(t, "submit_result", map[string]any{
				"run_id": run.RunID, "step_id": "publish-baseline", "generation": claim.Generation,
				"outputs": publishBaselineOutputs(head), "request_id": "submit-baseline",
			})
			if isError, _ := failed["isError"].(bool); !isError {
				t.Fatalf("expected baseline completion to fail: %+v", failed)
			}
			if code := errorCode(t, failed); code != string(v1.CodeNotFound) {
				t.Errorf("error code = %s, want NOT_FOUND", code)
			}
			if msg := errorText(t, failed); !strings.Contains(msg, tc.wantMissing) {
				t.Errorf("error message %q does not mention %q", msg, tc.wantMissing)
			}
		})
	}
}

// TestPhase5Gate_FeatureLine is the phase 5 gate for the feature line: a
// seeded three-feature project builds one seed end to end — the feature
// vanishes from the unimplemented list only after its verified commit is
// integrated and the delivery is published — while a verified but unmerged
// feature stays on that list.
func TestPhase5Gate_FeatureLine(t *testing.T) {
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
