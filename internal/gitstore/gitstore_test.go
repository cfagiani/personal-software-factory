package gitstore

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

const validConfig = `schema_version: 1
project_id: 3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d
canonical_branch: main
`

func writeRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := commandContext(context.Background(), dir, args...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e.st",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e.st",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return string(out)
	}
	run("init", "-b", "main", ".")
	if err := os.MkdirAll(filepath.Join(dir, "factory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "factory", "project.yaml"), []byte(validConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-m", "config")
	return dir
}

func TestDiscoverLinkedWorktreeSharesCommonDir(t *testing.T) {
	root := writeRepo(t)
	ctx := context.Background()

	repoA, err := Discover(ctx, root)
	if err != nil {
		t.Fatalf("discover main: %v", err)
	}
	wt := filepath.Join(t.TempDir(), "linked")
	cmd := commandContext(ctx, root, "worktree", "add", "-b", "feature/x", wt, "main")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("add worktree: %v\n%s", err, out)
	}

	repoB, err := Discover(ctx, wt)
	if err != nil {
		t.Fatalf("discover linked: %v", err)
	}
	if repoA.CommonDir != repoB.CommonDir {
		t.Errorf("common dir mismatch: %q vs %q", repoA.CommonDir, repoB.CommonDir)
	}
	if repoA.WorktreeRoot == repoB.WorktreeRoot {
		t.Errorf("worktree roots must differ")
	}
	if repoA.StateDBPath() != repoB.StateDBPath() {
		t.Errorf("state db path mismatch: %q vs %q", repoA.StateDBPath(), repoB.StateDBPath())
	}
	if !repoB.IsLinkedWorktree() {
		t.Errorf("linked worktree not detected")
	}
	if repoA.IsLinkedWorktree() {
		t.Errorf("main worktree misdetected as linked")
	}
	if repoA.Branch != "main" || repoB.Branch != "feature/x" {
		t.Errorf("branches: main=%q linked=%q", repoA.Branch, repoB.Branch)
	}
}

func TestLoadProjectConfigPrefersWorktreeThenHead(t *testing.T) {
	root := writeRepo(t)
	ctx := context.Background()
	repo, err := Discover(ctx, root)
	if err != nil {
		t.Fatal(err)
	}

	cfg, source, err := repo.LoadProjectConfig(ctx)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if source != ConfigFromWorktree || cfg.ProjectID == "" || cfg.CanonicalBranch != "main" {
		t.Fatalf("unexpected result: source=%q cfg=%+v", source, cfg)
	}

	// Remove the file from the worktree without committing: the loader must
	// fall back to the HEAD commit.
	if err := os.Remove(filepath.Join(root, "factory", "project.yaml")); err != nil {
		t.Fatal(err)
	}
	cfg, source, err = repo.LoadProjectConfig(ctx)
	if err != nil {
		t.Fatalf("load config from head: %v", err)
	}
	if source != ConfigFromHead || cfg == nil {
		t.Fatalf("expected head fallback, got source=%q cfg=%v", source, cfg)
	}
}

func TestLoadProjectConfigValidates(t *testing.T) {
	cases := map[string]string{
		"bad uuid":       "schema_version: 1\nproject_id: not-a-uuid\ncanonical_branch: main\n",
		"missing branch": "schema_version: 1\nproject_id: 3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d\n",
		"bad schema":     "schema_version: 2\nproject_id: 3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d\ncanonical_branch: main\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			cfg, perr := parseProjectConfig([]byte(body), "factory/project.yaml")
			if perr == nil {
				t.Fatalf("expected error for %s, got cfg %+v", name, cfg)
			}
			if cfg != nil {
				t.Fatalf("expected nil config for %s", name)
			}
		})
	}
}

func TestLoadProjectConfigMissing(t *testing.T) {
	dir := t.TempDir()
	cmd := commandContext(context.Background(), dir, "init", "-b", "main", ".")
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if _, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err)
	}
	repo, err := Discover(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	// No commits at all: HEAD does not resolve; config is missing.
	cfg, source, err := repo.LoadProjectConfig(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg != nil || source != ConfigMissing {
		t.Fatalf("expected missing config, got %v %q", cfg, source)
	}
}
