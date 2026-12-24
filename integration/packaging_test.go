// Packaging tests: packaging/build.sh assembles the three host plugin
// packages under dist/plugins/. The tests build the packages, check the
// required files, manifests and executable bits, and drive each packaged
// launcher over stdio on the current platform.
package integration

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// serverVersionRe finds the ServerVersion constant the package manifests
// render their version from.
var serverVersionRe = regexp.MustCompile(`(?m)^\s*ServerVersion\s*=\s*"([^"]+)"`)

// buildReleaseBinaries cross-compiles the two release binaries into dist/
// with the same flags as make release. They are always rebuilt so the
// packaging tests never check stale binaries.
func buildReleaseBinaries(t *testing.T, root string) {
	t.Helper()
	for _, combo := range []struct{ goos, goarch, name string }{
		{"darwin", "arm64", "factory-mcp-darwin-arm64"},
		{"linux", "amd64", "factory-mcp-linux-amd64"},
	} {
		out := filepath.Join(root, "dist", combo.name)
		cmd := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w", "-o", out, "./cmd/factory-mcp")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), "GOOS="+combo.goos, "GOARCH="+combo.goarch)
		if res, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", combo.name, err, res)
		}
	}
}

// runBuildSh runs packaging/build.sh and fails the test on error.
func runBuildSh(t *testing.T, root string) {
	t.Helper()
	cmd := exec.Command("sh", filepath.Join(root, "packaging", "build.sh"))
	cmd.Dir = root
	if res, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("packaging/build.sh: %v\n%s", err, res)
	}
}

// snapshot returns every file under dir as sorted "sha256  relpath" lines.
func snapshot(t *testing.T, dir string) []string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		lines = append(lines, fmt.Sprintf("%x  %s", sum, filepath.ToSlash(rel)))
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", dir, err)
	}
	slices.Sort(lines)
	return lines
}

// requireJSONFiles asserts that every *.json file under dir parses.
func requireJSONFiles(t *testing.T, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".json") {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var doc any
		if err := json.Unmarshal(data, &doc); err != nil {
			t.Errorf("%s does not parse as JSON: %v", path, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
}

// TestPluginPackages builds the packages and checks their structure.
func TestPluginPackages(t *testing.T) {
	root := testutil.RepoRoot(t)
	dist := filepath.Join(root, "dist", "plugins")
	buildReleaseBinaries(t, root)
	runBuildSh(t, root)

	t.Run("deterministic", func(t *testing.T) {
		first := snapshot(t, dist)
		runBuildSh(t, root)
		second := snapshot(t, dist)
		if !slices.Equal(first, second) {
			t.Errorf("building twice gave different file lists (%d vs %d files)", len(first), len(second))
			for i := range min(len(first), len(second)) {
				if first[i] != second[i] {
					t.Errorf("first difference:\n  %s\n  %s", first[i], second[i])
					break
				}
			}
		}
	})

	t.Run("required-files", func(t *testing.T) {
		required := []string{
			"claude/.claude-plugin/marketplace.json",
			"claude/plugins/factory/.claude-plugin/plugin.json",
			"claude/plugins/factory/.mcp.json",
			"claude/plugins/factory/skills/factory/SKILL.md",
			"claude/plugins/factory/skills/factory/interviews/INTERVIEW_GUIDELINES.md",
			"claude/plugins/factory/skills/factory/interviews/PROJECT_BRIEF.md",
			"claude/plugins/factory/skills/factory/interviews/ARCHITECTURE.md",
			"claude/plugins/factory/server/factory-mcp",
			"claude/plugins/factory/server/factory-mcp-darwin-arm64",
			"claude/plugins/factory/server/factory-mcp-linux-amd64",
			"codex/.agents/plugins/marketplace.json",
			"codex/plugins/factory/plugin.json",
			"codex/plugins/factory/mcp.json",
			"codex/plugins/factory/skills/factory/SKILL.md",
			"codex/plugins/factory/skills/factory/interviews/INTERVIEW_GUIDELINES.md",
			"codex/plugins/factory/skills/factory/interviews/PROJECT_BRIEF.md",
			"codex/plugins/factory/skills/factory/interviews/ARCHITECTURE.md",
			"codex/plugins/factory/server/factory-mcp",
			"codex/plugins/factory/server/factory-mcp-darwin-arm64",
			"codex/plugins/factory/server/factory-mcp-linux-amd64",
			"opencode/package.json",
			"opencode/index.ts",
			"opencode/skills/factory/SKILL.md",
			"opencode/skills/factory/interviews/INTERVIEW_GUIDELINES.md",
			"opencode/skills/factory/interviews/PROJECT_BRIEF.md",
			"opencode/skills/factory/interviews/ARCHITECTURE.md",
			"opencode/server/factory-mcp",
			"opencode/server/factory-mcp-darwin-arm64",
			"opencode/server/factory-mcp-linux-amd64",
			"opencode/commands/factory-list.md",
			"opencode/commands/factory-start.md",
			"opencode/commands/factory-revise.md",
			"opencode/commands/factory-resume.md",
			"opencode/commands/factory-status.md",
		}
		for _, rel := range required {
			info, err := os.Stat(filepath.Join(dist, rel))
			if err != nil {
				t.Errorf("missing %s", rel)
				continue
			}
			if strings.HasSuffix(rel, ".md") || strings.HasSuffix(rel, ".json") || strings.HasSuffix(rel, ".ts") {
				continue
			}
			// Launchers and binaries must be executable.
			if info.Mode().Perm()&0o111 == 0 {
				t.Errorf("%s is not executable (mode %v)", rel, info.Mode().Perm())
			}
		}
		// The manual-setup AGENTS.md entry is never packaged.
		err := filepath.WalkDir(dist, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && d.Name() == "AGENTS.md" {
				t.Errorf("AGENTS.md must not be packaged: %s", path)
			}
			return err
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dist, err)
		}
	})

	t.Run("manifests", func(t *testing.T) {
		requireJSONFiles(t, dist)

		src, err := os.ReadFile(filepath.Join(root, "internal", "mcp", "server.go"))
		if err != nil {
			t.Fatalf("read server.go: %v", err)
		}
		m := serverVersionRe.FindSubmatch(src)
		if m == nil {
			t.Fatal("ServerVersion constant not found in internal/mcp/server.go")
		}
		version := string(m[1])

		for _, rel := range []string{
			"claude/plugins/factory/.claude-plugin/plugin.json",
			"codex/plugins/factory/plugin.json",
			"opencode/package.json",
		} {
			var doc struct {
				Version string `json:"version"`
			}
			data, err := os.ReadFile(filepath.Join(dist, rel))
			if err != nil {
				t.Fatalf("read %s: %v", rel, err)
			}
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatalf("parse %s: %v", rel, err)
			}
			if doc.Version != version {
				t.Errorf("%s version = %q, want the server version %q", rel, doc.Version, version)
			}
		}

		// The host manifests must point at the packaged launcher.
		var claude struct {
			MCPServers map[string]struct {
				Command string `json:"command"`
			} `json:"mcpServers"`
		}
		data, err := os.ReadFile(filepath.Join(dist, "claude/plugins/factory/.mcp.json"))
		if err != nil {
			t.Fatalf("read claude .mcp.json: %v", err)
		}
		if err := json.Unmarshal(data, &claude); err != nil {
			t.Fatalf("parse claude .mcp.json: %v", err)
		}
		if cmd := claude.MCPServers["factory"].Command; cmd != "${CLAUDE_PLUGIN_ROOT}/server/factory-mcp" {
			t.Errorf("claude MCP command = %q, want ${CLAUDE_PLUGIN_ROOT}/server/factory-mcp", cmd)
		}

		var codex struct {
			MCPServers map[string]struct {
				Command string `json:"command"`
			} `json:"mcpServers"`
		}
		data, err = os.ReadFile(filepath.Join(dist, "codex/plugins/factory/mcp.json"))
		if err != nil {
			t.Fatalf("read codex mcp.json: %v", err)
		}
		if err := json.Unmarshal(data, &codex); err != nil {
			t.Fatalf("parse codex mcp.json: %v", err)
		}
		if cmd := codex.MCPServers["factory"].Command; cmd != "./server/factory-mcp" {
			t.Errorf("codex MCP command = %q, want ./server/factory-mcp", cmd)
		}

		entry, err := os.ReadFile(filepath.Join(dist, "opencode/index.ts"))
		if err != nil {
			t.Fatalf("read opencode index.ts: %v", err)
		}
		if !strings.Contains(string(entry), `server/factory-mcp`) {
			t.Error("opencode index.ts does not reference server/factory-mcp")
		}
	})

	// Drive each packaged launcher over stdio on the current platform.
	project := newProjectRepo(t)
	outside := t.TempDir()
	for _, host := range []struct{ name, rel string }{
		{"claude", "claude/plugins/factory/server/factory-mcp"},
		{"codex", "codex/plugins/factory/server/factory-mcp"},
		{"opencode", "opencode/server/factory-mcp"},
	} {
		t.Run("launcher/"+host.name, func(t *testing.T) {
			launcher := filepath.Join(dist, host.rel)
			// Launch from a directory outside any worktree: the launcher
			// must put the server into plugin mode on its own.
			session := startServerEnv(t, launcher, outside, nil)

			tools, err := session.ListTools(context.Background(), nil)
			if err != nil {
				t.Fatalf("list tools: %v", err)
			}
			if len(tools.Tools) != 25 {
				t.Errorf("expected 25 tools, got %d: %v", len(tools.Tools), toolNames(tools))
			}

			requirePluginRepoError(t, callTool(t, session, "factory_info", map[string]any{}),
				"factory_info without repo")

			info := callFactoryInfoArgs(t, session, map[string]any{"repo": project})
			if !info.Configured {
				t.Errorf("project not configured (source=%q)", info.ConfigSource)
			}
			if testutil.RealPath(t, info.WorktreeRoot) != testutil.RealPath(t, project) {
				t.Errorf("worktree root = %q, want %q", info.WorktreeRoot, project)
			}
		})
	}
}
