// Package integration holds the end-to-end tests for the factory. Each test
// builds real temporary Git repositories and linked worktrees and drives the
// factory-mcp server over its stdio transport.
package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	factorymcp "github.com/cfagiani/personal-software-factory/internal/mcp"
)

// serverEnv returns a hermetic environment for launched server processes.
// FACTORY_PLUGIN_ROOT is stripped so that the plugin mode of a launched
// server is fully controlled by the test.
func serverEnv() []string {
	env := make([]string, 0, len(os.Environ())+2)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, factorymcp.PluginRootEnv+"=") {
			env = append(env, entry)
		}
	}
	return append(env,
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
	)
}

// startServer launches factory-mcp in dir and connects an MCP client session.
func startServer(t *testing.T, bin, dir string) *sdk.ClientSession {
	t.Helper()
	return startServerEnv(t, bin, dir, nil)
}

// startServerEnv launches factory-mcp in dir with extra environment entries
// appended and connects an MCP client session.
func startServerEnv(t *testing.T, bin, dir string, extra []string) *sdk.ClientSession {
	t.Helper()
	return startServerOpts(t, bin, dir, extra, nil)
}

// startServerCaps launches factory-mcp in dir and connects an MCP client
// session that declares the given initialize capabilities — how a test
// poses as an MCP Apps host (or any other capability-flavored client).
func startServerCaps(t *testing.T, bin, dir string, caps *sdk.ClientCapabilities) *sdk.ClientSession {
	t.Helper()
	return startServerOpts(t, bin, dir, nil, caps)
}

// startServerOpts launches factory-mcp in dir with extra environment entries
// and client capabilities, and connects an MCP client session.
func startServerOpts(t *testing.T, bin, dir string, extra []string, caps *sdk.ClientCapabilities) *sdk.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	var options *sdk.ClientOptions
	if caps != nil {
		options = &sdk.ClientOptions{Capabilities: caps}
	}
	client := sdk.NewClient(&sdk.Implementation{Name: "factory-integration", Version: "0"}, options)
	cmd := exec.Command(bin)
	cmd.Dir = dir
	cmd.Env = append(serverEnv(), extra...)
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

// rawServer is a launched factory-mcp process driven with hand-written
// JSON-RPC frames. It can be killed mid-run to simulate a crashed agent
// session.
type rawServer struct {
	cmd   *exec.Cmd
	lines <-chan string
	stdin io.WriteCloser
	next  int
	mu    sync.Mutex
}

// startRawServer launches factory-mcp in dir with optional flags and
// connects it with hand-written JSON-RPC frames.
func startRawServer(t *testing.T, bin, dir string, args ...string) *rawServer {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = serverEnv()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("start server: %v", err)
	}
	s := &rawServer{cmd: cmd, lines: scanLines(t, stdout), stdin: stdin, next: 1}

	// Complete the initialize handshake.
	s.sendFrame(t, map[string]any{
		"jsonrpc": "2.0",
		"id":      0,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "factory-integration", "version": "0"},
		},
	})
	resp := readUntilID(t, s.lines, 0)
	if resp["result"] == nil {
		t.Fatalf("initialize failed: %v", resp)
	}
	s.sendNotification(t, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return s
}

func (s *rawServer) sendFrame(t *testing.T, frame map[string]any) {
	t.Helper()
	data, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("encode frame: %v", err)
	}
	if _, err := s.stdin.Write(append(data, '\n')); err != nil {
		t.Fatalf("write frame: %v", err)
	}
}

func (s *rawServer) sendNotification(t *testing.T, frame map[string]any) {
	t.Helper()
	s.sendFrame(t, frame)
}

// call invokes a tool and returns the raw JSON-RPC result object.
func (s *rawServer) call(t *testing.T, name string, args map[string]any) map[string]any {
	t.Helper()
	result, err := s.callNonFatal(name, args)
	if err != nil {
		t.Fatalf("tool %s: %v", name, err)
	}
	return result
}

// callNonFatal invokes a tool without failing the test, so it is safe to
// use from worker goroutines whose results the main test goroutine
// inspects. A t.Fatalf in a helper goroutine would Goexit without ever
// delivering a value on the result channel.
func (s *rawServer) callNonFatal(name string, args map[string]any) (map[string]any, error) {
	s.mu.Lock()
	id := s.next
	s.next++
	s.mu.Unlock()
	frame := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "tools/call",
		"params":  map[string]any{"name": name, "arguments": args},
	}
	data, err := json.Marshal(frame)
	if err != nil {
		return nil, err
	}
	if _, err := s.stdin.Write(append(data, '\n')); err != nil {
		return nil, err
	}
	resp, err := s.readUntilID(id)
	if err != nil {
		return nil, err
	}
	result, ok := resp["result"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("tool %s returned no result: %v", name, resp)
	}
	return result, nil
}

// readUntilID reads protocol messages until one carries the given id,
// reporting timeouts as errors instead of failing the test.
func (s *rawServer) readUntilID(id int) (map[string]any, error) {
	deadline := time.After(60 * time.Second)
	for {
		select {
		case line, ok := <-s.lines:
			if !ok {
				return nil, fmt.Errorf("stdout closed before response %d", id)
			}
			var msg map[string]any
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				continue
			}
			if msgID, ok := msg["id"]; ok {
				if v, ok := msgID.(float64); ok && int(v) == id {
					return msg, nil
				}
			}
		case <-deadline:
			return nil, fmt.Errorf("timed out waiting for response %d", id)
		}
	}
}

// callTyped invokes a tool, requires success and decodes structuredContent.
func callTyped[T any](t *testing.T, s *rawServer, name string, args map[string]any) T {
	t.Helper()
	result := s.call(t, name, args)
	if isError, _ := result["isError"].(bool); isError {
		t.Fatalf("tool %s returned an error: %+v", name, result["content"])
	}
	raw, err := json.Marshal(result["structuredContent"])
	if err != nil {
		t.Fatalf("encode %s result: %v", name, err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode %s result: %v", name, err)
	}
	return out
}

// errorCode extracts the domain error code from a failed tool result.
func errorCode(t *testing.T, result map[string]any) string {
	t.Helper()
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("error result has no content: %+v", result)
	}
	item, _ := content[0].(map[string]any)
	text, _ := item["text"].(string)
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("decode error payload %q: %v", text, err)
	}
	return payload.Error.Code
}

// errorText extracts the domain error message from a failed tool result.
func errorText(t *testing.T, result map[string]any) string {
	t.Helper()
	content, _ := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("error result has no content: %+v", result)
	}
	item, _ := content[0].(map[string]any)
	text, _ := item["text"].(string)
	var payload struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("decode error payload %q: %v", text, err)
	}
	return payload.Error.Message
}
