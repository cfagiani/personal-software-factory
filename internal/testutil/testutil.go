// Package testutil provides shared helpers for factory integration tests:
// real temporary Git repositories, linked worktrees and binary builds.
package testutil

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// GitEnv pins deterministic identities for test commits.
var GitEnv = append(os.Environ(),
	"GIT_AUTHOR_NAME=factory-test",
	"GIT_AUTHOR_EMAIL=factory-test@example.com",
	"GIT_COMMITTER_NAME=factory-test",
	"GIT_COMMITTER_EMAIL=factory-test@example.com",
	"GIT_CONFIG_GLOBAL=/dev/null",
	"GIT_CONFIG_SYSTEM=/dev/null",
)

// Git runs a git command in dir and returns trimmed combined output.
func Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = GitEnv
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// GitTry runs a git command and reports success without failing the test.
func GitTry(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = GitEnv
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// NewRepo creates a temporary Git repository with one commit on branch main.
// A repository-local identity is configured so that commits made by product
// code (which must not depend on test environment variables) stay hermetic
// even with GIT_CONFIG_GLOBAL disabled.
func NewRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	Git(t, dir, "init", "-b", "main", ".")
	Git(t, dir, "config", "user.name", "factory-test")
	Git(t, dir, "config", "user.email", "factory-test@example.com")
	WriteFile(t, dir, "README.md", "# factory test repository\n")
	CommitAll(t, dir, "initial commit")
	return dir
}

// AddWorktree creates a linked worktree checked out on a new branch from main.
func AddWorktree(t *testing.T, repoRoot, wtPath, branch string) {
	t.Helper()
	Git(t, repoRoot, "worktree", "add", "-b", branch, wtPath, "main")
}

// WriteFile writes content to rel under root, creating parent directories.
func WriteFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// ReadFile reads a file and fails the test on error.
func ReadFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// CommitAll stages everything and commits with the given message.
func CommitAll(t *testing.T, root, msg string) {
	t.Helper()
	Git(t, root, "add", "-A")
	Git(t, root, "commit", "-m", msg)
}

// HeadSHA returns the current HEAD commit SHA of root.
func HeadSHA(t *testing.T, root string) string {
	t.Helper()
	return Git(t, root, "rev-parse", "HEAD")
}

var (
	buildMu   sync.Mutex
	buildDir  string                // shared output dir; outlives tests on purpose
	buildOnce = map[string]string{} // key -> binary path
)

// BuildFactoryMCP compiles cmd/factory-mcp once per module and returns the
// binary path.
func BuildFactoryMCP(t *testing.T) string {
	t.Helper()
	return BuildCommand(t, "factory-mcp")
}

// BuildCommand compiles cmd/<name> once per module and returns the binary
// path. The build directory is intentionally never removed: the binary must
// outlive the tests that triggered the build.
func BuildCommand(t *testing.T, name string) string {
	t.Helper()
	root := RepoRoot(t)
	key := root + ":" + name
	buildMu.Lock()
	defer buildMu.Unlock()
	if cached, ok := buildOnce[key]; ok {
		return cached
	}
	if buildDir == "" {
		dir, err := os.MkdirTemp("", "factory-build-")
		if err != nil {
			t.Fatalf("create build dir: %v", err)
		}
		buildDir = dir
	}
	out := filepath.Join(buildDir, name+"-"+filepath.Base(root))
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", out, "./cmd/"+name)
	cmd.Dir = root
	if combo, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, combo)
	}
	buildOnce[key] = out
	return out
}

// RepoRoot walks up from this file to the module root containing go.mod.
func RepoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate testutil source directory")
	}
	dir := filepath.Dir(thisFile)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("go.mod not found above testutil")
		}
		dir = parent
	}
}

// RealPath resolves symlinks so paths can be compared across platforms
// (macOS temporary directories live under /var which symlinks to /private/var).
func RealPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("resolve symlinks for %s: %v", path, err)
	}
	return resolved
}
