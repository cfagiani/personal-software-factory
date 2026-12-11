package v1

// ImpactDisposition classifies one examined impact candidate.
type ImpactDisposition string

const (
	// DispositionSpecChangeRequired marks a candidate whose accepted
	// behavior must change; its spec joins the revision change set.
	DispositionSpecChangeRequired ImpactDisposition = "spec_change_required"
	// DispositionImplementationOnly marks a candidate needing code or test
	// work without an accepted spec change.
	DispositionImplementationOnly ImpactDisposition = "implementation_only"
	// DispositionNoImpact marks a candidate examined and unaffected.
	DispositionNoImpact ImpactDisposition = "no_impact"
	// DispositionBlocked marks a candidate whose review cannot conclude
	// until a blocker is resolved.
	DispositionBlocked ImpactDisposition = "blocked"
)

// ValidImpactDisposition reports whether kind is one of the four
// dispositions.
func ValidImpactDisposition(kind ImpactDisposition) bool {
	switch kind {
	case DispositionSpecChangeRequired, DispositionImplementationOnly,
		DispositionNoImpact, DispositionBlocked:
		return true
	}
	return false
}

// AnalyzeImpactInput discovers the features an accepted change may affect.
type AnalyzeImpactInput struct {
	RepoSelector
	// RunID links the analysis to a run; candidates are registered in the
	// run's impact register. Discovery without a run is allowed but leaves
	// no register state.
	RunID string `json:"run_id,omitempty"`
	// ProjectID is optional; when present it must match the configuration.
	ProjectID string `json:"project_id,omitempty"`
	// FeatureIDs seeds the search graph; it defaults to the run's features.
	FeatureIDs []string `json:"feature_ids,omitempty"`
	// Components and Interfaces seed the search graph directly.
	Components []string `json:"components,omitempty"`
	Interfaces []string `json:"interfaces,omitempty"`
	// AcceptedSince is the canonical commit the run last saw. Factory
	// documents changed at or after it seed lexical discovery. It defaults
	// to the run's pinned base SHA.
	AcceptedSince string `json:"accepted_since,omitempty"`
	// ProposedDigests maps feature ID to the digest of proposed new
	// content. Re-visiting a feature under a new digest reopens any prior
	// disposition, because register entries are keyed by content digest.
	ProposedDigests map[string]string `json:"proposed_digests,omitempty"`
	RequestID       string            `json:"request_id"`
}

// ChangedRecord is one factory document that changed on the canonical
// branch since the accepted-since commit.
type ChangedRecord struct {
	Path   string `json:"path"`
	Status string `json:"status"` // added, modified or removed
	ID     string `json:"id,omitempty"`
	Kind   string `json:"kind,omitempty"`
}

// ImpactCandidateView is one examined candidate as returned by tools.
type ImpactCandidateView struct {
	ID                string `json:"id"`
	FeatureID         string `json:"feature_id"`
	ContentDigest     string `json:"content_digest"`
	FoundVia          string `json:"found_via"`
	Reason            string `json:"reason"`
	PinnedRevision    int    `json:"pinned_revision"`
	Status            string `json:"status"`
	Disposition       string `json:"disposition"`
	DispositionReason string `json:"disposition_reason"`
	DecidedAt         string `json:"decided_at,omitempty"`
	ProposedDigest    string `json:"proposed_digest,omitempty"`
}

// ManifestRefresh reports one run manifest entry refreshed against the
// current canonical content.
type ManifestRefresh struct {
	Kind      string `json:"kind"`
	RefID     string `json:"ref_id"`
	OldDigest string `json:"old_digest"`
	NewDigest string `json:"new_digest"`
	Revision  int    `json:"revision"`
}

// AnalyzeImpactOutput returns the discovery result and the register state.
type AnalyzeImpactOutput struct {
	RunID           string `json:"run_id,omitempty"`
	CanonicalCommit string `json:"canonical_commit"`
	SourceRef       string `json:"source_ref"`
	// NewCommits are canonical commits since AcceptedSince that touched
	// factory documents.
	NewCommits        []string              `json:"new_commits"`
	ChangedRecords    []ChangedRecord       `json:"changed_records"`
	Candidates        []ImpactCandidateView `json:"candidates"`
	Unresolved        int                   `json:"unresolved"`
	RefreshedManifest []ManifestRefresh     `json:"refreshed_manifest"`
	RequestReused     bool                  `json:"request_reused,omitempty"`
}

// RecordImpactDispositionInput records the review decision for one
// candidate.
type RecordImpactDispositionInput struct {
	RepoSelector
	RunID       string            `json:"run_id"`
	CandidateID string            `json:"candidate_id"`
	Disposition ImpactDisposition `json:"disposition"`
	// Reason explains the classification, for example why an unaffected
	// candidate is unaffected.
	Reason    string `json:"reason"`
	RequestID string `json:"request_id"`
}

// RecordImpactDispositionOutput returns the updated candidate and the
// number of still-unresolved candidates of the run.
type RecordImpactDispositionOutput struct {
	Candidate     ImpactCandidateView `json:"candidate"`
	Unresolved    int                 `json:"unresolved"`
	RequestReused bool                `json:"request_reused,omitempty"`
}
