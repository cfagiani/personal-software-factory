package catalog

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
)

// IDPattern is the stable ID shape: a type prefix, a separator and a
// non-empty suffix (slug or UUID).
var IDPattern = regexp.MustCompile(`^[A-Za-z]+-[A-Za-z0-9][A-Za-z0-9._-]*$`)

// featureFront is the strict YAML shape of a feature document header.
type featureFront struct {
	SchemaVersion       *int     `yaml:"schema_version"`
	ID                  string   `yaml:"id"`
	Title               string   `yaml:"title"`
	Status              string   `yaml:"status"`
	SpecRevision        *int     `yaml:"spec_revision"`
	ImplementedRevision *int     `yaml:"implemented_revision"`
	Components          []string `yaml:"components"`
	DependsOn           []string `yaml:"depends_on"`
	Interfaces          []string `yaml:"interfaces"`
	Decisions           []string `yaml:"decisions"`
	ChangeType          string   `yaml:"change_type"`
	ChangeRationale     string   `yaml:"change_rationale"`
}

// artifactFront is the strict YAML shape of a non-feature document header.
type artifactFront struct {
	SchemaVersion   *int     `yaml:"schema_version"`
	ID              string   `yaml:"id"`
	Title           string   `yaml:"title"`
	Lifecycle       string   `yaml:"lifecycle"`
	Revision        *int     `yaml:"revision"`
	Scope           string   `yaml:"scope"`
	Expires         string   `yaml:"expires"`
	Features        []string `yaml:"features"`
	Components      []string `yaml:"components"`
	Interfaces      []string `yaml:"interfaces"`
	Decisions       []string `yaml:"decisions"`
	SupersededBy    string   `yaml:"superseded_by"`
	ChangeType      string   `yaml:"change_type"`
	ChangeRationale string   `yaml:"change_rationale"`
}

// decodeFront parses YAML front matter strictly: unknown fields are errors.
func decodeFront(front []byte, target any) error {
	dec := yaml.NewDecoder(bytes.NewReader(front))
	dec.KnownFields(true)
	if err := dec.Decode(target); err != nil {
		return err
	}
	return nil
}

// ParseFeature parses and validates one feature document.
func ParseFeature(path string, data []byte) (*v1.FeatureRecord, *v1.Error) {
	front, body, err := SplitFrontmatter(data)
	if err != nil {
		return nil, frontmatterError(path, err)
	}
	var fm featureFront
	if err := decodeFront(front, &fm); err != nil {
		return nil, v1.NewError(v1.CodeCatalogError, "invalid front matter in %s: %v", path, err).
			WithDetails(map[string]any{"path": path})
	}
	if err := validateCommon(fm.SchemaVersion, fm.ID, fm.Title, fm.ChangeType, fm.ChangeRationale, path); err != nil {
		return nil, err
	}
	status := v1.FeatureStatus(fm.Status)
	if !v1.ValidFeatureStatus(status) {
		return nil, v1.NewError(v1.CodeCatalogError,
			"%s: invalid status %q; want draft, fully-specified, implemented or revised", path, fm.Status).
			WithDetails(map[string]any{"path": path, "status": fm.Status})
	}
	if fm.SpecRevision == nil || *fm.SpecRevision < 1 {
		return nil, v1.NewError(v1.CodeCatalogError,
			"%s: spec_revision must be an integer >= 1", path).
			WithDetails(map[string]any{"path": path})
	}
	if perr := validateFeatureRevisions(status, *fm.SpecRevision, fm.ImplementedRevision, path); perr != nil {
		return nil, perr
	}
	rec := &v1.FeatureRecord{
		SchemaVersion:       *fm.SchemaVersion,
		ID:                  fm.ID,
		Title:               fm.Title,
		Status:              status,
		SpecRevision:        *fm.SpecRevision,
		ImplementedRevision: fm.ImplementedRevision,
		Components:          fm.Components,
		DependsOn:           fm.DependsOn,
		Interfaces:          fm.Interfaces,
		Decisions:           fm.Decisions,
		ChangeType:          v1.ChangeType(fm.ChangeType),
		ChangeRationale:     fm.ChangeRationale,
		Body:                strings.TrimLeft(string(body), "\n"),
		Path:                path,
	}
	return rec, nil
}

// ParseArtifact parses and validates one non-feature document. kind names
// the document class (brief, architecture, component, ...).
func ParseArtifact(path, kind string, data []byte) (*v1.ArtifactRecord, *v1.Error) {
	front, body, err := SplitFrontmatter(data)
	if err != nil {
		return nil, frontmatterError(path, err)
	}
	var fm artifactFront
	if err := decodeFront(front, &fm); err != nil {
		return nil, v1.NewError(v1.CodeCatalogError, "invalid front matter in %s: %v", path, err).
			WithDetails(map[string]any{"path": path})
	}
	if err := validateCommon(fm.SchemaVersion, fm.ID, fm.Title, fm.ChangeType, fm.ChangeRationale, path); err != nil {
		return nil, err
	}
	lifecycle := v1.Lifecycle(fm.Lifecycle)
	if !v1.ValidLifecycle(lifecycle) {
		return nil, v1.NewError(v1.CodeCatalogError,
			"%s: invalid lifecycle %q; want draft, accepted or superseded", path, fm.Lifecycle).
			WithDetails(map[string]any{"path": path, "lifecycle": fm.Lifecycle})
	}
	if fm.Revision == nil || *fm.Revision < 1 {
		return nil, v1.NewError(v1.CodeCatalogError,
			"%s: revision must be an integer >= 1", path).
			WithDetails(map[string]any{"path": path})
	}
	if kind == "exception" {
		if strings.TrimSpace(fm.Scope) == "" {
			return nil, v1.NewError(v1.CodeCatalogError,
				"%s: exceptions must carry a scope", path).
				WithDetails(map[string]any{"path": path})
		}
		if strings.TrimSpace(fm.Expires) == "" {
			return nil, v1.NewError(v1.CodeCatalogError,
				"%s: exceptions must carry an expiry", path).
				WithDetails(map[string]any{"path": path})
		}
		if _, perr := v1.ParseTimestamp(fm.Expires); perr != nil {
			return nil, v1.NewError(v1.CodeCatalogError,
				"%s: invalid exception expiry %q: %v", path, fm.Expires, perr).
				WithDetails(map[string]any{"path": path})
		}
	}
	rec := &v1.ArtifactRecord{
		SchemaVersion:   *fm.SchemaVersion,
		ID:              fm.ID,
		Title:           fm.Title,
		Lifecycle:       lifecycle,
		Revision:        *fm.Revision,
		Scope:           fm.Scope,
		Expires:         fm.Expires,
		Features:        fm.Features,
		Components:      fm.Components,
		Interfaces:      fm.Interfaces,
		Decisions:       fm.Decisions,
		SupersededBy:    fm.SupersededBy,
		ChangeType:      v1.ChangeType(fm.ChangeType),
		ChangeRationale: fm.ChangeRationale,
		Body:            strings.TrimLeft(string(body), "\n"),
		Path:            path,
		Kind:            kind,
	}
	return rec, nil
}

func validateCommon(schemaVersion *int, id, title, changeType, rationale, path string) *v1.Error {
	if schemaVersion == nil || *schemaVersion != 1 {
		return v1.NewError(v1.CodeCatalogError,
			"%s: schema_version must be 1", path).
			WithDetails(map[string]any{"path": path})
	}
	if !IDPattern.MatchString(id) {
		return v1.NewError(v1.CodeCatalogError,
			"%s: id %q must use the <Type>-<suffix> shape with a stable suffix", path, id).
			WithDetails(map[string]any{"path": path, "id": id})
	}
	if strings.TrimSpace(title) == "" {
		return v1.NewError(v1.CodeCatalogError, "%s: title is required", path).
			WithDetails(map[string]any{"path": path})
	}
	switch v1.ChangeType(changeType) {
	case "", v1.ChangeSubstantive:
	case v1.ChangeEditorial:
		if strings.TrimSpace(rationale) == "" {
			return v1.NewError(v1.CodeCatalogError,
				"%s: editorial change requires a recorded change_rationale", path).
				WithDetails(map[string]any{"path": path})
		}
	default:
		return v1.NewError(v1.CodeCatalogError,
			"%s: change_type %q must be substantive or editorial", path, changeType).
			WithDetails(map[string]any{"path": path})
	}
	return nil
}

// validateFeatureRevisions enforces the stored-status revision contract.
func validateFeatureRevisions(status v1.FeatureStatus, specRevision int, implemented *int, path string) *v1.Error {
	bad := func(format string, args ...any) *v1.Error {
		return v1.NewError(v1.CodeCatalogError, "%s: %s", path, fmt.Sprintf(format, args...)).
			WithDetails(map[string]any{"path": path})
	}
	switch status {
	case v1.FeatureDraft:
		if implemented != nil {
			return bad("%s: draft features must not carry implemented_revision", path)
		}
	case v1.FeatureFullySpecified:
		if implemented != nil {
			return bad("%s: fully-specified features must not carry implemented_revision", path)
		}
	case v1.FeatureImplemented:
		if implemented == nil || *implemented != specRevision {
			return bad("%s: implemented features must have implemented_revision equal to spec_revision %d", path, specRevision)
		}
	case v1.FeatureRevised:
		if implemented != nil && *implemented >= specRevision {
			return bad("%s: revised features must keep implemented_revision below spec_revision %d", path, specRevision)
		}
	}
	return nil
}

func frontmatterError(path string, err error) *v1.Error {
	return v1.NewError(v1.CodeCatalogError, "%s: %v", path, err).
		WithDetails(map[string]any{"path": path})
}

// AllowedFeatureTransition reports whether a feature may move from one
// stored status to another. Staying in the same status is always allowed
// (editorial changes and repeat publications).
func AllowedFeatureTransition(from, to v1.FeatureStatus) bool {
	if from == to {
		return true
	}
	switch from {
	case v1.FeatureDraft:
		return to == v1.FeatureFullySpecified
	case v1.FeatureFullySpecified:
		return to == v1.FeatureRevised || to == v1.FeatureImplemented
	case v1.FeatureImplemented:
		return to == v1.FeatureRevised
	case v1.FeatureRevised:
		return to == v1.FeatureImplemented
	}
	return false
}
