// Interview-gate tests for the project-definition line: discovery material
// must be registered with a checkpoint before an interview step advances, a
// review step advances only on the recorded approval of a resolved question
// blocker, an interrupted interview resumes from the run state and the
// temporary material, and the material is discarded only once the run has
// completed and its publications are acknowledged.
package integration

import (
	"os"
	"strings"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

const briefDiscovery = "# Brief discovery\n\nConfirmed requirement: owners keep notes.\n"

// TestProjectDefinitionInterviewGates: the interview steps refuse
// unregistered or stale discovery material, and the review steps refuse to
// advance without the explicit recorded approval of a question blocker.
func TestProjectDefinitionInterviewGates(t *testing.T) {
	root := newProjectRepo(t)
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	run := startProjectRun(t, server, "req-gates")
	if run.WorkflowVersion != 2 {
		t.Fatalf("new project-definition run pinned %d, want 2", run.WorkflowVersion)
	}
	if run.CurrentStep == nil || run.CurrentStep.StepID != "interview-brief" {
		t.Fatalf("first step = %+v, want interview-brief", run.CurrentStep)
	}

	// An interview step cannot advance on material that was never
	// checkpointed.
	claim := callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "interview-brief", "request_id": "claim-interview-brief",
	})
	failed := server.call(t, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "interview-brief", "generation": claim.Generation,
		"outputs": map[string]any{
			"brief_discovery_path":   "/nonexistent/brief-discovery.md",
			"brief_discovery_digest": strings.Repeat("a", 64),
		},
		"request_id": "submit-unregistered",
	})
	if isError, _ := failed["isError"].(bool); !isError {
		t.Fatalf("expected unregistered discovery to fail: %+v", failed)
	}
	if code := errorCode(t, failed); code != string(v1.CodeInvalidRequest) {
		t.Errorf("error code = %s, want INVALID_REQUEST", code)
	}
	if msg := errorText(t, failed); !strings.Contains(msg, "not registered") {
		t.Errorf("error message %q does not mention the missing checkpoint", msg)
	}

	// Checkpointed material whose digest no longer matches the submitted
	// one is refused: the run state pins the exact content that was
	// reviewed.
	path, _ := checkpointDiscovery(t, server, run.RunID, "brief-discovery.md", briefDiscovery,
		"checkpoint-brief-1", claim.Generation)
	if err := os.WriteFile(path, []byte("# Brief discovery\n\nrevised without checkpointing\n"), 0o644); err != nil {
		t.Fatalf("revise discovery material: %v", err)
	}
	stale := server.call(t, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "interview-brief", "generation": claim.Generation,
		"outputs": map[string]any{
			"brief_discovery_path":   path,
			"brief_discovery_digest": strings.Repeat("b", 64),
		},
		"request_id": "submit-stale-digest",
	})
	if isError, _ := stale["isError"].(bool); !isError {
		t.Fatalf("expected stale discovery digest to fail: %+v", stale)
	}
	if msg := errorText(t, stale); !strings.Contains(msg, "does not match the checkpointed digest") {
		t.Errorf("error message %q does not mention the digest mismatch", msg)
	}

	// The correctly checkpointed material advances the interview.
	path, digest := checkpointDiscovery(t, server, run.RunID, "brief-discovery.md", briefDiscovery,
		"checkpoint-brief-2", claim.Generation)
	callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "interview-brief", "generation": claim.Generation,
		"outputs": map[string]any{
			"brief_discovery_path":   path,
			"brief_discovery_digest": digest,
		},
		"request_id": "submit-interview-brief",
	})

	// The review step pauses with a question blocker; while the blocker is
	// open nothing can advance the run.
	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "review-brief", "request_id": "claim-review-brief",
	})
	blocked := callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "review-brief", "generation": claim.Generation,
		"blocker":    map[string]any{"kind": "question", "message": "approve the brief discovery?"},
		"request_id": "block-review-brief",
	})
	if blocked.RunStatus != v1.RunPaused || len(blocked.Blockers) == 0 {
		t.Fatalf("review-brief did not pause with a blocker: %+v", blocked)
	}
	blockerID := blocked.Blockers[0].ID

	paused := server.call(t, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "review-brief", "request_id": "claim-while-paused",
	})
	if isError, _ := paused["isError"].(bool); !isError {
		t.Fatalf("expected claims on a paused run to fail: %+v", paused)
	}
	if code := errorCode(t, paused); code != string(v1.CodeBlockedByRun) {
		t.Errorf("paused claim error code = %s, want BLOCKED_BY_RUN", code)
	}

	// An unknown blocker ID is not an approval.
	unknown := server.call(t, "resolve_blocker", map[string]any{
		"run_id": run.RunID, "blocker_id": "B-fabricated",
		"resolution": "owner approved", "request_id": "resolve-fabricated",
	})
	if isError, _ := unknown["isError"].(bool); !isError {
		t.Fatalf("expected resolving an unknown blocker to fail: %+v", unknown)
	}
	if code := errorCode(t, unknown); code != string(v1.CodeNotFound) {
		t.Errorf("unknown blocker error code = %s, want NOT_FOUND", code)
	}

	// A resolution without a recorded decision does not open the gate: the
	// owner must explicitly approve.
	callTyped[v1.ResolveBlockerOutput](t, server, "resolve_blocker", map[string]any{
		"run_id": run.RunID, "blocker_id": blockerID, "resolution": "",
		"request_id": "resolve-empty",
	})
	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "review-brief", "request_id": "claim-review-brief-2",
	})
	unapproved := server.call(t, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "review-brief", "generation": claim.Generation,
		"outputs":    map[string]any{"approval_blocker_id": blockerID},
		"request_id": "submit-unapproved",
	})
	if isError, _ := unapproved["isError"].(bool); !isError {
		t.Fatalf("expected an unapproved review submission to fail: %+v", unapproved)
	}
	if msg := errorText(t, unapproved); !strings.Contains(msg, "no recorded resolution") {
		t.Errorf("error message %q does not mention the missing resolution", msg)
	}

	// The owner is asked again and approves explicitly.
	callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "review-brief", "generation": claim.Generation,
		"blocker":    map[string]any{"kind": "question", "message": "approve the brief discovery?"},
		"request_id": "block-review-brief-2",
	})
	view := callTyped[v1.GetRunOutput](t, server, "get_run", map[string]any{"run_id": run.RunID})
	var second string
	for _, b := range view.Blockers {
		if b.Status == "open" {
			second = b.ID
		}
	}
	if second == "" {
		t.Fatalf("no open approval blocker after the second request: %+v", view.Blockers)
	}
	callTyped[v1.ResolveBlockerOutput](t, server, "resolve_blocker", map[string]any{
		"run_id": run.RunID, "blocker_id": second,
		"resolution": "owner approved the brief discovery explicitly",
		"request_id": "resolve-second",
	})
	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "review-brief", "request_id": "claim-review-brief-3",
	})
	done := callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "review-brief", "generation": claim.Generation,
		"outputs":    map[string]any{"approval_blocker_id": second},
		"request_id": "submit-review-brief",
	})
	if done.NextStep == nil || done.NextStep.StepID != "interview-architecture" {
		t.Fatalf("review-brief did not advance to interview-architecture: %+v", done)
	}

	// A conflict blocker is not an approval either: the gate only accepts
	// the resolved question blocker of this run.
	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "interview-architecture", "request_id": "claim-interview-architecture",
	})
	archPath, archDigest := checkpointDiscovery(t, server, run.RunID, "architecture-discovery.md",
		"# Architecture discovery\n\nConstraint: single-node deployment.\n",
		"checkpoint-architecture", claim.Generation)
	callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "interview-architecture", "generation": claim.Generation,
		"outputs": map[string]any{
			"architecture_discovery_path":   archPath,
			"architecture_discovery_digest": archDigest,
		},
		"request_id": "submit-interview-architecture",
	})

	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "review-architecture", "request_id": "claim-review-architecture",
	})
	conflict := callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "review-architecture", "generation": claim.Generation,
		"blocker":    map[string]any{"kind": "conflict", "message": "cost constraint conflicts with the brief"},
		"request_id": "block-conflict",
	})
	if conflict.RunStatus != v1.RunPaused {
		t.Fatalf("conflict blocker did not pause the run: %+v", conflict)
	}
	conflictID := conflict.Blockers[0].ID
	callTyped[v1.ResolveBlockerOutput](t, server, "resolve_blocker", map[string]any{
		"run_id": run.RunID, "blocker_id": conflictID,
		"resolution": "owner accepted the tradeoff", "request_id": "resolve-conflict",
	})
	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "review-architecture", "request_id": "claim-review-architecture-2",
	})
	wrongKind := server.call(t, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "review-architecture", "generation": claim.Generation,
		"outputs":    map[string]any{"approval_blocker_id": conflictID},
		"request_id": "submit-wrong-kind",
	})
	if isError, _ := wrongKind["isError"].(bool); !isError {
		t.Fatalf("expected a conflict blocker to be rejected as approval: %+v", wrongKind)
	}
	if msg := errorText(t, wrongKind); !strings.Contains(msg, "question blocker") {
		t.Errorf("error message %q does not mention the question blocker requirement", msg)
	}

	// The proper question blocker opens the gate.
	callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "review-architecture", "generation": claim.Generation,
		"blocker":    map[string]any{"kind": "question", "message": "approve the architecture discovery?"},
		"request_id": "block-review-architecture",
	})
	view = callTyped[v1.GetRunOutput](t, server, "get_run", map[string]any{"run_id": run.RunID})
	var approval string
	for _, b := range view.Blockers {
		if b.Status == "open" && b.Kind == v1.BlockerQuestion {
			approval = b.ID
		}
	}
	if approval == "" {
		t.Fatalf("no open question blocker: %+v", view.Blockers)
	}
	callTyped[v1.ResolveBlockerOutput](t, server, "resolve_blocker", map[string]any{
		"run_id": run.RunID, "blocker_id": approval,
		"resolution": "owner approved the architecture discovery explicitly",
		"request_id": "resolve-architecture",
	})
	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "review-architecture", "request_id": "claim-review-architecture-3",
	})
	done = callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "review-architecture", "generation": claim.Generation,
		"outputs":    map[string]any{"approval_blocker_id": approval},
		"request_id": "submit-review-architecture",
	})
	if done.NextStep == nil || done.NextStep.StepID != "write-brief" {
		t.Fatalf("review-architecture did not advance to write-brief: %+v", done)
	}
}

// TestProjectDefinitionInterviewResume: an interrupted interview resumes
// from the shared run state and the temporary material. A second server
// process sees the paused run, the registered discovery file and the open
// approval blocker, and can complete the approval without the first process.
func TestProjectDefinitionInterviewResume(t *testing.T) {
	root := newProjectRepo(t)
	bin := testutil.BuildFactoryMCP(t)
	serverA := startRawServer(t, bin, root)

	run := startProjectRun(t, serverA, "req-resume")
	claim := callTyped[v1.ClaimStepOutput](t, serverA, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "interview-brief", "request_id": "claim-interview-brief",
	})
	path, digest := checkpointDiscovery(t, serverA, run.RunID, "brief-discovery.md", briefDiscovery,
		"checkpoint-brief", claim.Generation)
	callTyped[v1.SubmitResultOutput](t, serverA, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "interview-brief", "generation": claim.Generation,
		"outputs": map[string]any{
			"brief_discovery_path":   path,
			"brief_discovery_digest": digest,
		},
		"request_id": "submit-interview-brief",
	})
	claim = callTyped[v1.ClaimStepOutput](t, serverA, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "review-brief", "request_id": "claim-review-brief",
	})
	blocked := callTyped[v1.SubmitResultOutput](t, serverA, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "review-brief", "generation": claim.Generation,
		"blocker":    map[string]any{"kind": "question", "message": "approve the brief discovery?"},
		"request_id": "block-review-brief",
	})
	blockerID := blocked.Blockers[0].ID

	// The first agent process dies here; a new process takes over.
	serverB := startRawServer(t, bin, root)
	view := callTyped[v1.GetRunOutput](t, serverB, "get_run", map[string]any{"run_id": run.RunID})
	if view.Status != v1.RunPaused || view.CurrentStep != "review-brief" {
		t.Fatalf("resumed run = %s at %s, want paused at review-brief: %+v", view.Status, view.CurrentStep, view)
	}
	if len(view.Blockers) == 0 || view.Blockers[0].ID != blockerID {
		t.Fatalf("the approval blocker is not visible to the new process: %+v", view.Blockers)
	}
	// The temporary discovery material survived the interruption.
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("discovery material is gone after the interruption: %v", err)
	}

	callTyped[v1.ResolveBlockerOutput](t, serverB, "resolve_blocker", map[string]any{
		"run_id": run.RunID, "blocker_id": blockerID,
		"resolution": "owner approved the brief discovery explicitly",
		"request_id": "resolve-review-brief",
	})
	claim = callTyped[v1.ClaimStepOutput](t, serverB, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "review-brief", "request_id": "claim-review-brief-b",
	})
	done := callTyped[v1.SubmitResultOutput](t, serverB, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "review-brief", "generation": claim.Generation,
		"outputs":    map[string]any{"approval_blocker_id": blockerID},
		"request_id": "submit-review-brief-b",
	})
	if done.NextStep == nil || done.NextStep.StepID != "interview-architecture" {
		t.Fatalf("the resumed run did not advance: %+v", done)
	}
}

// TestProjectDefinitionDiscoveryCleanup: a completed project-definition run
// discards its temporary run directory — with the discovery material inside.
func TestProjectDefinitionDiscoveryCleanup(t *testing.T) {
	root := newProjectRepo(t)
	writeBaseline(t, root, baselineOpts{})
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	run := startProjectRun(t, server, "req-cleanup")
	interviewWalk(t, server, run.RunID)
	advanceProjectRun(t, server, run)

	dir := runDirOf(t, server, run.RunID)
	material := dir + string(os.PathSeparator) + "brief-discovery.md"
	if _, err := os.Stat(material); err != nil {
		t.Fatalf("discovery material is missing before completion: %v", err)
	}
	// The material is temporary: it lives in the Git common directory and
	// never dirties the tracked working tree.
	if out := testutil.Git(t, root, "status", "--porcelain"); strings.TrimSpace(out) != "" {
		t.Errorf("discovery material dirtied the working tree: %s", out)
	}

	head := testutil.HeadSHA(t, root)
	claim := callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "publish-baseline", "request_id": "claim-baseline",
	})
	done := callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "publish-baseline", "generation": claim.Generation,
		"outputs": publishBaselineOutputs(head), "request_id": "submit-baseline",
	})
	if done.RunStatus != v1.RunCompleted {
		t.Fatalf("run did not complete: %+v", done)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("run directory survived completion: %v", err)
	}
}

// TestProjectDefinitionPendingPublicationKeepsDiscovery: temporary material
// survives a completed run while a publication still owes its
// acknowledgment, and is discarded once the acknowledgment lands.
func TestProjectDefinitionPendingPublicationKeepsDiscovery(t *testing.T) {
	root := newProjectRepo(t)
	writeBaseline(t, root, baselineOpts{})
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	run := startProjectRun(t, server, "req-pending")
	interviewWalk(t, server, run.RunID)
	advanceProjectRun(t, server, run)
	dir := runDirOf(t, server, run.RunID)

	// Publish one catalog document through the regular change-set flow,
	// linked to the run, and leave the acknowledgment outstanding.
	briefPath := "factory/brief.md"
	base := testutil.HeadSHA(t, root)
	revised := coreBrief + "\n## Addendum\n\nThe addendum was approved during discovery.\n"
	prop := callTyped[v1.ProposeChangeOutput](t, server, "propose_change", map[string]any{
		"change_set_id":     "cs-discovery-addendum",
		"operation_id":      "op-discovery-addendum",
		"run_id":            run.RunID,
		"kind":              "docs",
		"expected_base_sha": base,
		"records": []map[string]any{{
			"path":            briefPath,
			"content":         revised,
			"expected_digest": fileDigest(t, root+"/"+briefPath),
		}},
		"request_id": "prop-discovery",
	})
	if prop.Status != "proposed" {
		t.Fatalf("proposal not prepared: %+v", prop)
	}
	conf := callTyped[v1.ConfirmPublicationOutput](t, server, "confirm_publication", map[string]any{
		"operation_id":  "op-discovery-addendum",
		"change_digest": prop.ChangeDigest,
		"request_id":    "conf-discovery",
	})
	if conf.Status != "published" {
		t.Fatalf("publication not confirmed: %+v", conf)
	}

	head := testutil.HeadSHA(t, root)
	claim := callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "publish-baseline", "request_id": "claim-baseline",
	})
	done := callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "publish-baseline", "generation": claim.Generation,
		"outputs": publishBaselineOutputs(head), "request_id": "submit-baseline",
	})
	if done.RunStatus != v1.RunCompleted {
		t.Fatalf("run did not complete: %+v", done)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("run directory was discarded while the publication is unacknowledged: %v", err)
	}

	callTyped[v1.AckWriteOutput](t, server, "ack_write", map[string]any{
		"operation_id": "op-discovery-addendum", "request_id": "ack-discovery",
	})
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("run directory survived the acknowledgment: %v", err)
	}
}

// TestProjectDefinitionV1RunStillCompletes: the pre-interview version 1
// stays shipped so active runs keep their pinned definition; a v1 run
// advances through the original steps without the interview gates.
func TestProjectDefinitionV1RunStillCompletes(t *testing.T) {
	root := newProjectRepo(t)
	writeBaseline(t, root, baselineOpts{})
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	run := startProjectRunV1(t, server, "req-v1")
	if run.WorkflowVersion != 1 {
		t.Fatalf("pinned version = %d, want 1", run.WorkflowVersion)
	}
	if run.CurrentStep == nil || run.CurrentStep.StepID != "write-brief" {
		t.Fatalf("first step = %+v, want write-brief", run.CurrentStep)
	}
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
		t.Fatalf("v1 run did not complete: %+v", done)
	}
}
