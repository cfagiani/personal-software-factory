package integration

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// startProjectRun starts a project-definition run at the highest shipped
// version (the interview-driven version 2).
func startProjectRun(t *testing.T, server *rawServer, requestID string) v1.StartRunOutput {
	t.Helper()
	return callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key": "project-definition",
		"request_id":   requestID,
	})
}

// startProjectRunV1 starts a project-definition run pinned to version 1, the
// pre-interview line active runs may still use.
func startProjectRunV1(t *testing.T, server *rawServer, requestID string) v1.StartRunOutput {
	t.Helper()
	return callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key":      "project-definition",
		"workflow_version":  1,
		"request_id":        requestID,
	})
}

// runDirOf returns the absolute temporary directory reserved for one run.
func runDirOf(t *testing.T, server *rawServer, runID string) string {
	t.Helper()
	info := callTyped[v1.FactoryInfoOutput](t, server, "factory_info", map[string]any{})
	if info.RunsDir == "" {
		t.Fatal("factory_info reports no runs directory")
	}
	return filepath.Join(info.RunsDir, runID)
}

// checkpointDiscovery writes one piece of discovery material under the run's
// temporary directory and registers it with save_checkpoint (kind
// discovery). It returns the file's absolute path and content digest. Each
// revision of the material needs a fresh request ID.
func checkpointDiscovery(t *testing.T, server *rawServer, runID, name, content, requestID string, generation int64) (string, string) {
	t.Helper()
	dir := runDirOf(t, server, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("create run dir %s: %v", dir, err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write discovery material %s: %v", path, err)
	}
	callTyped[v1.SaveCheckpointOutput](t, server, "save_checkpoint", map[string]any{
		"run_id":     runID,
		"generation": generation,
		"files":      []map[string]any{{"path": path, "kind": "discovery"}},
		"request_id": requestID,
	})
	sum := sha256.Sum256([]byte(content))
	return path, hex.EncodeToString(sum[:])
}

// approveStep walks one review step of the interview line: claim it, pause
// with a question blocker carrying the approval request, resolve the blocker
// with the owner's recorded approval, claim afresh and submit the resolved
// blocker ID.
func approveStep(t *testing.T, server *rawServer, runID, stepID string) {
	t.Helper()
	claim := callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": runID, "step_id": stepID, "request_id": "claim-" + stepID,
	})
	blocked := callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": runID, "step_id": stepID, "generation": claim.Generation,
		"blocker":    map[string]any{"kind": "question", "message": "approve the discovery results?"},
		"request_id": "block-" + stepID,
	})
	if blocked.RunStatus != v1.RunPaused || len(blocked.Blockers) == 0 {
		t.Fatalf("review step %s did not pause with a blocker: %+v", stepID, blocked)
	}
	blockerID := blocked.Blockers[0].ID
	resolved := callTyped[v1.ResolveBlockerOutput](t, server, "resolve_blocker", map[string]any{
		"run_id":      runID,
		"blocker_id":  blockerID,
		"resolution":  "owner approved the discovery results explicitly",
		"request_id":  "resolve-" + stepID,
	})
	if resolved.RunStatus != v1.RunActive {
		t.Fatalf("run did not resume after the approval: %+v", resolved)
	}
	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": runID, "step_id": stepID, "request_id": "claim2-" + stepID,
	})
	callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": runID, "step_id": stepID, "generation": claim.Generation,
		"outputs":    map[string]any{"approval_blocker_id": blockerID},
		"request_id": "submit-" + stepID,
	})
}

// interviewWalk advances the four interview-driven steps of a
// project-definition@2 run: each interview step checkpoints its discovery
// material under the run directory, and each review step pauses with a
// question blocker that the recorded approval resolves.
func interviewWalk(t *testing.T, server *rawServer, runID string) {
	t.Helper()
	pairs := []struct {
		interview, review, file, content string
		pathKey, digestKey               string
	}{
		{
			"interview-brief", "review-brief", "brief-discovery.md",
			"# Brief discovery\n\nConfirmed requirement: owners keep notes.\n",
			"brief_discovery_path", "brief_discovery_digest",
		},
		{
			"interview-architecture", "review-architecture", "architecture-discovery.md",
			"# Architecture discovery\n\nConstraint: single-node deployment.\n",
			"architecture_discovery_path", "architecture_discovery_digest",
		},
	}
	for _, p := range pairs {
		claim := callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
			"run_id": runID, "step_id": p.interview, "request_id": "claim-" + p.interview,
		})
		path, digest := checkpointDiscovery(t, server, runID, p.file, p.content, "checkpoint-"+p.file, claim.Generation)
		callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
			"run_id": runID, "step_id": p.interview, "generation": claim.Generation,
			"outputs": map[string]any{p.pathKey: path, p.digestKey: digest},
			"request_id": "submit-" + p.interview,
		})
		approveStep(t, server, runID, p.review)
	}
}

// advanceProjectRun walks a project-definition run up to the completion step
// at its pinned version: version 2 runs conduct the interviews first, then
// the artifact steps. The semantic checks only gate the review steps, the
// interview registrations and publish-baseline.
func advanceProjectRun(t *testing.T, server *rawServer, run v1.StartRunOutput) {
	t.Helper()
	if run.WorkflowVersion >= 2 {
		interviewWalk(t, server, run.RunID)
	}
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
			"run_id": run.RunID, "step_id": s.id, "request_id": "claim-" + s.id,
		})
		callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
			"run_id": run.RunID, "step_id": s.id, "generation": claim.Generation,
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

// TestProjectDefinitionBaselineCompletion: the project-definition baseline
// completes only when every required document is published on the canonical
// branch and every architecture reference resolves. Removing each required
// document in turn must fail completion.
func TestProjectDefinitionBaselineCompletion(t *testing.T) {
	bin := testutil.BuildFactoryMCP(t)

	t.Run("complete baseline", func(t *testing.T) {
		root := newProjectRepo(t)
		writeBaseline(t, root, baselineOpts{})
		server := startRawServer(t, bin, root)
		run := startProjectRun(t, server, "req-baseline")
		advanceProjectRun(t, server, run)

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
			advanceProjectRun(t, server, run)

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
