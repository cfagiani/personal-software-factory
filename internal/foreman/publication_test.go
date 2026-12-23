package foreman_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/foreman"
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
		Records:     []v1.RecordChange{{Path: draft, ContentPath: draft}},
		RequestID:   "prop-staged",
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
			"factory/decisions/D-mm1.md": prop.Records[0].Digest, // matches the ledger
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
		// A body-only edit keeps the pinned revision: the pin must not move.
		rel := filepath.Join(root, "factory", "features", "F-job-queue.md")
		data, err := os.ReadFile(rel)
		if err != nil {
			t.Fatalf("read fixture: %v", err)
		}
		edited := strings.Replace(string(data),
			"Export and import jobs are queued durably and retried on failure.",
			"Export and import jobs are queued durably, retried on failure and reported.", 1)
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
