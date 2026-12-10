package integration

import (
	"strings"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// startProjectRun starts a project-definition run.
func startProjectRun(t *testing.T, server *rawServer, requestID string) v1.StartRunOutput {
	t.Helper()
	return callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key": "project-definition",
		"request_id":   requestID,
	})
}

// advanceProjectRun walks the first four steps of a project-definition run
// with plausible outputs; the semantic checks only gate publish-baseline.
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
