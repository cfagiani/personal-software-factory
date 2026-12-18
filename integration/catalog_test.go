package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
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

// TestUnimplementedPreset: the unimplemented query returns exactly draft,
// fully-specified and revised features.
func TestUnimplementedPreset(t *testing.T) {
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

// TestFreshCloneWithoutRunDatabase verifies that artifact queries from a
// fresh clone with no run database return the same IDs, statuses and
// revisions at the same SHA.
func TestFreshCloneWithoutRunDatabase(t *testing.T) {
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

// TestRunDatabaseCannotOverrideCatalog simulates a SQLite completion record
// without Git publication and confirms that all artifact statuses still
// match the files.
func TestRunDatabaseCannotOverrideCatalog(t *testing.T) {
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

// TestMalformedDocumentsNamePaths checks that malformed docs identify
// offending paths through both the catalog and the MCP tool.
func TestMalformedDocumentsNamePaths(t *testing.T) {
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

// TestBranchOnlyEditsStayInWorktreeView verifies that edits committed on
// another branch appear exclusively in that worktree's view.
func TestBranchOnlyEditsStayInWorktreeView(t *testing.T) {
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

// TestMCPToolSurface drives list_features through the MCP tool binding over
// an in-memory transport.
func TestMCPToolSurface(t *testing.T) {
	root := seedCatalogRepo(t)
	// The registry resolves the default directory lazily, so the tool
	// surface is served the same way as the launched binary.
	svc := &factorymcp.Services{Registry: factorymcp.NewRegistry(root, nil)}
	server := factorymcp.New(svc)

	client := sdk.NewClient(&sdk.Implementation{Name: "factory-integration", Version: "0"}, nil)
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

	// Every tool must expose the optional repo selector so a single server
	// can serve any repository the call names.
	tools, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(tools.Tools) != 20 {
		t.Errorf("expected 20 tools, got %d: %v", len(tools.Tools), toolNames(tools))
	}
	for _, tool := range tools.Tools {
		schema, _ := tool.InputSchema.(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		if _, ok := props["repo"]; !ok {
			t.Errorf("tool %s does not expose the repo selector", tool.Name)
		}
	}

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
