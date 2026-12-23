package foreman_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/foreman"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/publication"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// decisionDoc renders a minimal valid decision record for staging tests:
// staged catalog records must parse with their kind's catalog parser.
func decisionDoc(id, title string) string {
	return "---\nschema_version: 1\nid: " + id + "\ntitle: " + title +
		"\nlifecycle: accepted\nrevision: 1\n---\n\nBody.\n"
}

// errorCode extracts the factory error code of a failed call.
func errorCode(t *testing.T, err error) v1.ErrorCode {
	t.Helper()
	var de *v1.Error
	if !errors.As(err, &de) {
		t.Fatalf("expected a v1.Error, got %v", err)
	}
	return de.Code
}

func mustPropose(t *testing.T, fm *foreman.Foreman, in v1.ProposeChangeInput) v1.ProposeChangeOutput {
	t.Helper()
	out, err := fm.ProposeChange(context.Background(), in)
	if err != nil {
		t.Fatalf("propose: %v", err)
	}
	return out
}

func TestProposeChangeCreatesAndUpdates(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)

	existingDigest := digestOfFile(t, filepath.Join(root, "factory", "features", "F-import-retries.md"))
	out := mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: "cs-1", OperationID: "op-1", ExpectedBaseSHA: base,
		Records: []v1.RecordChange{
			{Path: "factory/features/F-import-retries.md",
				Content:        "---\nschema_version: 1\nid: F-import-retries\ntitle: Import retries\nstatus: implemented\nspec_revision: 2\nimplemented_revision: 2\n---\n\nUpdated.\n",
				ExpectedDigest: existingDigest},
			{Path: "factory/decisions/D-new.md",
				Content: decisionDoc("D-new", "New decision")},
		},
		RequestID: "prop-1",
	})
	if out.Status != "proposed" || out.ProposalCommit == "" || out.ChangeDigest == "" {
		t.Fatalf("unexpected proposal result: %+v", out)
	}
	if out.Records[0].Action != "updated" || out.Records[1].Action != "created" {
		t.Errorf("actions wrong: %+v", out.Records)
	}
	// The ledger entry and the proposal ref exist; canonical is untouched.
	if got := testutil.HeadSHA(t, root); got != base {
		t.Errorf("canonical moved during proposal: %q != %q", got, base)
	}
	writes, err := fm.ListPendingWrites(ctx, v1.ListPendingWritesInput{})
	if err != nil {
		t.Fatalf("list pending writes: %v", err)
	}
	if len(writes.Writes) != 1 || writes.Writes[0].OperationID != "op-1" {
		t.Errorf("ledger entry missing: %+v", writes.Writes)
	}
}

func TestProposeChangeRejectsStaleContent(t *testing.T) {
	root, fm := newForemanRepo(t)
	base := testutil.HeadSHA(t, root)

	// Updating without the current digest fails closed.
	_, err := fm.ProposeChange(context.Background(), v1.ProposeChangeInput{
		ChangeSetID: "cs-s1", OperationID: "op-s1", ExpectedBaseSHA: base,
		Records:   []v1.RecordChange{{Path: "factory/features/F-import-retries.md", Content: "x\n"}},
		RequestID: "prop-s1",
	})
	if errorCode(t, err) != v1.CodeStaleSpec {
		t.Fatalf("expected STALE_SPEC for a missing expected_digest, got %v", err)
	}

	// A wrong digest fails closed too.
	_, err = fm.ProposeChange(context.Background(), v1.ProposeChangeInput{
		ChangeSetID: "cs-s2", OperationID: "op-s2", ExpectedBaseSHA: base,
		Records: []v1.RecordChange{{
			Path: "factory/features/F-import-retries.md", Content: "x\n",
			ExpectedDigest: strings.Repeat("0", 64),
		}},
		RequestID: "prop-s2",
	})
	if errorCode(t, err) != v1.CodeStaleSpec {
		t.Fatalf("expected STALE_SPEC for a stale expected_digest, got %v", err)
	}

	// Creating a path that already exists also fails closed.
	_, err = fm.ProposeChange(context.Background(), v1.ProposeChangeInput{
		ChangeSetID: "cs-s3", OperationID: "op-s3", ExpectedBaseSHA: base,
		Records:   []v1.RecordChange{{Path: "factory/features/F-import-retries.md", Content: "y\n"}},
		RequestID: "prop-s3",
	})
	if errorCode(t, err) != v1.CodeStaleSpec {
		t.Fatalf("expected STALE_SPEC for creating over an existing record, got %v", err)
	}
}

func TestProposeChangeStaleBase(t *testing.T) {
	root, fm := newForemanRepo(t)
	staleBase := testutil.HeadSHA(t, root)
	testutil.WriteFile(t, root, "drift.txt", "someone moved on\n")
	testutil.CommitAll(t, root, "drift")

	_, err := fm.ProposeChange(context.Background(), v1.ProposeChangeInput{
		ChangeSetID: "cs-b", OperationID: "op-b", ExpectedBaseSHA: staleBase,
		Records:   []v1.RecordChange{{Path: "factory/decisions/D-b.md", Content: "x\n"}},
		RequestID: "prop-b",
	})
	if errorCode(t, err) != v1.CodeStaleSpec {
		t.Fatalf("expected STALE_SPEC when the base moved, got %v", err)
	}
}

func TestProposeChangeIdempotentRetry(t *testing.T) {
	root, fm := newForemanRepo(t)
	base := testutil.HeadSHA(t, root)
	in := v1.ProposeChangeInput{
		ChangeSetID: "cs-i", OperationID: "op-i", ExpectedBaseSHA: base,
		Records:   []v1.RecordChange{{Path: "factory/decisions/D-i.md", Content: decisionDoc("D-i", "I")}},
		RequestID: "prop-i",
	}
	first := mustPropose(t, fm, in)
	second := mustPropose(t, fm, in)
	if !second.RequestReused || second.ProposalCommit != first.ProposalCommit {
		t.Errorf("retry not reused: %+v", second)
	}
}

func TestProposeChangeOperationConflict(t *testing.T) {
	root, fm := newForemanRepo(t)
	base := testutil.HeadSHA(t, root)
	mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: "cs-x", OperationID: "op-x", ExpectedBaseSHA: base,
		Records:   []v1.RecordChange{{Path: "factory/decisions/D-x.md", Content: decisionDoc("D-x", "X")}},
		RequestID: "prop-x1",
	})
	_, err := fm.ProposeChange(context.Background(), v1.ProposeChangeInput{
		ChangeSetID: "cs-x", OperationID: "op-x", ExpectedBaseSHA: base,
		Records:   []v1.RecordChange{{Path: "factory/decisions/D-x.md", Content: decisionDoc("D-x", "X v2")}},
		RequestID: "prop-x2",
	})
	if errorCode(t, err) != v1.CodeConflict {
		t.Fatalf("expected CONFLICT for a reused operation id, got %v", err)
	}
}

func TestConfirmPublicationPublishes(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	prop := mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: "cs-p", OperationID: "op-p", ExpectedBaseSHA: base,
		Records:   []v1.RecordChange{{Path: "factory/decisions/D-p.md", Content: decisionDoc("D-p", "P")}},
		RequestID: "prop-p",
	})

	conf := v1.ConfirmPublicationInput{
		OperationID: "op-p", ChangeDigest: prop.ChangeDigest, RequestID: "conf-p",
	}
	out, err := fm.ConfirmPublication(ctx, conf)
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if out.Status != "published" || out.Reconciled {
		t.Fatalf("unexpected confirm result: %+v", out)
	}
	if got := testutil.HeadSHA(t, root); got != out.CanonicalCommit {
		t.Errorf("canonical head %q != confirmed commit %q", got, out.CanonicalCommit)
	}
	if _, err := os.Stat(filepath.Join(root, "factory", "decisions", "D-p.md")); err != nil {
		t.Errorf("published document missing: %v", err)
	}

	// A retry with the same request id returns the cached result.
	retry, err := fm.ConfirmPublication(ctx, conf)
	if err != nil {
		t.Fatalf("confirm retry: %v", err)
	}
	if !retry.RequestReused || retry.CanonicalCommit != out.CanonicalCommit {
		t.Errorf("confirm retry not reused: %+v", retry)
	}
}

func TestConfirmPublicationWrongDigest(t *testing.T) {
	root, fm := newForemanRepo(t)
	base := testutil.HeadSHA(t, root)
	mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: "cs-w", OperationID: "op-w", ExpectedBaseSHA: base,
		Records:   []v1.RecordChange{{Path: "factory/decisions/D-w.md", Content: decisionDoc("D-w", "W")}},
		RequestID: "prop-w",
	})
	_, err := fm.ConfirmPublication(context.Background(), v1.ConfirmPublicationInput{
		OperationID: "op-w", ChangeDigest: strings.Repeat("f", 64), RequestID: "conf-w",
	})
	if errorCode(t, err) != v1.CodeInvalidRequest {
		t.Fatalf("expected INVALID_REQUEST for a wrong change digest, got %v", err)
	}
}

func TestConfirmPublicationStaleCanonical(t *testing.T) {
	root, fm := newForemanRepo(t)
	base := testutil.HeadSHA(t, root)
	prop := mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: "cs-st", OperationID: "op-st", ExpectedBaseSHA: base,
		Records:   []v1.RecordChange{{Path: "factory/decisions/D-st.md", Content: decisionDoc("D-st", "ST")}},
		RequestID: "prop-st",
	})
	// Someone else publishes first.
	testutil.WriteFile(t, root, "other.txt", "concurrent\n")
	testutil.CommitAll(t, root, "concurrent publication")

	_, err := fm.ConfirmPublication(context.Background(), v1.ConfirmPublicationInput{
		OperationID: "op-st", ChangeDigest: prop.ChangeDigest, RequestID: "conf-st",
	})
	if errorCode(t, err) != v1.CodeStaleSpec {
		t.Fatalf("expected STALE_SPEC when the canonical branch moved, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "factory", "decisions", "D-st.md")); !os.IsNotExist(err) {
		t.Error("stale confirmation leaked its document into the worktree")
	}
}

func TestConfirmPublicationLostAckReplay(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	prop := mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: "cs-la", OperationID: "op-la", ExpectedBaseSHA: base,
		Records:   []v1.RecordChange{{Path: "factory/decisions/D-la.md", Content: decisionDoc("D-la", "LA")}},
		RequestID: "prop-la",
	})
	first, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-la", ChangeDigest: prop.ChangeDigest, RequestID: "conf-la1",
	})
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}

	// The acknowledgment is lost: a replay with a NEW request id after the
	// acknowledgment must reconcile against the canonical history instead of
	// publishing twice.
	if _, err := fm.AckWrite(ctx, v1.AckWriteInput{OperationID: "op-la", RequestID: "ack-la"}); err != nil {
		t.Fatalf("ack: %v", err)
	}
	replay, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-la", ChangeDigest: prop.ChangeDigest, RequestID: "conf-la2",
	})
	if err != nil {
		t.Fatalf("confirm replay after ack: %v", err)
	}
	if !replay.Reconciled || replay.Status != "acknowledged" {
		t.Errorf("expected a reconciled acknowledged result, got %+v", replay)
	}
	if replay.CanonicalCommit != first.CanonicalCommit {
		t.Errorf("reconciled commit %q != first %q", replay.CanonicalCommit, first.CanonicalCommit)
	}
	// The proposal ref is released after acknowledgment.
	if out, err := testutil.GitTry(root, "show-ref", "--verify", "refs/factory/proposal/cs-la"); err == nil {
		t.Error("proposal ref survived the acknowledgment:", out)
	}
}

func TestAnalyzeImpactRegistersCandidates(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	run := startFeatureRun(t, fm, "start-1", "F-import-retries")

	// Publish a decision change through the full proposal flow.
	base := testutil.HeadSHA(t, root)
	decisionPath := filepath.Join(root, "factory", "decisions", "D-cancellation-order.md")
	prop := mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: "cs-imp", OperationID: "op-imp", ExpectedBaseSHA: base,
		Records: []v1.RecordChange{{
			Path:           "factory/decisions/D-cancellation-order.md",
			Content:        "---\nschema_version: 1\nid: D-cancellation-order\ntitle: Cancellation stops scheduled retries\nlifecycle: accepted\nrevision: 2\nfeatures: [F-export-cancel]\n---\n\nCancelling a parent job also cancels every scheduled retry window.\n",
			ExpectedDigest: digestOfFile(t, decisionPath),
		}},
		RequestID: "prop-imp",
	})
	if _, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-imp", ChangeDigest: prop.ChangeDigest, RequestID: "conf-imp",
	}); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	out, err := fm.AnalyzeImpact(ctx, v1.AnalyzeImpactInput{RunID: run.RunID, RequestID: "ana-1"})
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if len(out.ChangedRecords) == 0 || out.ChangedRecords[0].ID != "D-cancellation-order" {
		t.Errorf("changed decision not reported: %+v", out.ChangedRecords)
	}
	byFeature := map[string]v1.ImpactCandidateView{}
	for _, c := range out.Candidates {
		byFeature[c.FeatureID] = c
	}
	for _, id := range []string{"F-export-cancel", "F-import-retries", "F-job-queue"} {
		c, ok := byFeature[id]
		if !ok {
			t.Errorf("candidate %s missing: %+v", id, out.Candidates)
			continue
		}
		if c.ID == "" || c.FoundVia == "" || c.Reason == "" {
			t.Errorf("candidate %s incomplete: %+v", id, c)
		}
	}
	if out.Unresolved != len(out.Candidates) {
		t.Errorf("unresolved %d != candidates %d", out.Unresolved, len(out.Candidates))
	}

	// Resolve one candidate; the register keeps the decision.
	jobQ := byFeature["F-job-queue"]
	disp, err := fm.RecordImpactDisposition(ctx, v1.RecordImpactDispositionInput{
		RunID: run.RunID, CandidateID: jobQ.ID,
		Disposition: v1.DispositionNoImpact,
		Reason:      "queue depth is unaffected by the retry window change",
		RequestID:   "disp-1",
	})
	if err != nil {
		t.Fatalf("disposition: %v", err)
	}
	if disp.Unresolved != len(out.Candidates)-1 {
		t.Errorf("unresolved after disposition = %d, want %d", disp.Unresolved, len(out.Candidates)-1)
	}

	// Re-analysis under unchanged content keeps the disposition.
	again, err := fm.AnalyzeImpact(ctx, v1.AnalyzeImpactInput{RunID: run.RunID, RequestID: "ana-2"})
	if err != nil {
		t.Fatalf("re-analyze: %v", err)
	}
	for _, c := range again.Candidates {
		if c.FeatureID == "F-job-queue" && c.Disposition != string(v1.DispositionNoImpact) {
			t.Errorf("disposition lost on re-analysis: %+v", c)
		}
	}
	if again.Unresolved != len(out.Candidates)-1 {
		t.Errorf("unresolved after re-analysis = %d, want %d", again.Unresolved, len(out.Candidates)-1)
	}

	// A proposed new digest reopens the register entry.
	reopened, err := fm.AnalyzeImpact(ctx, v1.AnalyzeImpactInput{
		RunID: run.RunID, RequestID: "ana-3",
		ProposedDigests: map[string]string{"F-job-queue": strings.Repeat("a", 64)},
	})
	if err != nil {
		t.Fatalf("reopen analyze: %v", err)
	}
	if reopened.Unresolved != len(out.Candidates) {
		t.Errorf("proposed digest did not reopen an entry: unresolved = %d, want %d",
			reopened.Unresolved, len(out.Candidates))
	}
}

func TestAnalyzeImpactStateless(t *testing.T) {
	_, fm := newForemanRepo(t)
	out, err := fm.AnalyzeImpact(context.Background(), v1.AnalyzeImpactInput{
		FeatureIDs: []string{"F-import-retries"}, RequestID: "ana-free",
	})
	if err != nil {
		t.Fatalf("stateless analyze: %v", err)
	}
	if out.RunID != "" || out.Unresolved != 0 {
		t.Errorf("stateless analysis must not touch the register: %+v", out)
	}
	found := false
	for _, c := range out.Candidates {
		if c.FeatureID == "F-export-cancel" {
			found = true
			if c.ID != "" {
				t.Errorf("stateless candidates must not carry register IDs: %+v", c)
			}
		}
	}
	if !found {
		t.Errorf("graph candidate missing: %+v", out.Candidates)
	}
}

func TestAnalyzeImpactRefreshesManifest(t *testing.T) {
	root, fm := newForemanRepo(t)
	run := startFeatureRun(t, fm, "start-m", "F-import-retries")

	// The pinned feature document changes on the canonical branch.
	featPath := filepath.Join(root, "factory", "features", "F-import-retries.md")
	data, err := os.ReadFile(featPath)
	if err != nil {
		t.Fatalf("read feature: %v", err)
	}
	if err := os.WriteFile(featPath, append(data, []byte("\nRetries are now bounded.\n")...), 0o644); err != nil {
		t.Fatalf("write feature: %v", err)
	}
	testutil.CommitAll(t, root, "feature edit")

	out, err := fm.AnalyzeImpact(context.Background(), v1.AnalyzeImpactInput{
		RunID: run.RunID, RequestID: "ana-m",
	})
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	var refresh *v1.ManifestRefresh
	for i := range out.RefreshedManifest {
		if out.RefreshedManifest[i].Kind == "feature" && out.RefreshedManifest[i].RefID == "F-import-retries" {
			refresh = &out.RefreshedManifest[i]
		}
	}
	if refresh == nil {
		t.Fatalf("manifest refresh missing: %+v", out.RefreshedManifest)
	}
	if refresh.OldDigest == refresh.NewDigest || refresh.NewDigest == "" {
		t.Errorf("refresh digests wrong: %+v", refresh)
	}

	// A second analysis sees no drift.
	again, err := fm.AnalyzeImpact(context.Background(), v1.AnalyzeImpactInput{
		RunID: run.RunID, RequestID: "ana-m2",
	})
	if err != nil {
		t.Fatalf("second analyze: %v", err)
	}
	for _, r := range again.RefreshedManifest {
		if r.RefID == "F-import-retries" {
			t.Errorf("second analysis refreshed again: %+v", r)
		}
	}
}

func TestRecordImpactDispositionValidation(t *testing.T) {
	_, fm := newForemanRepo(t)
	ctx := context.Background()
	run := startFeatureRun(t, fm, "start-d", "F-import-retries")
	out, err := fm.AnalyzeImpact(ctx, v1.AnalyzeImpactInput{RunID: run.RunID, RequestID: "ana-d"})
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	cand := out.Candidates[0]

	cases := []struct {
		name string
		in   v1.RecordImpactDispositionInput
		code v1.ErrorCode
	}{
		{"unknown disposition", v1.RecordImpactDispositionInput{
			RunID: run.RunID, CandidateID: cand.ID, Disposition: "banana",
			Reason: "x", RequestID: "d-1"}, v1.CodeInvalidRequest},
		{"missing reason", v1.RecordImpactDispositionInput{
			RunID: run.RunID, CandidateID: cand.ID,
			Disposition: v1.DispositionNoImpact, RequestID: "d-2"}, v1.CodeInvalidRequest},
		{"foreign run", v1.RecordImpactDispositionInput{
			RunID: "other-run", CandidateID: cand.ID,
			Disposition: v1.DispositionNoImpact, Reason: "x", RequestID: "d-3"}, v1.CodeInvalidRequest},
		{"unknown candidate", v1.RecordImpactDispositionInput{
			RunID: run.RunID, CandidateID: "no-such",
			Disposition: v1.DispositionNoImpact, Reason: "x", RequestID: "d-4"}, v1.CodeNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := fm.RecordImpactDisposition(ctx, tc.in)
			if errorCode(t, err) != tc.code {
				t.Errorf("code = %v, want %v (err %v)", errorCode(t, err), tc.code, err)
			}
		})
	}

	// The happy path is idempotent under the same request id.
	in := v1.RecordImpactDispositionInput{
		RunID: run.RunID, CandidateID: cand.ID,
		Disposition: v1.DispositionImplementationOnly,
		Reason:      "worker retry loop needs the new bound",
		RequestID:   "d-ok",
	}
	first, err := fm.RecordImpactDisposition(ctx, in)
	if err != nil {
		t.Fatalf("disposition: %v", err)
	}
	if first.Candidate.Disposition != string(v1.DispositionImplementationOnly) {
		t.Errorf("disposition not recorded: %+v", first.Candidate)
	}
	retry, err := fm.RecordImpactDisposition(ctx, in)
	if err != nil {
		t.Fatalf("disposition retry: %v", err)
	}
	if !retry.RequestReused {
		t.Error("disposition retry not reused")
	}
}

func TestProposeChangeStagedContent(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)

	// A draft document with a deliberate trailing-newline state. The staged
	// proposal must carry the file's exact bytes, not a re-typed copy.
	draft := "factory/decisions/D-staged.md"
	testutil.WriteFile(t, root, draft, decisionDoc("D-staged", "Staged")+"\n\n")

	in := v1.ProposeChangeInput{
		ChangeSetID: "cs-staged", OperationID: "op-staged", ExpectedBaseSHA: base,
		Records:   []v1.RecordChange{{Path: draft, ContentPath: draft}},
		RequestID: "prop-staged",
	}
	out := mustPropose(t, fm, in)
	wantDigest := digestOfFile(t, filepath.Join(root, draft))
	if len(out.Records) != 1 {
		t.Fatalf("unexpected records: %+v", out.Records)
	}
	if out.Records[0].Digest != wantDigest {
		t.Errorf("staged digest %q != file digest %q", out.Records[0].Digest, wantDigest)
	}
	if out.Records[0].SourcePath == "" {
		t.Error("staged record does not report its source path")
	}

	// The ledger carries the change digest and the per-record digests, so a
	// lost propose response never forces a client-side recomputation.
	writes, err := fm.ListPendingWrites(ctx, v1.ListPendingWritesInput{})
	if err != nil {
		t.Fatalf("list pending writes: %v", err)
	}
	if len(writes.Writes) != 1 {
		t.Fatalf("ledger entries: %+v", writes.Writes)
	}
	if writes.Writes[0].ChangeDigest != out.ChangeDigest {
		t.Errorf("ledger change digest %q != proposed %q",
			writes.Writes[0].ChangeDigest, out.ChangeDigest)
	}
	if writes.Writes[0].ExpectedDigests[draft] != wantDigest {
		t.Errorf("ledger expected digest %q != %q",
			writes.Writes[0].ExpectedDigests[draft], wantDigest)
	}

	// A retry of the same request answers from the receipt.
	replay := mustPropose(t, fm, in)
	if !replay.RequestReused || replay.ChangeDigest != out.ChangeDigest {
		t.Errorf("staged retry not reused: %+v", replay)
	}

	// A fresh request under the same change set reuses the proposal commit:
	// the staged content matches the proposal byte for byte.
	again := mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: "cs-staged", OperationID: "op-staged-2", ExpectedBaseSHA: base,
		Records:   []v1.RecordChange{{Path: draft, ContentPath: draft}},
		RequestID: "prop-staged-2",
	})
	if again.ProposalCommit != out.ProposalCommit {
		t.Errorf("second proposal built a different commit: %q != %q",
			again.ProposalCommit, out.ProposalCommit)
	}
}

func TestProposeChangeStagedContentErrors(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)

	cases := []struct {
		name string
		rec  v1.RecordChange
	}{
		{"both-content-and-path", v1.RecordChange{
			Path: "factory/decisions/D-se1.md", Content: "x\n", ContentPath: "factory/decisions/D-se1.md",
		}},
		{"missing-file", v1.RecordChange{
			Path: "factory/decisions/D-se2.md", ContentPath: "factory/decisions/missing.md",
		}},
		{"path-traversal", v1.RecordChange{
			Path: "factory/decisions/D-se3.md", ContentPath: "../outside.md",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := fm.ProposeChange(ctx, v1.ProposeChangeInput{
				ChangeSetID: "cs-se-" + tc.name, OperationID: "op-se-" + tc.name,
				ExpectedBaseSHA: base,
				Records:         []v1.RecordChange{tc.rec},
				RequestID:       "prop-se-" + tc.name,
			})
			if errorCode(t, err) != v1.CodeInvalidRequest {
				t.Fatalf("expected INVALID_REQUEST for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestConfirmMismatchNamesDifferingRecords(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	prop := mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: "cs-mm", OperationID: "op-mm", ExpectedBaseSHA: base,
		Records: []v1.RecordChange{
			{Path: "factory/decisions/D-mm1.md", Content: decisionDoc("D-mm1", "M1")},
			{Path: "factory/decisions/D-mm2.md", Content: decisionDoc("D-mm2", "M2")},
		},
		RequestID: "prop-mm",
	})
	writes, err := fm.ListPendingWrites(ctx, v1.ListPendingWritesInput{})
	if err != nil {
		t.Fatalf("list pending writes: %v", err)
	}
	expected := writes.Writes[0].ChangeDigest

	_, err = fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-mm", ChangeDigest: strings.Repeat("a", 64),
		RecordDigests: map[string]string{
			"factory/decisions/D-mm1.md": prop.Records[0].Digest,  // matches the ledger
			"factory/decisions/D-mm2.md": strings.Repeat("b", 64), // drifted
		},
		RequestID: "conf-mm",
	})
	if errorCode(t, err) != v1.CodeInvalidRequest {
		t.Fatalf("expected INVALID_REQUEST for a wrong change digest, got %v", err)
	}
	var de *v1.Error
	if !errors.As(err, &de) {
		t.Fatalf("expected a v1.Error, got %T", err)
	}
	if de.Details["expected"] != expected {
		t.Errorf("error expected digest %v != ledger %q", de.Details["expected"], expected)
	}
	records, ok := de.Details["expected_records"].(map[string]string)
	if !ok || len(records) != 2 {
		t.Errorf("error does not carry the expected record digests: %v", de.Details["expected_records"])
	}
	differing, ok := de.Details["differing_records"].([]map[string]any)
	if !ok || len(differing) != 1 {
		t.Fatalf("expected one differing record, got %v", de.Details["differing_records"])
	}
	if differing[0]["path"] != "factory/decisions/D-mm2.md" {
		t.Errorf("differing record path = %v, want D-mm2.md", differing[0]["path"])
	}
	if differing[0]["actual"] != strings.Repeat("b", 64) {
		t.Errorf("differing record actual = %v", differing[0]["actual"])
	}
}

// featureDoc renders a fully-specified feature document for staging tests.
func featureDoc(id, title, status string, specRev, implRev int, body string) string {
	doc := "---\nschema_version: 1\nid: " + id + "\ntitle: " + title +
		"\nstatus: " + status + "\nspec_revision: " + strconv.Itoa(specRev) + "\n"
	if implRev > 0 {
		doc += "implemented_revision: " + strconv.Itoa(implRev) + "\n"
	}
	doc += "---\n\n" + body
	return doc
}

// TestAckWriteRepinsOwnPublishedSpec: a run whose own publication advances
// the canonical revision of one of its claimed features is re-pinned when
// that publication is acknowledged, so the run stays closable.
func TestAckWriteRepinsOwnPublishedSpec(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	run := startFeatureRun(t, fm, "req-repin", "F-new-seed")
	if run.PinnedRevisions["F-new-seed"] != 1 {
		t.Fatalf("initial pin wrong: %+v", run.PinnedRevisions)
	}

	// The run's define step publishes the fully-specified spec at a bumped
	// revision through a run-linked change set.
	rel := filepath.Join(root, "factory", "features", "F-new-seed.md")
	prop := mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: "cs-repin", OperationID: "op-repin", RunID: run.RunID,
		ExpectedBaseSHA: testutil.HeadSHA(t, root),
		Records: []v1.RecordChange{{
			Path: "factory/features/F-new-seed.md",
			Content: featureDoc("F-new-seed", "Export usage dashboard",
				"fully-specified", 2, 0,
				"## Outcome\nWorkspace owners see export usage trends.\n\n"+
					"## Acceptance criteria\n\n- AC-1: the dashboard shows export counts.\n"),
			ExpectedDigest: digestOfFile(t, rel),
		}},
		RequestID: "prop-repin",
	})
	if _, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-repin", ChangeDigest: prop.ChangeDigest, RequestID: "conf-repin",
	}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	ack, err := fm.AckWrite(ctx, v1.AckWriteInput{OperationID: "op-repin", RequestID: "ack-repin"})
	if err != nil {
		t.Fatalf("ack: %v", err)
	}
	if ack.Status != "acknowledged" {
		t.Fatalf("ack result: %+v", ack)
	}
	view, err := fm.GetRun(ctx, v1.GetRunInput{RunID: run.RunID})
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	if view.PinnedRevisions["F-new-seed"] != 2 {
		t.Errorf("pin after ack = %d, want 2", view.PinnedRevisions["F-new-seed"])
	}
}

// TestAckWriteRepinNegativeCases: the re-pin fires only for the run whose own
// publication delivered the new revision, only for feature files of features
// the run claims, and only forward.
func TestAckWriteRepinNegativeCases(t *testing.T) {
	ctx := context.Background()

	t.Run("write has no run", func(t *testing.T) {
		root, fm := newForemanRepo(t)
		run := startFeatureRun(t, fm, "req-nr", "F-new-seed")
		rel := filepath.Join(root, "factory", "features", "F-new-seed.md")
		prop := mustPropose(t, fm, v1.ProposeChangeInput{
			ChangeSetID: "cs-nr", OperationID: "op-nr",
			ExpectedBaseSHA: testutil.HeadSHA(t, root),
			Records: []v1.RecordChange{{
				Path: "factory/features/F-new-seed.md",
				Content: featureDoc("F-new-seed", "Export usage dashboard",
					"fully-specified", 2, 0, "## Outcome\nTrends.\n"),
				ExpectedDigest: digestOfFile(t, rel),
			}},
			RequestID: "prop-nr",
		})
		if _, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
			OperationID: "op-nr", ChangeDigest: prop.ChangeDigest, RequestID: "conf-nr",
		}); err != nil {
			t.Fatalf("confirm: %v", err)
		}
		if _, err := fm.AckWrite(ctx, v1.AckWriteInput{OperationID: "op-nr", RequestID: "ack-nr"}); err != nil {
			t.Fatalf("ack: %v", err)
		}
		view, err := fm.GetRun(ctx, v1.GetRunInput{RunID: run.RunID})
		if err != nil {
			t.Fatalf("get run: %v", err)
		}
		if view.PinnedRevisions["F-new-seed"] != 1 {
			t.Errorf("unlinked publication re-pinned the run: %d", view.PinnedRevisions["F-new-seed"])
		}
	})

	t.Run("write touches no claimed feature", func(t *testing.T) {
		root, fm := newForemanRepo(t)
		run := startFeatureRun(t, fm, "req-nt", "F-new-seed")
		prop := mustPropose(t, fm, v1.ProposeChangeInput{
			ChangeSetID: "cs-nt", OperationID: "op-nt", RunID: run.RunID,
			ExpectedBaseSHA: testutil.HeadSHA(t, root),
			Records: []v1.RecordChange{{
				Path: "factory/decisions/D-nt.md", Content: decisionDoc("D-nt", "NT"),
			}},
			RequestID: "prop-nt",
		})
		if _, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
			OperationID: "op-nt", ChangeDigest: prop.ChangeDigest, RequestID: "conf-nt",
		}); err != nil {
			t.Fatalf("confirm: %v", err)
		}
		if _, err := fm.AckWrite(ctx, v1.AckWriteInput{OperationID: "op-nt", RequestID: "ack-nt"}); err != nil {
			t.Fatalf("ack: %v", err)
		}
		view, err := fm.GetRun(ctx, v1.GetRunInput{RunID: run.RunID})
		if err != nil {
			t.Fatalf("get run: %v", err)
		}
		if view.PinnedRevisions["F-new-seed"] != 1 {
			t.Errorf("decision publication moved the feature pin: %d", view.PinnedRevisions["F-new-seed"])
		}
	})

	t.Run("canonical revision equals pin", func(t *testing.T) {
		root, fm := newForemanRepo(t)
		run := startFeatureRun(t, fm, "req-nc", "F-job-queue")
		if run.PinnedRevisions["F-job-queue"] != 2 {
			t.Fatalf("initial pin wrong: %+v", run.PinnedRevisions)
		}
		// A frontmatter-only edit keeps the pinned revision: the pin must
		// not move. (A substantive body edit would breach the direct-edit
		// contract and confirm would reject it without a revision bump.)
		rel := filepath.Join(root, "factory", "features", "F-job-queue.md")
		data, err := os.ReadFile(rel)
		if err != nil {
			t.Fatalf("read fixture: %v", err)
		}
		edited := strings.Replace(string(data),
			"title: Job queue with retry support",
			"title: Job queue with retry support and reporting", 1)
		prop := mustPropose(t, fm, v1.ProposeChangeInput{
			ChangeSetID: "cs-nc", OperationID: "op-nc", RunID: run.RunID,
			ExpectedBaseSHA: testutil.HeadSHA(t, root),
			Records: []v1.RecordChange{{
				Path: "factory/features/F-job-queue.md", Content: edited,
				ExpectedDigest: digestOfFile(t, rel),
			}},
			RequestID: "prop-nc",
		})
		if _, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
			OperationID: "op-nc", ChangeDigest: prop.ChangeDigest, RequestID: "conf-nc",
		}); err != nil {
			t.Fatalf("confirm: %v", err)
		}
		if _, err := fm.AckWrite(ctx, v1.AckWriteInput{OperationID: "op-nc", RequestID: "ack-nc"}); err != nil {
			t.Fatalf("ack: %v", err)
		}
		view, err := fm.GetRun(ctx, v1.GetRunInput{RunID: run.RunID})
		if err != nil {
			t.Fatalf("get run: %v", err)
		}
		if view.PinnedRevisions["F-job-queue"] != 2 {
			t.Errorf("pin moved without a revision bump: %d", view.PinnedRevisions["F-job-queue"])
		}
	})

	t.Run("another run's publication advanced the feature", func(t *testing.T) {
		root, fm := newForemanRepo(t)
		runA := startFeatureRun(t, fm, "req-ra", "F-new-seed")
		runB := startFeatureRun(t, fm, "req-rb", "F-export-cancel")
		rel := filepath.Join(root, "factory", "features", "F-new-seed.md")
		// Run B publishes a revision of a feature it does not claim; run A,
		// which claims it, must not be re-pinned by someone else's write.
		prop := mustPropose(t, fm, v1.ProposeChangeInput{
			ChangeSetID: "cs-ar", OperationID: "op-ar", RunID: runB.RunID,
			ExpectedBaseSHA: testutil.HeadSHA(t, root),
			Records: []v1.RecordChange{{
				Path: "factory/features/F-new-seed.md",
				Content: featureDoc("F-new-seed", "Export usage dashboard",
					"fully-specified", 2, 0, "## Outcome\nTrends.\n"),
				ExpectedDigest: digestOfFile(t, rel),
			}},
			RequestID: "prop-ar",
		})
		if _, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
			OperationID: "op-ar", ChangeDigest: prop.ChangeDigest, RequestID: "conf-ar",
		}); err != nil {
			t.Fatalf("confirm: %v", err)
		}
		if _, err := fm.AckWrite(ctx, v1.AckWriteInput{OperationID: "op-ar", RequestID: "ack-ar"}); err != nil {
			t.Fatalf("ack: %v", err)
		}
		viewA, err := fm.GetRun(ctx, v1.GetRunInput{RunID: runA.RunID})
		if err != nil {
			t.Fatalf("get run A: %v", err)
		}
		if viewA.PinnedRevisions["F-new-seed"] != 1 {
			t.Errorf("run A re-pinned by run B's publication: %d", viewA.PinnedRevisions["F-new-seed"])
		}
		viewB, err := fm.GetRun(ctx, v1.GetRunInput{RunID: runB.RunID})
		if err != nil {
			t.Fatalf("get run B: %v", err)
		}
		if viewB.PinnedRevisions["F-export-cancel"] != runB.PinnedRevisions["F-export-cancel"] {
			t.Errorf("run B pin moved without a claimed feature path: %+v", viewB.PinnedRevisions)
		}
	})
}

// digestOfFile returns the sha256 digest of a file on disk.
func digestOfFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return publication.Digest(string(data))
}

// integrateRemoteFixture builds a foreman repo whose canonical repository has
// a local bare remote, so publications run in remote mode: confirm pushes
// the proposal branch and integrate fast-forwards canonical and pushes it.
func integrateRemoteFixture(t *testing.T) (string, *foreman.Foreman, string) {
	t.Helper()
	root, fm := newForemanRepo(t)
	remote := t.TempDir()
	testutil.Git(t, remote, "init", "-q", "--bare", "-b", "main", ".")
	testutil.Git(t, root, "remote", "add", "origin", remote)
	return root, fm, remote
}

// proposeDecision proposes a minimal decision change set and returns the
// proposal output.
func proposeDecision(t *testing.T, fm *foreman.Foreman, csID, opID, base, requestID string) v1.ProposeChangeOutput {
	t.Helper()
	return mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: csID, OperationID: opID, ExpectedBaseSHA: base,
		Records:   []v1.RecordChange{{Path: "factory/decisions/D-" + opID + ".md", Content: decisionDoc("D-"+opID, opID)}},
		RequestID: requestID,
	})
}

func TestIntegratePublicationFastForwardsAndPushes(t *testing.T) {
	root, fm, remote := integrateRemoteFixture(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	prop := proposeDecision(t, fm, "cs-ig", "op-ig", base, "prop-ig")

	conf, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-ig", ChangeDigest: prop.ChangeDigest, RequestID: "conf-ig",
	})
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if conf.Status != "pending" {
		t.Fatalf("remote confirm must stay pending, got %+v", conf)
	}
	if got := testutil.HeadSHA(t, root); got != base {
		t.Fatalf("confirm moved canonical in remote mode: %q", got)
	}

	out, err := fm.IntegratePublication(ctx, v1.IntegratePublicationInput{
		OperationID: "op-ig", RequestID: "int-ig",
	})
	if err != nil {
		t.Fatalf("integrate: %v", err)
	}
	if out.Status != "integrated" || out.Reconciled || !out.Pushed {
		t.Errorf("integrate result wrong: %+v", out)
	}
	// Canonical fast-forwarded onto the proposal commit; the push synced the
	// remote canonical branch with it.
	if got := testutil.HeadSHA(t, root); got != prop.ProposalCommit {
		t.Errorf("canonical = %q, want proposal commit %q", got, prop.ProposalCommit)
	}
	if got := strings.TrimSpace(testutil.Git(t, root, "ls-remote", remote, "refs/heads/main")); !strings.Contains(got, prop.ProposalCommit) {
		t.Errorf("remote canonical branch not updated: %q", got)
	}
	// The ledger acknowledged in the same call and the proposal ref is gone.
	writes, err := fm.ListPendingWrites(ctx, v1.ListPendingWritesInput{IncludeAcknowledged: true})
	if err != nil {
		t.Fatalf("list pending writes: %v", err)
	}
	if len(writes.Writes) != 1 || writes.Writes[0].Status != "acknowledged" {
		t.Errorf("ledger not acknowledged by integrate: %+v", writes.Writes)
	}
	if refs := strings.TrimSpace(testutil.Git(t, root, "for-each-ref", "refs/factory/proposal/")); refs != "" {
		t.Errorf("proposal ref survived integration: %q", refs)
	}
}

func TestIntegratePublicationRequiresConfirmation(t *testing.T) {
	ctx := context.Background()

	t.Run("remote-backed operation unconfirmed", func(t *testing.T) {
		root, fm, _ := integrateRemoteFixture(t)
		base := testutil.HeadSHA(t, root)
		proposeDecision(t, fm, "cs-pend", "op-pend", base, "prop-pend")
		_, err := fm.IntegratePublication(ctx, v1.IntegratePublicationInput{
			OperationID: "op-pend", RequestID: "int-pend",
		})
		if errorCode(t, err) != v1.CodePublicationPending {
			t.Fatalf("expected PUBLICATION_PENDING, got %v", err)
		}
		if !strings.Contains(err.Error(), "confirm_publication") {
			t.Errorf("error must point at confirm_publication: %v", err)
		}
	})

	t.Run("local-only repository publishes directly", func(t *testing.T) {
		root, fm := newForemanRepo(t)
		base := testutil.HeadSHA(t, root)
		proposeDecision(t, fm, "cs-lo", "op-lo", base, "prop-lo")
		_, err := fm.IntegratePublication(ctx, v1.IntegratePublicationInput{
			OperationID: "op-lo", RequestID: "int-lo",
		})
		if errorCode(t, err) != v1.CodePublicationPending {
			t.Fatalf("expected PUBLICATION_PENDING, got %v", err)
		}
		if !strings.Contains(err.Error(), "confirm_publication publishes a local-only repository directly") {
			t.Errorf("error must explain the local-only publication flow: %v", err)
		}
	})
}

func TestIntegratePublicationAcknowledgesLocalOnlyPublication(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	prop := proposeDecision(t, fm, "cs-lp", "op-lp", base, "prop-lp")

	conf, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-lp", ChangeDigest: prop.ChangeDigest, RequestID: "conf-lp",
	})
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if conf.Status != "published" {
		t.Fatalf("local confirm must publish directly, got %+v", conf)
	}

	// The canonical branch already carries the operation: integrating acks
	// the ledger as a no-op success instead of merging again.
	out, err := fm.IntegratePublication(ctx, v1.IntegratePublicationInput{
		OperationID: "op-lp", RequestID: "int-lp",
	})
	if err != nil {
		t.Fatalf("integrate: %v", err)
	}
	if out.Status != "acknowledged" || !out.Reconciled {
		t.Errorf("expected a reconciled no-op success, got %+v", out)
	}
	if out.CanonicalCommit != conf.CanonicalCommit {
		t.Errorf("canonical commit %q != confirmed %q", out.CanonicalCommit, conf.CanonicalCommit)
	}
	writes, err := fm.ListPendingWrites(ctx, v1.ListPendingWritesInput{IncludeAcknowledged: true})
	if err != nil {
		t.Fatalf("list pending writes: %v", err)
	}
	if len(writes.Writes) != 1 || writes.Writes[0].Status != "acknowledged" {
		t.Errorf("ledger not acknowledged: %+v", writes.Writes)
	}
}

func TestIntegratePublicationDivergedCanonical(t *testing.T) {
	root, fm, remote := integrateRemoteFixture(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	prop := proposeDecision(t, fm, "cs-div", "op-div", base, "prop-div")
	if _, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-div", ChangeDigest: prop.ChangeDigest, RequestID: "conf-div",
	}); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	// Canonical moves ahead by hand: the proposal is no longer a
	// fast-forward and the integration must fail safely.
	testutil.WriteFile(t, root, "README.md", "diverged\n")
	testutil.CommitAll(t, root, "canonical diverges")
	diverged := testutil.HeadSHA(t, root)

	_, err := fm.IntegratePublication(ctx, v1.IntegratePublicationInput{
		OperationID: "op-div", RequestID: "int-div",
	})
	if errorCode(t, err) != v1.CodeConflict {
		t.Fatalf("expected CONFLICT for a diverged canonical, got %v", err)
	}
	if got := testutil.HeadSHA(t, root); got != diverged {
		t.Errorf("failed integration moved canonical: %q != %q", got, diverged)
	}
	if got := strings.TrimSpace(testutil.Git(t, root, "ls-remote", remote, "refs/heads/main")); got != "" {
		t.Errorf("failed integration pushed canonical: %q", got)
	}
	writes, err := fm.ListPendingWrites(ctx, v1.ListPendingWritesInput{})
	if err != nil {
		t.Fatalf("list pending writes: %v", err)
	}
	if len(writes.Writes) != 1 || writes.Writes[0].Status != "pending" {
		t.Errorf("ledger must stay pending after a conflict: %+v", writes.Writes)
	}
	if refs := strings.TrimSpace(testutil.Git(t, root, "for-each-ref", "refs/factory/proposal/")); refs == "" {
		t.Error("the proposal ref must survive a conflict for repair or re-propose")
	}
}

func TestIntegratePublicationPushFalse(t *testing.T) {
	root, fm, remote := integrateRemoteFixture(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	prop := proposeDecision(t, fm, "cs-np", "op-np", base, "prop-np")
	if _, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-np", ChangeDigest: prop.ChangeDigest, RequestID: "conf-np",
	}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	push := false
	out, err := fm.IntegratePublication(ctx, v1.IntegratePublicationInput{
		OperationID: "op-np", Push: &push, RequestID: "int-np",
	})
	if err != nil {
		t.Fatalf("integrate: %v", err)
	}
	if out.Status != "integrated" || out.Pushed {
		t.Errorf("push:false result wrong: %+v", out)
	}
	if got := testutil.HeadSHA(t, root); got != prop.ProposalCommit {
		t.Errorf("canonical = %q, want proposal commit %q", got, prop.ProposalCommit)
	}
	if got := strings.TrimSpace(testutil.Git(t, root, "ls-remote", remote, "refs/heads/main")); got != "" {
		t.Errorf("push:false touched the remote canonical branch: %q", got)
	}
}

func TestIntegratePublicationDoubleIntegrate(t *testing.T) {
	root, fm, remote := integrateRemoteFixture(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	prop := proposeDecision(t, fm, "cs-dbl", "op-dbl", base, "prop-dbl")
	if _, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-dbl", ChangeDigest: prop.ChangeDigest, RequestID: "conf-dbl",
	}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	first, err := fm.IntegratePublication(ctx, v1.IntegratePublicationInput{
		OperationID: "op-dbl", RequestID: "int-dbl-1",
	})
	if err != nil {
		t.Fatalf("first integrate: %v", err)
	}
	if first.Status != "integrated" || first.RequestReused {
		t.Fatalf("first integrate result wrong: %+v", first)
	}

	// A second call with a different request id reports the recorded result
	// and never attempts another merge.
	second, err := fm.IntegratePublication(ctx, v1.IntegratePublicationInput{
		OperationID: "op-dbl", RequestID: "int-dbl-2",
	})
	if err != nil {
		t.Fatalf("second integrate: %v", err)
	}
	if second.Status != "acknowledged" || !second.Reconciled {
		t.Errorf("second integrate must report the recorded result, got %+v", second)
	}
	if second.CanonicalCommit != first.CanonicalCommit {
		t.Errorf("second integrate reported a different commit: %q != %q",
			second.CanonicalCommit, first.CanonicalCommit)
	}
	if got := testutil.HeadSHA(t, root); got != prop.ProposalCommit {
		t.Errorf("second integrate moved canonical: %q", got)
	}
	if got := strings.TrimSpace(testutil.Git(t, root, "ls-remote", remote, "refs/heads/main")); !strings.Contains(got, prop.ProposalCommit) {
		t.Errorf("remote canonical branch not updated: %q", got)
	}

	// The same request id replays idempotently: the acknowledged ledger
	// answers from the reconciliation path with the recorded result —
	// mirroring confirm_publication — and no merge is attempted again.
	replay, err := fm.IntegratePublication(ctx, v1.IntegratePublicationInput{
		OperationID: "op-dbl", RequestID: "int-dbl-1",
	})
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if replay.Status != "acknowledged" || replay.CanonicalCommit != first.CanonicalCommit {
		t.Errorf("replay result wrong: %+v", replay)
	}
	if got := testutil.HeadSHA(t, root); got != prop.ProposalCommit {
		t.Errorf("replay moved canonical: %q", got)
	}
}

func TestIntegratePublicationLostAckReplay(t *testing.T) {
	root, fm, _ := integrateRemoteFixture(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	prop := proposeDecision(t, fm, "cs-la", "op-la", base, "prop-la")
	if _, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-la", ChangeDigest: prop.ChangeDigest, RequestID: "conf-la",
	}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	// The merge lands on canonical by hand, but the acknowledgment is lost:
	// the ledger entry stays pending.
	testutil.Git(t, root, "merge", "--ff-only", "refs/factory/proposal/cs-la")

	out, err := fm.IntegratePublication(ctx, v1.IntegratePublicationInput{
		OperationID: "op-la", RequestID: "int-la-1",
	})
	if err != nil {
		t.Fatalf("integrate after manual merge: %v", err)
	}
	if out.Status != "acknowledged" || !out.Reconciled {
		t.Errorf("integrate must recognize the accepted commit: %+v", out)
	}
	if out.CanonicalCommit != prop.ProposalCommit {
		t.Errorf("canonical commit %q != %q", out.CanonicalCommit, prop.ProposalCommit)
	}

	// The same request replays idempotently: the acknowledged ledger answers
	// from the reconciliation path with the recorded result — mirroring
	// confirm_publication — and no merge is attempted again.
	replay, err := fm.IntegratePublication(ctx, v1.IntegratePublicationInput{
		OperationID: "op-la", RequestID: "int-la-1",
	})
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	if !replay.Reconciled || replay.Status != "acknowledged" ||
		replay.CanonicalCommit != out.CanonicalCommit {
		t.Errorf("replay result wrong: %+v", replay)
	}
	writes, err := fm.ListPendingWrites(ctx, v1.ListPendingWritesInput{IncludeAcknowledged: true})
	if err != nil {
		t.Fatalf("list pending writes: %v", err)
	}
	if len(writes.Writes) != 1 || writes.Writes[0].Status != "acknowledged" {
		t.Errorf("ledger not acknowledged: %+v", writes.Writes)
	}
}

func TestIntegratePublicationRepinsOwnPublishedSpec(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	run := startFeatureRun(t, fm, "req-ig-repin", "F-new-seed")
	rel := filepath.Join(root, "factory", "features", "F-new-seed.md")
	prop := mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: "cs-igr", OperationID: "op-igr", RunID: run.RunID,
		ExpectedBaseSHA: testutil.HeadSHA(t, root),
		Records: []v1.RecordChange{{
			Path: "factory/features/F-new-seed.md",
			Content: featureDoc("F-new-seed", "Export usage dashboard",
				"fully-specified", 2, 0,
				"## Outcome\nWorkspace owners see export usage trends.\n\n"+
					"## Acceptance criteria\n\n- AC-1: the dashboard shows export counts.\n"),
			ExpectedDigest: digestOfFile(t, rel),
		}},
		RequestID: "prop-igr",
	})
	if _, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-igr", ChangeDigest: prop.ChangeDigest, RequestID: "conf-igr",
	}); err != nil {
		t.Fatalf("confirm: %v", err)
	}
	// The integrated acknowledgment runs the same reconciliation as
	// ack_write: the run's pin advances to the revision it just published.
	if _, err := fm.IntegratePublication(ctx, v1.IntegratePublicationInput{
		OperationID: "op-igr", RequestID: "int-igr",
	}); err != nil {
		t.Fatalf("integrate: %v", err)
	}
	view, err := fm.GetRun(ctx, v1.GetRunInput{RunID: run.RunID})
	if err != nil {
		t.Fatalf("get run: %v", err)
	}
	if view.PinnedRevisions["F-new-seed"] != 2 {
		t.Errorf("pin after the integrated ack = %d, want 2", view.PinnedRevisions["F-new-seed"])
	}
}

func TestIntegratePublicationCleansIdleRunDir(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()
	repo, err := gitstore.Discover(ctx, root)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	run := startFeatureRun(t, fm, "req-ig-dir", "F-new-seed")
	runDir := repo.RunDir(run.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, root, filepath.Join(runDir, "notes.md"), "working notes\n")

	base := testutil.HeadSHA(t, root)
	prop := mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: "cs-dir", OperationID: "op-dir", RunID: run.RunID,
		ExpectedBaseSHA: base,
		Records: []v1.RecordChange{{
			Path: "factory/decisions/D-dir.md", Content: decisionDoc("D-dir", "Dir"),
		}},
		RequestID: "prop-dir",
	})
	if _, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-dir", ChangeDigest: prop.ChangeDigest, RequestID: "conf-dir",
	}); err != nil {
		t.Fatalf("confirm: %v", err)
	}

	// Cancelling while the publication is pending keeps the run directory:
	// the acknowledgment is what releases it.
	if _, err := fm.CancelRun(ctx, v1.CancelRunInput{RunID: run.RunID, RequestID: "cancel-dir"}); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := os.Stat(runDir); err != nil {
		t.Fatalf("run directory vanished while a publication was pending: %v", err)
	}

	// The integration acknowledges the run-linked publication; the run is
	// terminal and no write is pending, so the directory is discarded.
	out, err := fm.IntegratePublication(ctx, v1.IntegratePublicationInput{
		OperationID: "op-dir", RequestID: "int-dir",
	})
	if err != nil {
		t.Fatalf("integrate: %v", err)
	}
	if out.Status != "acknowledged" || !out.Reconciled {
		t.Errorf("integrate result wrong: %+v", out)
	}
	if _, err := os.Stat(runDir); !os.IsNotExist(err) {
		t.Errorf("run directory survived the acknowledgment: %v", err)
	}
}

// TestConfirmPublicationEnforcesCatalogContract: confirming a change set
// that flips a feature to implemented without a covering delivery record
// is rejected with the violation; the well-formed change set (delivery
// record with a verified commit reachable from canonical) confirms.
func TestConfirmPublicationEnforcesCatalogContract(t *testing.T) {
	root, fm := newForemanRepo(t)
	ctx := context.Background()

	// Canonical carries a fully-specified F-new-seed at revision 1 (the
	// spec publishes before the implementation does).
	rel := filepath.Join(root, "factory", "features", "F-new-seed.md")
	data, err := os.ReadFile(rel)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	specified := strings.Replace(string(data), "status: draft", "status: fully-specified", 1)
	specified += "\n## Acceptance criteria\n\n- AC-1: the dashboard shows export counts.\n"
	testutil.WriteFile(t, root, "factory/features/F-new-seed.md", specified)
	testutil.CommitAll(t, root, "specify F-new-seed")

	// Flip to implemented without a delivery record: rejected.
	implemented := strings.Replace(strings.Replace(specified,
		"status: fully-specified", "status: implemented", 1),
		"spec_revision: 1\n", "spec_revision: 1\nimplemented_revision: 1\n", 1)
	prop := mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: "cs-con-bad", OperationID: "op-con-bad",
		ExpectedBaseSHA: testutil.HeadSHA(t, root),
		Records: []v1.RecordChange{{
			Path: "factory/features/F-new-seed.md", Content: implemented,
			ExpectedDigest: digestOfFile(t, rel),
		}},
		RequestID: "prop-con-bad",
	})
	_, err = fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-con-bad", ChangeDigest: prop.ChangeDigest, RequestID: "conf-con-bad",
	})
	if errorCode(t, err) != v1.CodeInvalidRequest {
		t.Fatalf("expected INVALID_REQUEST for the uncovered implemented flip, got %v", err)
	}
	if !strings.Contains(err.Error(), "no delivery record covers") {
		t.Errorf("error must name the missing delivery evidence: %v", err)
	}
	// Nothing reached canonical; the ledger entry stays pending for repair.
	writes, err := fm.ListPendingWrites(ctx, v1.ListPendingWritesInput{})
	if err != nil {
		t.Fatalf("list pending writes: %v", err)
	}
	if len(writes.Writes) != 1 || writes.Writes[0].Status != "pending" {
		t.Errorf("ledger must stay pending after a contract rejection: %+v", writes.Writes)
	}

	// The well-formed change set — delivery record with a verified commit
	// reachable from canonical — confirms normally.
	delivery := fmt.Sprintf(`{
  "schema_version": 1,
  "change_id": "CH-777",
  "features": [
    {"feature_id": "F-new-seed", "spec_revision": 1, "implemented_revision": 1}
  ],
  "verified_commit": %q,
  "criteria": [
    {"criterion_id": "AC-1", "outcome": "pass", "evidence": "go test ./..."}
  ],
  "evidence": ["docs/reviews/CH-777.md"],
  "published_at": %q
}
`, testutil.HeadSHA(t, root), v1.NowUTC())
	prop2 := mustPropose(t, fm, v1.ProposeChangeInput{
		ChangeSetID: "cs-con-good", OperationID: "op-con-good",
		ExpectedBaseSHA: testutil.HeadSHA(t, root),
		Records: []v1.RecordChange{
			{
				Path: "factory/features/F-new-seed.md", Content: implemented,
				ExpectedDigest: digestOfFile(t, rel),
			},
			{
				Path: "factory/deliveries/CH-777.json", Content: delivery,
			},
		},
		RequestID: "prop-con-good",
	})
	conf, err := fm.ConfirmPublication(ctx, v1.ConfirmPublicationInput{
		OperationID: "op-con-good", ChangeDigest: prop2.ChangeDigest, RequestID: "conf-con-good",
	})
	if err != nil {
		t.Fatalf("well-formed change set must confirm: %v", err)
	}
	if conf.Status != "published" {
		t.Errorf("confirm status = %q, want published: %+v", conf.Status, conf)
	}
}

// TestProposeChangeStaleRunDirContentPath: a run-linked relative
// content_path whose run directory is gone gets a targeted diagnosis —
// a finished run discards its directory after acknowledgment — instead of
// a raw file-read error.
func TestProposeChangeStaleRunDirContentPath(t *testing.T) {
	ctx := context.Background()

	proposeFromRunDir := func(t *testing.T, fm *foreman.Foreman, runID, root string) error {
		t.Helper()
		_, err := fm.ProposeChange(ctx, v1.ProposeChangeInput{
			ChangeSetID: "cs-stale", OperationID: "op-stale", RunID: runID,
			ExpectedBaseSHA: testutil.HeadSHA(t, root),
			Records: []v1.RecordChange{{
				Path: "factory/decisions/D-stale.md", ContentPath: "draft.md",
			}},
			RequestID: "prop-stale",
		})
		return err
	}

	t.Run("finished run discards its directory", func(t *testing.T) {
		root, fm := newForemanRepo(t)
		repo, err := gitstore.Discover(ctx, root)
		if err != nil {
			t.Fatalf("discover: %v", err)
		}
		run := startFeatureRun(t, fm, "req-stale-1", "F-new-seed")
		runDir := repo.RunDir(run.RunID)
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatal(err)
		}
		testutil.WriteFile(t, runDir, "draft.md", "draft content\n")
		// Cancelling a run with no pending publication discards its
		// directory right away.
		if _, err := fm.CancelRun(ctx, v1.CancelRunInput{
			RunID: run.RunID, RequestID: "cancel-stale",
		}); err != nil {
			t.Fatalf("cancel: %v", err)
		}
		if _, err := os.Stat(runDir); !os.IsNotExist(err) {
			t.Fatalf("run directory survived the cancel: %v", err)
		}

		err = proposeFromRunDir(t, fm, run.RunID, root)
		if errorCode(t, err) != v1.CodeInvalidRequest {
			t.Fatalf("expected INVALID_REQUEST, got %v", err)
		}
		for _, want := range []string{run.RunID, "discarded after the run finished",
			"absolute content_path", "inline"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error must mention %q: %v", want, err)
			}
		}
	})

	t.Run("active run without a directory", func(t *testing.T) {
		root, fm := newForemanRepo(t)
		run := startFeatureRun(t, fm, "req-stale-2", "F-new-seed")
		err := proposeFromRunDir(t, fm, run.RunID, root)
		if errorCode(t, err) != v1.CodeInvalidRequest {
			t.Fatalf("expected INVALID_REQUEST, got %v", err)
		}
		for _, want := range []string{run.RunID, "does not exist", "absolute content_path"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error must mention %q: %v", want, err)
			}
		}
	})

	t.Run("run directory exists, file missing", func(t *testing.T) {
		root, fm := newForemanRepo(t)
		repo, err := gitstore.Discover(ctx, root)
		if err != nil {
			t.Fatalf("discover: %v", err)
		}
		run := startFeatureRun(t, fm, "req-stale-3", "F-new-seed")
		if err := os.MkdirAll(repo.RunDir(run.RunID), 0o755); err != nil {
			t.Fatal(err)
		}
		err = proposeFromRunDir(t, fm, run.RunID, root)
		if errorCode(t, err) != v1.CodeInvalidRequest {
			t.Fatalf("expected INVALID_REQUEST, got %v", err)
		}
		if !strings.Contains(err.Error(), "read content_path") {
			t.Errorf("a missing file under an existing run directory keeps the raw error: %v", err)
		}
	})
}
