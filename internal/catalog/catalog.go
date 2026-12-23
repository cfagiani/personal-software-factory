package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
)

// Default and maximum page sizes for queries.
const (
	defaultListLimit   = 50
	maxListLimit       = 500
	defaultSearchLimit = 20
	maxSearchLimit     = 100
)

// DocumentError records one malformed catalog document.
type DocumentError struct {
	Path    string
	Message string
}

// CatalogSnapshot is the fully parsed catalog at one resolved source: a
// canonical Git commit or the calling worktree.
type CatalogSnapshot struct {
	Commit string
	Ref    string
	View   v1.View
	// Files holds the raw factory/ file bytes keyed by repository-relative
	// path. Content digests are computed over these bytes so that catalog,
	// manifest and impact register comparisons stay consistent. The map is
	// treated as immutable by the parser and its consumers.
	Files      map[string][]byte
	Features   []*v1.FeatureRecord
	Artifacts  []*v1.ArtifactRecord
	Deliveries []*v1.DeliveryRecord
	Errors     []DocumentError

	featuresByID map[string]*v1.FeatureRecord
	artifactIDs  map[string]*v1.ArtifactRecord
	deliveryIDs  map[string]*v1.DeliveryRecord
}

// FileDigest returns the sha256 hex digest of one file's raw content, or
// the empty string when the snapshot does not contain the path.
func (s *CatalogSnapshot) FileDigest(path string) string {
	data, ok := s.Files[path]
	if !ok {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// FeatureByID returns the feature with the given ID, or nil.
func (s *CatalogSnapshot) FeatureByID(id string) *v1.FeatureRecord {
	return s.featuresByID[id]
}

// ArtifactByID returns the artifact with the given ID, or nil.
func (s *CatalogSnapshot) ArtifactByID(id string) *v1.ArtifactRecord {
	return s.artifactIDs[id]
}

// DeliveryByChangeID returns the delivery record for a change ID, or nil.
func (s *CatalogSnapshot) DeliveryByChangeID(id string) *v1.DeliveryRecord {
	return s.deliveryIDs[id]
}

// Strict reports a catalog error when any document in the snapshot is
// malformed, naming every offending path.
func (s *CatalogSnapshot) Strict() error {
	if len(s.Errors) == 0 {
		return nil
	}
	paths := make([]string, 0, len(s.Errors))
	messages := make([]string, 0, len(s.Errors))
	for _, e := range s.Errors {
		paths = append(paths, e.Path)
		messages = append(messages, e.Message)
	}
	return v1.NewError(v1.CodeCatalogError,
		"catalog contains %d invalid document(s)", len(s.Errors)).
		WithDetails(map[string]any{"paths": paths, "errors": messages})
}

// Catalog answers typed queries against the project's Markdown catalog.
// It is safe for concurrent use and never touches the run database.
type Catalog struct {
	repo *gitstore.Repo
	cfg  *v1.ProjectConfig

	mu    sync.Mutex
	cache map[string]*CatalogSnapshot // canonical snapshots by commit SHA
}

// New builds a catalog for the resolved repository and project config.
// A nil config means the project is not configured; queries then fail with
// an invalid-request error until factory/project.yaml is committed.
func New(repo *gitstore.Repo, cfg *v1.ProjectConfig) *Catalog {
	return &Catalog{repo: repo, cfg: cfg, cache: map[string]*CatalogSnapshot{}}
}

// Config returns the resolved project configuration (may be nil).
func (c *Catalog) Config() *v1.ProjectConfig { return c.cfg }

// Load parses the catalog for the requested view. Canonical snapshots are
// cached by commit SHA; the worktree view is reparsed on every call so
// unpublished edits are always current.
func (c *Catalog) Load(ctx context.Context, view v1.View) (*CatalogSnapshot, error) {
	if c.cfg == nil {
		return nil, v1.NewError(v1.CodeInvalidRequest,
			"project is not configured; commit factory/project.yaml first").
			WithDetails(map[string]any{"config_path": gitstore.ConfigPath})
	}
	switch view {
	case v1.ViewCanonical:
		sha, err := c.repo.ResolveCommit(ctx, c.cfg.CanonicalBranch)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		if snap, ok := c.cache[sha]; ok {
			c.mu.Unlock()
			return snap, nil
		}
		c.mu.Unlock()

		snapshot, err := c.repo.Snapshot(ctx, c.cfg.CanonicalBranch)
		if err != nil {
			return nil, err
		}
		parsed := parseFiles(snapshot.Files, snapshot.Commit, c.cfg.CanonicalBranch, v1.ViewCanonical)
		c.mu.Lock()
		c.cache[sha] = parsed
		c.mu.Unlock()
		return parsed, nil

	case v1.ViewWorktree:
		files, head, err := c.repo.WalkFactory(ctx)
		if err != nil {
			return nil, err
		}
		return parseFiles(files, head, c.repo.WorktreeRoot, v1.ViewWorktree), nil

	default:
		return nil, v1.NewError(v1.CodeInvalidRequest, "unknown view %q", view)
	}
}

// parseFiles turns a factory/ file set into a snapshot, collecting one
// DocumentError per malformed document instead of failing the whole scan.
func parseFiles(files map[string][]byte, commit, ref string, view v1.View) *CatalogSnapshot {
	return ParseFiles(files, commit, ref, view)
}

// ParseFiles parses a factory/ file set into a snapshot. It is exported for
// the validation entry point, which compares two trees document by document.
func ParseFiles(files map[string][]byte, commit, ref string, view v1.View) *CatalogSnapshot {
	snap := &CatalogSnapshot{
		Commit:       commit,
		Ref:          ref,
		View:         view,
		Files:        files,
		featuresByID: map[string]*v1.FeatureRecord{},
		artifactIDs:  map[string]*v1.ArtifactRecord{},
		deliveryIDs:  map[string]*v1.DeliveryRecord{},
	}
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	slices.Sort(paths) // deterministic ordering regardless of filesystem order

	for _, path := range paths {
		kind, ok := kindForPath(path)
		if !ok {
			continue // unrelated factory content (README, configs, ...)
		}
		data := files[path]
		switch kind {
		case "feature":
			rec, perr := ParseFeature(path, data)
			if perr != nil {
				snap.Errors = append(snap.Errors, DocumentError{Path: path, Message: perr.Error()})
				continue
			}
			if existing, dup := snap.featuresByID[rec.ID]; dup {
				snap.Errors = append(snap.Errors,
					DocumentError{Path: path, Message: fmt.Sprintf("duplicate feature ID %s also used by %s", rec.ID, existing.Path)},
					DocumentError{Path: existing.Path, Message: fmt.Sprintf("duplicate feature ID %s also used by %s", rec.ID, path)})
				continue
			}
			rec.Commit, rec.SourceRef = commit, ref
			snap.Features = append(snap.Features, rec)
			snap.featuresByID[rec.ID] = rec
		case "delivery":
			rec, perr := ParseDelivery(path, data)
			if perr != nil {
				snap.Errors = append(snap.Errors, DocumentError{Path: path, Message: perr.Error()})
				continue
			}
			if existing, dup := snap.deliveryIDs[rec.ChangeID]; dup {
				snap.Errors = append(snap.Errors,
					DocumentError{Path: path, Message: fmt.Sprintf("duplicate delivery change ID %s also used by %s", rec.ChangeID, existing.Path)})
				continue
			}
			snap.Deliveries = append(snap.Deliveries, rec)
			snap.deliveryIDs[rec.ChangeID] = rec
		default:
			rec, perr := ParseArtifact(path, kind, data)
			if perr != nil {
				snap.Errors = append(snap.Errors, DocumentError{Path: path, Message: perr.Error()})
				continue
			}
			if existing, dup := snap.artifactIDs[rec.ID]; dup {
				snap.Errors = append(snap.Errors,
					DocumentError{Path: path, Message: fmt.Sprintf("duplicate ID %s also used by %s", rec.ID, existing.Path)},
					DocumentError{Path: existing.Path, Message: fmt.Sprintf("duplicate ID %s also used by %s", rec.ID, path)})
				continue
			}
			rec.Commit, rec.SourceRef = commit, ref
			snap.Artifacts = append(snap.Artifacts, rec)
			snap.artifactIDs[rec.ID] = rec
		}
	}

	slices.SortFunc(snap.Features, func(a, b *v1.FeatureRecord) int {
		return strings.Compare(a.ID, b.ID)
	})
	slices.SortFunc(snap.Artifacts, func(a, b *v1.ArtifactRecord) int {
		return strings.Compare(a.ID, b.ID)
	})
	slices.SortFunc(snap.Deliveries, func(a, b *v1.DeliveryRecord) int {
		return strings.Compare(a.ChangeID, b.ChangeID)
	})
	return snap
}

// kindForPath maps a repository-relative path to its catalog kind.
func kindForPath(path string) (string, bool) {
	return KindForPath(path)
}

// KindForPath maps a repository-relative path to its catalog kind
// (feature, brief, architecture, component, decision, standard, fact,
// exception, change, delivery). It reports false for unrelated paths.
func KindForPath(path string) (string, bool) {
	switch {
	case path == "factory/brief.md":
		return "brief", true
	case path == "factory/project.yaml":
		return "", false
	case strings.HasPrefix(path, "factory/features/") && strings.HasSuffix(path, ".md"):
		return "feature", true
	case strings.HasPrefix(path, "factory/architecture/") && strings.HasSuffix(path, ".md"):
		return "architecture", true
	case strings.HasPrefix(path, "factory/components/") && strings.HasSuffix(path, ".md"):
		return "component", true
	case strings.HasPrefix(path, "factory/decisions/") && strings.HasSuffix(path, ".md"):
		return "decision", true
	case strings.HasPrefix(path, "factory/standards/") && strings.HasSuffix(path, ".md"):
		return "standard", true
	case strings.HasPrefix(path, "factory/facts/") && strings.HasSuffix(path, ".md"):
		return "fact", true
	case strings.HasPrefix(path, "factory/exceptions/") && strings.HasSuffix(path, ".md"):
		return "exception", true
	case strings.HasPrefix(path, "factory/changes/") && strings.HasSuffix(path, ".md"):
		return "change", true
	case strings.HasPrefix(path, "factory/deliveries/") && strings.HasSuffix(path, ".json"):
		return "delivery", true
	}
	return "", false
}

// ParseDelivery validates one factory/deliveries/<change-id>.json record.
// It is exported for the proposal staging checks, which reject malformed
// delivery records before they can reach canonical.
func ParseDelivery(path string, data []byte) (*v1.DeliveryRecord, *v1.Error) {
	var rec v1.DeliveryRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, v1.NewError(v1.CodeCatalogError, "invalid delivery JSON in %s: %v", path, err).
			WithDetails(map[string]any{"path": path})
	}
	if rec.SchemaVersion != 1 {
		return nil, v1.NewError(v1.CodeCatalogError, "%s: schema_version must be 1", path).
			WithDetails(map[string]any{"path": path})
	}
	if rec.ChangeID == "" {
		return nil, v1.NewError(v1.CodeCatalogError, "%s: change_id is required", path).
			WithDetails(map[string]any{"path": path})
	}
	if rec.VerifiedCommit == "" {
		return nil, v1.NewError(v1.CodeCatalogError, "%s: verified_commit is required", path).
			WithDetails(map[string]any{"path": path})
	}
	rec.Path = path
	return &rec, nil
}

// resolveStatuses expands the preset or validates explicit statuses.
func resolveStatuses(in v1.ListFeaturesInput) ([]v1.FeatureStatus, *v1.Error) {
	if len(in.Statuses) > 0 {
		for _, s := range in.Statuses {
			if !v1.ValidFeatureStatus(s) {
				return nil, v1.NewError(v1.CodeInvalidRequest, "invalid status %q", s).
					WithDetails(map[string]any{"status": s})
			}
		}
		return in.Statuses, nil
	}
	switch in.Preset {
	case "":
		return nil, nil
	case v1.PresetUnimplemented:
		return v1.UnimplementedStatuses(), nil
	case v1.PresetReady:
		return v1.ReadyStatuses(), nil
	default:
		return nil, v1.NewError(v1.CodeInvalidRequest, "unknown preset %q; want unimplemented or ready", in.Preset).
			WithDetails(map[string]any{"preset": in.Preset})
	}
}

// ListFeatures answers the list_features tool.
func (c *Catalog) ListFeatures(ctx context.Context, in v1.ListFeaturesInput) (v1.ListFeaturesOutput, error) {
	view, verr := v1.ParseView(in.View)
	if verr != nil {
		return v1.ListFeaturesOutput{}, verr
	}
	statuses, serr := resolveStatuses(in)
	if serr != nil {
		return v1.ListFeaturesOutput{}, serr
	}
	if in.ProjectID != "" && (c.cfg == nil || in.ProjectID != c.cfg.ProjectID) {
		return v1.ListFeaturesOutput{}, v1.NewError(v1.CodeInvalidRequest,
			"project_id %q does not match the configured project", in.ProjectID)
	}

	snap, err := c.Load(ctx, view)
	if err != nil {
		return v1.ListFeaturesOutput{}, err
	}
	if err := snap.Strict(); err != nil {
		return v1.ListFeaturesOutput{}, err
	}

	statusSet := map[v1.FeatureStatus]bool{}
	for _, s := range statuses {
		statusSet[s] = true
	}
	needle := strings.ToLower(in.TitleContains)

	var matched []*v1.FeatureRecord
	for _, rec := range snap.Features {
		if len(statusSet) > 0 && !statusSet[rec.Status] {
			continue
		}
		if in.Component != "" && !slices.Contains(rec.Components, in.Component) {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(rec.Title), needle) {
			continue
		}
		matched = append(matched, rec)
	}

	// Sort by case-folded title, then ID.
	slices.SortStableFunc(matched, func(a, b *v1.FeatureRecord) int {
		if cmp := strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ID, b.ID)
	})

	limit := in.Limit
	if limit <= 0 {
		limit = defaultListLimit
	}
	if limit > maxListLimit {
		limit = maxListLimit
	}

	start := 0
	if in.Cursor != "" {
		title, id, cerr := decodeCursor(in.Cursor)
		if cerr != nil {
			return v1.ListFeaturesOutput{}, cerr
		}
		start = len(matched) // past the end when the cursor is the last key
		for i, rec := range matched {
			cmp := strings.Compare(strings.ToLower(rec.Title), title)
			if cmp > 0 || (cmp == 0 && strings.Compare(rec.ID, id) > 0) {
				start = i
				break
			}
		}
	}

	out := v1.ListFeaturesOutput{
		Features:     []v1.FeatureSummary{},
		TotalMatched: len(matched),
		View:         snap.View,
		SourceRef:    snap.Ref,
		SourceCommit: snap.Commit,
	}
	end := start + limit
	if end > len(matched) {
		end = len(matched)
	}
	for _, rec := range matched[start:end] {
		out.Features = append(out.Features, v1.FeatureSummary{
			ID:                  rec.ID,
			Title:               rec.Title,
			Status:              rec.Status,
			SpecRevision:        rec.SpecRevision,
			ImplementedRevision: rec.ImplementedRevision,
		})
	}
	if end < len(matched) {
		last := matched[end-1]
		out.NextCursor = encodeCursor(strings.ToLower(last.Title), last.ID)
	}
	return out, nil
}

// encodeCursor builds an opaque pagination cursor from a sort key.
func encodeCursor(title, id string) string {
	raw, _ := json.Marshal([]string{title, id})
	return base64.RawURLEncoding.EncodeToString(raw)
}

// decodeCursor reverses encodeCursor.
func decodeCursor(cursor string) (title, id string, err *v1.Error) {
	raw, derr := base64.RawURLEncoding.DecodeString(cursor)
	if derr != nil {
		return "", "", v1.NewError(v1.CodeInvalidRequest, "invalid cursor").
			WithDetails(map[string]any{"cursor": cursor})
	}
	var pair []string
	if jerr := json.Unmarshal(raw, &pair); jerr != nil || len(pair) != 2 {
		return "", "", v1.NewError(v1.CodeInvalidRequest, "invalid cursor").
			WithDetails(map[string]any{"cursor": cursor})
	}
	return pair[0], pair[1], nil
}
