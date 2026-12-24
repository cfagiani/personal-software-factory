// View payloads: the versioned, read-only presentation contracts shared by
// the show_* MCP tools, the embedded MCP Apps pages and the local
// dashboard. They are assembled by internal/views from the run store, the
// catalog documents and the workflow definitions; nothing in this package is
// written by a view request.
package v1

// ViewsSchemaVersion is the schema version carried by every view payload.
// Bump it when a view model changes in a way a frontend must detect.
const ViewsSchemaVersion = 1

// --- tool inputs -----------------------------------------------------------

// ShowBoardInput requests the run board of one repository.
type ShowBoardInput struct {
	RepoSelector
}

// ShowRunInput requests the detail view of one run.
type ShowRunInput struct {
	RepoSelector
	// RunID is the required run to display.
	RunID string `json:"run_id"`
}

// ShowCatalogInput requests the catalog overview of one repository.
type ShowCatalogInput struct {
	RepoSelector
}

// --- tool results ----------------------------------------------------------

// ShowBoardResult is the structured content of show_board: the view payload
// plus the text-fallback summary.
type ShowBoardResult struct {
	// Summary repeats the essential Markdown fallback for clients that
	// surface structured content but hide text blocks.
	Summary string `json:"summary"`
	Board   Board  `json:"board"`
}

// ShowRunResult is the structured content of show_run.
type ShowRunResult struct {
	Summary   string    `json:"summary"`
	RunDetail RunDetail `json:"run"`
}

// ShowCatalogResult is the structured content of show_catalog.
type ShowCatalogResult struct {
	Summary string  `json:"summary"`
	Catalog Catalog `json:"catalog"`
}

// --- board -----------------------------------------------------------------

// Board is the run board: every run that needs attention or is in flight,
// grouped by state.
type Board struct {
	SchemaVersion int    `json:"schema_version"`
	GeneratedAt   string `json:"generated_at"`
	// Repo is the absolute worktree root the view was assembled for.
	Repo string `json:"repo"`
	// Branch is the worktree branch of the resolved session, when known.
	Branch string      `json:"branch,omitempty"`
	Counts BoardCounts `json:"counts"`
	Groups BoardGroups `json:"groups"`
}

// BoardCounts are the run counts per board group.
type BoardCounts struct {
	Blocked int `json:"blocked"`
	Active  int `json:"active"`
	Recent  int `json:"recent"`
}

// BoardGroups holds the runs of each board group, each sorted by last
// activity (most recent first).
type BoardGroups struct {
	Blocked []BoardRun `json:"blocked"`
	Active  []BoardRun `json:"active"`
	Recent  []BoardRun `json:"recent"`
}

// BoardRun is one run row on the board.
type BoardRun struct {
	RunID           string         `json:"run_id"`
	WorkflowKey     string         `json:"workflow_key"`
	WorkflowVersion int            `json:"workflow_version"`
	Status          RunStatus      `json:"status"`
	Features        []BoardFeature `json:"features"`
	// CurrentStep is the step ID the run sits at, when it has one.
	CurrentStep string `json:"current_step,omitempty"`
	StepTitle   string `json:"step_title,omitempty"`
	// StepPosition is the 1-based position of the current step in the
	// workflow; 0 when the step is unknown or the workflow is unavailable.
	StepPosition int `json:"step_position,omitempty"`
	StepCount    int `json:"step_count"`
	// Blocker is the first open blocker, when the run has one.
	Blocker *Blocker `json:"blocker,omitempty"`
	// BlockerCount is the number of open blockers.
	BlockerCount int `json:"blocker_count"`
	// NextAction is the checkpoint's next action, when recorded.
	NextAction string `json:"next_action,omitempty"`
	Worktree   string `json:"worktree"`
	Branch     string `json:"branch,omitempty"`
	WorkingSHA string `json:"working_sha,omitempty"`
	// LastActivityAt is the newest of the run's updated_at and checkpoint
	// saved_at; AgeSeconds is the age of that timestamp at generation time.
	LastActivityAt string `json:"last_activity_at"`
	AgeSeconds     int64  `json:"age_seconds"`
}

// BoardFeature is one feature attached to a board run. The title and status
// come from the canonical catalog and are empty when the catalog is
// unavailable.
type BoardFeature struct {
	ID     string        `json:"id"`
	Title  string        `json:"title,omitempty"`
	Status FeatureStatus `json:"status,omitempty"`
}

// --- run detail ------------------------------------------------------------

// RunDetail is the full display view of one run.
type RunDetail struct {
	SchemaVersion int    `json:"schema_version"`
	GeneratedAt   string `json:"generated_at"`
	Repo          string `json:"repo"`

	RunID           string    `json:"run_id"`
	WorkflowKey     string    `json:"workflow_key"`
	WorkflowVersion int       `json:"workflow_version"`
	WorkflowDigest  string    `json:"workflow_digest"`
	Status          RunStatus `json:"status"`
	CurrentStep     string    `json:"current_step,omitempty"`
	// CurrentStepTitle is the title of the current workflow step.
	CurrentStepTitle string          `json:"current_step_title,omitempty"`
	Features         []RunFeatureRef `json:"features"`

	// Steps lists every workflow step in execution order.
	Steps []RunStep `json:"steps"`
	// NextAction is the checkpoint's next action, when recorded.
	NextAction string `json:"next_action,omitempty"`

	Blockers   []Blocker        `json:"blockers"`
	Checkpoint *CheckpointState `json:"checkpoint,omitempty"`

	// Verification carries the checkpoint's recorded test progress: one
	// entry per criterion the run has reported on.
	Verification []VerificationCriterion `json:"verification"`
	// Attempts carries every recorded execution attempt of the run.
	Attempts []RunAttempt `json:"attempts"`

	PendingWrites []PendingWrite `json:"pending_writes"`
	// Events is the run's event timeline, newest first.
	Events []RunEvent `json:"events"`

	Branch     string `json:"branch,omitempty"`
	Worktree   string `json:"worktree"`
	WorkingSHA string `json:"working_sha,omitempty"`
	BaseSHA    string `json:"base_sha,omitempty"`

	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
	CompletedAt string `json:"completed_at,omitempty"`
}

// RunFeatureRef is one feature a run owns, with its pinned spec revision
// and the canonical catalog title/status when available.
type RunFeatureRef struct {
	ID           string        `json:"id"`
	Title        string        `json:"title,omitempty"`
	Status       FeatureStatus `json:"status,omitempty"`
	SpecRevision int           `json:"spec_revision"`
}

// RunStep is one workflow step in a run's execution order.
type RunStep struct {
	StepID string `json:"step_id"`
	Title  string `json:"title"`
	// Status is done, current or pending.
	Status      string `json:"status"`
	Generation  int64  `json:"generation,omitempty"`
	CompletedAt string `json:"completed_at,omitempty"`
}

// VerificationCriterion is one recorded verification outcome.
type VerificationCriterion struct {
	Criterion string `json:"criterion"`
	Outcome   string `json:"outcome"`
	Evidence  string `json:"evidence,omitempty"`
}

// RunAttempt is one recorded execution attempt of a run step.
type RunAttempt struct {
	AttemptID  string `json:"attempt_id"`
	StepID     string `json:"step_id"`
	Generation int64  `json:"generation"`
	StartedAt  string `json:"started_at"`
	EndedAt    string `json:"ended_at,omitempty"`
	// State is completed, blocked, superseded or live.
	State string `json:"state"`
	// Summary is a short, safe-to-display rendering of the attempt's
	// result summary (output names, code refs, blocker note).
	Summary string `json:"summary,omitempty"`
}

// RunEvent is one entry of the run's event timeline.
type RunEvent struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind"`
	At   string `json:"at"`
	// Summary is a concise, safe-to-display rendering of the event payload.
	Summary string `json:"summary,omitempty"`
}

// --- catalog ---------------------------------------------------------------

// Catalog is the catalog overview: every feature with its lifecycle state,
// unmet dependencies and active claims.
type Catalog struct {
	SchemaVersion int    `json:"schema_version"`
	GeneratedAt   string `json:"generated_at"`
	Repo          string `json:"repo"`
	// SourceRef and SourceCommit identify the catalog content the view was
	// assembled from (canonical branch and its commit).
	SourceRef    string `json:"source_ref"`
	SourceCommit string `json:"source_commit"`
	// Counts maps each feature status to its number of features.
	Counts map[string]int `json:"counts"`
	// BuildableCount is the number of features reported buildable.
	BuildableCount int              `json:"buildable_count"`
	Features       []CatalogFeature `json:"features"`
	// DocumentErrors names catalog documents that failed to parse; the
	// remaining features are still listed.
	DocumentErrors []string `json:"document_errors,omitempty"`
}

// CatalogFeature is one feature row of the catalog view.
type CatalogFeature struct {
	ID     string        `json:"id"`
	Title  string        `json:"title"`
	Status FeatureStatus `json:"status"`
	// SpecRevision is the current canonical spec revision;
	// ImplementedRevision is the revision verified as implemented, when any.
	SpecRevision        int      `json:"spec_revision"`
	ImplementedRevision *int     `json:"implemented_revision,omitempty"`
	Components          []string `json:"components,omitempty"`
	DependsOn           []string `json:"depends_on,omitempty"`
	// UnmetDependencies lists depends_on entries that are missing from the
	// catalog or not yet implemented.
	UnmetDependencies []string `json:"unmet_dependencies,omitempty"`
	// Buildable reports whether the feature can be started now: a ready
	// status, no unmet dependencies and no live claim by another run. A
	// buildable feature still needs an explicit start_run through the
	// workflow tools.
	Buildable bool `json:"buildable"`
	// Claim is the active feature claim, when one exists.
	Claim *CatalogClaim `json:"claim,omitempty"`
}

// CatalogClaim is the active claim on a feature.
type CatalogClaim struct {
	RunID        string    `json:"run_id"`
	RunStatus    RunStatus `json:"run_status,omitempty"`
	Worktree     string    `json:"worktree,omitempty"`
	LeaseExpires string    `json:"lease_expires_at"`
	// LeaseExpired reports whether the claim lease has passed its expiry.
	LeaseExpired bool `json:"lease_expired"`
}
