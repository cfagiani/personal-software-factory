package v1

// RunStatus is the lifecycle of a foreman run.
type RunStatus string

const (
	// RunActive means the run owns its claims and is progressing.
	RunActive RunStatus = "active"
	// RunPaused means an open blocker pauses the run.
	RunPaused RunStatus = "paused"
	// RunCompleted means every workflow step finished.
	RunCompleted RunStatus = "completed"
	// RunCancelled means the run was abandoned.
	RunCancelled RunStatus = "cancelled"
)

// BlockerKind classifies why a run paused.
type BlockerKind string

const (
	// BlockerQuestion waits for an owner answer.
	BlockerQuestion BlockerKind = "question"
	// BlockerConflict records conflicting requirements or evidence.
	BlockerConflict BlockerKind = "conflict"
	// BlockerOwnership records another run owning a required feature.
	BlockerOwnership BlockerKind = "ownership"
	// BlockerVerification records a failed or stale verification.
	BlockerVerification BlockerKind = "verification"
	// BlockerPublication records an outstanding Git publication.
	BlockerPublication BlockerKind = "publication"
)

// Blocker is one paused reason attached to a run.
type Blocker struct {
	ID         string      `json:"id"`
	Kind       BlockerKind `json:"kind"`
	Message    string      `json:"message"`
	Status     string      `json:"status"` // open | resolved
	Resolution string      `json:"resolution,omitempty"`
	CreatedAt  string      `json:"created_at"`
	ResolvedAt string      `json:"resolved_at,omitempty"`
}

// StepAssignment is the current work assignment of a run.
type StepAssignment struct {
	StepID         string `json:"step_id"`
	Title          string `json:"title"`
	Instructions   string `json:"instructions,omitempty"`
	Generation     int64  `json:"generation"`
	LeaseExpiresAt string `json:"lease_expires_at,omitempty"`
}

// StartRunInput starts (or resumes idempotently) one workflow run.
type StartRunInput struct {
	RepoSelector
	// WorkflowKey names the assembly line, e.g. feature-implementation.
	WorkflowKey string `json:"workflow_key"`
	// WorkflowVersion pins a version; 0 selects the highest shipped version.
	WorkflowVersion int `json:"workflow_version,omitempty"`
	// ProjectID is optional; when present it must match the configured project.
	ProjectID string `json:"project_id,omitempty"`
	// FeatureIDs are the features the run owns (claims acquired together
	// in stable ID order).
	FeatureIDs []string `json:"feature_ids,omitempty"`
	// NewRequest carries a free-form request for runs without features.
	NewRequest string `json:"new_request,omitempty"`
	// Worktree optionally overrides the launching worktree as run location.
	Worktree string `json:"worktree,omitempty"`
	// RequestID is the idempotency key for this start.
	RequestID string `json:"request_id"`
}

// StartRunOutput reports the started or resumed run.
type StartRunOutput struct {
	RunID           string          `json:"run_id"`
	WorkflowKey     string          `json:"workflow_key"`
	WorkflowVersion int             `json:"workflow_version"`
	WorkflowDigest  string          `json:"workflow_digest"`
	ProjectID       string          `json:"project_id"`
	FeatureIDs      []string        `json:"feature_ids"`
	PinnedRevisions map[string]int  `json:"pinned_revisions,omitempty"`
	Status          RunStatus       `json:"status"`
	CurrentStep     *StepAssignment `json:"current_step,omitempty"`
	Blockers        []Blocker       `json:"blockers"`
	RequestReused   bool            `json:"request_reused,omitempty"`
}

// FindRunsInput filters runs by feature, component, worktree or status.
type FindRunsInput struct {
	RepoSelector
	FeatureID string `json:"feature_id,omitempty"`
	Component string `json:"component,omitempty"`
	Worktree  string `json:"worktree,omitempty"`
	// Status filters one status (active, paused, completed or cancelled);
	// "any" disables the filter. Empty returns active and paused runs only.
	Status RunStatus `json:"status,omitempty"`
	Limit  int       `json:"limit,omitempty"`
}

// RunSummary is the compact run row returned by find_runs.
type RunSummary struct {
	RunID           string    `json:"run_id"`
	WorkflowKey     string    `json:"workflow_key"`
	WorkflowVersion int       `json:"workflow_version"`
	ProjectID       string    `json:"project_id"`
	Status          RunStatus `json:"status"`
	CurrentStep     string    `json:"current_step"`
	Worktree        string    `json:"worktree"`
	FeatureIDs      []string  `json:"feature_ids"`
	BlockerCount    int       `json:"blocker_count"`
	CreatedAt       string    `json:"created_at"`
	UpdatedAt       string    `json:"updated_at"`
}

// FindRunsOutput is the run search result.
type FindRunsOutput struct {
	Runs []RunSummary `json:"runs"`
}

// GetRunInput requests one run in full.
type GetRunInput struct {
	RepoSelector
	RunID string `json:"run_id"`
}

// StepState is one workflow step's progress inside a run.
type StepState struct {
	StepID      string `json:"step_id"`
	Title       string `json:"title"`
	Status      string `json:"status"` // done | current | pending
	Generation  int64  `json:"generation,omitempty"`
	CompletedAt string `json:"completed_at,omitempty"`
}

// CheckpointState is the recoverable state of a run.
type CheckpointState struct {
	Generation         int64             `json:"generation"`
	Remote             string            `json:"remote,omitempty"`
	Branch             string            `json:"branch,omitempty"`
	BaseSHA            string            `json:"base_sha,omitempty"`
	WorkingSHA         string            `json:"working_sha,omitempty"`
	Dirty              bool              `json:"dirty,omitempty"`
	LastAcceptedInputs map[string]any    `json:"last_accepted_inputs,omitempty"`
	TestProgress       map[string]string `json:"test_progress,omitempty"`
	NextAction         string            `json:"next_action,omitempty"`
	SavedAt            string            `json:"saved_at"`
}

// PendingWrite is one outstanding publication ledger entry.
type PendingWrite struct {
	OperationID string   `json:"operation_id"`
	RunID       string   `json:"run_id,omitempty"`
	ProjectID   string   `json:"project_id"`
	Kind        string   `json:"kind"`
	ProposalRef string   `json:"proposal_ref"`
	Paths       []string `json:"paths"`
	// ChangeDigest is the digest confirm_publication must carry for this
	// change set; the ledger records it so a lost response never forces a
	// client-side recomputation.
	ChangeDigest string `json:"change_digest,omitempty"`
	// ExpectedDigests maps every record path to the sha256 of its proposed
	// content, so the owner can verify the change set before confirming.
	ExpectedDigests map[string]string `json:"expected_digests,omitempty"`
	Status          string            `json:"status"` // pending | acknowledged | superseded
	CreatedAt       string            `json:"created_at"`
	AcknowledgedAt  string            `json:"acknowledged_at,omitempty"`
}

// GetRunOutput is the full view of one run.
type GetRunOutput struct {
	RunID           string           `json:"run_id"`
	WorkflowKey     string           `json:"workflow_key"`
	WorkflowVersion int              `json:"workflow_version"`
	WorkflowDigest  string           `json:"workflow_digest"`
	ProjectID       string           `json:"project_id"`
	Status          RunStatus        `json:"status"`
	CurrentStep     string           `json:"current_step"`
	Worktree        string           `json:"worktree"`
	FeatureIDs      []string         `json:"feature_ids"`
	PinnedRevisions map[string]int   `json:"pinned_revisions,omitempty"`
	Steps           []StepState      `json:"steps"`
	Checkpoint      *CheckpointState `json:"checkpoint,omitempty"`
	Blockers        []Blocker        `json:"blockers"`
	PendingWrites   []PendingWrite   `json:"pending_writes"`
	CreatedAt       string           `json:"created_at"`
	UpdatedAt       string           `json:"updated_at"`
}

// ClaimStepInput claims (or renews) the current step of a run.
type ClaimStepInput struct {
	RepoSelector
	RunID     string `json:"run_id"`
	StepID    string `json:"step_id"`
	RequestID string `json:"request_id"`
	// Generation fences stale workers; 0 claims afresh when possible.
	Generation int64 `json:"generation,omitempty"`
}

// ClaimStepOutput reports the fresh claim.
type ClaimStepOutput struct {
	RunID          string   `json:"run_id"`
	StepID         string   `json:"step_id"`
	Generation     int64    `json:"generation"`
	AttemptID      string   `json:"attempt_id"`
	LeaseExpiresAt string   `json:"lease_expires_at"`
	FeatureClaims  []string `json:"feature_claims,omitempty"`
	RequestReused  bool     `json:"request_reused,omitempty"`
}

// CheckpointFile registers one temporary run file (plan, note or discovery
// material) stored under the run directory in the Git common directory.
type CheckpointFile struct {
	// Path is repository-external, under factory/runs/<run-id>/.
	Path string `json:"path"`
	// Kind is plan, note or discovery.
	Kind string `json:"kind"`
}

// SaveCheckpointInput records recoverable run state.
type SaveCheckpointInput struct {
	RepoSelector
	RunID              string            `json:"run_id"`
	Generation         int64             `json:"generation"`
	Remote             string            `json:"remote,omitempty"`
	Branch             string            `json:"branch,omitempty"`
	BaseSHA            string            `json:"base_sha,omitempty"`
	WorkingSHA         string            `json:"working_sha,omitempty"`
	Dirty              bool              `json:"dirty,omitempty"`
	LastAcceptedInputs map[string]any    `json:"last_accepted_inputs,omitempty"`
	TestProgress       map[string]string `json:"test_progress,omitempty"`
	NextAction         string            `json:"next_action,omitempty"`
	Files              []CheckpointFile  `json:"files,omitempty"`
	RequestID          string            `json:"request_id"`
}

// SaveCheckpointOutput reports the accepted checkpoint and the next step.
type SaveCheckpointOutput struct {
	RunID         string          `json:"run_id"`
	Generation    int64           `json:"generation"`
	SavedAt       string          `json:"saved_at"`
	NextStep      *StepAssignment `json:"next_step,omitempty"`
	RequestReused bool            `json:"request_reused,omitempty"`
}

// SubmitResultInput completes (or blocks) the current step.
type SubmitResultInput struct {
	RepoSelector
	RunID      string `json:"run_id"`
	StepID     string `json:"step_id"`
	Generation int64  `json:"generation"`
	// Outputs carries the step's required outputs; names must match the
	// workflow definition exactly.
	Outputs map[string]any `json:"outputs,omitempty"`
	// CodeRefs are file paths or commits touched by the step.
	CodeRefs []string `json:"code_refs,omitempty"`
	// Blocker optionally pauses the run instead of advancing.
	Blocker   *BlockerInput `json:"blocker,omitempty"`
	RequestID string        `json:"request_id"`
}

// BlockerInput describes a new blocker.
type BlockerInput struct {
	Kind    BlockerKind `json:"kind"`
	Message string      `json:"message"`
}

// SubmitResultOutput reports the transition outcome.
type SubmitResultOutput struct {
	RunID         string          `json:"run_id"`
	StepCompleted string          `json:"step_completed,omitempty"`
	RunStatus     RunStatus       `json:"run_status"`
	NextStep      *StepAssignment `json:"next_step,omitempty"`
	Blockers      []Blocker       `json:"blockers"`
	RequestReused bool            `json:"request_reused,omitempty"`
}

// ResolveBlockerInput clears one blocker.
type ResolveBlockerInput struct {
	RepoSelector
	RunID      string `json:"run_id"`
	BlockerID  string `json:"blocker_id"`
	Resolution string `json:"resolution"`
	RequestID  string `json:"request_id"`
}

// ResolveBlockerOutput reports the run after resolution.
type ResolveBlockerOutput struct {
	RunID         string          `json:"run_id"`
	RunStatus     RunStatus       `json:"run_status"`
	CurrentStep   *StepAssignment `json:"current_step,omitempty"`
	Blockers      []Blocker       `json:"blockers"`
	RequestReused bool            `json:"request_reused,omitempty"`
}

// ListPendingWritesInput lists outstanding publication ledger entries.
type ListPendingWritesInput struct {
	RepoSelector
	RunID     string `json:"run_id,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
	// IncludeAcknowledged also returns acknowledged entries.
	IncludeAcknowledged bool `json:"include_acknowledged,omitempty"`
}

// ListPendingWritesOutput is the ledger page.
type ListPendingWritesOutput struct {
	Writes []PendingWrite `json:"writes"`
}

// AckWriteInput acknowledges one publication operation after Git confirms it.
type AckWriteInput struct {
	RepoSelector
	OperationID string `json:"operation_id"`
	RequestID   string `json:"request_id"`
}

// AckWriteOutput reports the reconciliation result.
type AckWriteOutput struct {
	OperationID     string `json:"operation_id"`
	Status          string `json:"status"`
	Reconciled      bool   `json:"reconciled"`
	CanonicalCommit string `json:"canonical_commit,omitempty"`
	RequestReused   bool   `json:"request_reused,omitempty"`
}

// CancelRunInput cancels one active or paused run. It is the escape hatch
// for an unrecoverable run: the feature claims are released immediately
// instead of waiting out the claim lease.
type CancelRunInput struct {
	RepoSelector
	RunID string `json:"run_id"`
	// Reason optionally records why the run is cancelled.
	Reason    string `json:"reason,omitempty"`
	RequestID string `json:"request_id"`
}

// CancelRunOutput reports the cancellation result.
type CancelRunOutput struct {
	RunID  string `json:"run_id"`
	Status string `json:"status"`
	// ClaimsReleased is true when the run held feature claims that this
	// call released.
	ClaimsReleased bool `json:"claims_released"`
	RequestReused  bool `json:"request_reused,omitempty"`
}

// ClaimFeaturesInput collects the feature claims of a run onto the affected
// implementation features. The revision line uses it to own every feature
// its coordinated plan will change, atomically.
type ClaimFeaturesInput struct {
	RepoSelector
	RunID      string   `json:"run_id"`
	FeatureIDs []string `json:"feature_ids"`
	// Transfer explicitly takes the claims of the listed features from
	// their current owning run. The original run keeps its history, branch
	// and SHA. Without the explicit transfer, a live claim of another run
	// blocks the whole collection with BLOCKED_BY_RUN.
	Transfer  []string `json:"transfer,omitempty"`
	RequestID string   `json:"request_id"`
}

// ClaimFeaturesOutput reports the collected claims.
type ClaimFeaturesOutput struct {
	Claims        []FeatureClaim `json:"claims"`
	Transferred   []string       `json:"transferred,omitempty"`
	RequestReused bool           `json:"request_reused,omitempty"`
}

// FeatureClaim is one collected feature claim.
type FeatureClaim struct {
	FeatureID  string `json:"feature_id"`
	RunID      string `json:"run_id"`
	Generation int64  `json:"generation"`
	Worktree   string `json:"worktree,omitempty"`
}
