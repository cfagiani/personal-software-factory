package v1

// GetContextInput assembles the durable context for one feature or run.
type GetContextInput struct {
	RepoSelector
	// ProjectID is optional; when present it must match the configuration.
	ProjectID string `json:"project_id,omitempty"`
	// View is canonical (default) or worktree.
	View string `json:"view,omitempty"`
	// RunID links the context to a run; its pinned revisions and impact
	// register are included.
	RunID string `json:"run_id,omitempty"`
	// FeatureIDs narrows the context; it defaults to the run's features and
	// finally to the whole catalog.
	FeatureIDs []string `json:"feature_ids,omitempty"`
}

// ContextFeature is one feature with the references a run needs.
type ContextFeature struct {
	ID                  string        `json:"id"`
	Title               string        `json:"title"`
	Status              FeatureStatus `json:"status"`
	SpecRevision        int           `json:"spec_revision"`
	ImplementedRevision int           `json:"implemented_revision"`
	Components          []string      `json:"components,omitempty"`
	DependsOn           []string      `json:"depends_on,omitempty"`
	Interfaces          []string      `json:"interfaces,omitempty"`
	Decisions           []string      `json:"decisions,omitempty"`
	Path                string        `json:"path"`
}

// ContextDocument is one durable artifact (architecture, standard, decision,
// component, change) with its content digest.
type ContextDocument struct {
	Path      string    `json:"path"`
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Kind      string    `json:"kind"`
	Lifecycle Lifecycle `json:"lifecycle"`
	Revision  int       `json:"revision"`
	Digest    string    `json:"digest"`
	Expired   bool      `json:"expired,omitempty"`
}

// GetContextOutput is the assembled project context.
type GetContextOutput struct {
	ProjectID string `json:"project_id"`
	View      string `json:"view"`
	SourceRef string `json:"source_ref"`
	Commit    string `json:"commit"`
	RunID     string `json:"run_id,omitempty"`
	// PinnedRevisions maps feature ID to the spec revision pinned by the
	// run; empty without a run.
	PinnedRevisions map[string]int    `json:"pinned_revisions,omitempty"`
	Features        []ContextFeature  `json:"features"`
	Architecture    []ContextDocument `json:"architecture"`
	Components      []ContextDocument `json:"components"`
	Standards       []ContextDocument `json:"standards"`
	Decisions       []ContextDocument `json:"decisions"`
	Changes         []ContextDocument `json:"changes"`
	// Candidates are the features related to the requested ones through the
	// reference graph or text, with the match reason.
	Candidates []ImpactCandidateView `json:"candidates"`
	// UnresolvedClassifications counts impact register candidates of the
	// run without a disposition.
	UnresolvedClassifications int `json:"unresolved_classifications"`
}
