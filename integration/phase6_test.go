package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// --- release scenario fixtures ----------------------------------------------
//
// The scenario seeds A, B, C and D as implemented plus E as draft. The
// requested change to A affects B's spec, B's new behavior affects C's
// spec, and D shares a component without behavioral impact. A and C form a
// reference cycle (A depends on C, C on B, B on A).

const scenarioComponentImports = `---
schema_version: 1
id: C-imports
title: Import component
lifecycle: accepted
revision: 1
---

Imports notes and retries failed imports.

- Path globs: internal/imports/**
- Dependencies: C-core
`

const scenarioComponentJobs = `---
schema_version: 1
id: C-jobs
title: Scheduling component
lifecycle: accepted
revision: 1
---

Schedules note jobs and their retries.

- Path globs: internal/jobs/**
- Dependencies: C-core
`

const scenarioFeatureA = `---
schema_version: 1
id: F-a
title: Parent job cancellation
status: implemented
spec_revision: 1
implemented_revision: 1
components: [C-core]
depends_on: [F-c]
---

## Outcome

Workspace owners cancel a parent job and every note of the job is cancelled.

## Acceptance criteria

- AC-1: cancelling a parent job cancels all of its notes.
- AC-2: cancelling a parent job is idempotent.
`

const scenarioFeatureB = `---
schema_version: 1
id: F-b
title: Import retry behavior
status: implemented
spec_revision: 1
implemented_revision: 1
components: [C-imports]
depends_on: [F-a]
---

## Outcome

Failed imports are retried with the job; retries stop when the parent job
is cancelled.

## Acceptance criteria

- AC-1: failed imports are retried with the job.
- AC-2: retries stop when the parent job is cancelled.
`

const scenarioFeatureC = `---
schema_version: 1
id: F-c
title: Scheduled job execution
status: implemented
spec_revision: 1
implemented_revision: 1
components: [C-jobs]
depends_on: [F-b]
---

## Outcome

Scheduled jobs execute at their scheduled time and follow the cancellation
behavior of F-b.

## Acceptance criteria

- AC-1: scheduled jobs execute at their scheduled time.
- AC-2: scheduled retries follow the cancellation behavior of F-b.
`

const scenarioFeatureD = `---
schema_version: 1
id: F-d
title: Note storage
status: implemented
spec_revision: 1
implemented_revision: 1
components: [C-core]
---

## Outcome

Notes are stored and read back through the core component.

## Acceptance criteria

- AC-1: notes are stored and read back reliably.
`

const scenarioFeatureE = `---
schema_version: 1
id: F-e
title: Note search
status: draft
spec_revision: 1
---

## Outcome

Workspace owners search their notes. Draft seed, not yet buildable.
`

// The first revision cycle: A changes, B and C follow, D stays untouched.
const revisedA1 = `---
schema_version: 1
id: F-a
title: Parent job cancellation
status: revised
spec_revision: 2
implemented_revision: 1
components: [C-core]
depends_on: [F-c]
---

## Outcome

Workspace owners cancel a parent job and every note and scheduled retry of
the job is cancelled.

## Acceptance criteria

- AC-1: cancelling a parent job cancels all of its notes.
- AC-2: cancelling a parent job is idempotent.
- AC-3: cancelling a parent job also cancels its scheduled retries.
`

const revisedB1 = `---
schema_version: 1
id: F-b
title: Import retry behavior
status: revised
spec_revision: 2
implemented_revision: 1
components: [C-imports]
depends_on: [F-a]
---

## Outcome

Failed imports are retried with the job; retries stop when the parent job
is cancelled, including the scheduled ones.

## Acceptance criteria

- AC-1: failed imports are retried with the job.
- AC-2: retries, including scheduled ones, stop when the parent job is cancelled.
`

const revisedC1 = `---
schema_version: 1
id: F-c
title: Scheduled job execution
status: revised
spec_revision: 2
implemented_revision: 1
components: [C-jobs]
depends_on: [F-b]
---

## Outcome

Scheduled jobs execute at their scheduled time and follow the cancellation
behavior of F-b, including the scheduled path.

## Acceptance criteria

- AC-1: scheduled jobs execute at their scheduled time.
- AC-2: scheduled retries follow the cancellation behavior of F-b.
`

// The second revision cycle: A changes again and B follows; a concurrent
// accepted edit to B then invalidates the closeout evidence.
const revisedA2 = `---
schema_version: 1
id: F-a
title: Parent job cancellation
status: revised
spec_revision: 3
implemented_revision: 2
components: [C-core]
depends_on: [F-c]
---

## Outcome

Workspace owners cancel a parent job and every note, scheduled retry of the
job is cancelled and reported.

## Acceptance criteria

- AC-1: cancelling a parent job cancels all of its notes.
- AC-2: cancelling a parent job is idempotent.
- AC-3: cancelling a parent job also cancels its scheduled retries.
- AC-4: the cancellation report counts the cancelled scheduled retries.
`

const revisedB2 = `---
schema_version: 1
id: F-b
title: Import retry behavior
status: revised
spec_revision: 3
implemented_revision: 2
components: [C-imports]
depends_on: [F-a]
---

## Outcome

Failed imports are retried with the job; the cancellation report covers the
scheduled retries of the job.

## Acceptance criteria

- AC-1: failed imports are retried with the job.
- AC-2: retries, including scheduled ones, stop when the parent job is cancelled.
`

const ownerEditB = `---
schema_version: 1
id: F-b
title: Import retry behavior
status: revised
spec_revision: 4
implemented_revision: 2
components: [C-imports]
depends_on: [F-a]
---

## Outcome

Failed imports are retried with the job; cancelled retries are reported in
the job summary.

## Acceptance criteria

- AC-1: failed imports are retried with the job.
- AC-2: retries, including scheduled ones, stop when the parent job is cancelled.
- AC-3: cancelled retries are reported in the job summary.
`

var implRevRE = regexp.MustCompile(`implemented_revision: \d+`)

// markImplemented turns a revised spec into its implemented closeout form.
func markImplemented(doc string, implRev int) string {
	doc = strings.Replace(doc, "status: revised", "status: implemented", 1)
	return implRevRE.ReplaceAllString(doc, fmt.Sprintf("implemented_revision: %d", implRev))
}

// deliveryJSON builds one delivery record of the scenario.
func deliveryJSON(changeID, verified string, features []v1.DeliveryFeature) string {
	data, err := json.Marshal(map[string]any{
		"schema_version":  1,
		"change_id":       changeID,
		"features":        features,
		"verified_commit": verified,
		"criteria": []map[string]any{
			{"criterion_id": "AC-1", "outcome": "pass", "evidence": "go test ./..."},
		},
		"evidence":     []string{"docs/reviews/" + changeID + ".md"},
		"published_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		panic(err)
	}
	return string(data) + "\n"
}

// seedScenario writes the release scenario baseline onto the canonical
// branch: the shared baseline documents, the five features and the delivery
// evidence of the implemented root.
func seedScenario(t *testing.T, root string) {
	t.Helper()
	testutil.WriteFile(t, root, "factory/brief.md", coreBrief)
	testutil.WriteFile(t, root, "factory/architecture/overview.md", coreOverview(false))
	testutil.WriteFile(t, root, "factory/architecture/interfaces.md", coreInterfaces)
	testutil.WriteFile(t, root, "factory/components/C-core.md", coreComponent)
	testutil.WriteFile(t, root, "factory/components/C-imports.md", scenarioComponentImports)
	testutil.WriteFile(t, root, "factory/components/C-jobs.md", scenarioComponentJobs)
	testutil.WriteFile(t, root, "factory/features/F-a.md", scenarioFeatureA)
	testutil.WriteFile(t, root, "factory/features/F-b.md", scenarioFeatureB)
	testutil.WriteFile(t, root, "factory/features/F-c.md", scenarioFeatureC)
	testutil.WriteFile(t, root, "factory/features/F-d.md", scenarioFeatureD)
	testutil.WriteFile(t, root, "factory/features/F-e.md", scenarioFeatureE)
	testutil.CommitAll(t, root, "seed release scenario baseline")

	base := testutil.HeadSHA(t, root)
	testutil.WriteFile(t, root, "factory/deliveries/CH-a.json", deliveryJSON("CH-a", base,
		[]v1.DeliveryFeature{{FeatureID: "F-a", SpecRevision: 1, ImplementedRevision: 1}}))
	testutil.CommitAll(t, root, "seed delivery evidence")
}

// --- scenario driving helpers ------------------------------------------------

// startRevisionRun starts a feature-revision run for the root feature.
func startRevisionRun(t *testing.T, server *rawServer, requestID, featureID string) v1.StartRunOutput {
	t.Helper()
	return callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key": "feature-revision",
		"feature_ids":  []string{featureID},
		"request_id":   requestID,
	})
}

// claimRevision claims the current step of a revision run.
func claimRevision(t *testing.T, server *rawServer, runID, stepID, suffix string) int64 {
	t.Helper()
	claim := callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": runID, "step_id": stepID,
		"request_id": "claim-" + runID + "-" + stepID + "-" + suffix,
	})
	return claim.Generation
}

// submitRevision completes the current step with the given generation.
func submitRevision(t *testing.T, server *rawServer, runID, stepID string,
	generation int64, suffix string, outputs map[string]any) v1.SubmitResultOutput {
	t.Helper()
	return callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": runID, "step_id": stepID, "generation": generation,
		"outputs": outputs, "request_id": "submit-" + runID + "-" + stepID + "-" + suffix,
	})
}

// revisionStep claims and completes one step without checkpoints.
func revisionStep(t *testing.T, server *rawServer, runID, stepID, suffix string,
	outputs map[string]any) v1.SubmitResultOutput {
	t.Helper()
	return submitRevision(t, server, runID, stepID, claimRevision(t, server, runID, stepID, suffix), suffix, outputs)
}

// revisionBlock pauses the run with a blocker; the required outputs of the
// step are carried as placeholders.
func revisionBlock(t *testing.T, server *rawServer, runID, stepID, suffix string,
	outputs map[string]any, kind v1.BlockerKind, message string) v1.SubmitResultOutput {
	t.Helper()
	return callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": runID, "step_id": stepID,
		"generation": claimRevision(t, server, runID, stepID, suffix),
		"outputs":    outputs,
		"blocker":    map[string]any{"kind": kind, "message": message},
		"request_id": "block-" + runID + "-" + stepID + "-" + suffix,
	})
}

// candidateID finds the register ID of one discovered candidate.
func candidateID(candidates []v1.ImpactCandidateView, featureID string) string {
	for _, c := range candidates {
		if c.FeatureID == featureID {
			return c.ID
		}
	}
	return ""
}

// unimplementedIDs returns the unimplemented list keyed by feature ID.
func unimplementedIDs(t *testing.T, server *rawServer) map[string]v1.FeatureSummary {
	t.Helper()
	feats := callTyped[v1.ListFeaturesOutput](t, server, "list_features", map[string]any{
		"preset": "unimplemented",
	})
	out := map[string]v1.FeatureSummary{}
	for _, fs := range feats.Features {
		out[fs.ID] = fs
	}
	return out
}

// recordUpdate builds one change-set record pinned to the current content.
func recordUpdate(t *testing.T, root, path, content string) map[string]any {
	t.Helper()
	return map[string]any{
		"path":            path,
		"content":         content,
		"expected_digest": fileDigest(t, filepath.Join(root, path)),
	}
}

// publishChange proposes and confirms one docs-only change set linked to
// the run that owes the acknowledgment.
func publishChange(t *testing.T, server *rawServer, runID, changeSetID, opID, base string,
	records []map[string]any) {
	t.Helper()
	prop := callTyped[v1.ProposeChangeOutput](t, server, "propose_change", map[string]any{
		"change_set_id":     changeSetID,
		"operation_id":      opID,
		"run_id":            runID,
		"expected_base_sha": base,
		"records":           records,
		"request_id":        "prop-" + opID,
	})
	conf := callTyped[v1.ConfirmPublicationOutput](t, server, "confirm_publication", map[string]any{
		"operation_id":  opID,
		"change_digest": prop.ChangeDigest,
		"request_id":    "conf-" + opID,
	})
	if conf.Status != "published" {
		t.Fatalf("publication %s failed: %+v", opID, conf)
	}
}

// TestPhase6Gate_RevisionRelease runs the full release scenario: the
// revision of A propagates to B and C (C transitively), D is explained as
// unaffected, the A-C cycle terminates, the specs publish together, a failed
// verification keeps the change set open across an agent restart, and a
// concurrent accepted edit to B before the closeout invalidates the stale
// evidence.
func TestPhase6Gate_RevisionRelease(t *testing.T) {
	root := newProjectRepo(t)
	seedScenario(t, root)
	bin := testutil.BuildFactoryMCP(t)

	// The revision run works in its own proposal worktree; the canonical
	// checkout stays clean for the publications.
	wtRev := filepath.Join(t.TempDir(), "worktree-revision")
	testutil.AddWorktree(t, root, wtRev, "revision/retry-cancel")
	serverRoot := startRawServer(t, bin, root)
	serverRev := startRawServer(t, bin, wtRev)

	// Hold F-b in another active run.
	runB := callTyped[v1.StartRunOutput](t, serverRoot, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-b"},
		"request_id":   "req-b-holder",
	})

	// --- revision run 1 -----------------------------------------------------
	run := startRevisionRun(t, serverRev, "req-rev-1", "F-a")

	revisionStep(t, serverRev, run.RunID, "select-baseline", "a", map[string]any{
		"root_feature_id":        "F-a",
		"baseline_spec_revision": 1,
		"implemented_revision":   1,
		"delivery_evidence":      []string{"CH-a"},
	})

	// The root spec is revised first, in the run's proposal worktree.
	testutil.WriteFile(t, wtRev, "factory/features/F-a.md", revisedA1)
	revisionStep(t, serverRev, run.RunID, "revise-root-spec", "a", map[string]any{
		"root_spec_revision": 2,
		"behavioral_diff": "Cancelling a parent job now also cancels its scheduled " +
			"retries; new criterion AC-3 covers the scheduled path.",
	})

	// Impact search finds B and D directly and C transitively through B.
	analysis := callTyped[v1.AnalyzeImpactOutput](t, serverRev, "analyze_impact", map[string]any{
		"run_id": run.RunID, "request_id": "an-1",
	})
	var found []string
	for _, c := range analysis.Candidates {
		found = append(found, c.FeatureID)
	}
	wantFound := []string{"F-a", "F-b", "F-c", "F-d"}
	if strings.Join(found, ",") != strings.Join(wantFound, ",") {
		t.Fatalf("candidates = %v, want %v", found, wantFound)
	}
	revisionStep(t, serverRev, run.RunID, "impact-search", "a", map[string]any{
		"candidates_examined": wantFound,
	})

	// Dispositions: the root and B and C need spec changes; D shares the
	// storage component but is unaffected.
	dispositions := []struct{ id, disposition, reason string }{
		{"F-a", string(v1.DispositionSpecChangeRequired), "root of the accepted change"},
		{"F-b", string(v1.DispositionSpecChangeRequired), "B promises that retries stop with the parent job; the scheduled path must change"},
		{"F-c", string(v1.DispositionSpecChangeRequired), "C's scheduled retries consume B's cancellation behavior"},
		{"F-d", string(v1.DispositionNoImpact), "D shares the storage component C-core but never touches retry cancellation"},
	}
	var recorded []any
	for _, d := range dispositions {
		callTyped[v1.RecordImpactDispositionOutput](t, serverRev, "record_impact_disposition", map[string]any{
			"run_id":       run.RunID,
			"candidate_id": candidateID(analysis.Candidates, d.id),
			"disposition":  d.disposition,
			"reason":       d.reason,
			"request_id":   "disp-" + d.id,
		})
		recorded = append(recorded, map[string]any{
			"feature_id": d.id, "disposition": d.disposition, "reason": d.reason,
		})
	}
	revisionStep(t, serverRev, run.RunID, "disposition", "a", map[string]any{
		"dispositions_recorded": recorded,
	})

	// Revisiting the same content terminates the A-C cycle: the register
	// keys visits by feature and digest, so nothing reopens.
	again := callTyped[v1.AnalyzeImpactOutput](t, serverRev, "analyze_impact", map[string]any{
		"run_id": run.RunID, "request_id": "an-2",
	})
	if again.Unresolved != 0 {
		t.Errorf("revisiting unchanged content reopened %d candidates", again.Unresolved)
	}
	revisionStep(t, serverRev, run.RunID, "impact-closure", "a", map[string]any{
		"queue_empty":             true,
		"all_candidates_disposed": true,
	})

	// Ownership: F-b is held by the other run, so the collection blocks; the
	// revision pauses and transfers only after the owner's confirmation.
	blocked := serverRev.call(t, "claim_features", map[string]any{
		"run_id":      run.RunID,
		"feature_ids": []string{"F-a", "F-b", "F-c"},
		"request_id":  "cf-1",
	})
	if isError, _ := blocked["isError"].(bool); !isError {
		t.Fatalf("expected the held feature to block the collection: %+v", blocked)
	}
	if code := errorCode(t, blocked); code != string(v1.CodeBlockedByRun) {
		t.Errorf("error code = %s, want BLOCKED_BY_RUN", code)
	}
	paused := revisionBlock(t, serverRev, run.RunID, "resolve-ownership", "a", map[string]any{
		"claims_collected": []string{},
		"transfers":        []string{},
	}, v1.BlockerOwnership, "F-b is claimed by run "+runB.RunID)
	if paused.RunStatus != v1.RunPaused || len(paused.Blockers) == 0 {
		t.Fatalf("the revision did not pause on the held feature: %+v", paused)
	}
	callTyped[v1.ResolveBlockerOutput](t, serverRev, "resolve_blocker", map[string]any{
		"run_id":     run.RunID,
		"blocker_id": paused.Blockers[0].ID,
		"resolution": "the owner confirmed transferring F-b into this revision run",
		"request_id": "rb-1",
	})
	claimed := callTyped[v1.ClaimFeaturesOutput](t, serverRev, "claim_features", map[string]any{
		"run_id":      run.RunID,
		"feature_ids": []string{"F-a", "F-b", "F-c"},
		"transfer":    []string{"F-b"},
		"request_id":  "cf-2",
	})
	if len(claimed.Transferred) != 1 || claimed.Transferred[0] != "F-b" {
		t.Fatalf("transferred = %v", claimed.Transferred)
	}
	for _, c := range claimed.Claims {
		if c.RunID != run.RunID {
			t.Errorf("claim of %s went to %s", c.FeatureID, c.RunID)
		}
	}
	// The original run keeps its history.
	held := callTyped[v1.GetRunOutput](t, serverRev, "get_run", map[string]any{"run_id": runB.RunID})
	if held.Status != v1.RunActive {
		t.Errorf("the transferred run lost its history: %+v", held)
	}
	revisionStep(t, serverRev, run.RunID, "resolve-ownership", "b", map[string]any{
		"claims_collected": []string{"F-a", "F-b", "F-c"},
		"transfers":        []string{"F-b"},
	})

	// The revised specs publish together in one change set.
	publishChange(t, serverRev, run.RunID, "cs-rev-specs-1", "op-specs-1",
		testutil.HeadSHA(t, root), []map[string]any{
			recordUpdate(t, root, "factory/features/F-a.md", revisedA1),
			recordUpdate(t, root, "factory/features/F-b.md", revisedB1),
			recordUpdate(t, root, "factory/features/F-c.md", revisedC1),
		})

	// Checkpoint: the unimplemented list returns exactly A, B, C and E.
	unimpl := unimplementedIDs(t, serverRev)
	if len(unimpl) != 4 {
		t.Fatalf("unimplemented after the spec publication = %v", unimpl)
	}
	for _, id := range []string{"F-a", "F-b", "F-c", "F-e"} {
		if _, ok := unimpl[id]; !ok {
			t.Errorf("%s missing from the unimplemented list", id)
		}
	}
	if unimpl["F-a"].Status != v1.FeatureRevised || unimpl["F-a"].SpecRevision != 2 {
		t.Errorf("F-a after publication: %+v", unimpl["F-a"])
	}

	revisionStep(t, serverRev, run.RunID, "publish-specs", "a", map[string]any{
		"publication_operation_id": "op-specs-1",
		"revised_feature_ids":      []string{"F-a", "F-b", "F-c"},
	})
	// The spec publication is acknowledged now, so the run's ledger owes
	// only the closeout at the end.
	ackSpecs := callTyped[v1.AckWriteOutput](t, serverRev, "ack_write", map[string]any{
		"operation_id": "op-specs-1", "request_id": "ack-specs-1",
	})
	if ackSpecs.Status != "acknowledged" {
		t.Fatalf("the spec publication acknowledgment failed: %+v", ackSpecs)
	}

	// The coordinated plan covers every affected feature and criterion.
	info := callTyped[v1.FactoryInfoOutput](t, serverRev, "factory_info", map[string]any{})
	runDir := filepath.Join(info.RunsDir, run.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, runDir, "plan.md",
		"# Coordinated revision plan\n\n"+
			"Ordering: F-b first (its cancellation fan-out is the prerequisite), "+
			"then F-a and F-c together.\n\n"+
			"- F-a: AC-1 store test, AC-2 idempotency test, AC-3 scheduled retry cancellation test\n"+
			"- F-b: AC-1 retry test, AC-2 cancellation fan-out test\n"+
			"- F-c: AC-1 scheduling test, AC-2 cancellation propagation test\n")
	gen := claimRevision(t, serverRev, run.RunID, "coordinated-plan", "a")
	callTyped[v1.SaveCheckpointOutput](t, serverRev, "save_checkpoint", map[string]any{
		"run_id": run.RunID, "generation": gen,
		"branch": "revision/retry-cancel", "next_action": "implement the coordinated plan",
		"files":      []map[string]any{{"path": filepath.Join(runDir, "plan.md"), "kind": "plan"}},
		"request_id": "cp-plan-1",
	})
	revisionStep(t, serverRev, run.RunID, "coordinated-plan", "b", map[string]any{
		"plan_digest":          fileDigest(t, filepath.Join(runDir, "plan.md")),
		"affected_feature_ids": []string{"F-a", "F-b", "F-c"},
	})

	// Implement on the run's integration branch and integrate into canonical.
	testutil.WriteFile(t, wtRev, "internal/notes/retry.go", "package notes\n")
	testutil.WriteFile(t, wtRev, "internal/imports/retry.go", "package imports\n")
	testutil.CommitAll(t, wtRev, "revision: cancel scheduled retries with the parent job")
	shaInt := testutil.HeadSHA(t, wtRev)
	testutil.Git(t, root, "merge", "revision/retry-cancel")

	gen = claimRevision(t, serverRev, run.RunID, "implement", "a")
	callTyped[v1.SaveCheckpointOutput](t, serverRev, "save_checkpoint", map[string]any{
		"run_id": run.RunID, "generation": gen,
		"branch": "revision/retry-cancel", "working_sha": shaInt,
		"next_action": "verify the criteria", "request_id": "cp-impl-1",
	})
	revisionStep(t, serverRev, run.RunID, "implement", "b", map[string]any{
		"working_sha":  shaInt,
		"test_summary": "all feature and cross-feature tests pass at the integration commit",
	})

	// Verify: C fails, so the whole change set stays open.
	failed := revisionBlock(t, serverRev, run.RunID, "verify-closeout", "a", map[string]any{
		"verified_commit":    "",
		"delivery_change_id": "",
		"integrated_sha":     "",
	}, v1.BlockerVerification, "F-c AC-2 fails at the integration commit: scheduled retries are not cancelled")
	if failed.RunStatus != v1.RunPaused {
		t.Fatalf("the failed verification did not pause the run: %+v", failed)
	}
	// Checkpoint: all three revised specs remain visible.
	unimpl = unimplementedIDs(t, serverRev)
	if len(unimpl) != 4 {
		t.Fatalf("unimplemented after the failed verification = %v", unimpl)
	}

	// Restart the agent: a fresh process resumes the paused run from state.
	serverRev2 := startRawServer(t, bin, wtRev)
	view := callTyped[v1.GetRunOutput](t, serverRev2, "get_run", map[string]any{"run_id": run.RunID})
	if view.Status != v1.RunPaused || view.CurrentStep != "verify-closeout" {
		t.Fatalf("the restarted agent did not resume the paused run: %+v", view)
	}
	callTyped[v1.ResolveBlockerOutput](t, serverRev2, "resolve_blocker", map[string]any{
		"run_id":     run.RunID,
		"blocker_id": failed.Blockers[0].ID,
		"resolution": "repaired the scheduled retry cancellation; AC-2 passes now",
		"request_id": "rb-2",
	})

	// Repair C and integrate the repair.
	testutil.WriteFile(t, wtRev, "internal/jobs/schedule.go", "package jobs\n")
	testutil.CommitAll(t, wtRev, "revision: repair the scheduled retry cancellation")
	shaFix := testutil.HeadSHA(t, wtRev)
	testutil.Git(t, root, "merge", "revision/retry-cancel")

	// The closeout publishes the delivery record and all status updates.
	publishChange(t, serverRev2, run.RunID, "cs-rev-close-1", "op-close-1",
		testutil.HeadSHA(t, root), []map[string]any{
			{
				"path": "factory/deliveries/CH-rev-1.json",
				"content": deliveryJSON("CH-rev-1", shaFix, []v1.DeliveryFeature{
					{FeatureID: "F-a", SpecRevision: 2, ImplementedRevision: 2},
					{FeatureID: "F-b", SpecRevision: 2, ImplementedRevision: 2},
					{FeatureID: "F-c", SpecRevision: 2, ImplementedRevision: 2},
				}),
			},
			recordUpdate(t, root, "factory/features/F-a.md", markImplemented(revisedA1, 2)),
			recordUpdate(t, root, "factory/features/F-b.md", markImplemented(revisedB1, 2)),
			recordUpdate(t, root, "factory/features/F-c.md", markImplemented(revisedC1, 2)),
		})
	done := revisionStep(t, serverRev2, run.RunID, "verify-closeout", "b", map[string]any{
		"verified_commit":    shaFix,
		"delivery_change_id": "CH-rev-1",
		"integrated_sha":     shaFix,
	})
	if done.RunStatus != v1.RunCompleted {
		t.Fatalf("the verified closeout did not complete the run: %+v", done)
	}

	// Checkpoint: only E remains unimplemented.
	unimpl = unimplementedIDs(t, serverRev2)
	if len(unimpl) != 1 {
		t.Fatalf("unimplemented after the closeout = %v", unimpl)
	}
	if _, ok := unimpl["F-e"]; !ok {
		t.Errorf("E vanished from the unimplemented list")
	}

	ack := callTyped[v1.AckWriteOutput](t, serverRev2, "ack_write", map[string]any{
		"operation_id": "op-close-1", "request_id": "ack-close-1",
	})
	if ack.Status != "acknowledged" {
		t.Fatalf("the closeout acknowledgment failed: %+v", ack)
	}
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Errorf("the completed run's directory survived the acknowledgment: %v", err)
	}

	// --- revision run 2: a concurrent accepted edit to B before closeout ----
	run2 := startRevisionRun(t, serverRev2, "req-rev-2", "F-a")

	revisionStep(t, serverRev2, run2.RunID, "select-baseline", "a", map[string]any{
		"root_feature_id":        "F-a",
		"baseline_spec_revision": 2,
		"implemented_revision":   2,
		"delivery_evidence":      []string{"CH-rev-1"},
	})
	testutil.WriteFile(t, wtRev, "factory/features/F-a.md", revisedA2)
	revisionStep(t, serverRev2, run2.RunID, "revise-root-spec", "a", map[string]any{
		"root_spec_revision": 3,
		"behavioral_diff":    "The cancellation report now counts the cancelled scheduled retries; new criterion AC-4.",
	})

	analysis2 := callTyped[v1.AnalyzeImpactOutput](t, serverRev2, "analyze_impact", map[string]any{
		"run_id": run2.RunID, "request_id": "an-3",
	})
	dispositions2 := []struct{ id, disposition, reason string }{
		{"F-a", string(v1.DispositionSpecChangeRequired), "root of the accepted change"},
		{"F-b", string(v1.DispositionSpecChangeRequired), "B's cancellation report must cover the scheduled retries"},
		{"F-c", string(v1.DispositionNoImpact), "C already propagates the cancellation accepted in the previous revision"},
		{"F-d", string(v1.DispositionNoImpact), "D shares the storage component C-core but never touches the cancellation report"},
	}
	for _, d := range dispositions2 {
		callTyped[v1.RecordImpactDispositionOutput](t, serverRev2, "record_impact_disposition", map[string]any{
			"run_id":       run2.RunID,
			"candidate_id": candidateID(analysis2.Candidates, d.id),
			"disposition":  d.disposition,
			"reason":       d.reason,
			"request_id":   "disp2-" + d.id,
		})
	}
	revisionStep(t, serverRev2, run2.RunID, "impact-search", "a", map[string]any{
		"candidates_examined": []string{"F-a", "F-b", "F-c", "F-d"},
	})
	var recorded2 []any
	for _, d := range dispositions2 {
		recorded2 = append(recorded2, map[string]any{
			"feature_id": d.id, "disposition": d.disposition, "reason": d.reason,
		})
	}
	revisionStep(t, serverRev2, run2.RunID, "disposition", "a", map[string]any{
		"dispositions_recorded": recorded2,
	})
	revisionStep(t, serverRev2, run2.RunID, "impact-closure", "a", map[string]any{
		"queue_empty":             true,
		"all_candidates_disposed": true,
	})

	// Ownership: nothing is held this time.
	callTyped[v1.ClaimFeaturesOutput](t, serverRev2, "claim_features", map[string]any{
		"run_id":      run2.RunID,
		"feature_ids": []string{"F-a", "F-b"},
		"request_id":  "cf-3",
	})
	revisionStep(t, serverRev2, run2.RunID, "resolve-ownership", "a", map[string]any{
		"claims_collected": []string{"F-a", "F-b"},
		"transfers":        []string{},
	})

	publishChange(t, serverRev2, run2.RunID, "cs-rev-specs-2", "op-specs-2",
		testutil.HeadSHA(t, root), []map[string]any{
			recordUpdate(t, root, "factory/features/F-a.md", revisedA2),
			recordUpdate(t, root, "factory/features/F-b.md", revisedB2),
		})
	revisionStep(t, serverRev2, run2.RunID, "publish-specs", "a", map[string]any{
		"publication_operation_id": "op-specs-2",
		"revised_feature_ids":      []string{"F-a", "F-b"},
	})

	testutil.WriteFile(t, runDir, "plan2.md",
		"# Coordinated revision plan (second revision)\n\n"+
			"- F-a: AC-1 store test, AC-2 idempotency test, AC-3 scheduled cancellation test, AC-4 cancellation report test\n"+
			"- F-b: AC-1 retry test, AC-2 cancellation fan-out test\n")
	gen = claimRevision(t, serverRev2, run2.RunID, "coordinated-plan", "a")
	callTyped[v1.SaveCheckpointOutput](t, serverRev2, "save_checkpoint", map[string]any{
		"run_id": run2.RunID, "generation": gen,
		"branch": "revision/retry-cancel", "next_action": "implement the coordinated plan",
		"files":      []map[string]any{{"path": filepath.Join(runDir, "plan2.md"), "kind": "plan"}},
		"request_id": "cp-plan-2",
	})
	revisionStep(t, serverRev2, run2.RunID, "coordinated-plan", "b", map[string]any{
		"plan_digest":          fileDigest(t, filepath.Join(runDir, "plan2.md")),
		"affected_feature_ids": []string{"F-a", "F-b"},
	})

	testutil.WriteFile(t, wtRev, "internal/notes/report.go", "package notes\n")
	testutil.CommitAll(t, wtRev, "revision: report the cancelled scheduled retries")
	sha2 := testutil.HeadSHA(t, wtRev)
	testutil.Git(t, root, "merge", "revision/retry-cancel")

	gen = claimRevision(t, serverRev2, run2.RunID, "implement", "a")
	callTyped[v1.SaveCheckpointOutput](t, serverRev2, "save_checkpoint", map[string]any{
		"run_id": run2.RunID, "generation": gen,
		"branch": "revision/retry-cancel", "working_sha": sha2,
		"next_action": "verify the criteria", "request_id": "cp-impl-2",
	})
	revisionStep(t, serverRev2, run2.RunID, "implement", "b", map[string]any{
		"working_sha":  sha2,
		"test_summary": "all feature tests pass at the integration commit",
	})

	// Before the closeout, the owner accepts a further edit to B.
	testutil.WriteFile(t, root, "factory/features/F-b.md", ownerEditB)
	testutil.CommitAll(t, root, "owner: further revision of the retry behavior")

	// The closeout evidence is now stale for B: propose it, but the
	// submission must refuse to advance B.
	callTyped[v1.ProposeChangeOutput](t, serverRev2, "propose_change", map[string]any{
		"change_set_id":     "cs-rev-close-2",
		"operation_id":      "op-close-2",
		"run_id":            run2.RunID,
		"expected_base_sha": testutil.HeadSHA(t, root),
		"records": []map[string]any{
			{
				"path": "factory/deliveries/CH-rev-2.json",
				"content": deliveryJSON("CH-rev-2", sha2, []v1.DeliveryFeature{
					{FeatureID: "F-a", SpecRevision: 3, ImplementedRevision: 3},
					{FeatureID: "F-b", SpecRevision: 3, ImplementedRevision: 3},
				}),
			},
			recordUpdate(t, root, "factory/features/F-a.md", markImplemented(revisedA2, 3)),
			recordUpdate(t, root, "factory/features/F-b.md", markImplemented(revisedB2, 3)),
		},
		"request_id": "prop-close-2",
	})
	closeGen := claimRevision(t, serverRev2, run2.RunID, "verify-closeout", "a")
	closeout := serverRev2.call(t, "submit_result", map[string]any{
		"run_id": run2.RunID, "step_id": "verify-closeout", "generation": closeGen,
		"outputs": map[string]any{
			"verified_commit":    sha2,
			"delivery_change_id": "CH-rev-2",
			"integrated_sha":     sha2,
		},
		"request_id": "submit-close-2",
	})
	if isError, _ := closeout["isError"].(bool); !isError {
		t.Fatalf("expected the stale closeout to be refused: %+v", closeout)
	}
	if code := errorCode(t, closeout); code != string(v1.CodeStaleSpec) {
		t.Errorf("error code = %s, want STALE_SPEC", code)
	}
	if msg := errorText(t, closeout); !strings.Contains(msg, "newer specification") {
		t.Errorf("error message %q does not explain the stale evidence", msg)
	}

	// B is not marked implemented; the run stays open at the closeout.
	view2 := callTyped[v1.GetRunOutput](t, serverRev2, "get_run", map[string]any{"run_id": run2.RunID})
	if view2.Status != v1.RunActive || view2.CurrentStep != "verify-closeout" {
		t.Errorf("the stale closeout left the run in an unexpected state: %+v", view2)
	}
	unimpl = unimplementedIDs(t, serverRev2)
	if _, ok := unimpl["F-b"]; !ok {
		t.Error("stale evidence marked B implemented")
	}
	if unimpl["F-b"].SpecRevision != 4 || unimpl["F-b"].Status != v1.FeatureRevised {
		t.Errorf("F-b after the refused closeout: %+v", unimpl["F-b"])
	}
	if _, ok := unimpl["F-a"]; !ok {
		t.Error("F-a vanished although its closeout was refused too")
	}
}
