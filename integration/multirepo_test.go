// Tests for the one-server-per-host model: a single factory-mcp process
// launched outside any repository serves every repository through the repo
// input on each tool call. Linked worktrees of a clone share their run state
// through the Git common directory, and the repo selector stays out of
// idempotency payload hashes.
package integration

import (
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// startHostServer launches one server in a plain directory outside any Git
// repository, the way a host registration starts it.
func startHostServer(t *testing.T, bin string, args ...string) *rawServer {
	t.Helper()
	return startRawServer(t, bin, t.TempDir(), args...)
}

// TestOneServerServesManyRepos: one server outside every repository resolves
// two unrelated repositories and one of their linked worktrees through the
// repo input, each against its own project and state database.
func TestOneServerServesManyRepos(t *testing.T) {
	repoA := seedCatalogRepo(t)
	repoB := newProjectRepo(t)
	wtB := filepath.Join(t.TempDir(), "feature-worktree")
	testutil.AddWorktree(t, repoB, wtB, "feature/many")
	bin := testutil.BuildFactoryMCP(t)

	server := startHostServer(t, bin)

	infoA := callTyped[v1.FactoryInfoOutput](t, server, "factory_info", map[string]any{"repo": repoA})
	infoB := callTyped[v1.FactoryInfoOutput](t, server, "factory_info", map[string]any{"repo": repoB})
	infoWT := callTyped[v1.FactoryInfoOutput](t, server, "factory_info", map[string]any{"repo": wtB})

	if !infoA.Configured || !infoB.Configured || !infoWT.Configured {
		t.Fatalf("all repos must be configured: %+v / %+v / %+v", infoA, infoB, infoWT)
	}
	if testutil.RealPath(t, infoA.WorktreeRoot) != testutil.RealPath(t, repoA) {
		t.Errorf("repo A worktree root = %q, want %q", infoA.WorktreeRoot, repoA)
	}
	if testutil.RealPath(t, infoB.WorktreeRoot) != testutil.RealPath(t, repoB) {
		t.Errorf("repo B worktree root = %q, want %q", infoB.WorktreeRoot, repoB)
	}
	if testutil.RealPath(t, infoWT.WorktreeRoot) != testutil.RealPath(t, wtB) {
		t.Errorf("linked worktree root = %q, want %q", infoWT.WorktreeRoot, wtB)
	}
	if infoWT.Branch != "feature/many" {
		t.Errorf("linked branch = %q, want feature/many", infoWT.Branch)
	}
	// The two clones keep separate state databases; the linked worktree
	// shares its clone's through the common directory.
	if infoA.StateDBPath == infoB.StateDBPath {
		t.Errorf("unrelated clones must not share a state db: %q", infoA.StateDBPath)
	}
	if infoB.StateDBPath != infoWT.StateDBPath {
		t.Errorf("linked worktree state db %q != clone %q", infoWT.StateDBPath, infoB.StateDBPath)
	}

	// Catalog queries hit the repository the call names.
	featsA := callTyped[v1.ListFeaturesOutput](t, server, "list_features", map[string]any{
		"repo":   repoA,
		"preset": "unimplemented",
	})
	if len(summaryIDs(featsA)) == 0 {
		t.Error("repo A catalog must list unimplemented features")
	}
	featsB := callTyped[v1.ListFeaturesOutput](t, server, "list_features", map[string]any{
		"repo":   repoB,
		"preset": "unimplemented",
	})
	if len(featsB.Features) != 0 {
		t.Errorf("repo B has an empty catalog, got %+v", featsB.Features)
	}

	// A directory inside a worktree resolves to the same worktree.
	nested := filepath.Join(repoA, "factory")
	infoNested := callTyped[v1.FactoryInfoOutput](t, server, "factory_info", map[string]any{"repo": nested})
	if testutil.RealPath(t, infoNested.WorktreeRoot) != testutil.RealPath(t, repoA) {
		t.Errorf("nested dir resolved to %q, want worktree %q", infoNested.WorktreeRoot, repoA)
	}
}

// TestSharedStateAcrossWorktreesOneServer: a run started through the main
// clone is visible from a linked worktree of the same server, and retrying
// the start from the worktree with the same request ID reuses the run — the
// repo selector is launch context, never request content.
func TestSharedStateAcrossWorktreesOneServer(t *testing.T) {
	root := seedCatalogRepo(t)
	wt := filepath.Join(t.TempDir(), "feature-worktree")
	testutil.AddWorktree(t, root, wt, "feature/shared")
	bin := testutil.BuildFactoryMCP(t)

	server := startHostServer(t, bin)

	startArgs := func(repo string) map[string]any {
		return map[string]any{
			"repo":         repo,
			"workflow_key": "feature-implementation",
			"feature_ids":  []string{"F-new-seed"},
			"request_id":   "req-shared-state",
		}
	}
	run := callTyped[v1.StartRunOutput](t, server, "start_run", startArgs(root))
	if run.RunID == "" {
		t.Fatalf("start_run must succeed: %+v", run)
	}

	// The linked worktree sees the run through the shared state database.
	found := callTyped[v1.FindRunsOutput](t, server, "find_runs", map[string]any{
		"repo":       wt,
		"feature_id": "F-new-seed",
	})
	if len(found.Runs) != 1 || found.Runs[0].RunID != run.RunID {
		t.Fatalf("worktree must see the run started from the main clone: %+v", found.Runs)
	}

	// Retrying the same request from the worktree reuses the run: the repo
	// input never entered the idempotency payload hash.
	retry := callTyped[v1.StartRunOutput](t, server, "start_run", startArgs(wt))
	if retry.RunID != run.RunID {
		t.Errorf("retry from worktree created run %q, want %q", retry.RunID, run.RunID)
	}
	if !retry.RequestReused {
		t.Error("retry from another worktree must reuse the run receipt")
	}
}

// TestRepoSelectorErrors: a repo input that does not resolve to a Git
// worktree, and a call without repo while the server's default directory
// sits outside any repository, both fail as INVALID_REQUEST.
func TestRepoSelectorErrors(t *testing.T) {
	bin := testutil.BuildFactoryMCP(t)
	server := startHostServer(t, bin)

	// A plain directory is not a worktree.
	notRepo := t.TempDir()
	res := server.call(t, "factory_info", map[string]any{"repo": notRepo})
	if isError, _ := res["isError"].(bool); !isError {
		t.Error("expected an error for a non-repo repo input")
	} else if code := errorCode(t, res); code != string(v1.CodeInvalidRequest) {
		t.Errorf("error code = %q, want INVALID_REQUEST", code)
	}

	// Without repo and without a repository default, the call must say so.
	res = server.call(t, "factory_info", map[string]any{})
	if isError, _ := res["isError"].(bool); !isError {
		t.Error("expected an error when no repo is resolvable")
	} else if code := errorCode(t, res); code != string(v1.CodeInvalidRequest) {
		t.Errorf("error code = %q, want INVALID_REQUEST", code)
	} else if msg := errorText(t, res); !strings.Contains(msg, "repo") {
		t.Errorf("error message must point at the repo input: %q", msg)
	}
}

// TestDefaultDirFlag: the -dir flag stays the default for calls that omit
// the repo input, so a host can still pin one repository per registration.
func TestDefaultDirFlag(t *testing.T) {
	root := seedCatalogRepo(t)
	bin := testutil.BuildFactoryMCP(t)

	server := startHostServer(t, bin, "-dir", root)

	info := callTyped[v1.FactoryInfoOutput](t, server, "factory_info", map[string]any{})
	if !info.Configured {
		t.Fatalf("default dir must resolve the project: %+v", info)
	}
	if testutil.RealPath(t, info.WorktreeRoot) != testutil.RealPath(t, root) {
		t.Errorf("worktree root = %q, want %q", info.WorktreeRoot, root)
	}
	feats := callTyped[v1.ListFeaturesOutput](t, server, "list_features", map[string]any{
		"preset": "unimplemented",
	})
	if len(summaryIDs(feats)) == 0 {
		t.Error("default dir must serve catalog queries")
	}
}

// TestLateProjectConfiguration: a session resolved before factory/project.yaml
// existed picks the configuration up once it is committed, without a restart.
func TestLateProjectConfiguration(t *testing.T) {
	root := testutil.NewRepo(t)
	bin := testutil.BuildFactoryMCP(t)
	server := startHostServer(t, bin)

	info := callTyped[v1.FactoryInfoOutput](t, server, "factory_info", map[string]any{"repo": root})
	if info.Configured {
		t.Fatalf("fresh repo must be unconfigured: %+v", info)
	}

	seedProject(t, root)

	info = callTyped[v1.FactoryInfoOutput](t, server, "factory_info", map[string]any{"repo": root})
	if !info.Configured {
		t.Fatalf("committed configuration must be picked up: %+v", info)
	}
	if info.ProjectID != "3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d" {
		t.Errorf("unexpected project id %q", info.ProjectID)
	}
	// Catalog tools work on the now-configured session.
	feats := callTyped[v1.ListFeaturesOutput](t, server, "list_features", map[string]any{
		"repo": root,
	})
	if len(feats.Features) != 0 {
		t.Errorf("fresh project must have an empty catalog: %+v", feats.Features)
	}
}
