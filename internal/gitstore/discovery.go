// Package gitstore resolves the Git environment a factory session runs in
// and performs every Git read and publication check the factory needs.
//
// All Git access goes through os/exec.CommandContext with separate arguments;
// no shell is ever involved. Diagnostic output goes to stderr via the host.
package gitstore

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// commandTimeout bounds every single Git invocation.
const commandTimeout = 30 * time.Second

// Repo is the resolved Git environment of one worktree. Linked worktrees of
// the same clone share CommonDir, which is where the factory keeps its
// SQLite state file and temporary run directories.
type Repo struct {
	// WorktreeRoot is the absolute root of the worktree the server was
	// launched from.
	WorktreeRoot string
	// GitDir is the absolute git directory of this worktree. For linked
	// worktrees it is a .git file pointing at the common directory.
	GitDir string
	// CommonDir is the absolute shared git directory (the main clone's .git).
	CommonDir string
	// Branch is the current branch name, empty when HEAD is detached.
	Branch string
	// Detached reports whether HEAD is not on any branch.
	Detached bool
}

// Discover resolves the Git repository containing startDir. It fails when
// startDir is not inside a Git worktree.
func Discover(ctx context.Context, startDir string) (*Repo, error) {
	abs, err := filepath.Abs(startDir)
	if err != nil {
		return nil, fmt.Errorf("resolve %q: %w", startDir, err)
	}
	root, err := gitOutput(ctx, abs, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("%q is not inside a Git worktree: %w", abs, err)
	}
	common, err := gitOutput(ctx, abs, "rev-parse", "--git-common-dir")
	if err != nil {
		return nil, fmt.Errorf("resolve git common dir: %w", err)
	}
	gitDir, err := gitOutput(ctx, abs, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return nil, fmt.Errorf("resolve git dir: %w", err)
	}
	branch, detached, err := currentBranch(ctx, abs)
	if err != nil {
		return nil, err
	}
	commonAbs := common
	if !filepath.IsAbs(commonAbs) {
		commonAbs = filepath.Join(abs, commonAbs)
	}
	// Normalize symlinks (macOS temporary directories live under /var which
	// symlinks to /private/var) so every worktree of a clone reports the
	// same common directory and state file path.
	if resolved, err := filepath.EvalSymlinks(commonAbs); err == nil {
		commonAbs = resolved
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	return &Repo{
		WorktreeRoot: root,
		GitDir:       gitDir,
		CommonDir:    commonAbs,
		Branch:       branch,
		Detached:     detached,
	}, nil
}

// IsLinkedWorktree reports whether this worktree is a linked worktree of
// another clone directory.
func (r *Repo) IsLinkedWorktree() bool {
	return filepath.Clean(r.GitDir) != filepath.Clean(r.CommonDir)
}

// StateDBPath is the absolute path of the shared SQLite state file inside
// the Git common directory.
func (r *Repo) StateDBPath() string {
	return filepath.Join(r.CommonDir, "factory", "state.sqlite")
}

// RunsDir is the absolute path of the directory holding temporary per-run
// files inside the Git common directory.
func (r *Repo) RunsDir() string {
	return filepath.Join(r.CommonDir, "factory", "runs")
}

// RunDir returns the temporary directory reserved for one run ID.
func (r *Repo) RunDir(runID string) string {
	return filepath.Join(r.RunsDir(), runID)
}

// GitOutput runs a Git command inside the repository and returns trimmed
// stdout. It is exported for adapters and tests.
func (r *Repo) GitOutput(ctx context.Context, args ...string) (string, error) {
	return gitOutput(ctx, r.WorktreeRoot, args...)
}

// currentBranch returns the checked-out branch and whether HEAD is detached.
// Repositories without any commit are tolerated: they report as detached.
func currentBranch(ctx context.Context, dir string) (string, bool, error) {
	out, err := gitOutput(ctx, dir, "symbolic-ref", "--short", "-q", "HEAD")
	if err == nil && out != "" {
		return out, false, nil
	}
	return "", true, nil
}

// gitOutput runs git with separate arguments in dir and returns trimmed stdout.
func gitOutput(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := commandContext(ctx, dir, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, msg)
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// commandContext builds a Git command with a context and working directory.
// Git is always invoked with separate arguments and never through a shell.
func commandContext(ctx context.Context, dir string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	return cmd
}
