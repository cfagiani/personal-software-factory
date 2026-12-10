package integration

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// fileDigest returns the sha256 hex digest of a file on disk.
func fileDigest(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

const revisedDecision = `---
schema_version: 1
id: D-cancellation-order
title: Cancellation stops scheduled retries
lifecycle: accepted
revision: 2
features: [F-export-cancel]
---

Cancelling a parent job also cancels every retry scheduled for it. The
scheduled retry window stops as soon as the cancellation is accepted.
`

// TestPhase4Gate_DecisionDetectedAcrossWorktrees is the phase 4 gate: a
// decision is proposed and published from worktree A while worktree B holds
// an active run. B detects the accepted decision through analyze_impact
// before its own verification, without A's feature branch ever being merged.
func TestPhase4Gate_DecisionDetectedAcrossWorktrees(t *testing.T) {
	root := seedCatalogRepo(t)
	wtA := filepath.Join(t.TempDir(), "worktree-a")
	wtB := filepath.Join(t.TempDir(), "worktree-b")
	testutil.AddWorktree(t, root, wtA, "feature/a")
	testutil.AddWorktree(t, root, wtB, "feature/b")

	// A carries unrelated work on its branch, so canonical can only move
	// past the publication path — never by merging A.
	testutil.WriteFile(t, wtA, "code/wip.txt", "work in progress on A\n")
	testutil.CommitAll(t, wtA, "wip on A")
	headA := testutil.HeadSHA(t, wtA)
	headB := testutil.HeadSHA(t, wtB)

	bin := testutil.BuildFactoryMCP(t)
	serverA := startRawServer(t, bin, wtA)
	serverB := startRawServer(t, bin, wtB)

	// B holds an active run pinned before the decision is published.
	runB := callTyped[v1.StartRunOutput](t, serverB, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-import-retries"},
		"request_id":   "req-b",
	})

	base := testutil.HeadSHA(t, root)
	decisionPath := "factory/decisions/D-cancellation-order.md"
	prop := callTyped[v1.ProposeChangeOutput](t, serverA, "propose_change", map[string]any{
		"change_set_id":     "cs-decision",
		"operation_id":      "op-decision",
		"expected_base_sha": base,
		"records": []map[string]any{{
			"path":            decisionPath,
			"content":         revisedDecision,
			"expected_digest": fileDigest(t, filepath.Join(root, decisionPath)),
		}},
		"request_id": "prop-decision",
	})
	if prop.Status != "proposed" {
		t.Fatalf("proposal not prepared: %+v", prop)
	}

	conf := callTyped[v1.ConfirmPublicationOutput](t, serverA, "confirm_publication", map[string]any{
		"operation_id":  "op-decision",
		"change_digest": prop.ChangeDigest,
		"request_id":    "conf-decision",
	})
	if conf.Status != "published" {
		t.Fatalf("decision not published: %+v", conf)
	}
	if got := testutil.HeadSHA(t, root); got != conf.CanonicalCommit {
		t.Errorf("canonical head %q != published commit %q", got, conf.CanonicalCommit)
	}
	// A's branch was never merged: its tip is untouched and is not an
	// ancestor shortcut — canonical moved through the publication path.
	if got := testutil.HeadSHA(t, wtA); got != headA {
		t.Errorf("worktree A branch moved during publication: %q != %q", got, headA)
	}

	// B detects the accepted decision before its own verification.
	impact := callTyped[v1.AnalyzeImpactOutput](t, serverB, "analyze_impact", map[string]any{
		"run_id":     runB.RunID,
		"request_id": "ana-b",
	})
	if len(impact.ChangedRecords) == 0 || impact.ChangedRecords[0].ID != "D-cancellation-order" {
		t.Errorf("B did not detect the decision change: %+v", impact.ChangedRecords)
	}
	byFeature := map[string]v1.ImpactCandidateView{}
	for _, c := range impact.Candidates {
		byFeature[c.FeatureID] = c
	}
	rootCand, ok := byFeature["F-export-cancel"]
	if !ok || rootCand.FoundVia != "root" {
		t.Errorf("decision's feature missing as root candidate: %+v", impact.Candidates)
	}
	if _, ok := byFeature["F-import-retries"]; !ok {
		t.Errorf("graph neighbour missing from B's analysis: %+v", impact.Candidates)
	}
	if _, ok := byFeature["F-job-queue"]; !ok {
		t.Errorf("dependency neighbour missing from B's analysis: %+v", impact.Candidates)
	}
	if impact.Unresolved == 0 {
		t.Error("impact register holds no unresolved candidates")
	}
	// B's own run is untouched by the detection.
	runView := callTyped[v1.GetRunOutput](t, serverB, "get_run", map[string]any{"run_id": runB.RunID})
	if runView.Status != v1.RunActive || runView.CurrentStep != "define" {
		t.Errorf("B's run state changed unexpectedly: %+v", runView)
	}
	if got := testutil.HeadSHA(t, wtB); got != headB {
		t.Errorf("worktree B HEAD moved during detection: %q != %q", got, headB)
	}
}

// TestPhase4Gate_StalePublicationFailsSafely is the phase 4 gate: when the
// canonical branch moves after a proposal was prepared, confirmation fails
// safely — nothing is applied — and recovery by re-proposing against the
// new base works.
func TestPhase4Gate_StalePublicationFailsSafely(t *testing.T) {
	root := seedCatalogRepo(t)
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-import-retries"},
		"request_id":   "req-stale-gate",
	})

	base := testutil.HeadSHA(t, root)
	staleDoc := "factory/decisions/D-stale-gate.md"
	prop := callTyped[v1.ProposeChangeOutput](t, server, "propose_change", map[string]any{
		"change_set_id":     "cs-stale-gate",
		"operation_id":      "op-stale-gate",
		"expected_base_sha": base,
		"records": []map[string]any{{
			"path": staleDoc, "content": "# Stale decision\n",
		}},
		"request_id": "prop-stale-gate",
	})

	// Someone else publishes first.
	testutil.WriteFile(t, root, "concurrent.txt", "concurrent change\n")
	testutil.CommitAll(t, root, "concurrent publication")
	moved := testutil.HeadSHA(t, root)

	failed := server.call(t, "confirm_publication", map[string]any{
		"operation_id":  "op-stale-gate",
		"change_digest": prop.ChangeDigest,
		"request_id":    "conf-stale-gate",
	})
	if isError, _ := failed["isError"].(bool); !isError {
		t.Fatalf("expected the stale publication to fail: %+v", failed)
	}
	if code := errorCode(t, failed); code != string(v1.CodeStaleSpec) {
		t.Errorf("error code = %s, want STALE_SPEC", code)
	}
	// Nothing was applied: canonical still points at the concurrent change
	// and the stale document never reached the worktree.
	if got := testutil.HeadSHA(t, root); got != moved {
		t.Errorf("stale publication moved the canonical branch: %q != %q", got, moved)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(staleDoc))); !os.IsNotExist(err) {
		t.Error("stale document leaked into the worktree")
	}

	// Recovery: re-propose against the new base and publish.
	recovered := callTyped[v1.ProposeChangeOutput](t, server, "propose_change", map[string]any{
		"change_set_id":     "cs-recovered",
		"operation_id":      "op-recovered",
		"expected_base_sha": moved,
		"records": []map[string]any{{
			"path": staleDoc, "content": "# Recovered decision\n",
		}},
		"request_id": "prop-recovered",
	})
	conf := callTyped[v1.ConfirmPublicationOutput](t, server, "confirm_publication", map[string]any{
		"operation_id":  "op-recovered",
		"change_digest": recovered.ChangeDigest,
		"request_id":    "conf-recovered",
	})
	if conf.Status != "published" {
		t.Fatalf("recovery publication failed: %+v", conf)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(staleDoc))); err != nil {
		t.Errorf("recovered document missing: %v", err)
	}
}

// TestPhase4Gate_LostAckReplay is the phase 4 gate: a confirmation succeeds
// but its acknowledgment is lost with the server process. A replay after
// restart recognizes the accepted Git commit instead of publishing twice,
// and the acknowledgment then completes normally.
func TestPhase4Gate_LostAckReplay(t *testing.T) {
	root := seedCatalogRepo(t)
	bin := testutil.BuildFactoryMCP(t)

	serverA := startRawServer(t, bin, root)
	callTyped[v1.StartRunOutput](t, serverA, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-import-retries"},
		"request_id":   "req-la-gate",
	})

	base := testutil.HeadSHA(t, root)
	prop := callTyped[v1.ProposeChangeOutput](t, serverA, "propose_change", map[string]any{
		"change_set_id":     "cs-la-gate",
		"operation_id":      "op-la-gate",
		"expected_base_sha": base,
		"records": []map[string]any{{
			"path": "factory/decisions/D-la-gate.md", "content": "# Lost ack decision\n",
		}},
		"request_id": "prop-la-gate",
	})
	first := callTyped[v1.ConfirmPublicationOutput](t, serverA, "confirm_publication", map[string]any{
		"operation_id":  "op-la-gate",
		"change_digest": prop.ChangeDigest,
		"request_id":    "conf-la-gate-1",
	})
	if first.Status != "published" || first.CanonicalCommit == "" {
		t.Fatalf("first confirmation failed: %+v", first)
	}

	// The acknowledgment is lost: the process dies before ack_write.
	if err := serverA.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill server: %v", err)
	}
	_ = serverA.cmd.Wait()

	serverB := startRawServer(t, bin, root)
	headBefore := testutil.HeadSHA(t, root)

	// Replay with a NEW request id: the canonical history already carries
	// the operation, so the result reconciles instead of republishing.
	replay := callTyped[v1.ConfirmPublicationOutput](t, serverB, "confirm_publication", map[string]any{
		"operation_id":  "op-la-gate",
		"change_digest": prop.ChangeDigest,
		"request_id":    "conf-la-gate-2",
	})
	if !replay.Reconciled || replay.CanonicalCommit != first.CanonicalCommit {
		t.Errorf("replay did not reconcile: %+v", replay)
	}
	if got := testutil.HeadSHA(t, root); got != headBefore {
		t.Errorf("replay published a second time: %q != %q", got, headBefore)
	}

	// The acknowledgment now completes and releases the proposal ref.
	ack := callTyped[v1.AckWriteOutput](t, serverB, "ack_write", map[string]any{
		"operation_id": "op-la-gate",
		"request_id":   "ack-la-gate",
	})
	if ack.Status != "acknowledged" {
		t.Errorf("ack did not complete: %+v", ack)
	}
	if out, err := testutil.GitTry(root, "show-ref", "--verify", "refs/factory/proposal/cs-la-gate"); err == nil {
		t.Error("proposal ref survived the acknowledgment:", out)
	}

	// A confirmation after acknowledgment stays reconciled, never pending.
	after := callTyped[v1.ConfirmPublicationOutput](t, serverB, "confirm_publication", map[string]any{
		"operation_id":  "op-la-gate",
		"change_digest": prop.ChangeDigest,
		"request_id":    "conf-la-gate-3",
	})
	if after.Status != "acknowledged" || !after.Reconciled {
		t.Errorf("post-ack confirmation wrong: %+v", after)
	}
}
