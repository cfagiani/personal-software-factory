package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// specifySeed publishes a fully-specified revision of the F-new-seed fixture
// with one acceptance criterion, so the feature line can advance it.
func specifySeed(t *testing.T, root string) {
	t.Helper()
	rel := filepath.Join("factory", "features", "F-new-seed.md")
	data, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	body := strings.Replace(string(data), "status: draft", "status: fully-specified", 1)
	body += "\n## Acceptance criteria\n\nAC-1: the seed behaves as specified.\n"
	testutil.WriteFile(t, root, rel, body)
	testutil.CommitAll(t, root, "specify F-new-seed")
}

// startOutcome carries one concurrent start_run result back to the main
// test goroutine without any t.Fatalf inside the worker.
type startOutcome struct {
	out     v1.StartRunOutput
	raw     map[string]any
	decoded bool
	err     error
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

func startRawServer(t *testing.T, bin, dir string) *rawServer {
	t.Helper()
	cmd := exec.Command(bin)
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
			"clientInfo":      map[string]any{"name": "phase3-gate", "version": "0"},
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

// TestPhase3Gate_ConcurrentStartProducesOneRun is the phase 3 gate: two
// server processes in different worktrees start the same run with the same
// request ID at the same time. Exactly one run must exist and both callers
// observe it.
func TestPhase3Gate_ConcurrentStartProducesOneRun(t *testing.T) {
	root := seedCatalogRepo(t)
	wt := filepath.Join(t.TempDir(), "concurrent-worktree")
	testutil.AddWorktree(t, root, wt, "feature/concurrent")
	bin := testutil.BuildFactoryMCP(t)

	serverA := startRawServer(t, bin, root)
	serverB := startRawServer(t, bin, wt)

	start := func(s *rawServer, requestID string) chan startOutcome {
		out := make(chan startOutcome, 1)
		go func() {
			raw, err := s.callNonFatal("start_run", map[string]any{
				"workflow_key": "feature-implementation",
				"feature_ids":  []string{"F-new-seed"},
				"request_id":   requestID,
			})
			if err != nil {
				out <- startOutcome{err: err}
				return
			}
			outcome := startOutcome{raw: raw}
			if isError, _ := raw["isError"].(bool); !isError {
				if data, merr := json.Marshal(raw["structuredContent"]); merr == nil {
					if uerr := json.Unmarshal(data, &outcome.out); uerr == nil {
						outcome.decoded = true
					}
				}
			}
			out <- outcome
		}()
		return out
	}

	// Fire both starts before waiting, so the requests really race.
	resA := start(serverA, "req-race")
	resB := start(serverB, "req-race")
	a := <-resA
	b := <-resB

	if a.err != nil || b.err != nil {
		t.Fatalf("both starts must succeed: %v / %v", a.err, b.err)
	}
	if !a.decoded || !b.decoded {
		t.Fatalf("both starts must return results: %+v / %+v", a.raw, b.raw)
	}
	if a.out.RunID == "" || b.out.RunID == "" {
		t.Fatalf("both starts must succeed: %+v / %+v", a.out, b.out)
	}
	if a.out.RunID != b.out.RunID {
		t.Errorf("concurrent starts created different runs: %q vs %q", a.out.RunID, b.out.RunID)
	}
	reusedCount := 0
	if a.out.RequestReused {
		reusedCount++
	}
	if b.out.RequestReused {
		reusedCount++
	}
	if reusedCount != 1 {
		t.Errorf("exactly one caller must be the creator, got reused=%d", reusedCount)
	}

	// find_runs from either server sees exactly one run for the feature.
	found := callTyped[v1.FindRunsOutput](t, serverB, "find_runs", map[string]any{
		"feature_id": "F-new-seed",
	})
	if len(found.Runs) != 1 || found.Runs[0].RunID != a.out.RunID {
		t.Errorf("expected exactly one run %s, got %+v", a.out.RunID, found.Runs)
	}

	// A retry with the same key but different content conflicts.
	conflict := serverA.call(t, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-import-retries"},
		"request_id":   "req-race",
	})
	if isError, _ := conflict["isError"].(bool); !isError {
		t.Error("expected CONFLICT for reused key with different content")
	} else if code := errorCode(t, conflict); code != string(v1.CodeConflict) {
		t.Errorf("error code = %s, want CONFLICT", code)
	}

	// A different request ID for the same feature is blocked by the run.
	blocked := serverB.call(t, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-new-seed"},
		"request_id":   "req-challenger",
	})
	if isError, _ := blocked["isError"].(bool); !isError {
		t.Error("expected BLOCKED_BY_RUN for a competing run")
	} else if code := errorCode(t, blocked); code != string(v1.CodeBlockedByRun) {
		t.Errorf("error code = %s, want BLOCKED_BY_RUN", code)
	}
}

// TestPhase3Gate_StaleClaimFails verifies generation fencing through the
// tool surface: a superseded generation can neither claim nor submit.
func TestPhase3Gate_StaleClaimFails(t *testing.T) {
	root := seedCatalogRepo(t)
	specifySeed(t, root)
	bin := testutil.BuildFactoryMCP(t)
	server := startRawServer(t, bin, root)

	run := callTyped[v1.StartRunOutput](t, server, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-new-seed"},
		"request_id":   "req-stale",
	})

	first := callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "define", "request_id": "claim-1",
	})
	if first.Generation != 1 {
		t.Fatalf("first generation = %d, want 1", first.Generation)
	}

	// Claim afresh: generation advances and supersedes the first attempt.
	fresh := callTyped[v1.ClaimStepOutput](t, server, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "define", "request_id": "claim-2",
	})
	if fresh.Generation != 2 || fresh.AttemptID == first.AttemptID {
		t.Errorf("fresh claim wrong: %+v vs %+v", fresh, first)
	}

	// The stale generation cannot renew.
	staleClaim := server.call(t, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "define", "generation": 1, "request_id": "claim-3",
	})
	if isError, _ := staleClaim["isError"].(bool); !isError {
		t.Error("expected STALE_CLAIM for the superseded generation")
	} else if code := errorCode(t, staleClaim); code != string(v1.CodeStaleClaim) {
		t.Errorf("error code = %s, want STALE_CLAIM", code)
	}

	// The stale generation cannot submit a result either.
	staleSubmit := server.call(t, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "define", "generation": 1,
		"outputs":    map[string]any{"feature_id": "F-new-seed", "spec_revision": 1, "status": "fully-specified"},
		"request_id": "submit-stale",
	})
	if isError, _ := staleSubmit["isError"].(bool); !isError {
		t.Error("expected STALE_CLAIM on stale submit")
	} else if code := errorCode(t, staleSubmit); code != string(v1.CodeStaleClaim) {
		t.Errorf("error code = %s, want STALE_CLAIM", code)
	}

	// The live generation submits successfully.
	done := callTyped[v1.SubmitResultOutput](t, server, "submit_result", map[string]any{
		"run_id": run.RunID, "step_id": "define", "generation": fresh.Generation,
		"outputs":    map[string]any{"feature_id": "F-new-seed", "spec_revision": 1, "status": "fully-specified"},
		"request_id": "submit-live",
	})
	if done.NextStep == nil || done.NextStep.StepID != "plan" {
		t.Errorf("advance wrong: %+v", done)
	}
}

// TestPhase3Gate_KillRestartResume is the phase 3 gate: a server process is
// killed between steps. A fresh process in the same worktree resumes the
// run from SQLite without any prior chat context: the pinned revisions,
// checkpoint, step state and claims all survive.
func TestPhase3Gate_KillRestartResume(t *testing.T) {
	root := seedCatalogRepo(t)
	specifySeed(t, root)
	bin := testutil.BuildFactoryMCP(t)

	// First process: start, claim, checkpoint — then die.
	serverA := startRawServer(t, bin, root)
	run := callTyped[v1.StartRunOutput](t, serverA, "start_run", map[string]any{
		"workflow_key": "feature-implementation",
		"feature_ids":  []string{"F-new-seed"},
		"request_id":   "req-resume",
	})
	claim := callTyped[v1.ClaimStepOutput](t, serverA, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "define", "request_id": "claim-a",
	})

	// Write a temporary plan file into the shared run directory.
	repoInfo := callTyped[v1.FactoryInfoOutput](t, serverA, "factory_info", map[string]any{})
	runDir := filepath.Join(repoInfo.RunsDir, run.RunID)
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	planPath := filepath.Join(runDir, "plan.md")
	if err := os.WriteFile(planPath, []byte("# Plan\n- AC-1 → seed test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	checkpointed := callTyped[v1.SaveCheckpointOutput](t, serverA, "save_checkpoint", map[string]any{
		"run_id":      run.RunID,
		"generation":  claim.Generation,
		"branch":      "feature/seed",
		"base_sha":    testutil.HeadSHA(t, root),
		"working_sha": "work-" + run.RunID[:8],
		"next_action": "write the definition",
		"files":       []map[string]any{{"path": planPath, "kind": "plan"}},
		"request_id":  "cp-a",
	})
	if checkpointed.SavedAt == "" {
		t.Error("checkpoint missing saved_at")
	}

	// Kill the process hard, as a crashed agent session would.
	if err := serverA.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill server A: %v", err)
	}
	if err := serverA.cmd.Wait(); err == nil {
		t.Log("server A exited cleanly after kill signal")
	}

	// Fresh process in the same worktree: no chat context, only Git and
	// the shared state database.
	serverB := startRawServer(t, bin, root)

	// The run is discoverable by feature and by worktree.
	found := callTyped[v1.FindRunsOutput](t, serverB, "find_runs", map[string]any{
		"feature_id": "F-new-seed",
	})
	if len(found.Runs) != 1 || found.Runs[0].RunID != run.RunID {
		t.Fatalf("run not resumable: %+v", found.Runs)
	}
	if found.Runs[0].Status != v1.RunActive || found.Runs[0].CurrentStep != "define" {
		t.Errorf("run state wrong after restart: %+v", found.Runs[0])
	}

	full := callTyped[v1.GetRunOutput](t, serverB, "get_run", map[string]any{"run_id": run.RunID})
	if full.Status != v1.RunActive || full.CurrentStep != "define" {
		t.Errorf("get_run wrong: %+v", full)
	}
	if full.Checkpoint == nil || full.Checkpoint.WorkingSHA != "work-"+run.RunID[:8] {
		t.Errorf("checkpoint lost across restart: %+v", full.Checkpoint)
	}
	if full.Checkpoint.NextAction != "write the definition" {
		t.Errorf("next action lost: %q", full.Checkpoint.NextAction)
	}
	if full.PinnedRevisions["F-new-seed"] != 1 {
		t.Errorf("pinned revision lost: %+v", full.PinnedRevisions)
	}
	if len(full.Steps) != 5 || full.Steps[0].Status != "current" {
		t.Errorf("step states lost: %+v", full.Steps)
	}

	// Claim afresh: the generation advances, which retires the dead
	// process's attempt.
	resumed := callTyped[v1.ClaimStepOutput](t, serverB, "claim_step", map[string]any{
		"run_id": run.RunID, "step_id": "define", "request_id": "claim-b",
	})
	if resumed.Generation <= claim.Generation {
		t.Errorf("resume did not advance the generation: %+v", resumed)
	}

	// The dead process's generation is now fenced, in the new process too.
	stale := serverB.call(t, "save_checkpoint", map[string]any{
		"run_id": run.RunID, "generation": claim.Generation,
		"next_action": "zombie write", "request_id": "cp-zombie",
	})
	if isError, _ := stale["isError"].(bool); !isError {
		t.Error("expected the dead process's generation to be fenced")
	} else if code := errorCode(t, stale); code != string(v1.CodeStaleClaim) {
		t.Errorf("error code = %s, want STALE_CLAIM", code)
	}

	// Advance with the live generation; the registered plan file survives.
	submitted := callTyped[v1.SubmitResultOutput](t, serverB, "submit_result", map[string]any{
		"run_id":     run.RunID,
		"step_id":    "define",
		"generation": resumed.Generation,
		"outputs":    map[string]any{"feature_id": "F-new-seed", "spec_revision": 1, "status": "fully-specified"},
		"request_id": "submit-b",
	})
	if submitted.NextStep == nil || submitted.NextStep.StepID != "plan" {
		t.Errorf("resume did not advance: %+v", submitted)
	}
	if _, err := os.Stat(planPath); err != nil {
		t.Errorf("registered plan file was removed mid-run: %v", err)
	}
}
