// The registry resolves tool calls to per-worktree sessions. The server is
// registered once per host and serves every repository: each call names its
// repository with the optional repo input (or the server's default directory
// applies), the registry discovers the Git environment on demand and caches
// one session per worktree root. Linked worktrees of one clone resolve their
// own session, but they share the state database through the Git common
// directory, so a run started from one worktree is visible from another.
//
// In plugin mode (a non-empty FACTORY_PLUGIN_ROOT environment variable, set
// by the plugin launchers) the server was started by a host outside any
// project: the registry never falls back to a default directory, and every
// call must name its repository with an absolute path.
package mcp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/catalog"
	"github.com/cfagiani/personal-software-factory/internal/foreman"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
)

// PluginRootEnv is the environment variable the plugin launchers set to
// start the server in plugin mode. A host launches a plugin's server from
// the plugin package, outside any project, so the server's working directory
// says nothing about the repository to work on.
const PluginRootEnv = "FACTORY_PLUGIN_ROOT"

// PluginMode reports whether the environment starts the server in plugin
// mode: a non-empty FACTORY_PLUGIN_ROOT.
func PluginMode() bool {
	return strings.TrimSpace(os.Getenv(PluginRootEnv)) != ""
}

// Session is the resolved factory environment of one worktree.
type Session struct {
	// Repo is the resolved Git environment of the worktree.
	Repo *gitstore.Repo
	// Config is the resolved factory/project.yaml; nil when the project is
	// not configured. Source says where the configuration came from.
	Config *v1.ProjectConfig
	Source gitstore.ProjectConfigSource
	// Catalog answers catalog queries; nil when the project is not configured.
	Catalog *catalog.Catalog
	// Foreman answers run lifecycle requests; nil when the project is not
	// configured. It opens the shared state database lazily.
	Foreman *foreman.Foreman
}

// Registry resolves tool calls to sessions, caching one session per
// worktree root. A session is created on first use: the repository is
// discovered, factory/project.yaml is loaded and the catalog and foreman are
// built. A session created before the project was configured re-reads the
// configuration on later calls, so committing factory/project.yaml takes
// effect without restarting the server.
type Registry struct {
	defaultDir string
	pluginMode bool
	log        func(msg, detail string)

	mu       sync.Mutex
	sessions map[string]*Session
}

// NewRegistry builds a registry. defaultDir is the directory resolved when a
// tool call omits the repo input; it may sit outside a Git worktree, in
// which case only calls that carry repo resolve. log receives diagnostics;
// it must never write to stdout.
func NewRegistry(defaultDir string, log func(msg, detail string)) *Registry {
	if log == nil {
		log = func(string, string) {}
	}
	return &Registry{defaultDir: defaultDir, log: log, sessions: map[string]*Session{}}
}

// NewPluginRegistry builds a registry for plugin mode: the server was started
// by a host from a plugin package outside any project, so there is no default
// directory and every call must name its repository with an absolute path.
// log receives diagnostics; it must never write to stdout.
func NewPluginRegistry(log func(msg, detail string)) *Registry {
	if log == nil {
		log = func(string, string) {}
	}
	return &Registry{pluginMode: true, log: log, sessions: map[string]*Session{}}
}

// Resolve returns the session for dir. An empty dir falls back to the
// registry's default directory — except in plugin mode, where a missing or
// relative repo is rejected with a typed error naming the absolute worktree
// path. The resolved worktree root keys the cache, so every worktree of a
// clone resolves its own session against the shared state database.
func (r *Registry) Resolve(ctx context.Context, dir string) (*Session, error) {
	explicit := strings.TrimSpace(dir) != ""
	if r.pluginMode {
		if !explicit {
			return nil, pluginRepoMissing()
		}
		if !filepath.IsAbs(dir) {
			return nil, pluginRepoRelative(dir)
		}
	}
	if !explicit {
		dir = r.defaultDir
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, repoError(dir, err)
	}
	repo, err := gitstore.Discover(ctx, abs)
	if err != nil {
		if !explicit {
			// A server registered once per host typically starts outside
			// any repository; every call must then name its repo.
			return nil, v1.NewError(v1.CodeInvalidRequest,
				"%s is not inside a Git worktree; pass the repo input naming the repository to work on", abs)
		}
		return nil, repoError(dir, err)
	}
	// Discover resolves symlinks, so the worktree root is a stable cache key
	// even when the path arrives through a symlinked directory (macOS
	// temporary directories live under /var, which symlinks to /private/var).
	key := repo.WorktreeRoot

	r.mu.Lock()
	defer r.mu.Unlock()
	if s, ok := r.sessions[key]; ok {
		// A session created before factory/project.yaml existed picks the
		// configuration up once it appears.
		if s.Config == nil {
			if aerr := r.attach(s, ctx); aerr != nil {
				return nil, aerr
			}
		}
		return s, nil
	}
	s := &Session{Repo: repo}
	if err := r.attach(s, ctx); err != nil {
		return nil, err
	}
	r.sessions[key] = s
	r.log("factory session resolved",
		"worktree "+repo.WorktreeRoot+" common "+repo.CommonDir+" branch "+repo.Branch)
	return s, nil
}

// Close releases the state database handles of every cached session.
func (r *Registry) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	var firstErr error
	for _, s := range r.sessions {
		if s.Foreman != nil {
			if err := s.Foreman.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// Log returns the registry's diagnostics logger.
func (r *Registry) Log() func(msg, detail string) { return r.log }

// Refresh reloads factory/project.yaml of a session and rebuilds its
// catalog and foreman, releasing any state database handle of the previous
// foreman. configure_project uses it so a newly written or replaced
// configuration takes effect immediately, in this server process.
func (r *Registry) Refresh(ctx context.Context, s *Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s.Foreman != nil {
		if err := s.Foreman.Close(); err != nil {
			r.log("state database close failed", err.Error())
		}
		s.Foreman = nil
	}
	s.Catalog = nil
	if err := r.attach(s, ctx); err != nil {
		return err
	}
	r.log("session refreshed", "worktree "+s.Repo.WorktreeRoot+" config "+string(s.Source))
	return nil
}

// attach loads factory/project.yaml and builds the catalog and foreman of a
// session. A missing configuration leaves the session unconfigured without
// an error; an invalid one fails the call so the owner sees the parse error.
func (r *Registry) attach(s *Session, ctx context.Context) error {
	cfg, source, err := s.Repo.LoadProjectConfig(ctx)
	if err != nil {
		return err
	}
	s.Config, s.Source = cfg, source
	if cfg == nil {
		r.log("project not configured", "config "+gitstore.ConfigPath+" at "+s.Repo.WorktreeRoot)
		return nil
	}
	s.Catalog = catalog.New(s.Repo, cfg)
	s.Foreman = foreman.New(s.Repo, s.Catalog, r.log)
	r.log("project resolved",
		"project_id "+cfg.ProjectID+" canonical "+cfg.CanonicalBranch+" source "+string(source))
	return nil
}

// repoError builds the invalid-request error for a repo input that does not
// resolve to a Git worktree.
func repoError(dir string, cause error) error {
	return v1.NewError(v1.CodeInvalidRequest,
		"repo %q does not resolve to a Git worktree: %v", dir, cause).
		WithDetails(map[string]any{"repo": dir})
}

// pluginRepoMissing builds the invalid-request error for a plugin-mode call
// that omits the repo input: the server's working directory says nothing
// about the repository to work on.
func pluginRepoMissing() error {
	return v1.NewError(v1.CodeInvalidRequest,
		"plugin mode: the repo input is required; pass the absolute path of the worktree to operate on").
		WithDetails(map[string]any{"plugin_mode": true})
}

// pluginRepoRelative builds the invalid-request error for a plugin-mode call
// whose repo input is not an absolute path.
func pluginRepoRelative(dir string) error {
	return v1.NewError(v1.CodeInvalidRequest,
		"plugin mode: repo %q is not absolute; pass the absolute path of the worktree to operate on", dir).
		WithDetails(map[string]any{"plugin_mode": true, "repo": dir})
}
