// Package dashboard serves the factory views over a loopback-only HTTP
// server: the same embedded single-file pages and the same versioned JSON
// view models the MCP show_* tools return.
//
// The dashboard is a local observation tool, never a control surface:
//
//   - it binds only to 127.0.0.1; the exact URL is printed, the token is
//     never part of it;
//   - a cryptographically random per-process token gates the /api endpoints
//     and reaches the browser through the local /bootstrap endpoint and the
//     X-Factory-Token header — never through a URL;
//   - the Host header is validated against the bound loopback hostnames and
//     the actual port, rejecting DNS-rebinding-style values;
//   - only GET endpoints exist; nothing can mutate factory state;
//   - every response carries conservative security headers, including a
//     CSP compatible with the bundled (fully inline) pages;
//   - there is no permissive CORS and the token is never logged.
//
// The dashboard is intended for local use only and must not be exposed
// through a reverse proxy or a network interface.
package dashboard

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/catalog"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/uibundle"
	"github.com/cfagiani/personal-software-factory/internal/views"
)

// Security policy of every dashboard response. The pages are single-file
// documents with inline style and script (the form MCP Apps resources take,
// with no server of their own to fetch subresources from), so the CSP has
// to allow inline style and script; everything else stays off, and the
// dashboard's own JSON API is the only connect-src target.
const contentSecurityPolicy = "default-src 'none'; " +
	"script-src 'unsafe-inline'; " +
	"style-src 'unsafe-inline'; " +
	"img-src 'self' data:; " +
	"connect-src 'self'; " +
	"frame-ancestors 'none'; " +
	"base-uri 'none'; " +
	"object-src 'none'; " +
	"form-action 'none'"

// validHostNames are the loopback Host header values accepted for the
// bound port. localhost is accepted because browsers resolve it to either
// loopback family; any other value is rejected (DNS rebinding).
var validHostNames = []string{"127.0.0.1", "::1", "localhost"}

// Dashboard serves the views of one resolved repository session.
type Dashboard struct {
	repo  *gitstore.Repo
	cfg   *v1.ProjectConfig
	svc   *views.Service
	token string
	port  int
}

// New resolves dir as a factory repository and builds its dashboard. The
// run store is only ever opened through the read-only view service; the
// dashboard never creates or migrates state.
func New(ctx context.Context, dir string) (*Dashboard, error) {
	abs, err := absPath(dir)
	if err != nil {
		return nil, err
	}
	repo, err := gitstore.Discover(ctx, abs)
	if err != nil {
		return nil, v1.NewError(v1.CodeInvalidRequest,
			"%s is not inside a Git worktree: %v", abs, err).
			WithDetails(map[string]any{"repo": dir})
	}
	cfg, _, err := repo.LoadProjectConfig(ctx)
	if err != nil {
		return nil, err
	}
	var cat *catalog.Catalog
	if cfg != nil {
		cat = catalog.New(repo, cfg)
	}
	token := make([]byte, 32)
	if _, err := rand.Read(token); err != nil {
		return nil, fmt.Errorf("generate dashboard token: %w", err)
	}
	return &Dashboard{
		repo:  repo,
		cfg:   cfg,
		svc:   views.New(repo, cfg, cat),
		token: hex.EncodeToString(token),
	}, nil
}

// RepoRoot returns the worktree root the dashboard serves.
func (d *Dashboard) RepoRoot() string { return d.repo.WorktreeRoot }

// Listen binds the dashboard to the loopback interface and returns the
// exact URL to open plus the listener. port 0 picks an available port; the
// bound port is what Host-header validation accepts afterwards.
func (d *Dashboard) Listen(port int) (string, net.Listener, error) {
	if port < 0 || port > 65535 {
		return "", nil, fmt.Errorf("invalid port %d", port)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return "", nil, fmt.Errorf("bind loopback: %w", err)
	}
	d.port = ln.Addr().(*net.TCPAddr).Port
	return fmt.Sprintf("http://127.0.0.1:%d/", d.port), ln, nil
}

// Serve runs the dashboard until ctx is cancelled, then shuts down
// gracefully.
func (d *Dashboard) Serve(ctx context.Context, ln net.Listener) error {
	server := &http.Server{
		Handler:           d.handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       75 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(ln) }()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if serr := server.Shutdown(shutdownCtx); serr != nil {
			return serr
		}
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// handler wires the middleware chain and the routes. The chain is:
// Host validation → security headers → routes. Only GET patterns are
// registered; net/http answers every other method with 405 (GET patterns
// also match HEAD, which serves the headers without the body).
func (d *Dashboard) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /bootstrap", d.handleBootstrap)
	mux.HandleFunc("GET /api/board", d.requireToken(d.handleBoard))
	mux.HandleFunc("GET /api/run", d.requireToken(d.handleRun))
	mux.HandleFunc("GET /api/catalog", d.requireToken(d.handleCatalog))
	mux.HandleFunc("GET /ui/{page}", d.handlePage)
	mux.HandleFunc("GET /", d.handleRoot)
	// No catch-all: unknown paths 404, and a known path called with a
	// non-GET method gets the 405 ServeMux derives from the GET patterns.
	return d.withSecurityHeaders(d.validateHost(mux))
}

// validateHost rejects requests whose Host header is not one of the
// loopback hostnames on the actual bound port (DNS-rebinding defense).
func (d *Dashboard) validateHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, port, err := net.SplitHostPort(r.Host)
		if err != nil || port != strconv.Itoa(d.port) || !slices.Contains(validHostNames, strings.Trim(host, "[]")) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// withSecurityHeaders sets the conservative policy on every response.
func (d *Dashboard) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

// requireToken gates the JSON API on the per-process access token, carried
// in the X-Factory-Token header. The comparison is constant-time; the
// token is never logged and never accepted from a URL.
func (d *Dashboard) requireToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("X-Factory-Token")
		if subtle.ConstantTimeCompare([]byte(got), []byte(d.token)) != 1 {
			writeError(w, http.StatusUnauthorized, v1.CodeInvalidRequest, "missing or invalid X-Factory-Token")
			return
		}
		next(w, r)
	}
}

// handleRoot points the bare URL at the board page.
func (d *Dashboard) handleRoot(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/ui/board.html", http.StatusFound)
}

// handlePage serves the embedded single-file view pages by exact name.
func (d *Dashboard) handlePage(w http.ResponseWriter, r *http.Request) {
	page := r.PathValue("page")
	if !slices.Contains(uibundle.Pages, page) {
		http.NotFound(w, r)
		return
	}
	data, err := views.Asset(page)
	if err != nil {
		writeError(w, http.StatusInternalServerError, v1.CodeInternal, "view asset unavailable")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(data)
}

// handleBootstrap hands the browser its access token and the repository
// identity. It is loopback-only and Host-validated like every other route;
// the token never travels in a URL.
func (d *Dashboard) handleBootstrap(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      d.token,
		"repo":       d.repo.WorktreeRoot,
		"branch":     d.repo.Branch,
		"configured": d.cfg != nil,
	})
}

func (d *Dashboard) handleBoard(w http.ResponseWriter, r *http.Request) {
	board, err := d.svc.Board(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"summary": views.SummaryBoard(board),
		"board":   board,
	})
}

func (d *Dashboard) handleRun(w http.ResponseWriter, r *http.Request) {
	runID := strings.TrimSpace(r.URL.Query().Get("run"))
	if runID == "" {
		writeError(w, http.StatusBadRequest, v1.CodeInvalidRequest, "run is required")
		return
	}
	detail, err := d.svc.Run(r.Context(), runID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"summary": views.SummaryRun(detail),
		"run":     detail,
	})
}

func (d *Dashboard) handleCatalog(w http.ResponseWriter, r *http.Request) {
	view, err := d.svc.Catalog(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"summary": views.SummaryCatalog(view),
		"catalog": view,
	})
}

// --- response helpers ---------------------------------------------------------

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code v1.ErrorCode, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{"code": code, "message": message},
	})
}

// writeDomainError maps a contract error onto its HTTP status, keeping the
// structured error shape the MCP tools return.
func writeDomainError(w http.ResponseWriter, err error) {
	domain := v1.AsError(err)
	status := http.StatusInternalServerError
	switch domain.Code {
	case v1.CodeNotFound:
		status = http.StatusNotFound
	case v1.CodeInvalidRequest:
		status = http.StatusBadRequest
	}
	writeJSON(w, status, map[string]any{"error": domain})
}

func absPath(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", v1.NewError(v1.CodeInvalidRequest, "a repository directory is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", v1.NewError(v1.CodeInvalidRequest, "repo %q: %v", dir, err)
	}
	return abs, nil
}
