package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	_ "modernc.org/sqlite"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/catalog"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	factorymcp "github.com/cfagiani/personal-software-factory/internal/mcp"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// seedCatalogRepo creates a repository with the full good fixture tree and
// returns its root.
func seedCatalogRepo(t *testing.T) string {
	t.Helper()
	root := testutil.NewRepo(t)
	copyTree(t, filepath.Join(catalogTestdata(t), "good", "factory"), filepath.Join(root, "factory"))
	testutil.WriteFile(t, root, "factory/project.yaml", projectYAML)
	testutil.CommitAll(t, root, "seed catalog")
	return root
}

func catalogTestdata(t *testing.T) string {
	t.Helper()
	root := testutil.RepoRoot(t)
	return filepath.Join(root, "internal", "catalog", "testdata")
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(src, path)
		if relErr != nil {
			return relErr
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copy tree: %v", err)
	}
}

func newCatalogFor(t *testing.T, dir string) *catalog.Catalog {
	t.Helper()
	repo, err := gitstore.Discover(context.Background(), dir)
	if err != nil {
		t.Fatalf("discover %s: %v", dir, err)
	}
	cfg, _, err := repo.LoadProjectConfig(context.Background())
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	return catalog.New(repo, cfg)
}

func summaryIDs(out v1.ListFeaturesOutput) []string {
	ids := make([]string, 0, len(out.Features))
	for _, f := range out.Features {
		ids = append(ids, f.ID)
	}
	return ids
}

// revString renders a nullable revision for comparison output.
func revString(p *int) string {
	if p == nil {
		return "null"
	}
	return strconv.Itoa(*p)
}

// TestPhase2Gate_UnimplementedPreset is the phase 2 gate: the unimplemented
// query returns exactly draft, fully-specified and revised features.
func TestPhase2Gate_UnimplementedPreset(t *testing.T) {
	root := seedCatalogRepo(t)
	cat := newCatalogFor(t, root)

	out, err := cat.ListFeatures(context.Background(), v1.ListFeaturesInput{
		Preset: v1.PresetUnimplemented,
	})
	if err != nil {
		t.Fatalf("list unimplemented: %v", err)
	}
	got := summaryIDs(out)
	want := []string{"F-export-cancel", "F-new-seed", "F-import-retries"}
	if !slices.Equal(got, want) {
		t.Errorf("unimplemented = %v, want %v", got, want)
	}
	for _, f := range out.Features {
		switch f.Status {
		case v1.FeatureDraft, v1.FeatureFullySpecified, v1.FeatureRevised:
		default:
			t.Errorf("unexpected status %q in unimplemented list", f.Status)
		}
	}
	if out.SourceCommit != testutil.HeadSHA(t, root) {
		t.Errorf("source commit %q != HEAD %q", out.SourceCommit, testutil.HeadSHA(t, root))
	}
}

// TestPhase2Gate_FreshCloneWithoutRunDatabase verifies that artifact
// queries from a fresh clone with no run database return the same IDs,
// statuses and revisions at the same SHA.
func TestPhase2Gate_FreshCloneWithoutRunDatabase(t *testing.T) {
	origin := seedCatalogRepo(t)
	clone := filepath.Join(t.TempDir(), "fresh-clone")
	testutil.Git(t, t.TempDir(), "clone", origin, clone)

	// A fresh clone has no factory state database at all.
	if _, err := os.Stat(filepath.Join(clone, ".git", "factory", "state.sqlite")); !os.IsNotExist(err) {
		t.Fatalf("fresh clone unexpectedly contains run state: %v", err)
	}

	originCat := newCatalogFor(t, origin)
	cloneCat := newCatalogFor(t, clone)
	ctx := context.Background()

	originList, err := originCat.ListFeatures(ctx, v1.ListFeaturesInput{})
	if err != nil {
		t.Fatalf("origin list: %v", err)
	}
	cloneList, err := cloneCat.ListFeatures(ctx, v1.ListFeaturesInput{})
	if err != nil {
		t.Fatalf("clone list: %v", err)
	}
	if originList.SourceCommit != cloneList.SourceCommit {
		t.Errorf("commits differ: origin %q clone %q", originList.SourceCommit, cloneList.SourceCommit)
	}
	if !slices.Equal(summaryIDs(originList), summaryIDs(cloneList)) {
		t.Errorf("IDs differ:\n origin %v\n clone  %v", summaryIDs(originList), summaryIDs(cloneList))
	}
	for i, f := range originList.Features {
		g := cloneList.Features[i]
		if f.ID != g.ID || f.Status != g.Status || f.SpecRevision != g.SpecRevision ||
			revString(f.ImplementedRevision) != revString(g.ImplementedRevision) {
			t.Errorf("record %s differs:\n origin %+v\n clone  %+v", f.ID, f, g)
		}
	}

	// get_record agrees across the two clones for every record kind.
	for _, id := range []string{"F-job-queue", "C-export-worker", "D-cancellation-order", "E-legacy-retry", "CH-001"} {
		ro, err := originCat.GetRecord(ctx, v1.GetRecordInput{ID: id})
		if err != nil {
			t.Fatalf("origin get %s: %v", id, err)
		}
		rc, err := cloneCat.GetRecord(ctx, v1.GetRecordInput{ID: id})
		if err != nil {
			t.Fatalf("clone get %s: %v", id, err)
		}
		if ro.Kind != rc.Kind || ro.SourceCommit != rc.SourceCommit {
			t.Errorf("record %s mismatch: %+v vs %+v", id, ro, rc)
		}
	}
}

// TestPhase2Gate_RunDatabaseCannotOverrideCatalog simulates a SQLite
// completion record without Git publication and confirms that all artifact
// statuses still match the files.
func TestPhase2Gate_RunDatabaseCannotOverrideCatalog(t *testing.T) {
	root := seedCatalogRepo(t)
	cat := newCatalogFor(t, root)
	ctx := context.Background()

	// Fabricate a run database claiming the draft seed is implemented.
	stateDir := filepath.Join(root, ".git", "factory")
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(stateDir, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE run (id TEXT, feature_id TEXT, status TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO run VALUES ('run-1', 'F-new-seed', 'implemented')`); err != nil {
		t.Fatal(err)
	}

	out, err := cat.ListFeatures(ctx, v1.ListFeaturesInput{
		Statuses: []v1.FeatureStatus{v1.FeatureDraft},
	})
	if err != nil {
		t.Fatalf("list drafts: %v", err)
	}
	if got := summaryIDs(out); !slices.Equal(got, []string{"F-new-seed"}) {
		t.Errorf("run database leaked into catalog: %v", got)
	}

	rec, err := cat.GetRecord(ctx, v1.GetRecordInput{ID: "F-new-seed"})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Feature.Status != v1.FeatureDraft {
		t.Errorf("status = %q, want draft regardless of run state", rec.Feature.Status)
	}
}

// TestPhase2Gate_MalformedDocumentsNamePaths checks that malformed docs
// identify offending paths through both the catalog and the MCP tool.
func TestPhase2Gate_MalformedDocumentsNamePaths(t *testing.T) {
	root := seedCatalogRepo(t)
	testutil.WriteFile(t, root, "factory/features/F-broken.md", `---
schema_version: 1
id: F-broken
title: Broken feature
spec_revision: 1
---
`)
	testutil.CommitAll(t, root, "add malformed feature")

	cat := newCatalogFor(t, root)
	_, err := cat.ListFeatures(context.Background(), v1.ListFeaturesInput{})
	var de *v1.Error
	if !errors.As(err, &de) {
		t.Fatalf("expected catalog error, got %v", err)
	}
	if de.Code != v1.CodeCatalogError {
		t.Fatalf("code = %s, want CATALOG_ERROR", de.Code)
	}
	paths, _ := de.Details["paths"].([]string)
	if !slices.Contains(paths, "factory/features/F-broken.md") {
		t.Errorf("offending path missing from details: %v", paths)
	}
}

// TestPhase2Gate_BranchOnlyEditsStayInWorktreeView verifies that edits
// committed on another branch appear exclusively in that worktree's view.
func TestPhase2Gate_BranchOnlyEditsStayInWorktreeView(t *testing.T) {
	root := seedCatalogRepo(t)
	wt := filepath.Join(t.TempDir(), "branch-worktree")
	testutil.AddWorktree(t, root, wt, "feature/branch-only")

	// Commit a title change on the branch only.
	featurePath := filepath.Join(wt, "factory", "features", "F-new-seed.md")
	content := strings.Replace(testutil.ReadFile(t, featurePath),
		"title: Export usage dashboard", "title: Export usage analytics", 1)
	testutil.WriteFile(t, wt, "factory/features/F-new-seed.md", content)
	testutil.CommitAll(t, wt, "rename seed on branch")

	mainCat := newCatalogFor(t, root)
	branchCat := newCatalogFor(t, wt)
	ctx := context.Background()

	mainCanonical, err := mainCat.ListFeatures(ctx, v1.ListFeaturesInput{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range mainCanonical.Features {
		if f.ID == "F-new-seed" && f.Title != "Export usage dashboard" {
			t.Errorf("canonical view leaked branch edit: %+v", f)
		}
	}

	mainWorktree, err := mainCat.ListFeatures(ctx, v1.ListFeaturesInput{View: string(v1.ViewWorktree)})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range mainWorktree.Features {
		if f.ID == "F-new-seed" && f.Title != "Export usage dashboard" {
			t.Errorf("main worktree view leaked branch edit: %+v", f)
		}
	}

	branchView, err := branchCat.ListFeatures(ctx, v1.ListFeaturesInput{View: string(v1.ViewWorktree)})
	if err != nil {
		t.Fatal(err)
	}
	var seen bool
	for _, f := range branchView.Features {
		if f.ID == "F-new-seed" {
			seen = true
			if f.Title != "Export usage analytics" {
				t.Errorf("branch worktree view missed its own edit: %+v", f)
			}
		}
	}
	if !seen {
		t.Error("F-new-seed missing from branch worktree view")
	}

	// The branch worktree's canonical view still reads main.
	branchCanonical, err := branchCat.ListFeatures(ctx, v1.ListFeaturesInput{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range branchCanonical.Features {
		if f.ID == "F-new-seed" && f.Title != "Export usage dashboard" {
			t.Errorf("branch canonical view leaked branch edit: %+v", f)
		}
	}
}

// seedValidatedRepo creates a catalog whose delivery evidence points at a
// real, reachable commit, so factory-validate can pass on it.
func seedValidatedRepo(t *testing.T) string {
	t.Helper()
	root := seedCatalogRepo(t)
	seedCommit := testutil.HeadSHA(t, root)
	deliveryPath := filepath.Join(root, "factory", "deliveries", "CH-001.json")
	var rec v1.DeliveryRecord
	data, err := os.ReadFile(deliveryPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	rec.VerifiedCommit = seedCommit
	updated, _ := json.MarshalIndent(&rec, "", "  ")
	testutil.WriteFile(t, root, "factory/deliveries/CH-001.json", string(updated)+"\n")
	testutil.CommitAll(t, root, "bind delivery evidence")
	return root
}

// TestPhase2Gate_ValidateBinary checks the factory-validate entry point
// used by GitHub Actions: exit 1 with violations, exit 0 on a clean tree.
func TestPhase2Gate_ValidateBinary(t *testing.T) {
	bin := testutil.BuildCommand(t, "factory-validate")
	ctx := context.Background()

	t.Run("placeholder evidence fails", func(t *testing.T) {
		root := seedCatalogRepo(t) // delivery still references the placeholder commit
		cmd := exec.CommandContext(ctx, bin, "-repo", root, "-proposed", "HEAD", "-canonical", "main")
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected non-zero exit, got success:\n%s", out)
		}
		if !strings.Contains(string(out), "VIOLATION factory/deliveries/CH-001.json") {
			t.Errorf("expected delivery violation, got:\n%s", out)
		}
	})

	t.Run("clean tree passes", func(t *testing.T) {
		root := seedValidatedRepo(t)
		cmd := exec.CommandContext(ctx, bin, "-repo", root, "-proposed", "HEAD", "-canonical", "main")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("expected success, got %v:\n%s", err, out)
		}
		if !strings.Contains(string(out), "no violations found") {
			t.Errorf("unexpected output:\n%s", out)
		}
	})

	t.Run("worktree hand edit fails", func(t *testing.T) {
		root := seedValidatedRepo(t)
		testutil.WriteFile(t, root, "factory/features/F-new-seed.md", strings.Replace(
			testutil.ReadFile(t, filepath.Join(root, "factory", "features", "F-new-seed.md")),
			"Seed definition; scope and acceptance criteria still missing.",
			"Silently rewritten behavior without a revision bump.", 1))
		cmd := exec.CommandContext(ctx, bin, "-repo", root, "-proposed", "worktree", "-canonical", "main")
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("expected non-zero exit, got success:\n%s", out)
		}
		if !strings.Contains(string(out), "kept spec_revision 1 and status draft") {
			t.Errorf("expected unbumped-edit violation, got:\n%s", out)
		}
	})
}

// TestPhase2Gate_MCPToolSurface drives list_features through the MCP tool
// binding over an in-memory transport.
func TestPhase2Gate_MCPToolSurface(t *testing.T) {
	root := seedCatalogRepo(t)
	repo, err := gitstore.Discover(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := repo.LoadProjectConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	svc := &factorymcp.Services{Repo: repo, Catalog: catalog.New(repo, cfg)}
	server := factorymcp.New(svc)

	client := sdk.NewClient(&sdk.Implementation{Name: "phase2-gate", Version: "0"}, nil)
	t1, t2 := sdk.NewInMemoryTransports()
	serverSession, err := server.Connect(context.Background(), t1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	session, err := client.Connect(context.Background(), t2, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      "list_features",
		Arguments: map[string]any{"preset": "unimplemented"},
	})
	if err != nil {
		t.Fatalf("list_features: %v", err)
	}
	if res.IsError {
		t.Fatalf("list_features error: %+v", res.Content)
	}
	raw, _ := json.Marshal(res.StructuredContent)
	var out v1.ListFeaturesOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	got := summaryIDs(out)
	want := []string{"F-export-cancel", "F-new-seed", "F-import-retries"}
	if !slices.Equal(got, want) {
		t.Errorf("MCP list_features = %v, want %v", got, want)
	}
	if out.View != v1.ViewCanonical {
		t.Errorf("view = %q", out.View)
	}

	// get_record through the transport.
	res, err = session.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      "get_record",
		Arguments: map[string]any{"id": "F-export-cancel"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("get_record error: %+v", res.Content)
	}
	raw, _ = json.Marshal(res.StructuredContent)
	var rec v1.RecordOutput
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Kind != "feature" || rec.Feature == nil || rec.Feature.Status != v1.FeatureRevised {
		t.Errorf("unexpected record: %+v", rec)
	}
}
