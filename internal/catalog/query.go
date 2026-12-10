package catalog

import (
	"context"
	"fmt"
	"slices"
	"strings"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
)

// GetRecord answers the get_record tool. It resolves one record by ID from
// the requested view and optionally walks the canonical Git history to a
// specific revision of that record.
func (c *Catalog) GetRecord(ctx context.Context, in v1.GetRecordInput) (v1.RecordOutput, error) {
	view, verr := v1.ParseView(in.View)
	if verr != nil {
		return v1.RecordOutput{}, verr
	}
	if strings.TrimSpace(in.ID) == "" {
		return v1.RecordOutput{}, v1.NewError(v1.CodeInvalidRequest, "record id is required")
	}
	if in.ProjectID != "" && (c.cfg == nil || in.ProjectID != c.cfg.ProjectID) {
		return v1.RecordOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"project_id %q does not match the configured project", in.ProjectID)
	}

	snap, err := c.Load(ctx, view)
	if err != nil {
		return v1.RecordOutput{}, err
	}

	out := v1.RecordOutput{View: snap.View, SourceRef: snap.Ref, SourceCommit: snap.Commit}

	// Deliveries are addressed by change ID and carry no revisions.
	if rec := snap.DeliveryByChangeID(in.ID); rec != nil {
		if in.Revision > 0 {
			return v1.RecordOutput{}, v1.NewError(v1.CodeInvalidRequest,
				"delivery records do not carry revisions; revision %d requested for %s", in.Revision, in.ID)
		}
		out.Kind = "delivery"
		out.Delivery = rec
		return out, nil
	}

	if rec := snap.FeatureByID(in.ID); rec != nil {
		if in.Revision > 0 && rec.SpecRevision != in.Revision {
			hist, herr := c.historicalFeature(ctx, rec, in.Revision)
			if herr != nil {
				return v1.RecordOutput{}, herr
			}
			out.Kind = "feature"
			out.Feature = hist
			out.Historical = true
			return out, nil
		}
		out.Kind = "feature"
		out.Feature = rec
		return out, nil
	}

	if rec := snap.ArtifactByID(in.ID); rec != nil {
		if in.Revision > 0 && rec.Revision != in.Revision {
			hist, herr := c.historicalArtifact(ctx, rec, in.Revision)
			if herr != nil {
				return v1.RecordOutput{}, herr
			}
			out.Kind = rec.Kind
			out.Artifact = hist
			out.Historical = true
			return out, nil
		}
		out.Kind = rec.Kind
		out.Artifact = rec
		return out, nil
	}

	details := map[string]any{"id": in.ID}
	if len(snap.Errors) > 0 {
		paths := make([]string, 0, len(snap.Errors))
		for _, e := range snap.Errors {
			paths = append(paths, e.Path)
		}
		details["invalid_paths"] = paths
	}
	return v1.RecordOutput{}, v1.NewError(v1.CodeNotFound, "no catalog record with ID %s", in.ID).
		WithDetails(details)
}

// historicalFeature walks the canonical history of a feature document and
// returns the version whose spec_revision matches.
func (c *Catalog) historicalFeature(ctx context.Context, rec *v1.FeatureRecord, revision int) (*v1.FeatureRecord, error) {
	commits, err := c.repo.FileHistory(ctx, c.cfg.CanonicalBranch, rec.Path)
	if err != nil {
		return nil, err
	}
	for _, sha := range commits {
		data, serr := c.repo.ShowFile(ctx, sha, rec.Path)
		if serr != nil {
			continue // file did not exist at this commit
		}
		old, perr := ParseFeature(rec.Path, data)
		if perr != nil {
			continue
		}
		if old.SpecRevision == revision {
			old.Commit = sha
			old.SourceRef = c.cfg.CanonicalBranch
			return old, nil
		}
	}
	return nil, v1.NewError(v1.CodeNotFound,
		"no historical revision %d of %s found in canonical history", revision, rec.ID).
		WithDetails(map[string]any{"id": rec.ID, "revision": revision, "path": rec.Path})
}

// historicalArtifact walks the canonical history of an artifact document.
func (c *Catalog) historicalArtifact(ctx context.Context, rec *v1.ArtifactRecord, revision int) (*v1.ArtifactRecord, error) {
	commits, err := c.repo.FileHistory(ctx, c.cfg.CanonicalBranch, rec.Path)
	if err != nil {
		return nil, err
	}
	for _, sha := range commits {
		data, serr := c.repo.ShowFile(ctx, sha, rec.Path)
		if serr != nil {
			continue
		}
		old, perr := ParseArtifact(rec.Path, rec.Kind, data)
		if perr != nil {
			continue
		}
		if old.Revision == revision {
			old.Commit = sha
			old.SourceRef = c.cfg.CanonicalBranch
			return old, nil
		}
	}
	return nil, v1.NewError(v1.CodeNotFound,
		"no historical revision %d of %s found in canonical history", revision, rec.ID).
		WithDetails(map[string]any{"id": rec.ID, "revision": revision, "path": rec.Path})
}

// matchReason describes where a search term was found.
type searchHit struct {
	match  v1.SearchMatch
	prio   int
	kind   string
	id     string
}

// SearchMemory answers the search_memory tool with substring matches over
// titles, bodies and reference fields, each with its matching reason.
func (c *Catalog) SearchMemory(ctx context.Context, in v1.SearchMemoryInput) (v1.SearchMemoryOutput, error) {
	view, verr := v1.ParseView(in.View)
	if verr != nil {
		return v1.SearchMemoryOutput{}, verr
	}
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return v1.SearchMemoryOutput{}, v1.NewError(v1.CodeInvalidRequest, "query is required")
	}
	if in.ProjectID != "" && (c.cfg == nil || in.ProjectID != c.cfg.ProjectID) {
		return v1.SearchMemoryOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"project_id %q does not match the configured project", in.ProjectID)
	}
	kindFilter := map[string]bool{}
	for _, k := range in.Kinds {
		kindFilter[k] = true
	}

	snap, err := c.Load(ctx, view)
	if err != nil {
		return v1.SearchMemoryOutput{}, err
	}
	if err := snap.Strict(); err != nil {
		return v1.SearchMemoryOutput{}, err
	}

	needle := strings.ToLower(query)
	wanted := func(kind string) bool {
		return len(kindFilter) == 0 || kindFilter[kind]
	}

	var hits []searchHit
	add := func(h searchHit) {
		if wanted(h.kind) {
			hits = append(hits, h)
		}
	}

	for _, rec := range snap.Features {
		if m, ok := matchFeature(rec, needle); ok {
			m.Kind, m.ID, m.Title, m.Path = "feature", rec.ID, rec.Title, rec.Path
			add(searchHit{match: m, prio: matchPriority(m.Reason), kind: "feature", id: rec.ID})
		}
	}
	for _, rec := range snap.Artifacts {
		if m, ok := matchArtifact(rec, needle); ok {
			m.Kind, m.ID, m.Title, m.Path = rec.Kind, rec.ID, rec.Title, rec.Path
			add(searchHit{match: m, prio: matchPriority(m.Reason), kind: rec.Kind, id: rec.ID})
		}
	}
	for _, rec := range snap.Deliveries {
		if m, ok := matchDelivery(rec, needle); ok {
			m.Kind, m.ID, m.Title = "delivery", rec.ChangeID, "Delivery " + rec.ChangeID
			m.Path = rec.Path
			add(searchHit{match: m, prio: matchPriority(m.Reason), kind: "delivery", id: rec.ChangeID})
		}
	}

	slices.SortStableFunc(hits, func(a, b searchHit) int {
		if a.prio != b.prio {
			return a.prio - b.prio
		}
		if c := strings.Compare(a.kind, b.kind); c != 0 {
			return c
		}
		return strings.Compare(a.id, b.id)
	})

	limit := in.Limit
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}
	if len(hits) > limit {
		hits = hits[:limit]
	}

	out := v1.SearchMemoryOutput{
		Matches:      []v1.SearchMatch{},
		View:         snap.View,
		SourceRef:    snap.Ref,
		SourceCommit: snap.Commit,
	}
	for _, h := range hits {
		out.Matches = append(out.Matches, h.match)
	}
	return out, nil
}

// matchPriority orders reasons so ID hits come before title hits, and
// title hits before body hits.
func matchPriority(reason string) int {
	switch {
	case strings.HasPrefix(reason, "id "):
		return 0
	case strings.HasPrefix(reason, "title"):
		return 1
	default:
		return 2
	}
}

func matchFeature(rec *v1.FeatureRecord, needle string) (v1.SearchMatch, bool) {
	if m, ok := fieldMatch("id", rec.ID, needle); ok {
		return m, true
	}
	if m, ok := fieldMatch("title", rec.Title, needle); ok {
		return m, true
	}
	if m, ok := bodyMatch(rec.Body, needle); ok {
		return m, true
	}
	for _, group := range []struct {
		name   string
		values []string
	}{
		{"components", rec.Components},
		{"depends_on", rec.DependsOn},
		{"interfaces", rec.Interfaces},
		{"decisions", rec.Decisions},
	} {
		if m, ok := listMatch(group.name, group.values, needle); ok {
			return m, true
		}
	}
	return v1.SearchMatch{}, false
}

func matchArtifact(rec *v1.ArtifactRecord, needle string) (v1.SearchMatch, bool) {
	if m, ok := fieldMatch("id", rec.ID, needle); ok {
		return m, true
	}
	if m, ok := fieldMatch("title", rec.Title, needle); ok {
		return m, true
	}
	if m, ok := bodyMatch(rec.Body, needle); ok {
		return m, true
	}
	for _, group := range []struct {
		name   string
		values []string
	}{
		{"features", rec.Features},
		{"components", rec.Components},
		{"interfaces", rec.Interfaces},
		{"decisions", rec.Decisions},
		{"scope", []string{rec.Scope}},
	} {
		if m, ok := listMatch(group.name, group.values, needle); ok {
			return m, true
		}
	}
	return v1.SearchMatch{}, false
}

func matchDelivery(rec *v1.DeliveryRecord, needle string) (v1.SearchMatch, bool) {
	if m, ok := fieldMatch("change_id", rec.ChangeID, needle); ok {
		return m, true
	}
	if m, ok := fieldMatch("verified_commit", rec.VerifiedCommit, needle); ok {
		return m, true
	}
	ids := make([]string, 0, len(rec.Features))
	for _, f := range rec.Features {
		ids = append(ids, f.FeatureID)
	}
	if m, ok := listMatch("features", ids, needle); ok {
		return m, true
	}
	return v1.SearchMatch{}, false
}

func fieldMatch(field, value, needle string) (v1.SearchMatch, bool) {
	if value == "" || !strings.Contains(strings.ToLower(value), needle) {
		return v1.SearchMatch{}, false
	}
	return v1.SearchMatch{Reason: field + " match"}, true
}

func listMatch(field string, values []string, needle string) (v1.SearchMatch, bool) {
	for _, v := range values {
		if v != "" && strings.Contains(strings.ToLower(v), needle) {
			return v1.SearchMatch{Reason: fmt.Sprintf("%s match: %s", field, v)}, true
		}
	}
	return v1.SearchMatch{}, false
}

// bodyMatch finds the query in a document body and builds a snippet window.
func bodyMatch(body, needle string) (v1.SearchMatch, bool) {
	idx := strings.Contains(strings.ToLower(body), needle)
	if !idx {
		return v1.SearchMatch{}, false
	}
	lower := strings.ToLower(body)
	at := strings.Index(lower, needle)
	const window = 60
	start := at - window
	if start < 0 {
		start = 0
	}
	end := at + len(needle) + window
	if end > len(body) {
		end = len(body)
	}
	snippet := strings.TrimSpace(body[start:end])
	if start > 0 {
		snippet = "…" + snippet
	}
	if end < len(body) {
		snippet += "…"
	}
	return v1.SearchMatch{Reason: "body match", Snippet: snippet}, true
}