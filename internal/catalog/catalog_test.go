package catalog_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/catalog"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

const projectYAML = `schema_version: 1
project_id: 3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d
canonical_branch: main
`

// newCatalogRepo builds a temporary Git repository containing the given
// testdata tree plus factory/project.yaml, committed on main.
func newCatalogRepo(t *testing.T, tree string) (string, *catalog.Catalog) {
	t.Helper()
	root := testutil.NewRepo(t)
	copyTree(t, filepath.Join("testdata", tree, "factory"), filepath.Join(root, "factory"))
	testutil.WriteFile(t, root, "factory/project.yaml", projectYAML)
	testutil.CommitAll(t, root, "seed catalog")

	repo, err := gitstore.Discover(context.Background(), root)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	cfg, _, err := repo.LoadProjectConfig(context.Background())
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	return root, catalog.New(repo, cfg)
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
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
		t.Fatalf("copy tree %s: %v", src, err)
	}
}

func ids(features []v1.FeatureSummary) []string {
	out := make([]string, 0, len(features))
	for _, f := range features {
		out = append(out, f.ID)
	}
	return out
}

func TestListFeaturesUnimplementedPreset(t *testing.T) {
	_, cat := newCatalogRepo(t, "good")
	out, err := cat.ListFeatures(context.Background(), v1.ListFeaturesInput{
		Preset: v1.PresetUnimplemented,
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	got := ids(out.Features)
	want := []string{"F-export-cancel", "F-import-retries", "F-new-seed"}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("unimplemented preset = %v, want %v", got, want)
	}
	if out.TotalMatched != 3 {
		t.Errorf("total matched = %d, want 3", out.TotalMatched)
	}
	if out.View != v1.ViewCanonical || out.SourceRef != "main" || out.SourceCommit == "" {
		t.Errorf("source metadata wrong: %+v", out)
	}
	// Sorted by case-folded title then ID.
	titles := make([]string, 0, len(out.Features))
	for _, f := range out.Features {
		titles = append(titles, f.Title)
	}
	wantTitles := []string{"Cancel a queued export", "Export usage dashboard", "Import retries honour cancellation"}
	if !slices.Equal(titles, wantTitles) {
		t.Errorf("sort order = %v, want %v", titles, wantTitles)
	}
}

func TestListFeaturesReadyPreset(t *testing.T) {
	_, cat := newCatalogRepo(t, "good")
	out, err := cat.ListFeatures(context.Background(), v1.ListFeaturesInput{
		Preset: v1.PresetReady,
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	got := ids(out.Features)
	want := []string{"F-export-cancel", "F-import-retries"}
	if !slices.Equal(got, want) {
		t.Errorf("ready preset = %v, want %v", got, want)
	}
}

func TestListFeaturesFilters(t *testing.T) {
	_, cat := newCatalogRepo(t, "good")
	ctx := context.Background()

	t.Run("component", func(t *testing.T) {
		out, err := cat.ListFeatures(ctx, v1.ListFeaturesInput{Component: "C-import-worker"})
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(out.Features); !slices.Equal(got, []string{"F-import-retries"}) {
			t.Errorf("component filter = %v", got)
		}
	})

	t.Run("title substring", func(t *testing.T) {
		out, err := cat.ListFeatures(ctx, v1.ListFeaturesInput{TitleContains: "JOB QUEUE"})
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(out.Features); !slices.Equal(got, []string{"F-job-queue"}) {
			t.Errorf("title filter = %v", got)
		}
	})

	t.Run("explicit statuses", func(t *testing.T) {
		out, err := cat.ListFeatures(ctx, v1.ListFeaturesInput{
			Statuses: []v1.FeatureStatus{v1.FeatureImplemented},
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(out.Features); !slices.Equal(got, []string{"F-job-queue"}) {
			t.Errorf("status filter = %v", got)
		}
	})

	t.Run("invalid status", func(t *testing.T) {
		_, err := cat.ListFeatures(ctx, v1.ListFeaturesInput{
			Statuses: []v1.FeatureStatus{"shipped"},
		})
		var de *v1.Error
		if !errors.As(err, &de) || de.Code != v1.CodeInvalidRequest {
			t.Errorf("expected invalid request, got %v", err)
		}
	})

	t.Run("empty result after successful scan", func(t *testing.T) {
		out, err := cat.ListFeatures(ctx, v1.ListFeaturesInput{TitleContains: "zzz-no-match"})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Features) != 0 || out.TotalMatched != 0 {
			t.Errorf("expected empty valid result, got %+v", out)
		}
	})
}

func TestListFeaturesPagination(t *testing.T) {
	_, cat := newCatalogRepo(t, "good")
	ctx := context.Background()

	page1, err := cat.ListFeatures(ctx, v1.ListFeaturesInput{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page1.Features) != 2 || page1.NextCursor == "" {
		t.Fatalf("page1 = %+v", page1)
	}
	page2, err := cat.ListFeatures(ctx, v1.ListFeaturesInput{Limit: 2, Cursor: page1.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Features) != 2 || page2.NextCursor != "" {
		t.Fatalf("page2 = %+v", page2)
	}
	all := append(ids(page1.Features), ids(page2.Features)...)
	want := []string{"F-export-cancel", "F-new-seed", "F-import-retries", "F-job-queue"}
	if !slices.Equal(all, want) {
		t.Errorf("paged ids = %v, want %v", all, want)
	}

	if _, err := cat.ListFeatures(ctx, v1.ListFeaturesInput{Cursor: "not-a-cursor"}); err == nil {
		t.Error("expected invalid cursor error")
	}
}

func TestListFeaturesWorktreeViewShowsUnpublishedEdits(t *testing.T) {
	root, cat := newCatalogRepo(t, "good")
	ctx := context.Background()

	canonical, err := cat.ListFeatures(ctx, v1.ListFeaturesInput{})
	if err != nil {
		t.Fatal(err)
	}

	// Unpublished edit in the calling worktree.
	edited := strings.Replace(
		testutil.ReadFile(t, filepath.Join(root, "factory", "features", "F-new-seed.md")),
		"title: Export usage dashboard", "title: Export usage analytics", 1)
	testutil.WriteFile(t, root, "factory/features/F-new-seed.md", edited)

	worktree, err := cat.ListFeatures(ctx, v1.ListFeaturesInput{View: string(v1.ViewWorktree)})
	if err != nil {
		t.Fatal(err)
	}
	if worktree.View != v1.ViewWorktree {
		t.Errorf("worktree view not labeled: %+v", worktree)
	}
	if testutil.RealPath(t, worktree.SourceRef) != testutil.RealPath(t, root) {
		t.Errorf("worktree source ref = %q, want %q", worktree.SourceRef, root)
	}
	var found bool
	for _, f := range worktree.Features {
		if f.ID == "F-new-seed" && f.Title == "Export usage analytics" {
			found = true
		}
	}
	if !found {
		t.Errorf("worktree view missed the unpublished edit: %+v", worktree.Features)
	}

	// The canonical view is unaffected by the uncommitted edit, including
	// through the commit-keyed cache.
	after, err := cat.ListFeatures(ctx, v1.ListFeaturesInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Features) != len(canonical.Features) {
		t.Errorf("canonical view changed after unpublished edit: %+v", after.Features)
	}
	for i, f := range after.Features {
		if f.ID != canonical.Features[i].ID || f.Title != canonical.Features[i].Title {
			t.Errorf("canonical view picked up unpublished edit: %+v vs %+v", f, canonical.Features[i])
		}
	}
}

func TestGetRecordKinds(t *testing.T) {
	_, cat := newCatalogRepo(t, "good")
	ctx := context.Background()

	t.Run("feature", func(t *testing.T) {
		out, err := cat.GetRecord(ctx, v1.GetRecordInput{ID: "F-export-cancel"})
		if err != nil {
			t.Fatal(err)
		}
		if out.Kind != "feature" || out.Feature == nil {
			t.Fatalf("unexpected record: %+v", out)
		}
		if out.Feature.Status != v1.FeatureRevised || out.Feature.SpecRevision != 3 ||
			out.Feature.ImplementedRevision == nil || *out.Feature.ImplementedRevision != 2 {
			t.Errorf("feature record wrong: %+v", out.Feature)
		}
		if !strings.Contains(out.Feature.Body, "AC-2") {
			t.Errorf("body missing criteria: %q", out.Feature.Body)
		}
	})

	t.Run("component", func(t *testing.T) {
		out, err := cat.GetRecord(ctx, v1.GetRecordInput{ID: "C-export-worker"})
		if err != nil {
			t.Fatal(err)
		}
		if out.Kind != "component" || out.Artifact == nil || out.Artifact.Lifecycle != v1.LifecycleAccepted {
			t.Fatalf("unexpected record: %+v", out)
		}
	})

	t.Run("exception carries scope and expiry", func(t *testing.T) {
		out, err := cat.GetRecord(ctx, v1.GetRecordInput{ID: "E-legacy-retry"})
		if err != nil {
			t.Fatal(err)
		}
		if out.Artifact == nil || out.Artifact.Scope == "" || out.Artifact.Expires == "" {
			t.Fatalf("exception missing scope/expiry: %+v", out.Artifact)
		}
		if out.Artifact.IsExpired("2026-02-01T00:00:00Z") {
			t.Error("exception expired too early")
		}
		if !out.Artifact.IsExpired("2026-04-01T00:00:00Z") {
			t.Error("exception should be expired after its expiry date")
		}
	})

	t.Run("delivery", func(t *testing.T) {
		out, err := cat.GetRecord(ctx, v1.GetRecordInput{ID: "CH-001"})
		if err != nil {
			t.Fatal(err)
		}
		if out.Kind != "delivery" || out.Delivery == nil || len(out.Delivery.Features) != 1 {
			t.Fatalf("unexpected record: %+v", out)
		}
	})

	t.Run("not found", func(t *testing.T) {
		_, err := cat.GetRecord(ctx, v1.GetRecordInput{ID: "F-nope"})
		var de *v1.Error
		if !errors.As(err, &de) || de.Code != v1.CodeNotFound {
			t.Errorf("expected NOT_FOUND, got %v", err)
		}
	})
}

func TestSearchMemory(t *testing.T) {
	_, cat := newCatalogRepo(t, "good")
	ctx := context.Background()

	out, err := cat.SearchMemory(ctx, v1.SearchMemoryInput{Query: "cancel"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Matches) == 0 {
		t.Fatal("expected matches for 'cancel'")
	}
	var foundFeature, foundDecision bool
	for _, m := range out.Matches {
		if m.ID == "F-export-cancel" &&
			(strings.HasPrefix(m.Reason, "title") || strings.HasPrefix(m.Reason, "id ")) {
			foundFeature = true
		}
		if m.ID == "D-cancellation-order" {
			foundDecision = true
		}
	}
	if !foundFeature {
		t.Errorf("feature match missing: %+v", out.Matches)
	}
	if !foundDecision {
		t.Errorf("decision match missing: %+v", out.Matches)
	}

	// A body-only term still produces a snippet with a match reason.
	bodyHits, err := cat.SearchMemory(ctx, v1.SearchMemoryInput{Query: "honours cancellation"})
	if err != nil {
		t.Fatal(err)
	}
	var bodyHit bool
	for _, m := range bodyHits.Matches {
		if m.Reason == "body match" && m.Snippet != "" {
			bodyHit = true
		}
	}
	if !bodyHit {
		t.Errorf("expected a body match with snippet: %+v", bodyHits.Matches)
	}

	kinds, err := cat.SearchMemory(ctx, v1.SearchMemoryInput{Query: "retry", Kinds: []string{"decision"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range kinds.Matches {
		if m.Kind != "decision" {
			t.Errorf("kind filter leaked %s", m.Kind)
		}
	}

	if _, err := cat.SearchMemory(ctx, v1.SearchMemoryInput{Query: "  "}); err == nil {
		t.Error("expected error for empty query")
	}
}

func TestCatalogErrorsNameOffendingPaths(t *testing.T) {
	cases := map[string][]string{
		"missing-status":          {"factory/features/F-x.md"},
		"duplicate-id":            {"factory/features/F-dup-a.md", "factory/features/F-dup-b.md"},
		"contradictory-revision":  {"factory/features/F-x.md"},
		"bad-frontmatter":         {"factory/features/F-x.md"},
		"bad-yaml":                {"factory/features/F-x.md"},
	}
	for name, wantPaths := range cases {
		t.Run(name, func(t *testing.T) {
			_, cat := newCatalogRepo(t, "bad/"+name)
			_, err := cat.ListFeatures(context.Background(), v1.ListFeaturesInput{})
			var de *v1.Error
			if !errors.As(err, &de) || de.Code != v1.CodeCatalogError {
				t.Fatalf("expected CATALOG_ERROR, got %v", err)
			}
			paths, _ := de.Details["paths"].([]string)
			for _, want := range wantPaths {
				if !slices.Contains(paths, want) {
					t.Errorf("error paths %v missing %s", paths, want)
				}
			}
		})
	}
}

func TestSnapshotReadsFixtureBytes(t *testing.T) {
	root, _ := newCatalogRepo(t, "good")
	repo, err := gitstore.Discover(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := repo.Snapshot(context.Background(), "main")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Commit != testutil.HeadSHA(t, root) {
		t.Errorf("snapshot commit %q != HEAD %q", snap.Commit, testutil.HeadSHA(t, root))
	}
	data, ok := snap.Files["factory/features/F-export-cancel.md"]
	if !ok {
		t.Fatalf("snapshot missing feature file; have %d files", len(snap.Files))
	}
	if !strings.Contains(string(data), "id: F-export-cancel") {
		t.Errorf("snapshot bytes wrong: %q", data[:80])
	}
	// project.yaml is part of the factory tree snapshot.
	if _, ok := snap.Files["factory/project.yaml"]; !ok {
		t.Error("snapshot missing factory/project.yaml")
	}
}