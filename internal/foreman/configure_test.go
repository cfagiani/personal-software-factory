package foreman_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/foreman"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// discoverRepo resolves the Git environment of root.
func discoverRepo(t *testing.T, root string) *gitstore.Repo {
	t.Helper()
	repo, err := gitstore.Discover(context.Background(), root)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	return repo
}

func TestConfigureProjectWritesAndCommits(t *testing.T) {
	root := testutil.NewRepo(t)
	ctx := context.Background()

	out, err := foreman.ConfigureProject(ctx, discoverRepo(t, root), nil,
		v1.ConfigureProjectInput{RequestID: "cfg-1"})
	if err != nil {
		t.Fatalf("configure: %v", err)
	}
	if !out.Info.Configured {
		t.Fatalf("factory_info not configured: %+v", out.Info)
	}
	if !gitstore.ValidUUID(out.Info.ProjectID) {
		t.Errorf("project_id %q is not a UUID", out.Info.ProjectID)
	}
	if out.Info.CanonicalBranch != "main" {
		t.Errorf("canonical_branch = %q, want main", out.Info.CanonicalBranch)
	}
	if out.Commit != testutil.HeadSHA(t, root) {
		t.Errorf("commit %q != HEAD %q", out.Commit, testutil.HeadSHA(t, root))
	}
	if out.Replaced {
		t.Error("fresh configuration reported as replaced")
	}

	// The file exists and is committed with Git.
	data, rerr := os.ReadFile(filepath.Join(root, "factory", "project.yaml"))
	if rerr != nil {
		t.Fatalf("read config: %v", rerr)
	}
	cfg, perr := gitstore.ParseProjectConfig(data, "factory/project.yaml")
	if perr != nil {
		t.Fatalf("parse written config: %v", perr)
	}
	if cfg.ProjectID != out.Info.ProjectID || cfg.SchemaVersion != v1.ConfigSchemaVersion {
		t.Errorf("written config mismatch: %+v", cfg)
	}
	if shown, gerr := testutil.GitTry(root, "show", "HEAD:factory/project.yaml"); gerr != nil {
		t.Errorf("config not committed: %v", gerr)
	} else if !strings.Contains(shown, cfg.ProjectID) {
		t.Errorf("committed config does not carry the project id: %q", shown)
	}
}

func TestConfigureProjectIdempotent(t *testing.T) {
	root := testutil.NewRepo(t)
	ctx := context.Background()
	repo := discoverRepo(t, root)
	in := v1.ConfigureProjectInput{RequestID: "cfg-i"}

	first, err := foreman.ConfigureProject(ctx, repo, nil, in)
	if err != nil {
		t.Fatalf("configure: %v", err)
	}
	second, err := foreman.ConfigureProject(ctx, repo, nil, in)
	if err != nil {
		t.Fatalf("configure replay: %v", err)
	}
	if !second.RequestReused {
		t.Error("replay not reused")
	}
	if second.Commit != first.Commit || second.Info.ProjectID != first.Info.ProjectID {
		t.Errorf("replay differs: %+v vs %+v", second, first)
	}

	// A different payload under the same request id conflicts.
	_, err = foreman.ConfigureProject(ctx, repo, nil,
		v1.ConfigureProjectInput{RequestID: "cfg-i", Remote: "origin/main"})
	if errorCode(t, err) != v1.CodeConflict {
		t.Fatalf("expected CONFLICT for a reused request id, got %v", err)
	}
}

func TestConfigureProjectRefusesOverwrite(t *testing.T) {
	root := testutil.NewRepo(t)
	ctx := context.Background()
	repo := discoverRepo(t, root)

	first, err := foreman.ConfigureProject(ctx, repo, nil, v1.ConfigureProjectInput{RequestID: "cfg-o1"})
	if err != nil {
		t.Fatalf("configure: %v", err)
	}
	_, err = foreman.ConfigureProject(ctx, repo, nil, v1.ConfigureProjectInput{RequestID: "cfg-o2"})
	if errorCode(t, err) != v1.CodeConflict {
		t.Fatalf("expected CONFLICT overwriting an existing config, got %v", err)
	}
	var de *v1.Error
	if !errors.As(err, &de) || de.Details["project_id"] != first.Info.ProjectID {
		t.Errorf("conflict error does not name the project: %v", err)
	}

	// With replace the configuration is overwritten under a new project id.
	replaced, err := foreman.ConfigureProject(ctx, repo, nil,
		v1.ConfigureProjectInput{RequestID: "cfg-o3", Replace: true})
	if err != nil {
		t.Fatalf("configure with replace: %v", err)
	}
	if !replaced.Replaced {
		t.Error("replace not reported")
	}
	if replaced.Info.ProjectID == first.Info.ProjectID {
		t.Error("replacement reused the old project id")
	}
	if replaced.Commit == first.Commit {
		t.Error("replacement did not commit")
	}
}

func TestConfigureProjectFreshRepository(t *testing.T) {
	// A repository without any commit: the unborn branch still counts as
	// the current branch, and the configuration commit is the first one.
	root := t.TempDir()
	testutil.Git(t, root, "init", "-b", "main", ".")
	testutil.Git(t, root, "config", "user.name", "factory-test")
	testutil.Git(t, root, "config", "user.email", "factory-test@example.com")
	ctx := context.Background()

	out, err := foreman.ConfigureProject(ctx, discoverRepo(t, root), nil,
		v1.ConfigureProjectInput{RequestID: "cfg-f1"})
	if err != nil {
		t.Fatalf("configure fresh repo: %v", err)
	}
	if out.Info.CanonicalBranch != "main" {
		t.Errorf("canonical_branch = %q, want main", out.Info.CanonicalBranch)
	}
	if out.Commit != testutil.HeadSHA(t, root) {
		t.Errorf("commit %q != HEAD %q", out.Commit, testutil.HeadSHA(t, root))
	}

	// A detached HEAD has no current branch and must name one explicitly.
	detached := t.TempDir()
	testutil.Git(t, detached, "init", "-b", "main", ".")
	testutil.Git(t, detached, "config", "user.name", "factory-test")
	testutil.Git(t, detached, "config", "user.email", "factory-test@example.com")
	testutil.WriteFile(t, detached, "README.md", "# x\n")
	testutil.CommitAll(t, detached, "initial commit")
	testutil.Git(t, detached, "checkout", "--detach", "HEAD")

	_, err = foreman.ConfigureProject(ctx, discoverRepo(t, detached), nil,
		v1.ConfigureProjectInput{RequestID: "cfg-f2"})
	if errorCode(t, err) != v1.CodeInvalidRequest {
		t.Fatalf("expected INVALID_REQUEST on a detached HEAD, got %v", err)
	}
	out, err = foreman.ConfigureProject(ctx, discoverRepo(t, detached), nil,
		v1.ConfigureProjectInput{RequestID: "cfg-f3", CanonicalBranch: "main"})
	if err != nil {
		t.Fatalf("configure detached repo with explicit branch: %v", err)
	}
	if out.Info.CanonicalBranch != "main" {
		t.Errorf("canonical_branch = %q, want main", out.Info.CanonicalBranch)
	}
}

func TestConfigureProjectRejectsBadProjectID(t *testing.T) {
	root := testutil.NewRepo(t)
	_, err := foreman.ConfigureProject(context.Background(), discoverRepo(t, root), nil,
		v1.ConfigureProjectInput{RequestID: "cfg-b1", ProjectID: "not-a-uuid"})
	if errorCode(t, err) != v1.CodeInvalidRequest {
		t.Fatalf("expected INVALID_REQUEST for a non-UUID project id, got %v", err)
	}
	// The rejection left no configuration behind.
	if _, rerr := os.Stat(filepath.Join(root, "factory", "project.yaml")); !os.IsNotExist(rerr) {
		t.Error("rejected configuration wrote factory/project.yaml")
	}
}

func TestConfigureProjectMissingRequestID(t *testing.T) {
	root := testutil.NewRepo(t)
	_, err := foreman.ConfigureProject(context.Background(), discoverRepo(t, root), nil,
		v1.ConfigureProjectInput{})
	if errorCode(t, err) != v1.CodeInvalidRequest {
		t.Fatalf("expected INVALID_REQUEST without a request id, got %v", err)
	}
}
