// Package views assembles the read-only view models the show_* tools, the
// embedded MCP Apps pages and the local dashboard share.
//
// Every view is assembled from existing read paths only: the run store is
// opened through runstore.OpenReadOnly (which never creates, migrates or
// writes), catalog documents come from the canonical branch through the
// existing catalog service, and workflow definitions from the embedded
// package. A view request never updates run timestamps, leases, claims,
// events, workflow state, Git refs or files.
//
// The Markdown renderers in render.go are the single text source for the
// MCP tool responses and their tests; the MCP registration layer must not
// maintain a second, divergent summary.
package views

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sort"
	"strings"
	"time"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/catalog"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/runstore"
	"github.com/cfagiani/personal-software-factory/workflows"
)

// Board group sizes and recency window. The board shows every run that
// needs attention (active and paused) plus recently finished runs; the
// caps keep the payload bounded for large projects.
const (
	// BoardActiveLimit caps the active and paused runs of a board.
	BoardActiveLimit = 100
	// RecentWindow is how far back the "recent" group reaches.
	RecentWindow = 30 * 24 * time.Hour
	// RecentLimit caps the recent group.
	RecentLimit = 20
	// EventLimit caps the run detail event timeline.
	EventLimit = 50
	// SummaryListLimit caps how many items a rendered summary lists
	// before it collapses the remainder.
	SummaryListLimit = 6
)

// Service assembles views for one resolved repository session. It holds no
// state of its own beyond the session inputs and a clock, and is safe for
// concurrent use.
type Service struct {
	repo *gitstore.Repo
	cfg  *v1.ProjectConfig
	cat  *catalog.Catalog
	// now returns the assembly time; every generated timestamp and age is
	// derived from it, so tests inject a fixed clock.
	now func() time.Time
}

// New builds a view service for a resolved session. cfg and cat may be nil
// when the project is not configured; the run-level views still work, the
// catalog view fails with an invalid-request error.
func New(repo *gitstore.Repo, cfg *v1.ProjectConfig, cat *catalog.Catalog) *Service {
	return &Service{repo: repo, cfg: cfg, cat: cat, now: func() time.Time { return time.Now() }}
}

// openState opens the run store read-only. It reports (nil, false, nil)
// when the state database does not exist: a missing database is an empty
// run state, never a reason to create one.
func (s *Service) openState() (*runstore.Store, bool, error) {
	store, err := runstore.OpenReadOnly(s.repo.StateDBPath())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return store, true, nil
}

// snapshot loads the canonical catalog snapshot for feature titles and
// dependency state. It returns nil when the catalog is unavailable or
// malformed; callers that depend on catalog content treat nil as "no
// catalog data" and keep the rest of the view intact.
func (s *Service) snapshot(ctx context.Context) *catalog.CatalogSnapshot {
	if s.cat == nil {
		return nil
	}
	snap, err := s.cat.Load(ctx, v1.ViewCanonical)
	if err != nil || snap == nil {
		return nil
	}
	return snap
}

// featureTitle returns the canonical title of a feature, or "".
func featureTitle(snap *catalog.CatalogSnapshot, id string) string {
	if snap == nil {
		return ""
	}
	if rec := snap.FeatureByID(id); rec != nil {
		return rec.Title
	}
	return ""
}

// featureStatus returns the canonical status of a feature, or "".
func featureStatus(snap *catalog.CatalogSnapshot, id string) v1.FeatureStatus {
	if snap == nil {
		return ""
	}
	if rec := snap.FeatureByID(id); rec != nil {
		return rec.Status
	}
	return ""
}

// Board assembles the run board: blocked (paused), active and recently
// finished runs with their step position, first blocker, next action and
// age.
func (s *Service) Board(ctx context.Context) (v1.Board, error) {
	now := s.now().UTC()
	// The groups start as empty arrays, never nil: a nil Go slice marshals
	// to JSON null, and the board pages read .length on each group. Empty
	// groups must serialize as [] (the same wire guarantee Run() makes for
	// its lists below).
	board := v1.Board{
		SchemaVersion: v1.ViewsSchemaVersion,
		GeneratedAt:   v1.FormatUTC(now),
		Repo:          s.repo.WorktreeRoot,
		Branch:        s.repo.Branch,
		Groups: v1.BoardGroups{
			Blocked: []v1.BoardRun{},
			Active:  []v1.BoardRun{},
			Recent:  []v1.BoardRun{},
		},
	}

	store, exists, err := s.openState()
	if err != nil {
		return board, err
	}
	if !exists {
		return board, nil
	}
	defer store.Close()

	snap := s.snapshot(ctx)
	err = store.Read(ctx, func(tx *runstore.Tx) error {
		activeRuns, err := tx.ListRuns(runstore.RunFilter{
			Statuses: []string{string(v1.RunActive), string(v1.RunPaused)},
			Limit:    BoardActiveLimit,
		})
		if err != nil {
			return err
		}
		recentRuns, err := tx.ListRuns(runstore.RunFilter{
			Statuses: []string{string(v1.RunCompleted), string(v1.RunCancelled)},
			Limit:    RecentLimit * 4, // filter by window in Go, then cap
		})
		if err != nil {
			return err
		}

		// The recent group only reaches back RecentWindow.
		cutoff := now.Add(-RecentWindow)
		var recent []runstore.Run
		for _, r := range recentRuns {
			at, perr := v1.ParseTimestamp(r.UpdatedAt)
			if perr != nil || at.Before(cutoff) {
				continue
			}
			recent = append(recent, r)
			if len(recent) >= RecentLimit {
				break
			}
		}

		var blocked, active, recentGroup []v1.BoardRun
		if blocked, err = s.boardRows(tx, activeRuns, snap, now, func(r runstore.Run) bool {
			return r.Status == string(v1.RunPaused)
		}); err != nil {
			return err
		}
		if active, err = s.boardRows(tx, activeRuns, snap, now, func(r runstore.Run) bool {
			return r.Status == string(v1.RunActive)
		}); err != nil {
			return err
		}
		if recentGroup, err = s.boardRows(tx, recent, snap, now, func(runstore.Run) bool {
			return true
		}); err != nil {
			return err
		}
		board.Groups.Blocked = blocked
		board.Groups.Active = active
		board.Groups.Recent = recentGroup
		board.Counts = v1.BoardCounts{
			Blocked: len(blocked),
			Active:  len(active),
			Recent:  len(recentGroup),
		}
		return nil
	})
	if err != nil {
		return board, err
	}
	return board, nil
}

// boardRows assembles the board rows of the runs matching keep, sorted by
// last activity (most recent first). It runs inside the caller's read
// transaction so every group observes one snapshot.
func (s *Service) boardRows(tx *runstore.Tx, runs []runstore.Run,
	snap *catalog.CatalogSnapshot, now time.Time, keep func(runstore.Run) bool) ([]v1.BoardRun, error) {
	rows := make([]v1.BoardRun, 0, len(runs))
	for _, r := range runs {
		if !keep(r) {
			continue
		}
		row := v1.BoardRun{
			RunID: r.ID, WorkflowKey: r.WorkflowKey, WorkflowVersion: r.Version,
			Status: v1.RunStatus(r.Status), Worktree: r.Worktree,
		}
		features, err := tx.RunFeatures(r.ID)
		if err != nil {
			return nil, err
		}
		for _, f := range features {
			row.Features = append(row.Features, v1.BoardFeature{
				ID: f.FeatureID, Title: featureTitle(snap, f.FeatureID), Status: featureStatus(snap, f.FeatureID),
			})
		}
		blockers, err := tx.OpenBlockers(r.ID)
		if err != nil {
			return nil, err
		}
		row.BlockerCount = len(blockers)
		if len(blockers) > 0 {
			row.Blocker = &v1.Blocker{
				ID: blockers[0].ID, Kind: v1.BlockerKind(blockers[0].Kind),
				Message: blockers[0].Message, Status: blockers[0].Status,
				CreatedAt: blockers[0].CreatedAt,
			}
		}
		lastActivity := r.UpdatedAt
		if cp, cerr := tx.GetCheckpoint(r.ID); cerr == nil {
			row.NextAction = cp.NextAction
			row.Branch = cp.Branch
			row.WorkingSHA = cp.WorkingSHA
			if newerActivity(cp.SavedAt, lastActivity) {
				lastActivity = cp.SavedAt
			}
		} else if !errors.Is(cerr, runstore.ErrNotFound) {
			return nil, cerr
		}
		row.LastActivityAt = lastActivity
		row.AgeSeconds = ageSeconds(lastActivity, now)
		if def, _, derr := workflows.Load(r.WorkflowKey, r.Version); derr == nil {
			row.StepCount = len(def.Steps)
			if idx := def.Index(r.CurrentStep); idx >= 0 {
				row.CurrentStep = r.CurrentStep
				row.StepTitle = def.Steps[idx].Title
				row.StepPosition = idx + 1
			}
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].LastActivityAt != rows[j].LastActivityAt {
			return newerActivity(rows[i].LastActivityAt, rows[j].LastActivityAt)
		}
		return rows[i].RunID < rows[j].RunID
	})
	return rows, nil
}

// Run assembles the detail view of one run: step track, blockers, next
// action, checkpoint, verification progress, attempts, pending writes and
// the event timeline.
func (s *Service) Run(ctx context.Context, runID string) (v1.RunDetail, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return v1.RunDetail{}, v1.NewError(v1.CodeInvalidRequest, "run_id is required")
	}
	now := s.now().UTC()
	detail := v1.RunDetail{
		SchemaVersion: v1.ViewsSchemaVersion,
		GeneratedAt:   v1.FormatUTC(now),
		Repo:          s.repo.WorktreeRoot,
	}

	store, exists, err := s.openState()
	if err != nil {
		return detail, err
	}
	if !exists {
		return detail, v1.NewError(v1.CodeNotFound, "run %s does not exist", runID)
	}
	defer store.Close()

	snap := s.snapshot(ctx)
	// One read transaction assembles the whole detail, so every part
	// observes the same snapshot. The workflow definition may no longer
	// ship with this server: the view then degrades to an empty step track
	// instead of failing.
	err = store.Read(ctx, func(tx *runstore.Tx) error {
		run, err := tx.GetRun(runID)
		if err != nil {
			if errors.Is(err, runstore.ErrNotFound) {
				return v1.NewError(v1.CodeNotFound, "run %s does not exist", runID)
			}
			return err
		}
		def, _, _ := workflows.Load(run.WorkflowKey, run.Version)

		detail.RunID = run.ID
		detail.WorkflowKey = run.WorkflowKey
		detail.WorkflowVersion = run.Version
		detail.WorkflowDigest = run.Digest
		detail.Status = v1.RunStatus(run.Status)
		detail.CurrentStep = run.CurrentStep
		detail.Worktree = run.Worktree
		detail.CreatedAt = run.CreatedAt
		detail.UpdatedAt = run.UpdatedAt
		detail.CompletedAt = run.CompletedAt
		if def != nil {
			if idx := def.Index(run.CurrentStep); idx >= 0 {
				detail.CurrentStepTitle = def.Steps[idx].Title
			}
		}

		features, err := tx.RunFeatures(run.ID)
		if err != nil {
			return err
		}
		for _, f := range features {
			detail.Features = append(detail.Features, v1.RunFeatureRef{
				ID: f.FeatureID, Title: featureTitle(snap, f.FeatureID), Status: featureStatus(snap, f.FeatureID),
				SpecRevision: f.SpecRevision,
			})
		}

		if def != nil {
			completed, err := tx.CompletedSteps(run.ID)
			if err != nil {
				return err
			}
			generations, err := tx.StepGenerations(run.ID)
			if err != nil {
				return err
			}
			for _, step := range def.Steps {
				state := v1.RunStep{StepID: step.ID, Title: step.Title, Status: "pending"}
				if ended, done := completed[step.ID]; done {
					state.Status = "done"
					state.CompletedAt = ended
				}
				if step.ID == run.CurrentStep && run.Status != string(v1.RunCompleted) {
					state.Status = "current"
					state.Generation = generations[step.ID]
				}
				detail.Steps = append(detail.Steps, state)
			}
		}

		if cp, cerr := tx.GetCheckpoint(run.ID); cerr == nil {
			detail.Checkpoint = &v1.CheckpointState{
				Generation:         cp.Generation,
				Remote:             cp.Remote,
				Branch:             cp.Branch,
				BaseSHA:            cp.BaseSHA,
				WorkingSHA:         cp.WorkingSHA,
				Dirty:              cp.Dirty,
				LastAcceptedInputs: unmarshalMap(cp.LastAcceptedInputs),
				TestProgress:       unmarshalStringMap(cp.TestProgress),
				NextAction:         cp.NextAction,
				SavedAt:            cp.SavedAt,
			}
			detail.NextAction = cp.NextAction
			detail.Branch = cp.Branch
			detail.WorkingSHA = cp.WorkingSHA
			detail.BaseSHA = cp.BaseSHA
			for criterion, outcome := range unmarshalStringMap(cp.TestProgress) {
				detail.Verification = append(detail.Verification, v1.VerificationCriterion{
					Criterion: criterion, Outcome: outcome,
				})
			}
			sort.Slice(detail.Verification, func(i, j int) bool {
				return detail.Verification[i].Criterion < detail.Verification[j].Criterion
			})
		} else if !errors.Is(cerr, runstore.ErrNotFound) {
			return cerr
		}

		blockers, err := tx.AllBlockers(run.ID)
		if err != nil {
			return err
		}
		for _, b := range blockers {
			detail.Blockers = append(detail.Blockers, v1.Blocker{
				ID: b.ID, Kind: v1.BlockerKind(b.Kind), Message: b.Message,
				Status: b.Status, Resolution: b.Resolution,
				CreatedAt: b.CreatedAt, ResolvedAt: b.ResolvedAt,
			})
		}

		attempts, err := tx.ListAttempts(run.ID)
		if err != nil {
			return err
		}
		for _, a := range attempts {
			state := attemptState(a)
			detail.Attempts = append(detail.Attempts, v1.RunAttempt{
				AttemptID: a.ID, StepID: a.StepID, Generation: a.Generation,
				StartedAt: a.StartedAt, EndedAt: a.EndedAt,
				State: state, Summary: attemptSummary(a, state),
			})
		}

		writes, err := tx.ListPendingWrites(run.ID, "", true)
		if err != nil {
			return err
		}
		for _, w := range writes {
			out := v1.PendingWrite{
				OperationID: w.ID, RunID: w.RunID, ProjectID: w.ProjectID,
				Kind: w.Kind, ProposalRef: w.ProposalRef, ChangeDigest: w.ChangeDigest,
				Status: w.Status, CreatedAt: w.CreatedAt, AcknowledgedAt: w.AcknowledgedAt,
			}
			_ = json.Unmarshal([]byte(w.Paths), &out.Paths)
			if digests := unmarshalStringMap(w.ExpectedDigests); len(digests) > 0 {
				out.ExpectedDigests = digests
			}
			detail.PendingWrites = append(detail.PendingWrites, out)
		}

		events, err := tx.ListEvents(run.ID, EventLimit)
		if err != nil {
			return err
		}
		for _, e := range events {
			detail.Events = append(detail.Events, v1.RunEvent{
				ID: e.ID, Kind: e.Kind, At: e.CreatedAt, Summary: eventSummary(e.Payload),
			})
		}
		return nil
	})
	if err != nil {
		return detail, err
	}
	if detail.Blockers == nil {
		detail.Blockers = []v1.Blocker{}
	}
	if detail.PendingWrites == nil {
		detail.PendingWrites = []v1.PendingWrite{}
	}
	if detail.Events == nil {
		detail.Events = []v1.RunEvent{}
	}
	if detail.Attempts == nil {
		detail.Attempts = []v1.RunAttempt{}
	}
	if detail.Verification == nil {
		detail.Verification = []v1.VerificationCriterion{}
	}
	if detail.Steps == nil {
		detail.Steps = []v1.RunStep{}
	}
	if detail.Features == nil {
		detail.Features = []v1.RunFeatureRef{}
	}
	return detail, nil
}

// Catalog assembles the catalog overview: every feature with its lifecycle
// state, unmet dependencies and active claims.
func (s *Service) Catalog(ctx context.Context) (v1.Catalog, error) {
	now := s.now().UTC()
	view := v1.Catalog{
		SchemaVersion: v1.ViewsSchemaVersion,
		GeneratedAt:   v1.FormatUTC(now),
		Repo:          s.repo.WorktreeRoot,
		Counts:        map[string]int{},
	}
	if s.cat == nil || s.cfg == nil {
		return view, v1.NewError(v1.CodeInvalidRequest,
			"project is not configured; commit factory/project.yaml first").
			WithDetails(map[string]any{"config_path": "factory/project.yaml"})
	}
	snap, err := s.cat.Load(ctx, v1.ViewCanonical)
	if err != nil {
		return view, err
	}
	for _, docErr := range snap.Errors {
		view.DocumentErrors = append(view.DocumentErrors,
			docErr.Path+": "+docErr.Message)
	}
	view.SourceRef = snap.Ref
	view.SourceCommit = snap.Commit

	// Active claims, when a run state database exists. A missing database
	// simply means no claims.
	claimsByID := map[string]runstore.Claim{}
	runStatuses := map[string]v1.RunStatus{}
	if store, exists, oerr := s.openState(); oerr != nil {
		return view, oerr
	} else if exists {
		defer store.Close()
		err = store.Read(ctx, func(tx *runstore.Tx) error {
			claims, err := tx.ListClaims()
			if err != nil {
				return err
			}
			for _, c := range claims {
				claimsByID[c.FeatureID] = c
			}
			// Resolve the owning run's status for each claim.
			seen := map[string]bool{}
			for _, c := range claims {
				if seen[c.RunID] {
					continue
				}
				seen[c.RunID] = true
				if run, rerr := tx.GetRun(c.RunID); rerr == nil {
					runStatuses[c.RunID] = v1.RunStatus(run.Status)
				} else if !errors.Is(rerr, runstore.ErrNotFound) {
					return rerr
				}
			}
			return nil
		})
		if err != nil {
			return view, err
		}
	}

	features := slices.Clone(snap.Features)
	sort.Slice(features, func(i, j int) bool { return features[i].ID < features[j].ID })
	view.Features = make([]v1.CatalogFeature, 0, len(features))
	for _, rec := range features {
		feature := v1.CatalogFeature{
			ID: rec.ID, Title: rec.Title, Status: rec.Status,
			SpecRevision: rec.SpecRevision, ImplementedRevision: rec.ImplementedRevision,
			Components: rec.Components, DependsOn: rec.DependsOn,
		}
		for _, dep := range rec.DependsOn {
			depRec := snap.FeatureByID(dep)
			if depRec == nil || depRec.Status != v1.FeatureImplemented {
				feature.UnmetDependencies = append(feature.UnmetDependencies, dep)
			}
		}
		if claim, ok := claimsByID[rec.ID]; ok {
			leaseExpiry, perr := v1.ParseTimestamp(claim.LeaseExpires)
			feature.Claim = &v1.CatalogClaim{
				RunID:        claim.RunID,
				RunStatus:    runStatuses[claim.RunID],
				Worktree:     claim.Worktree,
				LeaseExpires: claim.LeaseExpires,
				LeaseExpired: perr == nil && leaseExpiry.Before(now),
			}
		}
		feature.Buildable = buildable(&feature, rec.Status)
		view.Counts[string(rec.Status)]++
		if feature.Buildable {
			view.BuildableCount++
		}
		view.Features = append(view.Features, feature)
	}
	return view, nil
}

// buildable reports whether a feature can be started now: a ready status,
// no unmet dependencies and no live claim by a run that is still in
// flight. The verdict is a display aid only; starting work always goes
// through start_run.
func buildable(feature *v1.CatalogFeature, status v1.FeatureStatus) bool {
	if status != v1.FeatureFullySpecified && status != v1.FeatureRevised {
		return false
	}
	if len(feature.UnmetDependencies) > 0 {
		return false
	}
	if feature.Claim != nil && !feature.Claim.LeaseExpired {
		switch feature.Claim.RunStatus {
		case v1.RunActive, v1.RunPaused, "":
			// An unexpired claim of a running (or unknown) run owns the
			// feature. An unknown run status keeps the conservative verdict.
			return false
		}
	}
	return true
}

// --- small helpers ----------------------------------------------------------

// newerActivity reports whether a is more recent than b. Unparseable
// timestamps sort as old.
func newerActivity(a, b string) bool {
	at, aerr := v1.ParseTimestamp(a)
	bt, berr := v1.ParseTimestamp(b)
	if aerr != nil {
		return false
	}
	if berr != nil {
		return true
	}
	return at.After(bt)
}

// ageSeconds is the whole-second age of the RFC 3339 timestamp at now,
// clamped to zero for future timestamps.
func ageSeconds(timestamp string, now time.Time) int64 {
	at, err := v1.ParseTimestamp(timestamp)
	if err != nil {
		return 0
	}
	secs := int64(now.Sub(at).Seconds())
	if secs < 0 {
		return 0
	}
	return secs
}

// attemptState classifies an attempt from its lifecycle and result summary.
func attemptState(a runstore.Attempt) string {
	if a.EndedAt == "" {
		return "live"
	}
	var marker map[string]any
	if json.Unmarshal([]byte(a.ResultSummary), &marker) == nil {
		if superseded, ok := marker["superseded"].(bool); ok && superseded {
			return "superseded"
		}
		if blocked, ok := marker["blocked"].(bool); ok && blocked {
			return "blocked"
		}
	}
	return "completed"
}

// attemptSummary renders a short, safe-to-display summary of an attempt's
// result: output names and code ref counts for completed attempts.
func attemptSummary(a runstore.Attempt, state string) string {
	switch state {
	case "live":
		return "attempt in progress"
	case "superseded":
		return "superseded by a newer attempt"
	case "blocked":
		return "step paused with a blocker"
	}
	var summary struct {
		Outputs  map[string]any `json:"outputs"`
		CodeRefs []string       `json:"code_refs"`
	}
	if json.Unmarshal([]byte(a.ResultSummary), &summary) != nil {
		return ""
	}
	var parts []string
	if len(summary.Outputs) > 0 {
		names := make([]string, 0, len(summary.Outputs))
		for name := range summary.Outputs {
			names = append(names, name)
		}
		sort.Strings(names)
		parts = append(parts, "outputs: "+joinLimited(names))
	}
	if len(summary.CodeRefs) > 0 {
		parts = append(parts, "code refs: "+joinLimited(summary.CodeRefs))
	}
	return strings.Join(parts, " · ")
}

// eventSummary renders a concise, safe-to-display summary of an event
// payload. Plain-text payloads are rendered as-is (single line, truncated);
// JSON object payloads collapse to key=value pairs.
func eventSummary(payload string) string {
	payload = strings.TrimSpace(payload)
	if payload == "" {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal([]byte(payload), &obj) == nil && len(obj) > 0 {
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		pairs := make([]string, 0, len(keys))
		for _, k := range keys {
			pairs = append(pairs, k+"="+flattenValue(obj[k]))
		}
		return truncateText(strings.Join(pairs, " "), 200)
	}
	return truncateText(payload, 200)
}

// flattenValue renders one JSON value as a short scalar string.
func flattenValue(v any) string {
	switch typed := v.(type) {
	case string:
		return typed
	case nil:
		return ""
	case float64:
		return fmt.Sprintf("%v", typed)
	default:
		data, err := json.Marshal(typed)
		if err != nil {
			return ""
		}
		return string(data)
	}
}

// joinLimited renders a list, collapsing everything past
// SummaryListLimit items into a "+n more" marker.
func joinLimited(items []string) string {
	if len(items) <= SummaryListLimit {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:SummaryListLimit], ", ") +
		fmt.Sprintf(" (+%d more)", len(items)-SummaryListLimit)
}

// truncateText collapses whitespace and caps the text at max runes,
// marking the cut.
func truncateText(text string, max int) string {
	space := strings.NewReplacer("\n", " ", "\r", " ", "\t", " ")
	text = strings.TrimSpace(space.Replace(text))
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max]) + "…"
}

// unmarshalMap decodes a JSON object, returning nil on any failure.
func unmarshalMap(s string) map[string]any {
	if s == "" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil
	}
	return m
}

// unmarshalStringMap decodes a JSON string map, returning nil on any
// failure. It mirrors the foreman converter of the same shape.
func unmarshalStringMap(s string) map[string]string {
	if s == "" {
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil
	}
	return m
}
