package v1

// FeatureStatus is the stored lifecycle state of a feature document.
type FeatureStatus string

const (
	// FeatureDraft is a seed or incomplete definition.
	FeatureDraft FeatureStatus = "draft"
	// FeatureFullySpecified is the first accepted, buildable definition.
	FeatureFullySpecified FeatureStatus = "fully-specified"
	// FeatureImplemented means verified code on the canonical branch
	// satisfies the current spec.
	FeatureImplemented FeatureStatus = "implemented"
	// FeatureRevised means the accepted spec has outstanding implementation work.
	FeatureRevised FeatureStatus = "revised"
)

// ValidFeatureStatus reports whether s is one of the four feature states.
func ValidFeatureStatus(s FeatureStatus) bool {
	switch s {
	case FeatureDraft, FeatureFullySpecified, FeatureImplemented, FeatureRevised:
		return true
	}
	return false
}

// UnimplementedStatuses is the expansion of the "unimplemented" preset.
func UnimplementedStatuses() []FeatureStatus {
	return []FeatureStatus{FeatureDraft, FeatureFullySpecified, FeatureRevised}
}

// ReadyStatuses is the expansion of the "ready" preset.
func ReadyStatuses() []FeatureStatus {
	return []FeatureStatus{FeatureFullySpecified, FeatureRevised}
}

// Lifecycle is the document lifecycle of every non-feature catalog record.
type Lifecycle string

const (
	LifecycleDraft      Lifecycle = "draft"
	LifecycleAccepted   Lifecycle = "accepted"
	LifecycleSuperseded Lifecycle = "superseded"
)

// ValidLifecycle reports whether s is a permitted artifact lifecycle.
func ValidLifecycle(s Lifecycle) bool {
	switch s {
	case LifecycleDraft, LifecycleAccepted, LifecycleSuperseded:
		return true
	}
	return false
}

// ChangeType classifies a spec-body edit. Substantive is the default.
type ChangeType string

const (
	// ChangeSubstantive alters behavior or obligations and must bump the revision.
	ChangeSubstantive ChangeType = "substantive"
	// ChangeEditorial corrects spelling or layout only; it preserves revision
	// and status and requires a recorded rationale.
	ChangeEditorial ChangeType = "editorial"
)

// FeatureRecord is one factory/features/<feature-id>.md document.
type FeatureRecord struct {
	SchemaVersion       int           `json:"schema_version"`
	ID                  string        `json:"id"`
	Title               string        `json:"title"`
	Status              FeatureStatus `json:"status"`
	SpecRevision        int           `json:"spec_revision"`
	ImplementedRevision *int          `json:"implemented_revision"`
	Components          []string      `json:"components,omitempty"`
	DependsOn           []string      `json:"depends_on,omitempty"`
	Interfaces          []string      `json:"interfaces,omitempty"`
	Decisions           []string      `json:"decisions,omitempty"`
	ChangeType          ChangeType    `json:"change_type,omitempty"`
	ChangeRationale     string        `json:"change_rationale,omitempty"`
	Body                string        `json:"body,omitempty"`
	Path                string        `json:"path"`
	Commit              string        `json:"commit,omitempty"`
	SourceRef           string        `json:"source_ref,omitempty"`
}

// ArtifactRecord is a brief, architecture document, component, decision,
// standard, fact, exception or revision summary.
type ArtifactRecord struct {
	SchemaVersion int       `json:"schema_version"`
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	Lifecycle     Lifecycle `json:"lifecycle"`
	Revision      int       `json:"revision"`
	// Scope and Expires belong to exceptions.
	Scope   string `json:"scope,omitempty"`
	Expires string `json:"expires,omitempty"`
	// Links to other catalog records.
	Features   []string `json:"features,omitempty"`
	Components []string `json:"components,omitempty"`
	Interfaces []string `json:"interfaces,omitempty"`
	Decisions  []string `json:"decisions,omitempty"`
	// SupersededBy names the record that replaces this one.
	SupersededBy    string     `json:"superseded_by,omitempty"`
	ChangeType      ChangeType `json:"change_type,omitempty"`
	ChangeRationale string     `json:"change_rationale,omitempty"`
	Body            string     `json:"body,omitempty"`
	Path            string     `json:"path"`
	Kind            string     `json:"kind"`
	Commit          string     `json:"commit,omitempty"`
	SourceRef       string     `json:"source_ref,omitempty"`
}

// IsExpired reports whether an exception record has passed its expiry at the
// given time. Records without an expiry are never expired.
func (a *ArtifactRecord) IsExpired(now string) bool {
	if a.Expires == "" {
		return false
	}
	expiry, err := ParseTimestamp(a.Expires)
	if err != nil {
		return false
	}
	at, err := ParseTimestamp(now)
	if err != nil {
		return false
	}
	return at.After(expiry)
}

// DeliveryFeature links one delivered feature to its verified revisions.
type DeliveryFeature struct {
	FeatureID           string `json:"feature_id"`
	SpecRevision        int    `json:"spec_revision"`
	ImplementedRevision int    `json:"implemented_revision"`
}

// CriterionResult is the recorded outcome of one acceptance criterion.
type CriterionResult struct {
	CriterionID string `json:"criterion_id"`
	Outcome     string `json:"outcome"` // pass | fail | manual
	Evidence    string `json:"evidence,omitempty"`
}

// DeliveryRecord is factory/deliveries/<change-id>.json: compact
// verification evidence for a published change set.
type DeliveryRecord struct {
	SchemaVersion  int               `json:"schema_version"`
	ChangeID       string            `json:"change_id"`
	Features       []DeliveryFeature `json:"features"`
	VerifiedCommit string            `json:"verified_commit"`
	Criteria       []CriterionResult `json:"criteria"`
	Evidence       []string          `json:"evidence,omitempty"`
	PublishedAt    string            `json:"published_at,omitempty"`
	Path           string            `json:"path,omitempty"`
}

// FeaturePreset expands to a fixed set of statuses.
type FeaturePreset string

const (
	// PresetUnimplemented expands to draft, fully-specified and revised.
	PresetUnimplemented FeaturePreset = "unimplemented"
	// PresetReady expands to fully-specified and revised.
	PresetReady FeaturePreset = "ready"
)

// ListFeaturesInput filters the feature catalog.
type ListFeaturesInput struct {
	RepoSelector
	// ProjectID is optional; when present it must match the configured project.
	ProjectID string `json:"project_id,omitempty"`
	// View is canonical (default) or worktree.
	View string `json:"view,omitempty"`
	// Preset expands to a status set; explicit Statuses override it.
	Preset FeaturePreset `json:"preset,omitempty"`
	// Statuses filters by exact status; overrides Preset when given.
	Statuses []FeatureStatus `json:"statuses,omitempty"`
	// Component keeps features listing the component ID.
	Component string `json:"component,omitempty"`
	// TitleContains is a case-insensitive substring filter on the title.
	TitleContains string `json:"title_contains,omitempty"`
	// Limit caps the page size; default 50, maximum 500.
	Limit int `json:"limit,omitempty"`
	// Cursor resumes after the last record of the previous page.
	Cursor string `json:"cursor,omitempty"`
}

// FeatureSummary is the compact feature row returned by list_features.
type FeatureSummary struct {
	ID                  string        `json:"id"`
	Title               string        `json:"title"`
	Status              FeatureStatus `json:"status"`
	SpecRevision        int           `json:"spec_revision"`
	ImplementedRevision *int          `json:"implemented_revision"`
}

// ListFeaturesOutput is one page of the feature catalog.
type ListFeaturesOutput struct {
	Features     []FeatureSummary `json:"features"`
	TotalMatched int              `json:"total_matched"`
	NextCursor   string           `json:"next_cursor,omitempty"`
	View         View             `json:"view"`
	SourceRef    string           `json:"source_ref"`
	SourceCommit string           `json:"source_commit"`
}

// GetRecordInput requests one catalog record by ID.
type GetRecordInput struct {
	RepoSelector
	// ID is the record's stable ID (feature, component, decision, ...).
	ID string `json:"id"`
	// Revision optionally requests a historical revision of the record.
	Revision int `json:"revision,omitempty"`
	// View is canonical (default) or worktree.
	View string `json:"view,omitempty"`
	// ProjectID is optional; when present it must match the configured project.
	ProjectID string `json:"project_id,omitempty"`
}

// RecordOutput is a typed union of the catalog record kinds.
type RecordOutput struct {
	Kind         string          `json:"kind"`
	Feature      *FeatureRecord  `json:"feature,omitempty"`
	Artifact     *ArtifactRecord `json:"artifact,omitempty"`
	Delivery     *DeliveryRecord `json:"delivery,omitempty"`
	View         View            `json:"view"`
	SourceRef    string          `json:"source_ref"`
	SourceCommit string          `json:"source_commit"`
	Historical   bool            `json:"historical,omitempty"`
}

// SearchMemoryInput is a substring search across catalog memory.
type SearchMemoryInput struct {
	RepoSelector
	// Query is the required search term (case-insensitive substring).
	Query string `json:"query"`
	// View is canonical (default) or worktree.
	View string `json:"view,omitempty"`
	// Kinds optionally restricts the search (feature, brief, architecture,
	// component, decision, standard, fact, exception, change, delivery).
	Kinds []string `json:"kinds,omitempty"`
	// Limit caps the result count; default 20, maximum 100.
	Limit int `json:"limit,omitempty"`
	// ProjectID is optional; when present it must match the configured project.
	ProjectID string `json:"project_id,omitempty"`
}

// SearchMatch is one catalog hit with its matching reason.
type SearchMatch struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Title   string `json:"title"`
	Path    string `json:"path"`
	Reason  string `json:"reason"`
	Snippet string `json:"snippet,omitempty"`
}

// SearchMemoryOutput is the search result page.
type SearchMemoryOutput struct {
	Matches      []SearchMatch `json:"matches"`
	View         View          `json:"view"`
	SourceRef    string        `json:"source_ref"`
	SourceCommit string        `json:"source_commit"`
}
