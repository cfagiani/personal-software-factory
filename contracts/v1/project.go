package v1

// View selects which project state a catalog or workflow query reads.
type View string

const (
	// ViewCanonical reads the configured canonical ref (branch or remote-tracking ref).
	ViewCanonical View = "canonical"
	// ViewWorktree reads the calling worktree, including unpublished edits,
	// and labels the result accordingly.
	ViewWorktree View = "worktree"
)

// ParseView validates a view string, defaulting to the canonical view.
func ParseView(s string) (View, *Error) {
	switch View(s) {
	case "":
		return ViewCanonical, nil
	case ViewCanonical:
		return ViewCanonical, nil
	case ViewWorktree:
		return ViewWorktree, nil
	default:
		return "", NewError(CodeInvalidRequest, "unknown view %q; want canonical or worktree", s).
			WithDetails(map[string]any{"view": s})
	}
}

// ConfigSchemaVersion is the only supported schema_version for project configuration.
const ConfigSchemaVersion = 1

// ProjectConfig is the contents of factory/project.yaml. The project owner
// commits it once; every worktree of the clone resolves the same project.
type ProjectConfig struct {
	SchemaVersion   int    `json:"schema_version" yaml:"schema_version"`
	ProjectID       string `json:"project_id" yaml:"project_id"`
	CanonicalBranch string `json:"canonical_branch" yaml:"canonical_branch"`
	// Remote is optional. When set, the canonical branch is a remote-tracking
	// ref such as origin/main and publication goes through the repository's
	// normal merge process.
	Remote string `json:"remote,omitempty" yaml:"remote,omitempty"`
}

// RepoSelector is the optional repository selector carried by every tool
// input. The factory server is registered once per host and serves every
// repository: a call names the repository it operates on, or the server's
// default directory applies. The selector is the launch context of the call,
// not request content — idempotency payload hashes never see it, so retrying
// the same request from another worktree of the clone reuses the run.
type RepoSelector struct {
	// Repo optionally names the repository root or any directory inside the
	// worktree to operate on. Linked worktrees of one clone share the run
	// state through the Git common directory.
	Repo string `json:"repo,omitempty"`
}

// RepoPath returns the selected repository path ("" when unset).
func (r RepoSelector) RepoPath() string { return r.Repo }

// ClearRepo removes the selector so it never enters an idempotency payload
// hash or a replayed request.
func (r *RepoSelector) ClearRepo() { r.Repo = "" }

// FactoryInfoInput resolves the factory state of one repository.
type FactoryInfoInput struct {
	RepoSelector
}

// FactoryInfoOutput describes the resolved project, worktree and factory
// state locations of the repository the call selected.
type FactoryInfoOutput struct {
	// Configured reports whether factory/project.yaml was resolved.
	Configured bool `json:"configured"`
	// ConfigSource says where the configuration came from: worktree, head,
	// origin-head or missing.
	ConfigSource    string `json:"config_source"`
	ProjectID       string `json:"project_id,omitempty"`
	CanonicalBranch string `json:"canonical_branch,omitempty"`
	Remote          string `json:"remote,omitempty"`
	WorktreeRoot    string `json:"worktree_root"`
	CommonDir       string `json:"common_dir"`
	Branch          string `json:"branch,omitempty"`
	Detached        bool   `json:"detached,omitempty"`
	StateDBPath     string `json:"state_db_path"`
	RunsDir         string `json:"runs_dir"`
}
