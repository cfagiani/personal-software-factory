// Bootstrap primitives for the configure_project tool live here: writing and
// committing factory/project.yaml, and building the factory_info view of a
// resolved repository. They work before a project is configured, so they
// depend only on the resolved Git environment.
package gitstore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
)

// WriteProjectConfig commits cfg as factory/project.yaml in the worktree and
// returns the commit carrying it. The configuration round-trips through
// ParseProjectConfig so the factory never writes a file it would reject.
// When the committed tree already carries exactly this configuration the call
// is a no-op and reports the current HEAD, which keeps retries and replays
// from piling up empty commits.
func (r *Repo) WriteProjectConfig(ctx context.Context, cfg *v1.ProjectConfig) (string, error) {
	data, merr := yaml.Marshal(cfg)
	if merr != nil {
		return "", fmt.Errorf("encode %s: %w", ConfigPath, merr)
	}
	if _, perr := ParseProjectConfig(data, ConfigPath); perr != nil {
		return "", perr
	}
	path := filepath.Join(r.WorktreeRoot, ConfigPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("create %s directory: %w", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", fmt.Errorf("write %s: %w", ConfigPath, err)
	}
	if out, err := r.GitOutput(ctx, "add", "--", ConfigPath); err != nil {
		return "", fmt.Errorf("stage %s: %w: %s", ConfigPath, err, out)
	}
	staged, serr := r.GitOutput(ctx, "diff", "--cached", "--name-only")
	if serr != nil {
		return "", fmt.Errorf("inspect staged %s: %w", ConfigPath, serr)
	}
	head, herr := r.GitOutput(ctx, "rev-parse", "HEAD")
	if herr != nil {
		// A brand-new repository has no commit yet; the commit below creates
		// the first one.
		head = ""
	}
	if strings.TrimSpace(staged) == "" {
		// The tree already carries this exact configuration.
		return head, nil
	}
	if err := r.requireGitIdentity(ctx); err != nil {
		return "", err
	}
	msg := fmt.Sprintf("factory: configure project %s", cfg.ProjectID)
	if out, cerr := r.GitOutput(ctx, "commit", "-m", msg); cerr != nil {
		return "", fmt.Errorf("commit %s: %w: %s", ConfigPath, cerr, out)
	}
	sha, rerr := r.GitOutput(ctx, "rev-parse", "HEAD")
	if rerr != nil {
		return "", fmt.Errorf("resolve HEAD after configuring: %w", rerr)
	}
	return sha, nil
}

// requireGitIdentity fails with actionable guidance when Git has no commit
// identity configured for this repository.
func (r *Repo) requireGitIdentity(ctx context.Context) error {
	for _, key := range []string{"user.name", "user.email"} {
		out, err := r.GitOutput(ctx, "config", "--get", key)
		if err != nil || strings.TrimSpace(out) == "" {
			return v1.NewError(v1.CodeInvalidRequest,
				"git identity %s is not configured; set it before configuring the project", key)
		}
	}
	return nil
}

// BuildFactoryInfo assembles the factory_info view of a repository. cfg may
// be nil, which reports an unconfigured project.
func BuildFactoryInfo(repo *Repo, cfg *v1.ProjectConfig, source ProjectConfigSource) v1.FactoryInfoOutput {
	out := v1.FactoryInfoOutput{
		WorktreeRoot: repo.WorktreeRoot,
		CommonDir:    repo.CommonDir,
		Branch:       repo.Branch,
		Detached:     repo.Detached,
		StateDBPath:  repo.StateDBPath(),
		RunsDir:      repo.RunsDir(),
		ConfigSource: string(source),
	}
	if cfg != nil {
		out.Configured = true
		out.ProjectID = cfg.ProjectID
		out.CanonicalBranch = cfg.CanonicalBranch
		out.Remote = cfg.Remote
	}
	return out
}