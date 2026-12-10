package integration

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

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

// TestValidateBinary checks the factory-validate entry point used by GitHub
// Actions: exit 1 with violations, exit 0 on a clean tree.
func TestValidateBinary(t *testing.T) {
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
