package v1

// RecordChange is one document change inside a proposed change set. The
// record content is carried inline or staged from a file, never both:
// staged bytes keep the proposal identical to the source document.
type RecordChange struct {
	// Path is a repository-relative catalog path under factory/.
	Path string `json:"path"`
	// Content is the full new file content. Mutually exclusive with
	// ContentPath; exactly one of the two carries the record bytes.
	Content string `json:"content,omitempty"`
	// ContentPath optionally names a file whose exact bytes are the record
	// content. Relative paths resolve under the run directory (when the
	// proposal is linked to a run) or the worktree root; absolute paths are
	// used as given. The server reads the file and computes the digests,
	// so no content is re-typed into the request.
	ContentPath string `json:"content_path,omitempty"`
	// ExpectedDigest is the sha256 of the current canonical content at the
	// path. It must be empty exactly when the path does not exist yet, so a
	// proposal either creates a new document or updates a known revision.
	ExpectedDigest string `json:"expected_digest,omitempty"`
}

// ProposeChangeInput prepares a docs-only change set.
type ProposeChangeInput struct {
	RepoSelector
	// ChangeSetID names the change set; the proposal ref is derived from
	// it and stays reachable until the publication is acknowledged.
	ChangeSetID string `json:"change_set_id"`
	// OperationID is the publication ledger ID. Retries must reuse it.
	OperationID string `json:"operation_id"`
	// RunID optionally links the ledger entry to a run.
	RunID string `json:"run_id,omitempty"`
	// Kind classifies the ledger entry, for example docs or delivery.
	Kind string `json:"kind,omitempty"`
	// ExpectedBaseSHA is the canonical commit the proposal was prepared
	// against. Publication fails safely when the canonical branch moved.
	ExpectedBaseSHA string         `json:"expected_base_sha"`
	Records         []RecordChange `json:"records"`
	RequestID       string         `json:"request_id"`
}

// ProposedRecord is one prepared document change with its new digest.
type ProposedRecord struct {
	Path   string `json:"path"`
	Action string `json:"action"` // created or updated
	Digest string `json:"digest"`
	// SourcePath is the file the server read when the record was staged
	// with content_path; it is empty for inline content.
	SourcePath string `json:"source_path,omitempty"`
}

// ProposeChangeOutput describes the prepared proposal commit.
type ProposeChangeOutput struct {
	OperationID    string `json:"operation_id"`
	ChangeSetID    string `json:"change_set_id"`
	ProposalCommit string `json:"proposal_commit"`
	ProposalRef    string `json:"proposal_ref"`
	// ChangeDigest covers the whole change set; confirming a publication
	// must carry it so the owner confirms exactly this content.
	ChangeDigest  string           `json:"change_digest"`
	BaseSHA       string           `json:"base_sha"`
	Records       []ProposedRecord `json:"records"`
	Status        string           `json:"status"`
	RequestReused bool             `json:"request_reused,omitempty"`
}

// ConfirmPublicationInput confirms a prepared change set for publication.
type ConfirmPublicationInput struct {
	RepoSelector
	OperationID string `json:"operation_id"`
	// ChangeDigest must match the digest returned by the proposal step;
	// the confirmation is recorded against the exact change content.
	ChangeDigest string `json:"change_digest"`
	// RecordDigests optionally carries the per-record digests the caller
	// holds (for example captured from the proposal response or computed
	// from the staged sources). When they disagree with the ledger, the
	// mismatch error names the differing record paths.
	RecordDigests map[string]string `json:"record_digests,omitempty"`
	RequestID     string            `json:"request_id"`
}

// ConfirmPublicationOutput reports the publication result.
type ConfirmPublicationOutput struct {
	OperationID string `json:"operation_id"`
	// Status is published when the canonical branch carries the change, or
	// pending when the change awaits confirmation on the canonical branch
	// through the repository's normal merge process.
	Status string `json:"status"`
	// CanonicalCommit is the canonical commit carrying the operation ID.
	CanonicalCommit string `json:"canonical_commit"`
	// Reconciled is true when the canonical branch already carried the
	// operation before this call, for example after a lost acknowledgment.
	Reconciled bool `json:"reconciled,omitempty"`
	// ProposalCommit is the prepared change commit that was published.
	ProposalCommit string `json:"proposal_commit,omitempty"`
	RequestReused  bool   `json:"request_reused,omitempty"`
}

// IntegratePublicationInput integrates a confirmed publication onto the
// canonical branch of a repository that publishes through a remote. The
// integration is a fast-forward merge only: it never forces, never creates
// merge commits and never switches branches under the operator.
type IntegratePublicationInput struct {
	RepoSelector
	OperationID string `json:"operation_id"`
	// Push controls whether the integrated canonical branch is pushed to
	// the configured remote. It defaults to true; false integrates the
	// local canonical branch only.
	Push      *bool  `json:"push,omitempty"`
	RequestID string `json:"request_id"`
}

// IntegratePublicationOutput reports the integration result.
type IntegratePublicationOutput struct {
	OperationID string `json:"operation_id"`
	// Status is "integrated" when this call fast-forwarded the canonical
	// branch, or "acknowledged" when the canonical branch already carried
	// the operation — by hand, by an earlier call whose acknowledgment was
	// lost, or by a local-only publication.
	Status string `json:"status"`
	// CanonicalCommit is the canonical commit carrying the operation ID.
	CanonicalCommit string `json:"canonical_commit"`
	// Pushed is true when the canonical branch reached the remote.
	Pushed bool `json:"pushed,omitempty"`
	// Reconciled is true when the canonical branch already carried the
	// operation before this call.
	Reconciled bool `json:"reconciled,omitempty"`
	// ProposalCommit is the prepared change commit that was integrated.
	ProposalCommit string `json:"proposal_commit,omitempty"`
	RequestReused  bool   `json:"request_reused,omitempty"`
}
