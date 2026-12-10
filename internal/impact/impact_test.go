package impact_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cfagiani/personal-software-factory/internal/catalog"
	"github.com/cfagiani/personal-software-factory/internal/impact"
)

// fixtureSnapshot parses the shipped good catalog fixture.
func fixtureSnapshot(t *testing.T) *catalog.CatalogSnapshot {
	t.Helper()
	root := filepath.Join("..", "..", "internal", "catalog", "testdata", "good", "factory")
	files := map[string][]byte{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(filepath.Join("..", "..", "internal", "catalog", "testdata", "good"), path)
		if relErr != nil {
			return relErr
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		files[filepath.ToSlash(rel)] = data
		return nil
	})
	if err != nil {
		t.Fatalf("walk fixture: %v", err)
	}
	snap := catalog.ParseFiles(files, "abc123", "main", "canonical")
	if len(snap.Errors) != 0 {
		t.Fatalf("fixture has catalog errors: %+v", snap.Errors)
	}
	return snap
}

func candidateOf(cands []impact.Candidate, id string) *impact.Candidate {
	for i := range cands {
		if cands[i].FeatureID == id {
			return &cands[i]
		}
	}
	return nil
}

func TestGraphDiscoverySharesInterfaceAndDecision(t *testing.T) {
	snap := fixtureSnapshot(t)
	cands := impact.Discover(snap, impact.Seeds{FeatureIDs: []string{"F-import-retries"}})

	root := candidateOf(cands, "F-import-retries")
	if root == nil || root.FoundVia != impact.ViaRoot {
		t.Fatalf("root missing or misclassified: %+v", cands)
	}
	if root.Reason == "" {
		t.Error("root must carry a reason")
	}

	other := candidateOf(cands, "F-export-cancel")
	if other == nil {
		t.Fatalf("shared-interface feature missing: %+v", cands)
	}
	if other.FoundVia != impact.ViaGraph {
		t.Errorf("FoundVia = %q, want graph", other.FoundVia)
	}
	if other.Reason == "" {
		t.Error("graph candidate must explain the connection")
	}
	if other.PinnedRevision != 3 {
		t.Errorf("pinned revision = %d, want 3", other.PinnedRevision)
	}
	if other.Status != "revised" {
		t.Errorf("status = %q, want revised", other.Status)
	}
}

func TestComponentSeedFindsUsers(t *testing.T) {
	snap := fixtureSnapshot(t)
	cands := impact.Discover(snap, impact.Seeds{Components: []string{"C-export-worker"}})
	other := candidateOf(cands, "F-export-cancel")
	if other == nil || other.FoundVia != impact.ViaGraph {
		t.Fatalf("component seed did not find its user: %+v", cands)
	}
}

func TestLexicalDiscovery(t *testing.T) {
	snap := fixtureSnapshot(t)
	// "scheduled" appears only in the export cancellation spec.
	cands := impact.Discover(snap, impact.Seeds{Keywords: []string{"scheduled"}})
	other := candidateOf(cands, "F-export-cancel")
	if other == nil || other.FoundVia != impact.ViaLexical {
		t.Fatalf("lexical candidate missing or misclassified: %+v", cands)
	}
	if imp := candidateOf(cands, "F-import-retries"); imp != nil {
		t.Errorf("unrelated feature matched lexically: %+v", imp)
	}
	if q := candidateOf(cands, "F-job-queue"); q != nil {
		t.Errorf("unrelated feature matched lexically: %+v", q)
	}
}

func TestStrongestEvidenceWins(t *testing.T) {
	snap := fixtureSnapshot(t)
	// F-export-cancel is both the lexical match and a graph neighbour.
	cands := impact.Discover(snap, impact.Seeds{
		FeatureIDs: []string{"F-import-retries"},
		Keywords:   []string{"queued"},
	})
	other := candidateOf(cands, "F-export-cancel")
	if other == nil || other.FoundVia != impact.ViaGraph {
		t.Fatalf("graph evidence should win over lexical: %+v", cands)
	}
}

func TestUnknownSeedsAreIgnored(t *testing.T) {
	snap := fixtureSnapshot(t)
	cands := impact.Discover(snap, impact.Seeds{
		FeatureIDs: []string{"F-ghost"},
		Components: []string{"C-ghost"},
		Interfaces: []string{"I-ghost"},
	})
	if len(cands) != 0 {
		t.Errorf("unknown seeds produced candidates: %+v", cands)
	}
}

func TestDigestMatchesFileContent(t *testing.T) {
	snap := fixtureSnapshot(t)
	cands := impact.Discover(snap, impact.Seeds{FeatureIDs: []string{"F-export-cancel"}})
	rec := snap.FeatureByID("F-export-cancel")
	if rec == nil {
		t.Fatal("fixture feature missing")
	}
	c := candidateOf(cands, "F-export-cancel")
	if c == nil {
		t.Fatal("candidate missing")
	}
	if c.Digest != snap.FileDigest(rec.Path) || len(c.Digest) != 64 {
		t.Errorf("digest %q does not match file digest %q", c.Digest, snap.FileDigest(rec.Path))
	}
	if impact.FileDigest([]byte("x")) != "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881" {
		t.Error("FileDigest is not stable sha256")
	}
}

func TestCycleTerminates(t *testing.T) {
	snap := fixtureSnapshot(t)
	// The two cancellation features reference each other through shared
	// decisions and interfaces, and both depend on F-job-queue; discovery
	// must visit each feature once and terminate.
	cands := impact.Discover(snap, impact.Seeds{FeatureIDs: []string{"F-import-retries", "F-export-cancel"}})
	ids := map[string]bool{}
	for _, c := range cands {
		ids[c.FeatureID] = true
	}
	if len(cands) != 3 || !ids["F-import-retries"] || !ids["F-export-cancel"] || !ids["F-job-queue"] {
		t.Fatalf("expected the two cancellation features plus their dependency, got %+v", cands)
	}
}
