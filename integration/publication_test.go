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

// decisionDoc renders a minimal valid decision record. Staged catalog
// records must parse with their kind's catalog parser before a proposal is
// accepted, so mechanism tests stage valid documents.
func decisionDoc(id, title string) string {
	return "---\nschema_version: 1\nid: " + id + "\ntitle: " + title +
		"\nlifecycle: accepted\nrevision: 1\n---\n\nBody.\n"
}

// TestDecisionDetectedAcrossWorktrees: a decision is proposed and published
// from worktree A while worktree B holds an active run. B detects the
// accepted decision through analyze_impact before its own verification,
// without A's feature branch ever being merged.
func TestDecisionDetectedAcrossWorktrees(t *testing.T) {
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

// TestStalePublicationFailsSafely: when the canonical branch moves after a
// proposal was prepared, confirmation fails safely — nothing is applied —
// and recovery by re-proposing against the new base works.
func TestStalePublicationFailsSafely(t *testing.T) {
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
			"path": staleDoc, "content": decisionDoc("D-stale-gate", "Stale decision"),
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
			"path": staleDoc, "content": decisionDoc("D-recovered", "Recovered decision"),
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

// TestProposeChangeStagedContentFile: records staged with content_path carry
// the source file's exact bytes. Run-linked proposals resolve relative paths
// under the run directory; unlinked proposals resolve them under the
// worktree root. The published content equals the staged file byte for byte,
// and the ledger reports the digests a confirmation must carry.
func TestProposeChangeStagedContentFile(t *testing.T) {
	root := seedCatalogRepo(t)
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	info := callTyped[v1.FactoryInfoOutput](t, server, "factory_info", map[string]any{})
	run := callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-import-retries"},
		"request_id":   "req-staged-file",
	})

	// The run-directory draft carries a deliberate trailing-newline state
	// that re-typing the content would silently normalize.
	runDraft := filepath.Join(info.RunsDir, run.RunID, "staged-decision.md")
	runContent := "---\nschema_version: 1\nid: D-staged-file\ntitle: Staged decision\n" +
		"lifecycle: accepted\nrevision: 1\nfeatures: [F-import-retries]\n---\n\n" +
		"Written by the agent's file tool.\n\n\n"
	testutil.WriteFile(t, info.RunsDir, filepath.Join(run.RunID, "staged-decision.md"), runContent)

	base := testutil.HeadSHA(t, root)
	docPath := "factory/decisions/D-staged-file.md"
	prop := callTyped[v1.ProposeChangeOutput](t, server, "propose_change", map[string]any{
		"change_set_id":     "cs-staged-file",
		"operation_id":      "op-staged-file",
		"run_id":            run.RunID,
		"expected_base_sha": base,
		"records": []map[string]any{{
			"path":         docPath,
			"content_path": "staged-decision.md",
		}},
		"request_id": "prop-staged-file",
	})
	if len(prop.Records) != 1 ||
		prop.Records[0].Digest != fileDigest(t, runDraft) {
		t.Errorf("staged digest %v != file digest %q",
			prop.Records, fileDigest(t, runDraft))
	}
	if prop.Records[0].SourcePath != runDraft {
		t.Errorf("source path = %q, want %q", prop.Records[0].SourcePath, runDraft)
	}

	// The ledger reports the change digest and the per-record digests.
	writes := callTyped[v1.ListPendingWritesOutput](t, server, "list_pending_writes",
		map[string]any{"run_id": run.RunID})
	if len(writes.Writes) != 1 {
		t.Fatalf("ledger entries: %+v", writes.Writes)
	}
	if writes.Writes[0].ChangeDigest != prop.ChangeDigest {
		t.Errorf("ledger change digest %q != proposed %q",
			writes.Writes[0].ChangeDigest, prop.ChangeDigest)
	}
	if writes.Writes[0].ExpectedDigests[docPath] != prop.Records[0].Digest {
		t.Errorf("ledger expected digest %q != %q",
			writes.Writes[0].ExpectedDigests[docPath], prop.Records[0].Digest)
	}

	// Confirming with the captured digests publishes the exact bytes.
	conf := callTyped[v1.ConfirmPublicationOutput](t, server, "confirm_publication", map[string]any{
		"operation_id":  "op-staged-file",
		"change_digest": prop.ChangeDigest,
		"record_digests": map[string]string{
			docPath: prop.Records[0].Digest,
		},
		"request_id": "conf-staged-file",
	})
	if conf.Status != "published" {
		t.Fatalf("staged publication failed: %+v", conf)
	}
	published, rerr := os.ReadFile(filepath.Join(root, filepath.FromSlash(docPath)))
	if rerr != nil {
		t.Fatalf("read published document: %v", rerr)
	}
	if string(published) != runContent {
		t.Errorf("published content != staged file bytes:\n%q\n%q", published, runContent)
	}
	callTyped[v1.AckWriteOutput](t, server, "ack_write", map[string]any{
		"operation_id": "op-staged-file", "request_id": "ack-staged-file",
	})

	// An unlinked proposal resolves a relative content_path under the
	// worktree root.
	wtDraft := "staged-worktree.md"
	wtContent := "---\nschema_version: 1\nid: D-staged-worktree\ntitle: Worktree staged\n" +
		"lifecycle: accepted\nrevision: 1\nfeatures: [F-import-retries]\n---\n\n" +
		"No trailing newline here."
	testutil.WriteFile(t, root, wtDraft, wtContent)
	// The draft is committed so the canonical worktree stays clean: an
	// uncommitted file blocks publication's fast-forward merge.
	testutil.CommitAll(t, root, "stage worktree draft")
	wtPath := "factory/decisions/D-staged-worktree.md"
	prop2 := callTyped[v1.ProposeChangeOutput](t, server, "propose_change", map[string]any{
		"change_set_id":     "cs-staged-wt",
		"operation_id":      "op-staged-wt",
		"expected_base_sha": testutil.HeadSHA(t, root),
		"records": []map[string]any{{
			"path":         wtPath,
			"content_path": wtDraft,
		}},
		"request_id": "prop-staged-wt",
	})
	if len(prop2.Records) != 1 ||
		prop2.Records[0].Digest != fileDigest(t, filepath.Join(root, wtDraft)) {
		t.Errorf("worktree staged digest %v != file digest %q",
			prop2.Records, fileDigest(t, filepath.Join(root, wtDraft)))
	}
	conf2 := callTyped[v1.ConfirmPublicationOutput](t, server, "confirm_publication", map[string]any{
		"operation_id":  "op-staged-wt",
		"change_digest": prop2.ChangeDigest,
		"request_id":    "conf-staged-wt",
	})
	if conf2.Status != "published" {
		t.Fatalf("worktree staged publication failed: %+v", conf2)
	}
	published2, rerr := os.ReadFile(filepath.Join(root, filepath.FromSlash(wtPath)))
	if rerr != nil || string(published2) != wtContent {
		t.Errorf("worktree staged content wrong: %q (%v)", published2, rerr)
	}
}

// TestLostAckReplay: a confirmation succeeds but its acknowledgment is lost
// with the server process. A replay after restart recognizes the accepted
// Git commit instead of publishing twice, and the acknowledgment then
// completes normally.
func TestLostAckReplay(t *testing.T) {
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
			"path": "factory/decisions/D-la-gate.md", "content": decisionDoc("D-la-gate", "Lost ack decision"),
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

// TestProposeChangeRejectsMalformedRecords: the staging gate rejects catalog
// records that would brick a later catalog load. A malformed delivery JSON
// or an unparseable feature document is refused before any proposal artifact
// exists: no proposal ref and no ledger entry survive a rejection, while a
// well-formed change set still proposes.
func TestProposeChangeRejectsMalformedRecords(t *testing.T) {
	root := seedCatalogRepo(t)
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	verified := testutil.HeadSHA(t, root)
	delivery := func(overrides map[string]any) string {
		rec := map[string]any{
			"schema_version":  1,
			"change_id":       "CH-900",
			"features":        []map[string]any{{"feature_id": "F-job-queue", "spec_revision": 2, "implemented_revision": 2}},
			"verified_commit": verified,
			"criteria":        []map[string]any{{"criterion_id": "AC-1", "outcome": "pass", "evidence": "go test ./..."}},
		}
		for k, v := range overrides {
			if v == nil {
				delete(rec, k)
				continue
			}
			rec[k] = v
		}
		data, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("marshal delivery: %v", err)
		}
		return string(data) + "\n"
	}

	cases := []struct {
		name    string
		path    string
		content string
		mustMsg string
	}{
		{
			name:    "delivery-schema-version-2",
			path:    "factory/deliveries/CH-900.json",
			content: delivery(map[string]any{"schema_version": 2}),
			mustMsg: "schema_version",
		},
		{
			name:    "delivery-missing-verified-commit",
			path:    "factory/deliveries/CH-901.json",
			content: delivery(map[string]any{"verified_commit": nil}),
			mustMsg: "verified_commit",
		},
		{
			name:    "delivery-unknown-feature",
			path:    "factory/deliveries/CH-902.json",
			content: delivery(map[string]any{"features": []map[string]any{{"feature_id": "F-ghost", "spec_revision": 1, "implemented_revision": 1}}}),
			mustMsg: "F-ghost",
		},
		{
			name:    "delivery-invalid-json",
			path:    "factory/deliveries/CH-903.json",
			content: "{not json at all\n",
			mustMsg: "CH-903.json",
		},
		{
			name:    "delivery-unresolvable-verified-commit",
			path:    "factory/deliveries/CH-904.json",
			content: delivery(map[string]any{"verified_commit": strings.Repeat("0", 40)}),
			mustMsg: "verified_commit",
		},
		{
			name:    "feature-unparseable-front-matter",
			path:    "factory/features/F-broken.md",
			content: "# Just a heading, no front matter\n",
			mustMsg: "F-broken.md",
		},
	}
	for i, tc := range cases {
		cs := fmt.Sprintf("cs-bad-%d", i)
		op := fmt.Sprintf("op-bad-%d", i)
		failed := server.call(t, "propose_change", map[string]any{
			"change_set_id":     cs,
			"operation_id":      op,
			"expected_base_sha": testutil.HeadSHA(t, root),
			"records": []map[string]any{{
				"path": tc.path, "content": tc.content,
			}},
			"request_id": fmt.Sprintf("prop-bad-%d", i),
		})
		if isError, _ := failed["isError"].(bool); !isError {
			t.Fatalf("%s: expected the proposal to be rejected: %+v", tc.name, failed)
		}
		if code := errorCode(t, failed); code != string(v1.CodeInvalidRequest) {
			t.Errorf("%s: error code = %s, want INVALID_REQUEST", tc.name, code)
		}
		if msg := errorText(t, failed); !strings.Contains(msg, tc.mustMsg) {
			t.Errorf("%s: error message %q does not mention %q", tc.name, msg, tc.mustMsg)
		}
		// No proposal artifact survived the rejection.
		if out, err := testutil.GitTry(root, "show-ref", "--verify", "refs/factory/proposal/"+cs); err == nil {
			t.Errorf("%s: proposal ref survived the rejection: %s", tc.name, out)
		}
	}
	writes := callTyped[v1.ListPendingWritesOutput](t, server, "list_pending_writes",
		map[string]any{"include_acknowledged": true})
	if len(writes.Writes) != 0 {
		t.Errorf("ledger changed despite the rejections: %+v", writes.Writes)
	}

	// The well-formed change set still proposes.
	good := callTyped[v1.ProposeChangeOutput](t, server, "propose_change", map[string]any{
		"change_set_id":     "cs-good-900",
		"operation_id":      "op-good-900",
		"expected_base_sha": testutil.HeadSHA(t, root),
		"records": []map[string]any{{
			"path": "factory/deliveries/CH-900.json", "content": delivery(nil),
		}},
		"request_id": "prop-good-900",
	})
	if good.Status != "proposed" {
		t.Fatalf("well-formed delivery not proposed: %+v", good)
	}
}

// remoteFixture adds a local bare remote to a project repository so
// publications run in remote mode: confirmations stay pending until
// integrate_publication fast-forwards canonical and pushes it.
func remoteFixture(t *testing.T, root string) string {
	t.Helper()
	remote := t.TempDir()
	testutil.Git(t, remote, "init", "-q", "--bare", "-b", "main", ".")
	testutil.Git(t, root, "remote", "add", "origin", remote)
	return remote
}

// TestIntegratePublicationClosesRemoteLoop walks a full feature run against
// a repository with a remote. Every confirmation stays pending until
// integrate_publication fast-forwards canonical, pushes it and acknowledges
// the ledger in the same call. The define publication is integrated through
// the same tool, so the run's re-pin rides on the integration acknowledgment;
// the completed run's directory is discarded once its last publication is
// integrated.
func TestIntegratePublicationClosesRemoteLoop(t *testing.T) {
	root := newProjectRepo(t)
	writeBaseline(t, root, baselineOpts{})
	remote := remoteFixture(t, root)
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	run := callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-alpha"},
		"request_id":   "req-ig-loop",
	})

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
		"change_set_id":     "cs-ig-define",
		"operation_id":      "op-ig-define",
		"run_id":            run.RunID,
		"expected_base_sha": testutil.HeadSHA(t, root),
		"records": []map[string]any{{
			"path":            alphaRel,
			"content":         specified,
			"expected_digest": fileDigest(t, filepath.Join(root, alphaRel)),
		}},
		"request_id": "prop-ig-define",
	})
	conf := callTyped[v1.ConfirmPublicationOutput](t, server, "confirm_publication", map[string]any{
		"operation_id":  "op-ig-define",
		"change_digest": prop.ChangeDigest,
		"request_id":    "conf-ig-define",
	})
	if conf.Status != "pending" {
		t.Fatalf("remote confirm must stay pending: %+v", conf)
	}
	ig := callTyped[v1.IntegratePublicationOutput](t, server, "integrate_publication", map[string]any{
		"operation_id": "op-ig-define", "request_id": "int-ig-define",
	})
	if ig.Status != "integrated" || !ig.Pushed || ig.Reconciled {
		t.Fatalf("define integration failed: %+v", ig)
	}
	if got := testutil.HeadSHA(t, root); got != ig.CanonicalCommit {
		t.Fatalf("canonical = %q, integrated commit %q", got, ig.CanonicalCommit)
	}
	if got := strings.TrimSpace(testutil.Git(t, root, "ls-remote", remote, "refs/heads/main")); !strings.Contains(got, ig.CanonicalCommit) {
		t.Fatalf("remote canonical branch not updated: %q", got)
	}

	// The integrated acknowledgment runs the same reconciliation ack_write
	// does: the run re-pinned to the revision it just published.
	view := callTyped[v1.GetRunOutput](t, server, "get_run", map[string]any{"run_id": run.RunID})
	if view.PinnedRevisions["F-alpha"] != 2 {
		t.Fatalf("pin after integration = %d, want 2: %+v", view.PinnedRevisions["F-alpha"], view.PinnedRevisions)
	}

	// Define submits at the published revision and advances.
	claim := callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "define", "request_id": "claim-ig-define",
	})
	done := callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "define", "generation": claim.Generation,
		"outputs": map[string]any{
			"feature_id": "F-alpha", "spec_revision": 2, "status": "fully-specified",
		},
		"request_id": "submit-ig-define",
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
		"run_id": run.RunID, "step_id": "plan", "request_id": "claim-ig-plan",
	})
	callTyped[v1.SaveCheckpointOutput](t, server, "save_checkpoint", map[string]any{
		"run_id": run.RunID, "generation": claim.Generation,
		"branch": "feature/alpha", "next_action": "implement the plan",
		"files":      []map[string]any{{"path": filepath.Join(runDir, "plan.md"), "kind": "plan"}},
		"request_id": "cp-ig-plan",
	})
	done = callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "plan", "generation": claim.Generation,
		"outputs": map[string]any{
			"plan_digest": "alpha-plan", "spec_revision": 2,
			"canonical_commit": testutil.HeadSHA(t, root),
		},
		"request_id": "submit-ig-plan",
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
		"run_id": run.RunID, "step_id": "implement", "request_id": "claim-ig-implement",
	})
	callTyped[v1.SaveCheckpointOutput](t, server, "save_checkpoint", map[string]any{
		"run_id": run.RunID, "generation": claim.Generation,
		"branch": "feature/alpha", "base_sha": testutil.HeadSHA(t, root),
		"working_sha": shaA, "next_action": "verify the criteria",
		"request_id": "cp-ig-implement",
	})
	done = callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "implement", "generation": claim.Generation,
		"outputs": map[string]any{
			"working_sha": shaA, "test_summary": "both criterion tests pass",
		},
		"request_id": "submit-ig-implement",
	})
	if done.NextStep == nil || done.NextStep.StepID != "verify" {
		t.Fatalf("implement did not advance: %+v", done)
	}

	// Verify: criterion evidence at the integrated commit.
	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "verify", "request_id": "claim-ig-verify",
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
		"request_id": "submit-ig-verify",
	})
	if done.NextStep == nil || done.NextStep.StepID != "close" {
		t.Fatalf("verify did not advance: %+v", done)
	}

	// Close: the delivery record and the implemented status publish together
	// at the re-pinned revision. The confirmation stays pending; the run
	// completes on the pending write and the integration finishes it.
	implemented := strings.Replace(specified, "status: fully-specified", "status: implemented", 1)
	implemented = strings.Replace(implemented, "spec_revision: 2\n",
		"spec_revision: 2\nimplemented_revision: 2\n", 1)
	delivery := fmt.Sprintf(`{
  "schema_version": 1,
  "change_id": "CH-301",
  "features": [
    {"feature_id": "F-alpha", "spec_revision": 2, "implemented_revision": 2}
  ],
  "verified_commit": %q,
  "criteria": [
    {"criterion_id": "AC-1", "outcome": "pass", "evidence": "go test ./internal/notes"},
    {"criterion_id": "AC-2", "outcome": "pass", "evidence": "go test ./internal/notes"}
  ],
  "evidence": ["docs/reviews/CH-301.md"],
  "published_at": %q
}
`, shaA, time.Now().UTC().Format(time.RFC3339))

	prop = callTyped[v1.ProposeChangeOutput](t, server, "propose_change", map[string]any{
		"change_set_id":     "cs-ig-close",
		"operation_id":      "op-ig-close",
		"run_id":            run.RunID,
		"expected_base_sha": testutil.HeadSHA(t, root),
		"records": []map[string]any{
			{
				"path":            alphaRel,
				"content":         implemented,
				"expected_digest": fileDigest(t, filepath.Join(root, alphaRel)),
			},
			{
				"path":    "factory/deliveries/CH-301.json",
				"content": delivery,
			},
		},
		"request_id": "prop-ig-close",
	})
	conf = callTyped[v1.ConfirmPublicationOutput](t, server, "confirm_publication", map[string]any{
		"operation_id":  "op-ig-close",
		"change_digest": prop.ChangeDigest,
		"request_id":    "conf-ig-close",
	})
	if conf.Status != "pending" {
		t.Fatalf("closeout confirm must stay pending: %+v", conf)
	}

	claim = callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "close", "request_id": "claim-ig-close",
	})
	done = callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "close", "generation": claim.Generation,
		"outputs": map[string]any{
			"delivery_change_id":       "CH-301",
			"implemented_revision":     2,
			"publication_operation_id": "op-ig-close",
		},
		"request_id": "submit-ig-close",
	})
	if done.RunStatus != v1.RunCompleted {
		t.Fatalf("closeout did not complete the run: %+v", done)
	}
	// The run directory survives while the closeout publication is pending.
	if _, err := os.Stat(runDir); err != nil {
		t.Fatalf("run directory vanished while a publication was pending: %v", err)
	}

	ig = callTyped[v1.IntegratePublicationOutput](t, server, "integrate_publication", map[string]any{
		"operation_id": "op-ig-close", "request_id": "int-ig-close",
	})
	if ig.Status != "integrated" || !ig.Pushed {
		t.Fatalf("closeout integration failed: %+v", ig)
	}
	if got := testutil.HeadSHA(t, root); got != ig.CanonicalCommit {
		t.Fatalf("canonical = %q, integrated commit %q", got, ig.CanonicalCommit)
	}
	if got := strings.TrimSpace(testutil.Git(t, root, "ls-remote", remote, "refs/heads/main")); !strings.Contains(got, ig.CanonicalCommit) {
		t.Fatalf("remote canonical branch not updated: %q", got)
	}
	// The run is terminal and no publication is pending: its directory is
	// discarded with the acknowledgment.
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Errorf("run directory survived the integrated closeout: %v", err)
	}

	// The ledger is fully acknowledged and every proposal artifact is gone.
	writes := callTyped[v1.ListPendingWritesOutput](t, server, "list_pending_writes", map[string]any{
		"include_acknowledged": true,
	})
	if len(writes.Writes) != 2 {
		t.Fatalf("expected both publications in the ledger: %+v", writes.Writes)
	}
	for _, w := range writes.Writes {
		if w.Status != "acknowledged" {
			t.Errorf("operation %s not acknowledged: %q", w.OperationID, w.Status)
		}
	}
	if refs := strings.TrimSpace(testutil.Git(t, root, "for-each-ref", "refs/factory/proposal/")); refs != "" {
		t.Errorf("proposal refs survived the integrations: %q", refs)
	}
}

// TestIntegratePublicationDivergedCanonicalFailsSafely: when canonical moved
// ahead by hand, the integration fails with CONFLICT and leaves canonical,
// the remote and the ledger untouched.
func TestIntegratePublicationDivergedCanonicalFailsSafely(t *testing.T) {
	root := newProjectRepo(t)
	writeBaseline(t, root, baselineOpts{})
	remote := remoteFixture(t, root)
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	prop := callTyped[v1.ProposeChangeOutput](t, server, "propose_change", map[string]any{
		"change_set_id":     "cs-ig-div",
		"operation_id":      "op-ig-div",
		"expected_base_sha": testutil.HeadSHA(t, root),
		"records": []map[string]any{{
			"path": "factory/decisions/D-ig-div.md", "content": decisionDoc("D-ig-div", "IG div"),
		}},
		"request_id": "prop-ig-div",
	})
	callTyped[v1.ConfirmPublicationOutput](t, server, "confirm_publication", map[string]any{
		"operation_id":  "op-ig-div",
		"change_digest": prop.ChangeDigest,
		"request_id":    "conf-ig-div",
	})

	// Canonical diverges by hand: the proposal is no longer a fast-forward.
	testutil.WriteFile(t, root, "README.md", "diverged\n")
	testutil.CommitAll(t, root, "canonical diverges")
	diverged := testutil.HeadSHA(t, root)

	failed := server.call(t, "integrate_publication", map[string]any{
		"operation_id": "op-ig-div", "request_id": "int-ig-div",
	})
	if isError, _ := failed["isError"].(bool); !isError {
		t.Fatalf("expected the integration to fail: %+v", failed)
	}
	if code := errorCode(t, failed); code != string(v1.CodeConflict) {
		t.Errorf("error code = %s, want CONFLICT", code)
	}
	if got := testutil.HeadSHA(t, root); got != diverged {
		t.Errorf("failed integration moved canonical: %q", got)
	}
	if got := strings.TrimSpace(testutil.Git(t, root, "ls-remote", remote, "refs/heads/main")); got != "" {
		t.Errorf("failed integration pushed canonical: %q", got)
	}
	writes := callTyped[v1.ListPendingWritesOutput](t, server, "list_pending_writes", map[string]any{})
	if len(writes.Writes) != 1 || writes.Writes[0].Status != "pending" {
		t.Errorf("ledger must stay pending after a conflict: %+v", writes.Writes)
	}
}

// TestConfirmPublicationRejectsContractViolations: the direct-edit contract
// guards the door — confirming a change set that flips a feature to
// implemented without a covering delivery record is rejected with the
// violation, and the well-formed change set (delivery record with a
// verified commit reachable from canonical) confirms normally.
func TestConfirmPublicationRejectsContractViolations(t *testing.T) {
	root := newProjectRepo(t)
	writeBaseline(t, root, baselineOpts{})
	// Canonical carries a fully-specified F-alpha at revision 1 before the
	// implementation does.
	specifyFeatureFile(t, root, "F-alpha")
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	alphaRel := filepath.Join("factory", "features", "F-alpha.md")
	data, err := os.ReadFile(filepath.Join(root, alphaRel))
	if err != nil {
		t.Fatalf("read %s: %v", alphaRel, err)
	}
	implemented := strings.Replace(strings.Replace(string(data),
		"status: fully-specified", "status: implemented", 1),
		"spec_revision: 1\n", "spec_revision: 1\nimplemented_revision: 1\n", 1)

	// Flip to implemented without a delivery record: rejected.
	prop := callTyped[v1.ProposeChangeOutput](t, server, "propose_change", map[string]any{
		"change_set_id":     "cs-con-bad",
		"operation_id":      "op-con-bad",
		"expected_base_sha": testutil.HeadSHA(t, root),
		"records": []map[string]any{{
			"path":            alphaRel,
			"content":         implemented,
			"expected_digest": fileDigest(t, filepath.Join(root, alphaRel)),
		}},
		"request_id": "prop-con-bad",
	})
	rejected := server.call(t, "confirm_publication", map[string]any{
		"operation_id":  "op-con-bad",
		"change_digest": prop.ChangeDigest,
		"request_id":    "conf-con-bad",
	})
	if isError, _ := rejected["isError"].(bool); !isError {
		t.Fatalf("expected the uncovered flip to be rejected: %+v", rejected)
	}
	if code := errorCode(t, rejected); code != string(v1.CodeInvalidRequest) {
		t.Errorf("error code = %s, want INVALID_REQUEST", code)
	}
	if !strings.Contains(errorText(t, rejected), "no delivery record covers") {
		t.Errorf("error must name the missing delivery evidence: %s", errorText(t, rejected))
	}

	// The well-formed change set — delivery record with a verified commit
	// reachable from canonical — confirms normally.
	delivery := fmt.Sprintf(`{
  "schema_version": 1,
  "change_id": "CH-778",
  "features": [
    {"feature_id": "F-alpha", "spec_revision": 1, "implemented_revision": 1}
  ],
  "verified_commit": %q,
  "criteria": [
    {"criterion_id": "AC-1", "outcome": "pass", "evidence": "go test ./..."},
    {"criterion_id": "AC-2", "outcome": "pass", "evidence": "go test ./..."}
  ],
  "evidence": ["docs/reviews/CH-778.md"],
  "published_at": %q
}
`, testutil.HeadSHA(t, root), time.Now().UTC().Format(time.RFC3339))
	prop2 := callTyped[v1.ProposeChangeOutput](t, server, "propose_change", map[string]any{
		"change_set_id":     "cs-con-good",
		"operation_id":      "op-con-good",
		"expected_base_sha": testutil.HeadSHA(t, root),
		"records": []map[string]any{
			{
				"path":            alphaRel,
				"content":         implemented,
				"expected_digest": fileDigest(t, filepath.Join(root, alphaRel)),
			},
			{
				"path":    "factory/deliveries/CH-778.json",
				"content": delivery,
			},
		},
		"request_id": "prop-con-good",
	})
	conf := callTyped[v1.ConfirmPublicationOutput](t, server, "confirm_publication", map[string]any{
		"operation_id":  "op-con-good",
		"change_digest": prop2.ChangeDigest,
		"request_id":    "conf-con-good",
	})
	if conf.Status != "published" {
		t.Fatalf("well-formed change set must confirm: %+v", conf)
	}
}
