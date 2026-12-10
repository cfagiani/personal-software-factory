package validate_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
	"github.com/cfagiani/personal-software-factory/internal/validate"
)

const projectYAML = `schema_version: 1
project_id: 3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d
canonical_branch: main
`

// seedValidatedRepo creates a repository whose catalog passes validation:
// the delivery record's verified commit is rewritten to a real commit that
// stays reachable from main.
func seedValidatedRepo(t *testing.T) string {
	t.Helper()
	root := testutil.NewRepo(t)
	copyTree(t, filepath.Join("..", "catalog", "testdata", "good", "factory"), filepath.Join(root, "factory"))
	testutil.WriteFile(t, root, "factory/project.yaml", projectYAML)
	testutil.CommitAll(t, root, "seed catalog")

	// Point the delivery evidence at the real seed commit.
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
		t.Fatalf("copy tree: %v", err)
	}
}

func compareWorktree(t *testing.T, root string) *validate.Result {
	t.Helper()
	repo, err := gitstore.Discover(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	result, err := validate.Compare(context.Background(), repo, validate.Options{
		Proposed:  "worktree",
		Canonical: "main",
	})
	if err != nil {
		t.Fatalf("compare: %v", err)
	}
	return result
}

func editFile(t *testing.T, root, rel, from, to string) {
	t.Helper()
	path := filepath.Join(root, rel)
	content := strings.Replace(testutil.ReadFile(t, path), from, to, 1)
	if content == testutil.ReadFile(t, path) {
		t.Fatalf("pattern %q not found in %s", from, rel)
	}
	testutil.WriteFile(t, root, rel, content)
}

func TestCleanCatalogPasses(t *testing.T) {
	root := seedValidatedRepo(t)
	result := compareWorktree(t, root)
	if len(result.Violations) != 0 {
		t.Errorf("expected no violations, got %+v", result.Violations)
	}
}

func TestSubstantiveEditWithoutBumpFails(t *testing.T) {
	root := seedValidatedRepo(t)
	editFile(t, root, "factory/features/F-new-seed.md",
		"Seed definition; scope and acceptance criteria still missing.",
		"Seed definition with silently rewritten behavior: exports expire after 24h.")
	result := compareWorktree(t, root)
	if !hasViolationContaining(result, "kept spec_revision 1 and status draft") {
		t.Errorf("expected unbumped-edit violation, got %+v", result.Violations)
	}
}

func TestEditorialChangeWithRationalePasses(t *testing.T) {
	root := seedValidatedRepo(t)
	// Punctuation fix recorded as an explicit editorial change.
	editFile(t, root, "factory/features/F-new-seed.md",
		"Seed definition; scope and acceptance criteria still missing.",
		"Seed definition; scope and acceptance criteria are still missing.")
	editFile(t, root, "factory/features/F-new-seed.md",
		"spec_revision: 1",
		"spec_revision: 1\nchange_type: editorial\nchange_rationale: punctuation fix")
	result := compareWorktree(t, root)
	if len(result.Violations) != 0 {
		t.Errorf("editorial change should pass, got %+v", result.Violations)
	}
}

func TestWhitespaceOnlyLayoutChangePasses(t *testing.T) {
	root := seedValidatedRepo(t)
	path := filepath.Join(root, "factory", "features", "F-new-seed.md")
	content := testutil.ReadFile(t, path)
	testutil.WriteFile(t, root, "factory/features/F-new-seed.md",
		strings.ReplaceAll(content, "\n\n## Outcome", "\n\n\n## Outcome"))
	result := compareWorktree(t, root)
	if len(result.Violations) != 0 {
		t.Errorf("pure layout change should pass, got %+v", result.Violations)
	}
}

func TestIllegalStatusTransitionFails(t *testing.T) {
	root := seedValidatedRepo(t)
	// Hand-edit a draft straight to implemented.
	editFile(t, root, "factory/features/F-new-seed.md",
		"status: draft", "status: implemented")
	editFile(t, root, "factory/features/F-new-seed.md",
		"spec_revision: 1", "spec_revision: 1\nimplemented_revision: 1")
	result := compareWorktree(t, root)
	if !hasViolationContaining(result, "status transition draft → implemented is not permitted") {
		t.Errorf("expected transition violation, got %+v", result.Violations)
	}
	if !hasViolationContaining(result, "no delivery record covers revision 1") {
		t.Errorf("expected delivery evidence violation, got %+v", result.Violations)
	}
}

func TestImplementedWithoutDeliveryEvidenceFails(t *testing.T) {
	root := seedValidatedRepo(t)
	// Break the evidence binding for the implemented feature.
	editFile(t, root, "factory/deliveries/CH-001.json",
		`"implemented_revision": 2`, `"implemented_revision": 1`)
	result := compareWorktree(t, root)
	if !hasViolationContaining(result, "no delivery record covers revision 2") {
		t.Errorf("expected evidence violation, got %+v", result.Violations)
	}
}

func TestDeletingAcceptedDocumentFails(t *testing.T) {
	root := seedValidatedRepo(t)
	if err := os.Remove(filepath.Join(root, "factory", "decisions", "D-cancellation-order.md")); err != nil {
		t.Fatal(err)
	}
	result := compareWorktree(t, root)
	if !hasViolationContaining(result, "was deleted; supersede it") {
		t.Errorf("expected deletion violation, got %+v", result.Violations)
	}
}

func TestVerifiedCommitUnreachableFails(t *testing.T) {
	root := seedValidatedRepo(t)
	// Point the evidence at a commit that exists but is not an ancestor of
	// main: a side branch commit.
	testutil.Git(t, root, "checkout", "-b", "side", "main")
	testutil.WriteFile(t, root, "side.txt", "side work\n")
	testutil.CommitAll(t, root, "side commit")
	sideCommit := testutil.HeadSHA(t, root)
	testutil.Git(t, root, "checkout", "main")

	deliveryPath := filepath.Join(root, "factory", "deliveries", "CH-001.json")
	var rec v1.DeliveryRecord
	data, err := os.ReadFile(deliveryPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	rec.VerifiedCommit = sideCommit
	updated, _ := json.MarshalIndent(&rec, "", "  ")
	testutil.WriteFile(t, root, "factory/deliveries/CH-001.json", string(updated)+"\n")

	result := compareWorktree(t, root)
	if !hasViolationContaining(result, "is not reachable from canonical main") {
		t.Errorf("expected reachability violation, got %+v", result.Violations)
	}
}

func hasViolationContaining(result *validate.Result, fragment string) bool {
	for _, v := range result.Violations {
		if strings.Contains(v.Message, fragment) {
			return true
		}
	}
	return false
}
