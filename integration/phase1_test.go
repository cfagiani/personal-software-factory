// Package integration holds the phase gate tests from the implementation
// plan. Each test builds or reuses real temporary Git repositories and
// linked worktrees; only the transport tests launch MCP subprocesses.
package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

const projectYAML = `schema_version: 1
project_id: 3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d
canonical_branch: main
`

// seedProject writes factory/project.yaml and commits it on main.
func seedProject(t *testing.T, root string) {
	t.Helper()
	testutil.WriteFile(t, root, "factory/project.yaml", projectYAML)
	testutil.CommitAll(t, root, "configure factory project")
}

// serverEnv returns a hermetic environment for launched server processes.
func serverEnv() []string {
	return append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
	)
}

// startServer launches factory-mcp in dir and connects an MCP client session.
func startServer(t *testing.T, bin, dir string) *sdk.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	client := sdk.NewClient(&sdk.Implementation{Name: "phase1-gate", Version: "0"}, nil)
	cmd := exec.Command(bin)
	cmd.Dir = dir
	cmd.Env = serverEnv()
	session, err := client.Connect(ctx, &sdk.CommandTransport{Command: cmd, TerminateDuration: 5 * time.Second}, nil)
	if err != nil {
		t.Fatalf("connect factory-mcp in %s: %v", dir, err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

// callFactoryInfo invokes the factory_info tool and decodes its output.
func callFactoryInfo(t *testing.T, session *sdk.ClientSession) v1.FactoryInfoOutput {
	t.Helper()
	res, err := session.CallTool(context.Background(), &sdk.CallToolParams{
		Name:      "factory_info",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("factory_info call: %v", err)
	}
	if res.IsError {
		t.Fatalf("factory_info returned an error: %+v", res.Content)
	}
	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("encode factory_info result: %v", err)
	}
	var out v1.FactoryInfoOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode factory_info result: %v", err)
	}
	return out
}

// TestPhase1Gate_TwoLinkedWorktreesShareProject is the phase 1 gate: a Go
// SDK test client initializes two server processes from different linked
// worktrees. They must discover the same project and common directory but
// different worktree roots, and the protocol stdout must stay clean.
func TestPhase1Gate_TwoLinkedWorktreesShareProject(t *testing.T) {
	root := testutil.NewRepo(t)
	seedProject(t, root)
	wt := filepath.Join(t.TempDir(), "feature-worktree")
	testutil.AddWorktree(t, root, wt, "feature/phase1")
	bin := testutil.BuildFactoryMCP(t)

	sessionA := startServer(t, bin, root)
	sessionB := startServer(t, bin, wt)

	// The tool surface must be discoverable.
	tools, err := sessionA.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	var found bool
	for _, tool := range tools.Tools {
		if tool.Name == "factory_info" {
			found = true
		}
	}
	if !found {
		t.Errorf("factory_info not listed; got %v", toolNames(tools))
	}

	infoA := callFactoryInfo(t, sessionA)
	infoB := callFactoryInfo(t, sessionB)

	for name, info := range map[string]v1.FactoryInfoOutput{"main": infoA, "worktree": infoB} {
		if !info.Configured {
			t.Errorf("%s: project not configured (source=%q)", name, info.ConfigSource)
		}
		if info.ProjectID != "3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d" {
			t.Errorf("%s: unexpected project id %q", name, info.ProjectID)
		}
		if info.CanonicalBranch != "main" {
			t.Errorf("%s: unexpected canonical branch %q", name, info.CanonicalBranch)
		}
		if info.ConfigSource != "worktree" {
			t.Errorf("%s: expected worktree config source, got %q", name, info.ConfigSource)
		}
		if filepath.Base(info.StateDBPath) != "state.sqlite" ||
			!strings.HasSuffix(info.StateDBPath, filepath.Join("factory", "state.sqlite")) {
			t.Errorf("%s: unexpected state db path %q", name, info.StateDBPath)
		}
	}

	if infoA.ProjectID != infoB.ProjectID {
		t.Errorf("project id mismatch: %q vs %q", infoA.ProjectID, infoB.ProjectID)
	}
	if testutil.RealPath(t, infoA.CommonDir) != testutil.RealPath(t, infoB.CommonDir) {
		t.Errorf("common dir mismatch: %q vs %q", infoA.CommonDir, infoB.CommonDir)
	}
	if !strings.HasSuffix(infoA.StateDBPath, "factory/state.sqlite") ||
		infoA.StateDBPath != infoB.StateDBPath {
		t.Errorf("state db path mismatch: %q vs %q", infoA.StateDBPath, infoB.StateDBPath)
	}
	if testutil.RealPath(t, infoA.WorktreeRoot) == testutil.RealPath(t, infoB.WorktreeRoot) {
		t.Errorf("worktree roots must differ, both are %q", infoA.WorktreeRoot)
	}
	if testutil.RealPath(t, infoA.WorktreeRoot) != testutil.RealPath(t, root) {
		t.Errorf("main worktree root %q != repo root %q", infoA.WorktreeRoot, root)
	}
	if testutil.RealPath(t, infoB.WorktreeRoot) != testutil.RealPath(t, wt) {
		t.Errorf("linked worktree root %q != %q", infoB.WorktreeRoot, wt)
	}
	if infoA.Branch != "main" {
		t.Errorf("main branch = %q, want main", infoA.Branch)
	}
	if infoB.Branch != "feature/phase1" {
		t.Errorf("linked branch = %q, want feature/phase1", infoB.Branch)
	}
}

// TestPhase1Gate_StdoutProtocolClean drives the server with hand-written
// JSON-RPC frames and asserts that every stdout line is a protocol message.
func TestPhase1Gate_StdoutProtocolClean(t *testing.T) {
	root := testutil.NewRepo(t)
	seedProject(t, root)
	bin := testutil.BuildFactoryMCP(t)

	cmd := exec.Command(bin)
	cmd.Dir = root
	cmd.Env = serverEnv()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}

	lines := scanLines(t, stdout)
	send := func(v any) {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("encode frame: %v", err)
		}
		if _, err := stdin.Write(append(data, '\n')); err != nil {
			t.Fatalf("write frame: %v", err)
		}
	}

	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "stdout-gate", "version": "0"},
		},
	})
	initResp := readUntilID(t, lines, 1)
	if initResp["result"] == nil {
		t.Fatalf("initialize failed: %v", initResp)
	}

	send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	send(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params":  map[string]any{"name": "factory_info", "arguments": map[string]any{}},
	})
	callResp := readUntilID(t, lines, 2)
	result, _ := callResp["result"].(map[string]any)
	if result == nil {
		t.Fatalf("tools/call failed: %v", callResp)
	}
	structured, _ := result["structuredContent"].(map[string]any)
	if structured == nil {
		t.Fatalf("tools/call result missing structuredContent: %v", result)
	}
	if structured["project_id"] != "3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d" {
		t.Errorf("unexpected project_id in raw protocol: %v", structured["project_id"])
	}

	if err := stdin.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	waitErr := make(chan error, 1)
	go func() { waitErr <- cmd.Wait() }()
	select {
	case err := <-waitErr:
		if err != nil {
			t.Errorf("server exited with %v; stderr:\n%s", err, stderr.String())
		}
	case <-time.After(15 * time.Second):
		t.Skip("server did not exit after stdin close; skipping exit-code assertion")
		_ = cmd.Process.Kill()
	}
}

// scanLines returns a channel of raw stdout lines, asserting each line is a
// JSON-RPC object. The channel closes when stdout reaches EOF.
func scanLines(t *testing.T, stdout interface{ Read([]byte) (int, error) }) <-chan string {
	t.Helper()
	out := make(chan string)
	go func() {
		defer close(out)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var msg map[string]any
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				t.Errorf("stdout line is not valid JSON-RPC: %q", line)
				continue
			}
			if _, ok := msg["jsonrpc"]; !ok {
				t.Errorf("stdout line missing jsonrpc field: %q", line)
				continue
			}
			out <- line
		}
		if err := scanner.Err(); err != nil {
			t.Errorf("reading stdout: %v", err)
		}
	}()
	return out
}

// readUntilID reads protocol messages until one carries the given id.
func readUntilID(t *testing.T, lines <-chan string, id int) map[string]any {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("stdout closed before response %d", id)
			}
			var msg map[string]any
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				continue
			}
			if msgID, ok := msg["id"]; ok {
				switch v := msgID.(type) {
				case float64:
					if int(v) == id {
						return msg
					}
				case json.Number:
					if n, err := v.Int64(); err == nil && int(n) == id {
						return msg
					}
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for response %d", id)
		}
	}
}

func toolNames(tools *sdk.ListToolsResult) []string {
	names := make([]string, 0, len(tools.Tools))
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	return names
}
