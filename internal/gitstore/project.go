package gitstore

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v3"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
)

// ConfigPath is the project configuration file inside a repository.
const ConfigPath = "factory/project.yaml"

// ProjectConfigSource identifies where factory/project.yaml was resolved from.
type ProjectConfigSource string

const (
	// ConfigFromWorktree means the file is present in the calling worktree.
	ConfigFromWorktree ProjectConfigSource = "worktree"
	// ConfigFromHead means the file was read from the HEAD commit.
	ConfigFromHead ProjectConfigSource = "head"
	// ConfigFromOriginHead means the file was read from origin/HEAD.
	ConfigFromOriginHead ProjectConfigSource = "origin-head"
	// ConfigMissing means no configuration could be resolved.
	ConfigMissing ProjectConfigSource = "missing"
)

// LoadProjectConfig resolves factory/project.yaml. It prefers the calling
// worktree, then the HEAD commit, then origin/HEAD, so a fresh clone of a
// configured project works even before any local branch carries the file.
func (r *Repo) LoadProjectConfig(ctx context.Context) (*v1.ProjectConfig, ProjectConfigSource, error) {
	data, err := os.ReadFile(filepath.Join(r.WorktreeRoot, ConfigPath))
	switch {
	case err == nil:
		cfg, perr := ParseProjectConfig(data, ConfigPath)
		if perr != nil {
			return nil, "", perr
		}
		return cfg, ConfigFromWorktree, nil
	case !errors.Is(err, fs.ErrNotExist):
		return nil, "", fmt.Errorf("read %s: %w", ConfigPath, err)
	}

	for _, ref := range []string{"HEAD", "origin/HEAD"} {
		data, err := r.ShowFile(ctx, ref, ConfigPath)
		if err != nil {
			continue
		}
		cfg, perr := ParseProjectConfig(data, ConfigPath+"@"+ref)
		if perr != nil {
			return nil, "", perr
		}
		source := ConfigFromHead
		if ref == "origin/HEAD" {
			source = ConfigFromOriginHead
		}
		return cfg, source, nil
	}
	return nil, ConfigMissing, nil
}

// ParseProjectConfig decodes and validates factory/project.yaml content.
// It is exported so the configure_project flow can round-trip the
// configuration it is about to write.
func ParseProjectConfig(data []byte, where string) (*v1.ProjectConfig, *v1.Error) {
	var cfg v1.ProjectConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, v1.NewError(v1.CodeCatalogError, "parse %s: %v", where, err).
			WithDetails(map[string]any{"path": where})
	}
	if cfg.SchemaVersion != v1.ConfigSchemaVersion {
		return nil, v1.NewError(v1.CodeCatalogError,
			"%s: unsupported schema_version %d; want %d", where, cfg.SchemaVersion, v1.ConfigSchemaVersion).
			WithDetails(map[string]any{"path": where, "schema_version": cfg.SchemaVersion})
	}
	if cfg.ProjectID == "" {
		return nil, v1.NewError(v1.CodeCatalogError, "%s: project_id is required", where).
			WithDetails(map[string]any{"path": where})
	}
	if !ValidUUID(cfg.ProjectID) {
		return nil, v1.NewError(v1.CodeCatalogError,
			"%s: project_id %q is not a UUID", where, cfg.ProjectID).
			WithDetails(map[string]any{"path": where, "project_id": cfg.ProjectID})
	}
	if cfg.CanonicalBranch == "" {
		return nil, v1.NewError(v1.CodeCatalogError, "%s: canonical_branch is required", where).
			WithDetails(map[string]any{"path": where})
	}
	return &cfg, nil
}

// ShowFile returns the contents of path at the given Git ref.
func (r *Repo) ShowFile(ctx context.Context, ref, path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := commandContext(ctx, r.WorktreeRoot, "show", ref+":"+path)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git show %s:%s: %w", ref, path, err)
	}
	return out, nil
}

// RefExists reports whether the given ref resolves to a commit.
func (r *Repo) RefExists(ctx context.Context, ref string) bool {
	_, err := r.GitOutput(ctx, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	return err == nil
}

// ValidUUID performs a loose UUID shape check (8-4-4-4-12 hexadecimal).
func ValidUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range s {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !isHex(byte(c)) {
				return false
			}
		}
	}
	return true
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}
