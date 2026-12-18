package integration

import (
	"strings"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// TestConfigureProjectBootstrap drives the full bootstrap acceptance: an
// unconfigured repository reaches an active project-definition run using
// only the documented tool surface.
func TestConfigureProjectBootstrap(t *testing.T) {
	root := testutil.NewRepo(t)
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	// The repository starts unconfigured and catalog tools refuse.
	info := callTyped[v1.FactoryInfoOutput](t, server, "factory_info", map[string]any{})
	if info.Configured {
		t.Fatalf("repository unexpectedly configured: %+v", info)
	}
	if info.ConfigSource != string(gitstore.ConfigMissing) {
		t.Errorf("config source = %q, want missing", info.ConfigSource)
	}
	res := server.call(t, "list_features", map[string]any{})
	if isError, _ := res["isError"].(bool); !isError {
		t.Errorf("list_features accepted an unconfigured repository: %+v", res)
	} else if code := errorCode(t, res); code != string(v1.CodeInvalidRequest) {
		t.Errorf("list_features error code = %s, want INVALID_REQUEST", code)
	}

	// configure_project writes, commits and resolves the configuration.
	out := callTyped[v1.ConfigureProjectOutput](t, server, "configure_project", map[string]any{
		"request_id": "cfg-boot",
	})
	if !out.Info.Configured {
		t.Fatalf("factory_info still unconfigured after configure: %+v", out.Info)
	}
	if !gitstore.ValidUUID(out.Info.ProjectID) {
		t.Errorf("generated project_id %q is not a UUID", out.Info.ProjectID)
	}
	if out.Info.CanonicalBranch != "main" {
		t.Errorf("canonical_branch = %q, want main", out.Info.CanonicalBranch)
	}
	if out.Commit != testutil.HeadSHA(t, root) {
		t.Errorf("commit %q != HEAD %q", out.Commit, testutil.HeadSHA(t, root))
	}
	committed, err := testutil.GitTry(root, "show", "HEAD:factory/project.yaml")
	if err != nil {
		t.Fatalf("factory/project.yaml not committed: %v", err)
	}
	if !strings.Contains(committed, "schema_version: 1") || !strings.Contains(committed, out.Info.ProjectID) {
		t.Errorf("committed config unexpected: %q", committed)
	}

	// The replay of the same request answers from the receipt.
	replay := callTyped[v1.ConfigureProjectOutput](t, server, "configure_project", map[string]any{
		"request_id": "cfg-boot",
	})
	if !replay.RequestReused || replay.Commit != out.Commit ||
		replay.Info.ProjectID != out.Info.ProjectID {
		t.Errorf("replay differs: %+v", replay)
	}

	// A fresh request refuses to overwrite without replace.
	res = server.call(t, "configure_project", map[string]any{"request_id": "cfg-again"})
	if isError, _ := res["isError"].(bool); !isError {
		t.Errorf("configure_project overwrote an existing configuration: %+v", res)
	} else if code := errorCode(t, res); code != string(v1.CodeConflict) {
		t.Errorf("overwrite error code = %s, want CONFLICT", code)
	}

	// The same server session picks the configuration up immediately.
	info = callTyped[v1.FactoryInfoOutput](t, server, "factory_info", map[string]any{})
	if !info.Configured || info.ProjectID != out.Info.ProjectID {
		t.Errorf("session did not pick up the configuration: %+v", info)
	}

	// With the project configured, the project-definition run starts.
	run := callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key": "project-definition",
		"request_id":   "start-boot",
	})
	if run.RunID == "" {
		t.Fatalf("start_run after bootstrap did not start a run: %+v", run)
	}
	if run.ProjectID != out.Info.ProjectID {
		t.Errorf("run project %q != configured project %q", run.ProjectID, out.Info.ProjectID)
	}
}

// TestConfigureProjectExplicitFields exercises the optional inputs: an
// explicit project id, remote and replace.
func TestConfigureProjectExplicitFields(t *testing.T) {
	root := testutil.NewRepo(t)
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	first := callTyped[v1.ConfigureProjectOutput](t, server, "configure_project", map[string]any{
		"request_id": "cfg-x1",
		"project_id": "3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d",
		"remote":     "origin/main",
	})
	if first.Info.ProjectID != "3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d" {
		t.Errorf("explicit project_id not honored: %+v", first.Info)
	}
	if first.Info.Remote != "origin/main" {
		t.Errorf("remote not honored: %+v", first.Info)
	}

	replaced := callTyped[v1.ConfigureProjectOutput](t, server, "configure_project", map[string]any{
		"request_id": "cfg-x2",
		"replace":    true,
	})
	if !replaced.Replaced {
		t.Error("replace not reported")
	}
	if replaced.Info.ProjectID == first.Info.ProjectID {
		t.Error("replacement reused the old project id")
	}
	if replaced.Info.CanonicalBranch != "main" {
		t.Errorf("replacement canonical_branch = %q, want main", replaced.Info.CanonicalBranch)
	}

	// A non-UUID project id is rejected without touching the repository.
	res := server.call(t, "configure_project", map[string]any{
		"request_id": "cfg-x3", "project_id": "nope", "replace": true,
	})
	if isError, _ := res["isError"].(bool); !isError {
		t.Errorf("non-UUID project_id accepted: %+v", res)
	} else if code := errorCode(t, res); code != string(v1.CodeInvalidRequest) {
		t.Errorf("non-UUID error code = %s, want INVALID_REQUEST", code)
	}
}

// TestConfigureProjectFreshRepository bootstraps a repository without any
// commit: the configuration commit is the first one and the unborn branch
// serves as the default canonical branch.
func TestConfigureProjectFreshRepository(t *testing.T) {
	root := t.TempDir()
	testutil.Git(t, root, "init", "-b", "main", ".")
	testutil.Git(t, root, "config", "user.name", "factory-test")
	testutil.Git(t, root, "config", "user.email", "factory-test@example.com")
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	out := callTyped[v1.ConfigureProjectOutput](t, server, "configure_project", map[string]any{
		"request_id": "cfg-fresh",
	})
	if out.Info.CanonicalBranch != "main" {
		t.Errorf("canonical_branch = %q, want main", out.Info.CanonicalBranch)
	}
	if out.Commit != testutil.HeadSHA(t, root) {
		t.Errorf("commit %q != HEAD %q", out.Commit, testutil.HeadSHA(t, root))
	}
	if _, err := testutil.GitTry(root, "show", "HEAD:factory/project.yaml"); err != nil {
		t.Errorf("configuration not committed: %v", err)
	}

	// The fresh project accepts a run.
	run := callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key": "project-definition",
		"request_id":   "start-fresh",
	})
	if run.RunID == "" {
		t.Fatalf("start_run on a freshly configured repository failed: %+v", run)
	}
}
