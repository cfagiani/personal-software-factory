package views

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/catalog"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/runstore"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// fixedNow is the deterministic assembly clock of every test: 2026-06-15
// 12:00 UTC.
var fixedNow = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

const projectYAML = `schema_version: 1
project_id: 3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d
canonical_branch: main
`

// featureDoc renders one catalog feature document.
func featureDoc(id, title string, status v1.FeatureStatus, specRev int, implementedRev *int, dependsOn []string) string {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString("schema_version: 1\n")
	b.WriteString("id: " + id + "\n")
	b.WriteString("title: " + title + "\n")
	b.WriteString("status: " + string(status) + "\n")
	b.WriteString("spec_revision: " + itoa(specRev) + "\n")
	if implementedRev != nil {
		b.WriteString("implemented_revision: " + itoa(*implementedRev) + "\n")
	}
	if len(dependsOn) > 0 {
		b.WriteString("depends_on:\n")
		for _, dep := range dependsOn {
			b.WriteString("  - " + dep + "\n")
		}
	}
	b.WriteString("---\n\n## Outcome\n\n" + title + ".\n")
	return b.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// newService builds a configured project repository with the view test
// catalog and returns the fixed-clock view service for it.
func newService(t *testing.T) (*Service, string) {
	t.Helper()
	root := testutil.NewRepo(t)
	testutil.WriteFile(t, root, "factory/project.yaml", projectYAML)
	implemented1 := 1
	implemented2 := 2
	docs := map[string]string{
		"factory/features/F-alpha.md":   featureDoc("F-alpha", "Login flow", v1.FeatureFullySpecified, 2, nil, nil),
		"factory/features/F-beta.md":    featureDoc("F-beta", "Export formats", v1.FeatureRevised, 3, &implemented2, []string{"F-alpha"}),
		"factory/features/F-gamma.md":   featureDoc("F-gamma", "Seed idea", v1.FeatureDraft, 1, nil, nil),
		"factory/features/F-delta.md":   featureDoc("F-delta", "Old feature", v1.FeatureImplemented, 1, &implemented1, nil),
		"factory/features/F-epsilon.md": featureDoc("F-epsilon", "Claimed feature", v1.FeatureFullySpecified, 1, nil, nil),
		"factory/features/F-zeta.md":    featureDoc("F-zeta", "Dependent feature", v1.FeatureFullySpecified, 1, nil, []string{"F-delta"}),
		"factory/features/F-eta.md":     featureDoc("F-eta", "Finished-run claim", v1.FeatureFullySpecified, 1, nil, nil),
	}
	for path, content := range docs {
		testutil.WriteFile(t, root, path, content)
	}
	testutil.CommitAll(t, root, "seed factory project")

	repo, err := gitstore.Discover(context.Background(), root)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	cfg, _, err := repo.LoadProjectConfig(context.Background())
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	svc := &Service{repo: repo, cfg: cfg, cat: catalog.New(repo, cfg), now: func() time.Time { return fixedNow }}
	return svc, repo.WorktreeRoot
}

// seedState creates the run state database with the fixture runs of the
// view tests.
func seedState(t *testing.T, svc *Service) {
	t.Helper()
	err := runstoreOpenAndSeed(svc.repo.StateDBPath())
	if err != nil {
		t.Fatalf("seed run state: %v", err)
	}
}

func runstoreOpenAndSeed(dbPath string) error {
	store, err := runstore.Open(dbPath)
	if err != nil {
		return err
	}
	defer store.Close()
	return store.Transaction(context.Background(), func(tx *runstore.Tx) error {
		// Active run at the implement step with a stale claim, a live
		// attempt, verification progress and a pending write.
		if err := tx.InsertRun(runstore.Run{
			ID: "run-alpha", ProjectID: "proj-1", WorkflowKey: "feature-implementation",
			Version: 1, Digest: "digest-alpha", Status: "active", CurrentStep: "implement",
			Worktree: "/wt/alpha", BaseRef: "main", BaseSHA: "base111",
			CreatedAt: "2026-06-15T09:00:00Z", UpdatedAt: "2026-06-15T10:00:00Z",
		}, []runstore.RunFeature{{RunID: "run-alpha", FeatureID: "F-alpha", SpecRevision: 2}}, nil); err != nil {
			return err
		}
		if err := tx.InsertClaim(runstore.Claim{FeatureID: "F-alpha", RunID: "run-alpha", Generation: 1,
			LeaseExpires: "2026-06-15T11:55:00Z", HeartbeatAt: "2026-06-15T09:00:00Z", Worktree: "/wt/alpha"}); err != nil {
			return err
		}
		// A live claim (lease still valid at the fixed clock) blocks the
		// buildable verdict of its feature.
		if err := tx.InsertClaim(runstore.Claim{FeatureID: "F-epsilon", RunID: "run-alpha", Generation: 2,
			LeaseExpires: "2026-06-15T13:00:00Z", HeartbeatAt: "2026-06-15T12:00:00Z", Worktree: "/wt/alpha"}); err != nil {
			return err
		}
		if err := tx.UpsertCheckpoint(runstore.Checkpoint{RunID: "run-alpha", Generation: 3,
			Branch: "factory/F-alpha", BaseSHA: "base111", WorkingSHA: "work999",
			TestProgress: `{"criterion-b":"fail","criterion-a":"pass"}`,
			NextAction:   "run criterion tests at a clean commit", SavedAt: "2026-06-15T10:30:00Z"}); err != nil {
			return err
		}
		if err := tx.InsertAttempt(runstore.Attempt{ID: "att-alpha-1", RunID: "run-alpha", StepID: "define", Generation: 1, StartedAt: "2026-06-15T09:00:00Z"}); err != nil {
			return err
		}
		if err := tx.EndAttempt("att-alpha-1", `{"outputs":{"feature_id":"F-alpha","spec_revision":2}}`); err != nil {
			return err
		}
		if err := tx.InsertAttempt(runstore.Attempt{ID: "att-alpha-2", RunID: "run-alpha", StepID: "plan", Generation: 1, StartedAt: "2026-06-15T09:30:00Z"}); err != nil {
			return err
		}
		if err := tx.EndAttempt("att-alpha-2", `{"outputs":{"plan_digest":"abc"},"code_refs":["src/a.go","src/b.go","src/c.go","src/d.go","src/e.go","src/f.go","src/g.go"]}`); err != nil {
			return err
		}
		if err := tx.InsertAttempt(runstore.Attempt{ID: "att-alpha-3", RunID: "run-alpha", StepID: "implement", Generation: 1, StartedAt: "2026-06-15T10:00:00Z"}); err != nil {
			return err
		}
		if err := tx.LogEvent("run-alpha", "run_started", "feature-implementation@1"); err != nil {
			return err
		}
		if err := tx.LogEvent("run-alpha", "step_completed", "define → plan"); err != nil {
			return err
		}
		if err := tx.LogEvent("run-alpha", "step_completed", "plan → implement"); err != nil {
			return err
		}
		if err := tx.InsertPendingWrite(runstore.PendingWrite{
			ID: "write-alpha", RunID: "run-alpha", ProjectID: "proj-1", Kind: "change-set",
			ProposalRef: "refs/factory/proposal/cs-alpha", Paths: `["factory/deliveries/CH-002.json"]`,
			ExpectedDigests: `{"factory/deliveries/CH-002.json":"d1"}`,
			ChangeDigest:    "sha256:deadbeefdeadbeef", Status: "pending", CreatedAt: "2026-06-15T10:45:00Z",
		}); err != nil {
			return err
		}

		// Paused run at the verify step: superseded attempt, blocked
		// attempt and an open question blocker.
		if err := tx.InsertRun(runstore.Run{
			ID: "run-beta", ProjectID: "proj-1", WorkflowKey: "feature-implementation",
			Version: 1, Digest: "digest-beta", Status: "paused", CurrentStep: "verify",
			Worktree: "/wt/beta", BaseRef: "main", BaseSHA: "base222",
			CreatedAt: "2026-06-15T08:00:00Z", UpdatedAt: "2026-06-15T11:00:00Z",
		}, []runstore.RunFeature{{RunID: "run-beta", FeatureID: "F-beta", SpecRevision: 3}}, nil); err != nil {
			return err
		}
		if err := tx.InsertBlocker(runstore.Blocker{ID: "blocker-beta", RunID: "run-beta",
			Kind: "question", Message: "Need a decision on the export format", Status: "open",
			CreatedAt: "2026-06-15T11:00:00Z"}); err != nil {
			return err
		}
		if err := tx.InsertAttempt(runstore.Attempt{ID: "att-beta-1", RunID: "run-beta", StepID: "implement", Generation: 1, StartedAt: "2026-06-15T08:30:00Z"}); err != nil {
			return err
		}
		if _, err := tx.EndLiveAttempts("run-beta", "implement"); err != nil {
			return err
		}
		if err := tx.InsertAttempt(runstore.Attempt{ID: "att-beta-2", RunID: "run-beta", StepID: "verify", Generation: 1, StartedAt: "2026-06-15T10:00:00Z"}); err != nil {
			return err
		}
		if err := tx.EndAttempt("att-beta-2", `{"blocked":true}`); err != nil {
			return err
		}
		if err := tx.LogEvent("run-beta", "step_blocked", "verify: Need a decision on the export format"); err != nil {
			return err
		}

		// Completed run inside the recent window.
		if err := tx.InsertRun(runstore.Run{
			ID: "run-done", ProjectID: "proj-1", WorkflowKey: "feature-implementation",
			Version: 1, Digest: "digest-done", Status: "completed",
			Worktree: "/wt/done", CreatedAt: "2026-06-14T09:00:00Z", UpdatedAt: "2026-06-15T08:00:00Z",
			CompletedAt: "2026-06-15T08:00:00Z",
		}, []runstore.RunFeature{{RunID: "run-done", FeatureID: "F-delta", SpecRevision: 1}}, nil); err != nil {
			return err
		}
		// A leftover claim of a finished run: unexpired, but the owning
		// run is completed, so it must not block buildability.
		if err := tx.InsertClaim(runstore.Claim{FeatureID: "F-eta", RunID: "run-done", Generation: 1,
			LeaseExpires: "2026-06-15T13:00:00Z", HeartbeatAt: "2026-06-15T08:00:00Z", Worktree: "/wt/done"}); err != nil {
			return err
		}
		if err := tx.LogEvent("run-done", "run_completed", "feature-implementation@1"); err != nil {
			return err
		}

		// Completed run outside the recent window.
		return tx.InsertRun(runstore.Run{
			ID: "run-old", ProjectID: "proj-1", WorkflowKey: "feature-implementation",
			Version: 1, Digest: "digest-old", Status: "completed",
			Worktree: "/wt/old", CreatedAt: "2026-03-01T09:00:00Z", UpdatedAt: "2026-04-01T08:00:00Z",
			CompletedAt: "2026-04-01T08:00:00Z",
		}, nil, nil)
	})
}

func dbFileSHA(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func repoHead(t *testing.T, root string) string {
	t.Helper()
	return testutil.Git(t, root, "rev-parse", "HEAD")
}

// TestBoardMissingState proves a missing database yields an empty board
// and never creates one.
func TestBoardMissingState(t *testing.T) {
	svc, _ := newService(t)
	dbPath := svc.repo.StateDBPath()

	board, err := svc.Board(context.Background())
	if err != nil {
		t.Fatalf("Board: %v", err)
	}
	if board.Counts.Blocked != 0 || board.Counts.Active != 0 || board.Counts.Recent != 0 {
		t.Errorf("empty board counts: %+v", board.Counts)
	}
	if len(board.Groups.Blocked)+len(board.Groups.Active)+len(board.Groups.Recent) != 0 {
		t.Errorf("empty board groups: %+v", board.Groups)
	}
	if board.SchemaVersion != v1.ViewsSchemaVersion || board.GeneratedAt != v1.FormatUTC(fixedNow) {
		t.Errorf("board metadata wrong: %+v", board)
	}
	if _, err := os.Stat(dbPath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Board created the state database: %v", err)
	}
}

// TestBoardGroupsSerializeAsArrays pins the wire contract the board pages
// depend on: a group with no runs serializes as [], never JSON null. A nil
// Go slice marshals to null, and the board pages read .length on each
// group, so null groups used to break rendering ("Cannot read properties of
// null (reading 'length')") whenever a group happened to be empty.
func TestBoardGroupsSerializeAsArrays(t *testing.T) {
	svc, _ := newService(t)

	getBoard := func(t *testing.T, label string) v1.Board {
		t.Helper()
		board, err := svc.Board(context.Background())
		if err != nil {
			t.Fatalf("%s: Board: %v", label, err)
		}
		data, err := json.Marshal(board)
		if err != nil {
			t.Fatalf("%s: marshal board: %v", label, err)
		}
		text := string(data)
		for _, key := range []string{"blocked", "active", "recent"} {
			if strings.Contains(text, `"`+key+`":null`) {
				t.Errorf("%s: %q group serialized as null (want []): %s", label, key, text)
			}
		}
		return board
	}

	// No state database at all: every group is empty.
	getBoard(t, "missing-state")

	// State with only an active run: the blocked and recent groups must be
	// empty arrays, not null. This is the shape that broke the board page.
	store, err := runstore.Open(svc.repo.StateDBPath())
	if err != nil {
		t.Fatalf("open run state: %v", err)
	}
	err = store.Transaction(context.Background(), func(tx *runstore.Tx) error {
		return tx.InsertRun(runstore.Run{
			ID: "run-solo", ProjectID: "proj-1", WorkflowKey: "feature-implementation",
			Version: 1, Digest: "digest-solo", Status: "active", CurrentStep: "implement",
			Worktree: "/wt/solo", BaseRef: "main", BaseSHA: "base111",
			CreatedAt: "2026-06-15T09:00:00Z", UpdatedAt: "2026-06-15T10:00:00Z",
		}, nil, nil)
	})
	if err != nil {
		t.Fatalf("seed solo run: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close run state: %v", err)
	}

	board := getBoard(t, "active-only")
	if len(board.Groups.Active) != 1 || board.Groups.Active[0].RunID != "run-solo" {
		t.Errorf("active-only board groups = %+v, want run-solo in active", board.Groups)
	}
	if len(board.Groups.Blocked) != 0 || len(board.Groups.Recent) != 0 {
		t.Errorf("active-only board has non-empty blocked/recent groups: %+v", board.Groups)
	}
}

// TestBoardPopulated checks grouping, counts, step positions, blockers,
// ages and the recent window.
func TestBoardPopulated(t *testing.T) {
	svc, root := newService(t)
	seedState(t, svc)

	board, err := svc.Board(context.Background())
	if err != nil {
		t.Fatalf("Board: %v", err)
	}
	if board.Counts.Blocked != 1 || board.Counts.Active != 1 || board.Counts.Recent != 1 {
		t.Fatalf("counts = %+v, want 1/1/1", board.Counts)
	}
	if board.Repo != root {
		t.Errorf("board repo = %q, want %q", board.Repo, root)
	}

	blocked := board.Groups.Blocked[0]
	if blocked.RunID != "run-beta" || blocked.Status != v1.RunPaused {
		t.Errorf("blocked group = %+v", blocked)
	}
	if blocked.Blocker == nil || blocked.Blocker.Kind != v1.BlockerQuestion {
		t.Errorf("blocked run blocker missing: %+v", blocked.Blocker)
	}
	if blocked.StepPosition != 4 || blocked.StepCount != 5 || blocked.CurrentStep != "verify" {
		t.Errorf("blocked run step position = %d/%d (current %q), want 4/5 verify",
			blocked.StepPosition, blocked.StepCount, blocked.CurrentStep)
	}
	if blocked.AgeSeconds != 3600 {
		t.Errorf("blocked run age = %ds, want 3600", blocked.AgeSeconds)
	}
	if len(blocked.Features) != 1 || blocked.Features[0].Title != "Export formats" {
		t.Errorf("blocked run features = %+v, want the canonical title", blocked.Features)
	}

	active := board.Groups.Active[0]
	if active.RunID != "run-alpha" || active.StepPosition != 3 || active.StepCount != 5 {
		t.Errorf("active run = %+v", active)
	}
	if active.NextAction != "run criterion tests at a clean commit" {
		t.Errorf("active run next action = %q", active.NextAction)
	}
	if active.WorkingSHA != "work999" || active.Branch != "factory/F-alpha" {
		t.Errorf("active run checkpoint fields = sha %q branch %q", active.WorkingSHA, active.Branch)
	}
	// Last activity is the newer of updated_at (10:00) and checkpoint
	// saved_at (10:30): 1.5h before the fixed clock.
	if active.AgeSeconds != 5400 {
		t.Errorf("active run age = %ds, want 5400", active.AgeSeconds)
	}

	recent := board.Groups.Recent[0]
	if recent.RunID != "run-done" {
		t.Errorf("recent group = %+v, want only run-done (run-old is outside the window)", recent.RunID)
	}
}

// TestBoardDegradesWithoutCatalog proves board titles disappear (but the
// board survives) when the catalog cannot be read.
func TestBoardDegradesWithoutCatalog(t *testing.T) {
	svc, _ := newService(t)
	seedState(t, svc)
	svc.cat = nil

	board, err := svc.Board(context.Background())
	if err != nil {
		t.Fatalf("Board without catalog: %v", err)
	}
	if len(board.Groups.Blocked) != 1 {
		t.Fatalf("board lost its runs: %+v", board.Counts)
	}
	if title := board.Groups.Blocked[0].Features[0].Title; title != "" {
		t.Errorf("feature title = %q, want empty without a catalog", title)
	}
	if id := board.Groups.Blocked[0].Features[0].ID; id != "F-beta" {
		t.Errorf("feature ID = %q, want F-beta", id)
	}
}

// TestRunDetail checks the full run assembly: step track, blockers,
// verification, attempts in every state, pending writes and events.
func TestRunDetail(t *testing.T) {
	svc, _ := newService(t)
	seedState(t, svc)

	detail, err := svc.Run(context.Background(), "run-alpha")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if detail.Status != v1.RunActive || detail.CurrentStep != "implement" || detail.CurrentStepTitle != "Implement the feature" {
		t.Errorf("run identity = %+v", detail)
	}
	if len(detail.Steps) != 5 {
		t.Fatalf("steps = %+v, want the 5 workflow steps", detail.Steps)
	}
	states := map[string]string{}
	for _, s := range detail.Steps {
		states[s.StepID] = s.Status
	}
	if states["define"] != "done" || states["plan"] != "done" || states["implement"] != "current" ||
		states["verify"] != "pending" || states["close"] != "pending" {
		t.Errorf("step states = %v", states)
	}
	if len(detail.Features) != 1 || detail.Features[0].Title != "Login flow" || detail.Features[0].SpecRevision != 2 {
		t.Errorf("features = %+v", detail.Features)
	}
	if detail.NextAction == "" || detail.WorkingSHA != "work999" || detail.BaseSHA != "base111" {
		t.Errorf("checkpoint fields missing: next %q sha %q base %q", detail.NextAction, detail.WorkingSHA, detail.BaseSHA)
	}
	if len(detail.Verification) != 2 ||
		detail.Verification[0].Criterion != "criterion-a" || detail.Verification[0].Outcome != "pass" ||
		detail.Verification[1].Criterion != "criterion-b" || detail.Verification[1].Outcome != "fail" {
		t.Errorf("verification = %+v, want sorted criterion-a pass then criterion-b fail", detail.Verification)
	}
	if len(detail.PendingWrites) != 1 {
		t.Fatalf("pending writes = %+v", detail.PendingWrites)
	}
	write := detail.PendingWrites[0]
	if write.ChangeDigest != "sha256:deadbeefdeadbeef" || len(write.Paths) != 1 ||
		write.Paths[0] != "factory/deliveries/CH-002.json" {
		t.Errorf("pending write = %+v", write)
	}
	if len(detail.Events) != 3 || detail.Events[0].Kind != "step_completed" ||
		detail.Events[0].Summary != "plan → implement" {
		t.Errorf("events = %+v, want newest first with plain payloads", detail.Events)
	}

	// Attempt states across both runs.
	attemptsByStep := map[string][]string{}
	for _, a := range detail.Attempts {
		attemptsByStep[a.StepID] = append(attemptsByStep[a.StepID], a.State)
	}
	if got := attemptsByStep["define"]; len(got) != 1 || got[0] != "completed" {
		t.Errorf("define attempts = %v", got)
	}
	if got := attemptsByStep["implement"]; len(got) != 1 || got[0] != "live" {
		t.Errorf("implement attempts = %v", got)
	}

	beta, err := svc.Run(context.Background(), "run-beta")
	if err != nil {
		t.Fatalf("Run(run-beta): %v", err)
	}
	betaStates := map[string][]string{}
	for _, a := range beta.Attempts {
		betaStates[a.StepID] = append(betaStates[a.StepID], a.State)
	}
	if got := betaStates["implement"]; len(got) != 1 || got[0] != "superseded" {
		t.Errorf("beta implement attempts = %v, want superseded", got)
	}
	if got := betaStates["verify"]; len(got) != 1 || got[0] != "blocked" {
		t.Errorf("beta verify attempts = %v, want blocked", got)
	}
	open := 0
	for _, b := range beta.Blockers {
		if b.Status == "open" {
			open++
		}
	}
	if open != 1 {
		t.Errorf("beta open blockers = %d, want 1", open)
	}
}

// TestRunErrors covers the invalid and missing run cases, including a
// missing state database.
func TestRunErrors(t *testing.T) {
	svc, _ := newService(t)

	_, err := svc.Run(context.Background(), "  ")
	if err == nil || !strings.Contains(err.Error(), "run_id is required") {
		t.Errorf("empty run_id error = %v", err)
	}

	// Missing database: not found, and no database created.
	_, err = svc.Run(context.Background(), "run-alpha")
	if err == nil {
		t.Fatal("Run against a missing database succeeded")
	}
	if verr := v1.AsError(err); verr == nil || verr.Code != v1.CodeNotFound {
		t.Errorf("missing-state run error = %v, want NOT_FOUND", err)
	}
	if _, statErr := os.Stat(svc.repo.StateDBPath()); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("Run created the state database: %v", statErr)
	}

	seedState(t, svc)
	_, err = svc.Run(context.Background(), "run-ghost")
	if verr := v1.AsError(err); verr == nil || verr.Code != v1.CodeNotFound {
		t.Errorf("unknown run error = %v, want NOT_FOUND", err)
	}
}

// TestCatalogView checks statuses, unmet dependencies, claims, stale
// leases and the buildable verdict.
func TestCatalogView(t *testing.T) {
	svc, _ := newService(t)
	seedState(t, svc)

	view, err := svc.Catalog(context.Background())
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if view.SourceRef != "main" || view.SourceCommit == "" {
		t.Errorf("source metadata = ref %q commit %q", view.SourceRef, view.SourceCommit)
	}
	if len(view.Features) != 7 {
		t.Fatalf("features = %d, want 7", len(view.Features))
	}
	byID := map[string]v1.CatalogFeature{}
	for _, f := range view.Features {
		byID[f.ID] = f
	}

	alpha := byID["F-alpha"]
	if !alpha.Buildable {
		t.Errorf("F-alpha should be buildable: stale claim of a running run does not block it")
	}
	if alpha.Claim == nil || !alpha.Claim.LeaseExpired {
		t.Errorf("F-alpha claim = %+v, want an expired lease", alpha.Claim)
	}

	beta := byID["F-beta"]
	if len(beta.UnmetDependencies) != 1 || beta.UnmetDependencies[0] != "F-alpha" {
		t.Errorf("F-beta unmet deps = %v", beta.UnmetDependencies)
	}
	if beta.Buildable {
		t.Errorf("F-beta must not be buildable with an unmet dependency")
	}
	if beta.ImplementedRevision == nil || *beta.ImplementedRevision != 2 {
		t.Errorf("F-beta implemented revision = %v", beta.ImplementedRevision)
	}

	epsilon := byID["F-epsilon"]
	if epsilon.Buildable {
		t.Errorf("F-epsilon must not be buildable under a live claim")
	}
	if epsilon.Claim == nil || epsilon.Claim.LeaseExpired ||
		epsilon.Claim.RunID != "run-alpha" || epsilon.Claim.RunStatus != v1.RunActive {
		t.Errorf("F-epsilon claim = %+v, want a live claim of run-alpha", epsilon.Claim)
	}

	zeta := byID["F-zeta"]
	if !zeta.Buildable {
		t.Errorf("F-zeta should be buildable: its dependency F-delta is implemented")
	}
	if len(zeta.UnmetDependencies) != 0 {
		t.Errorf("F-zeta unmet deps = %v, want none", zeta.UnmetDependencies)
	}

	gamma := byID["F-gamma"]
	if gamma.Buildable || gamma.Status != v1.FeatureDraft {
		t.Errorf("F-gamma = %+v, want a non-buildable draft", gamma)
	}
	delta := byID["F-delta"]
	if delta.Buildable {
		t.Errorf("F-delta must not be buildable: already implemented")
	}

	if view.BuildableCount != 3 {
		t.Errorf("buildable count = %d, want 3 (F-alpha, F-zeta, F-eta)", view.BuildableCount)
	}
	if view.Counts["fully-specified"] != 4 || view.Counts["revised"] != 1 ||
		view.Counts["draft"] != 1 || view.Counts["implemented"] != 1 {
		t.Errorf("counts = %v", view.Counts)
	}
}

// TestCatalogLiveClaim proves an unexpired claim of a finished run does
// not block the buildable verdict, while the claim stays visible.
func TestCatalogLiveClaim(t *testing.T) {
	svc, _ := newService(t)
	seedState(t, svc)

	view, err := svc.Catalog(context.Background())
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	for _, f := range view.Features {
		if f.ID != "F-eta" {
			continue
		}
		if !f.Buildable {
			t.Errorf("F-eta must stay buildable: its claim belongs to a completed run")
		}
		if f.Claim == nil || f.Claim.LeaseExpired || f.Claim.RunID != "run-done" || f.Claim.RunStatus != v1.RunCompleted {
			t.Errorf("F-eta claim = %+v, want the completed run's claim", f.Claim)
		}
		return
	}
	t.Errorf("F-eta missing from the catalog view")
}

// TestCatalogMalformedDocuments proves one invalid document does not blank
// the view: valid features stay listed and the error is reported.
func TestCatalogMalformedDocuments(t *testing.T) {
	svc, root := newService(t)
	testutil.WriteFile(t, root, "factory/features/F-broken.md", "this is not frontmatter\nid: F-broken\n")
	testutil.CommitAll(t, root, "add a broken document")

	view, err := svc.Catalog(context.Background())
	if err != nil {
		t.Fatalf("Catalog with a malformed document: %v", err)
	}
	if len(view.Features) != 7 {
		t.Errorf("features = %d, want the 7 valid ones", len(view.Features))
	}
	if len(view.DocumentErrors) == 0 {
		t.Errorf("document errors missing: %+v", view.DocumentErrors)
	}
}

// TestCatalogUnconfigured checks the not-configured error.
func TestCatalogUnconfigured(t *testing.T) {
	svc, _ := newService(t)
	svc.cat = nil
	svc.cfg = nil
	_, err := svc.Catalog(context.Background())
	if verr := v1.AsError(err); verr == nil || verr.Code != v1.CodeInvalidRequest {
		t.Errorf("unconfigured catalog error = %v, want INVALID_REQUEST", err)
	}
}

// TestViewsNeverWrite pins the central read-only guarantee: assembling
// every view leaves the state database byte-identical and the repository
// untouched.
func TestViewsNeverWrite(t *testing.T) {
	svc, root := newService(t)
	seedState(t, svc)

	dbPath := svc.repo.StateDBPath()
	dbBefore := dbFileSHA(t, dbPath)
	headBefore := repoHead(t, root)
	factoryBefore := dirSHA(t, filepath.Join(root, "factory"))

	for _, call := range []func(context.Context) error{
		func(ctx context.Context) error { _, err := svc.Board(ctx); return err },
		func(ctx context.Context) error { _, err := svc.Run(ctx, "run-alpha"); return err },
		func(ctx context.Context) error { _, err := svc.Catalog(ctx); return err },
	} {
		if err := call(context.Background()); err != nil {
			t.Fatalf("view call: %v", err)
		}
	}

	if dbAfter := dbFileSHA(t, dbPath); dbAfter != dbBefore {
		t.Errorf("state database changed: %s -> %s", dbBefore, dbAfter)
	}
	if headAfter := repoHead(t, root); headAfter != headBefore {
		t.Errorf("repository HEAD moved: %s -> %s", headBefore, headAfter)
	}
	if factoryAfter := dirSHA(t, filepath.Join(root, "factory")); factoryAfter != factoryBefore {
		t.Errorf("factory documents changed")
	}
}

// dirSHA hashes the sorted names and contents of a directory tree.
func dirSHA(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		h.Write([]byte(rel))
		h.Write(data)
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))
}

// TestViewsDeterministic proves the same input produces stable JSON and
// Markdown across assemblies.
func TestViewsDeterministic(t *testing.T) {
	svc, _ := newService(t)
	seedState(t, svc)
	ctx := context.Background()

	board1, err := svc.Board(ctx)
	if err != nil {
		t.Fatalf("Board: %v", err)
	}
	board2, err := svc.Board(ctx)
	if err != nil {
		t.Fatalf("Board again: %v", err)
	}
	json1, _ := json.Marshal(board1)
	json2, _ := json.Marshal(board2)
	if string(json1) != string(json2) {
		t.Errorf("board JSON is not stable:\n%s\n%s", json1, json2)
	}
	if RenderBoard(board1) != RenderBoard(board2) {
		t.Errorf("board Markdown is not stable")
	}

	run1, err := svc.Run(ctx, "run-alpha")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	run2, err := svc.Run(ctx, "run-alpha")
	if err != nil {
		t.Fatalf("Run again: %v", err)
	}
	jsonRun1, _ := json.Marshal(run1)
	jsonRun2, _ := json.Marshal(run2)
	if string(jsonRun1) != string(jsonRun2) {
		t.Errorf("run JSON is not stable")
	}
	if RenderRun(run1) != RenderRun(run2) {
		t.Errorf("run Markdown is not stable")
	}

	cat1, err := svc.Catalog(ctx)
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	cat2, err := svc.Catalog(ctx)
	if err != nil {
		t.Fatalf("Catalog again: %v", err)
	}
	jsonCat1, _ := json.Marshal(cat1)
	jsonCat2, _ := json.Marshal(cat2)
	if string(jsonCat1) != string(jsonCat2) {
		t.Errorf("catalog JSON is not stable")
	}
}

// TestRenderersCoverTheEssentials checks the Markdown fallbacks actually
// answer each tool's question.
func TestRenderersCoverTheEssentials(t *testing.T) {
	svc, _ := newService(t)
	seedState(t, svc)
	ctx := context.Background()

	board, err := svc.Board(ctx)
	if err != nil {
		t.Fatalf("Board: %v", err)
	}
	md := RenderBoard(board)
	for _, want := range []string{
		"1 blocked · 1 active · 1 recent",
		"run-beta", "Need a decision on the export format",
		"run-alpha", "run criterion tests",
		"3/5", // step position of the implement step... see below
	} {
		if !strings.Contains(md, want) {
			t.Errorf("board Markdown missing %q:\n%s", want, md)
		}
	}
	if !strings.Contains(md, "(4/5)") {
		t.Errorf("board Markdown missing the blocked run's step position:\n%s", md)
	}
	summary := SummaryBoard(board)
	if !strings.Contains(summary, "1 blocked") || !strings.Contains(summary, "Blocker [question]") {
		t.Errorf("board summary missing essentials:\n%s", summary)
	}

	run, err := svc.Run(ctx, "run-beta")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	runMD := RenderRun(run)
	for _, want := range []string{
		"Status: paused", "## Blockers", "[question]", "Need a decision on the export format",
		"## Steps", "## Attempts", "superseded", "blocked", "## Events",
	} {
		if !strings.Contains(runMD, want) {
			t.Errorf("run Markdown missing %q:\n%s", want, runMD)
		}
	}
	runSummary := SummaryRun(run)
	if !strings.Contains(runSummary, "is paused") || !strings.Contains(runSummary, "Blocker [question]") {
		t.Errorf("run summary missing essentials:\n%s", runSummary)
	}

	cat, err := svc.Catalog(ctx)
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	catMD := RenderCatalog(cat)
	for _, want := range []string{"## Buildable now", "F-alpha", "F-zeta", "unmet deps: F-alpha", "lease expired"} {
		if !strings.Contains(catMD, want) {
			t.Errorf("catalog Markdown missing %q:\n%s", want, catMD)
		}
	}
	if strings.Contains(catMD, "F-epsilon [buildable]") {
		t.Errorf("catalog Markdown marks a claimed feature buildable:\n%s", catMD)
	}
	catSummary := SummaryCatalog(cat)
	if !strings.Contains(catSummary, "Buildable now") || !strings.Contains(catSummary, "F-alpha") {
		t.Errorf("catalog summary missing essentials:\n%s", catSummary)
	}
}

// TestHelpers pins the small formatting and classification helpers.
func TestHelpers(t *testing.T) {
	if got := humanAge(45); got != "45s" {
		t.Errorf("humanAge(45) = %q", got)
	}
	if got := humanAge(3600); got != "1h" {
		t.Errorf("humanAge(3600) = %q", got)
	}
	if got := humanAge(-5); got != "unknown" {
		t.Errorf("humanAge(-5) = %q", got)
	}
	if got := truncateText("a\nb", 10); got != "a b" {
		t.Errorf("truncateText collapse = %q", got)
	}
	if got := truncateText(strings.Repeat("x", 300), 200); len([]rune(got)) != 201 {
		t.Errorf("truncateText length = %d runes, want 201 (200 + ellipsis)", len([]rune(got)))
	}

	live := runstore.Attempt{EndedAt: ""}
	if got := attemptState(live); got != "live" {
		t.Errorf("attemptState(live) = %q", got)
	}
	blocked := runstore.Attempt{EndedAt: "t", ResultSummary: `{"blocked":true}`}
	if got := attemptState(blocked); got != "blocked" {
		t.Errorf("attemptState(blocked) = %q", got)
	}
	superseded := runstore.Attempt{EndedAt: "t", ResultSummary: `{"superseded":true}`}
	if got := attemptState(superseded); got != "superseded" {
		t.Errorf("attemptState(superseded) = %q", got)
	}
	completed := runstore.Attempt{EndedAt: "t", ResultSummary: `{"outputs":{"a":1},"code_refs":["x"]}`}
	if got := attemptState(completed); got != "completed" {
		t.Errorf("attemptState(completed) = %q", got)
	}
	summary := attemptSummary(completed, "completed")
	if !strings.Contains(summary, "outputs: a") || !strings.Contains(summary, "code refs: x") {
		t.Errorf("attemptSummary = %q", summary)
	}
	if got := attemptSummary(runstore.Attempt{ResultSummary: "not json"}, "completed"); got != "" {
		t.Errorf("attemptSummary of malformed JSON = %q, want empty", got)
	}
	if got := eventSummary("define → plan"); got != "define → plan" {
		t.Errorf("eventSummary(plain) = %q", got)
	}
	if got := eventSummary(`{"reason":"user cancelled","run_id":"r1"}`); !strings.Contains(got, "reason=user cancelled") {
		t.Errorf("eventSummary(JSON) = %q", got)
	}
	if got := eventSummary(strings.Repeat("y", 300)); len([]rune(got)) != 201 {
		t.Errorf("eventSummary truncation = %d runes", len([]rune(got)))
	}
}
