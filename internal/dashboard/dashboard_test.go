package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/runstore"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

const projectYAML = `schema_version: 1
project_id: 3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d
canonical_branch: main
`

// newTestDashboard builds a configured repository with one active run and
// starts the dashboard handler against it.
func newTestDashboard(t *testing.T) (*Dashboard, string) {
	t.Helper()
	root := testutil.NewRepo(t)
	testutil.WriteFile(t, root, "factory/project.yaml", projectYAML)
	testutil.WriteFile(t, root, "factory/features/F-alpha.md", `---
schema_version: 1
id: F-alpha
title: Login flow
status: fully-specified
spec_revision: 1
---

## Outcome

Users can log in.
`)
	testutil.CommitAll(t, root, "seed factory project")

	ctx := context.Background()
	dash, err := New(ctx, root)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Seed one active run through the read-write store (the test setup,
	// never the dashboard itself).
	store, err := runstore.Open(dash.repo.StateDBPath())
	if err != nil {
		t.Fatalf("open state: %v", err)
	}
	err = store.Transaction(ctx, func(tx *runstore.Tx) error {
		return tx.InsertRun(runstore.Run{
			ID: "run-alpha", ProjectID: "proj-1", WorkflowKey: "feature-implementation",
			Version: 1, Digest: "digest", Status: "active", CurrentStep: "implement",
			Worktree: "/wt/alpha", CreatedAt: "2026-06-15T09:00:00Z", UpdatedAt: "2026-06-15T10:00:00Z",
		}, []runstore.RunFeature{{RunID: "run-alpha", FeatureID: "F-alpha", SpecRevision: 1}}, nil)
	})
	store.Close()
	if err != nil {
		t.Fatalf("seed run: %v", err)
	}

	url, ln, err := dash.Listen(0)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	if !strings.HasPrefix(url, "http://127.0.0.1:") {
		t.Errorf("URL %q is not loopback", url)
	}
	return dash, root
}

// get performs a request against the dashboard handler with the given Host
// header and extra headers.
func get(t *testing.T, dash *Dashboard, host, path string, headers map[string]string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = host
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	dash.handler().ServeHTTP(rec, req)
	return rec.Result()
}

func hostOf(dash *Dashboard) string {
	return "127.0.0.1:" + itoa(dash.port)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}

// TestBootstrapAndTokenGate checks the token bootstrap flow: the API
// rejects missing and wrong tokens and accepts the bootstrapped one.
func TestBootstrapAndTokenGate(t *testing.T) {
	dash, _ := newTestDashboard(t)
	host := hostOf(dash)

	resp := get(t, dash, host, "/bootstrap", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("bootstrap status = %d", resp.StatusCode)
	}
	var boot struct {
		Token      string `json:"token"`
		Repo       string `json:"repo"`
		Configured bool   `json:"configured"`
	}
	decodeJSON(t, resp, &boot)
	if len(boot.Token) != 64 {
		t.Errorf("bootstrap token = %q, want 64 hex characters", boot.Token)
	}
	if !boot.Configured {
		t.Errorf("bootstrap reports the project unconfigured")
	}

	// No token: 401.
	resp = get(t, dash, host, "/api/board", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("api without token = %d, want 401", resp.StatusCode)
	}
	// Wrong token: 401.
	resp = get(t, dash, host, "/api/board", map[string]string{"X-Factory-Token": "deadbeef"})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("api with wrong token = %d, want 401", resp.StatusCode)
	}
	// Bootstrapped token: 200.
	resp = get(t, dash, host, "/api/board", map[string]string{"X-Factory-Token": boot.Token})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("api with token = %d", resp.StatusCode)
	}
	var payload struct {
		Summary string   `json:"summary"`
		Board   v1.Board `json:"board"`
	}
	decodeJSON(t, resp, &payload)
	if payload.Board.Counts.Active != 1 {
		t.Errorf("board counts = %+v, want one active run", payload.Board.Counts)
	}
	if payload.Summary == "" {
		t.Errorf("board payload carries no summary")
	}
}

// TestHostValidation rejects DNS-rebinding-style Host headers and wrong
// ports, and accepts the loopback names on the bound port.
func TestHostValidation(t *testing.T) {
	dash, _ := newTestDashboard(t)

	for _, bad := range []string{
		"evil.example.com",
		"evil.example.com:" + itoa(dash.port),
		"127.0.0.1:1",
		"localhost:1",
		"",
	} {
		resp := get(t, dash, bad, "/bootstrap", nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("Host %q = %d, want 403", bad, resp.StatusCode)
		}
	}
	for _, good := range []string{
		"127.0.0.1:" + itoa(dash.port),
		"localhost:" + itoa(dash.port),
		"[::1]:" + itoa(dash.port),
	} {
		resp := get(t, dash, good, "/bootstrap", nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("Host %q = %d, want 200", good, resp.StatusCode)
		}
	}
}

// TestSecurityHeaders pins the conservative response policy.
func TestSecurityHeaders(t *testing.T) {
	dash, _ := newTestDashboard(t)
	resp := get(t, dash, hostOf(dash), "/ui/board.html", nil)
	h := resp.Header
	if h.Get("Content-Security-Policy") == "" ||
		!strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("CSP = %q", h.Get("Content-Security-Policy"))
	}
	if h.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", h.Get("X-Content-Type-Options"))
	}
	if h.Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("Referrer-Policy = %q", h.Get("Referrer-Policy"))
	}
	if h.Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", h.Get("Cache-Control"))
	}
	if h.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("dashboard must not enable CORS, got %q", h.Get("Access-Control-Allow-Origin"))
	}
}

// TestMethodGuard rejects every non-GET method.
func TestMethodGuard(t *testing.T) {
	dash, _ := newTestDashboard(t)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req := httptest.NewRequest(method, "/api/board", nil)
		req.Host = hostOf(dash)
		rec := httptest.NewRecorder()
		dash.handler().ServeHTTP(rec, req)
		if rec.Result().StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s /api/board = %d, want 405", method, rec.Result().StatusCode)
		}
	}
}

// TestPageRoutes serves the embedded pages by exact name and nothing else.
func TestPageRoutes(t *testing.T) {
	dash, _ := newTestDashboard(t)
	host := hostOf(dash)

	for _, page := range []string{"board.html", "run.html", "catalog.html"} {
		resp := get(t, dash, host, "/ui/"+page, nil)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("/ui/%s = %d", page, resp.StatusCode)
			continue
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("/ui/%s content type = %q", page, ct)
		}
		body, _ := io.ReadAll(resp.Body)
		if !strings.Contains(string(body), "<!DOCTYPE html>") {
			t.Errorf("/ui/%s does not serve an HTML document", page)
		}
	}
	for _, path := range []string{"/ui/other.html", "/ui/", "/secrets.yaml", "/api/nope"} {
		resp := get(t, dash, host, path, map[string]string{"X-Factory-Token": dash.token})
		if resp.StatusCode == http.StatusOK {
			t.Errorf("%s served with 200", path)
		}
	}
}

// TestRunAndCatalogEndpoints checks the run detail and catalog payloads.
func TestRunAndCatalogEndpoints(t *testing.T) {
	dash, _ := newTestDashboard(t)
	host := hostOf(dash)
	auth := map[string]string{"X-Factory-Token": dash.token}

	resp := get(t, dash, host, "/api/run?run=run-alpha", auth)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/api/run = %d", resp.StatusCode)
	}
	var runPayload struct {
		Summary string       `json:"summary"`
		Run     v1.RunDetail `json:"run"`
	}
	decodeJSON(t, resp, &runPayload)
	if runPayload.Run.RunID != "run-alpha" || runPayload.Run.WorkflowKey != "feature-implementation" {
		t.Errorf("run payload = %+v", runPayload.Run)
	}

	resp = get(t, dash, host, "/api/run", auth)
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("/api/run without run = %d, want 400", resp.StatusCode)
	}

	resp = get(t, dash, host, "/api/run?run=ghost", auth)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("/api/run?run=ghost = %d, want 404", resp.StatusCode)
	}

	resp = get(t, dash, host, "/api/catalog", auth)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/api/catalog = %d", resp.StatusCode)
	}
	var catPayload struct {
		Catalog v1.Catalog `json:"catalog"`
	}
	decodeJSON(t, resp, &catPayload)
	if len(catPayload.Catalog.Features) != 1 || catPayload.Catalog.Features[0].ID != "F-alpha" {
		t.Errorf("catalog payload = %+v", catPayload.Catalog)
	}
}

// TestDashboardNeverWrites pins the read-only guarantee end to end:
// serving every endpoint leaves the state database byte-identical.
func TestDashboardNeverWrites(t *testing.T) {
	dash, _ := newTestDashboard(t)
	dbPath := dash.repo.StateDBPath()
	before := fileSHA(t, dbPath)

	host := hostOf(dash)
	auth := map[string]string{"X-Factory-Token": dash.token}
	for _, path := range []string{"/bootstrap", "/ui/board.html", "/api/board", "/api/run?run=run-alpha", "/api/catalog"} {
		headers := auth
		if path == "/bootstrap" || path == "/ui/board.html" {
			headers = nil
		}
		resp := get(t, dash, host, path, headers)
		if resp.StatusCode >= 400 {
			t.Errorf("%s = %d", path, resp.StatusCode)
		}
	}
	if after := fileSHA(t, dbPath); after != before {
		t.Errorf("state database changed: %s -> %s", before, after)
	}
}

// TestNewRejectsNonRepo checks the repository boundary validation.
func TestNewRejectsNonRepo(t *testing.T) {
	dir := t.TempDir()
	if _, err := New(context.Background(), dir); err == nil {
		t.Errorf("New accepted a directory outside a Git worktree")
	}
	if _, err := New(context.Background(), "  "); err == nil {
		t.Errorf("New accepted an empty directory")
	}
}

func decodeJSON(t *testing.T, resp *http.Response, out any) {
	t.Helper()
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
}

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
