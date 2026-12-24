package runstore

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrNotFound is returned when a row lookup matches nothing.
var ErrNotFound = errors.New("not found")

// Run is one foreman workflow run.
type Run struct {
	ID          string
	ProjectID   string
	WorkflowKey string
	Version     int
	Digest      string
	Status      string
	CurrentStep string
	Worktree    string
	BaseRef     string
	BaseSHA     string
	CreatedAt   string
	UpdatedAt   string
	CompletedAt string
}

// RunFeature binds one feature (at its pinned revision) to a run.
type RunFeature struct {
	RunID        string
	FeatureID    string
	SpecRevision int
}

// ManifestItem is one catalog record pinned by a run for later comparison.
type ManifestItem struct {
	RunID    string
	Kind     string
	RefID    string
	Revision int
	Digest   string
}

// Attempt is one claimed execution of a run step.
type Attempt struct {
	ID            string
	RunID         string
	StepID        string
	Generation    int64
	StartedAt     string
	EndedAt       string
	ResultSummary string
}

// Claim is one active feature claim.
type Claim struct {
	FeatureID    string
	RunID        string
	Generation   int64
	LeaseExpires string
	HeartbeatAt  string
	Worktree     string
}

// Checkpoint is the recoverable state of a run.
type Checkpoint struct {
	RunID              string
	Generation         int64
	Remote             string
	Branch             string
	BaseSHA            string
	WorkingSHA         string
	Dirty              bool
	LastAcceptedInputs string
	TestProgress       string
	NextAction         string
	SavedAt            string
}

// FileRef is a path and digest for a temporary run file.
type FileRef struct {
	RunID  string
	Path   string
	Digest string
	Kind   string
}

// Blocker is one paused reason attached to a run.
type Blocker struct {
	ID         string
	RunID      string
	Kind       string
	Message    string
	Status     string
	Resolution string
	CreatedAt  string
	ResolvedAt string
}

// PendingWrite is one outstanding publication ledger entry.
type PendingWrite struct {
	ID              string
	RunID           string
	ProjectID       string
	Kind            string
	ProposalRef     string
	Paths           string
	ExpectedDigests string
	// ChangeDigest is the digest confirm_publication must carry for this
	// change set. Entries proposed before schema version 2 carry an empty
	// digest and fall back to recomputation.
	ChangeDigest   string
	Status         string
	CreatedAt      string
	AcknowledgedAt string
}

// Receipt stores the result of an idempotent request.
type Receipt struct {
	RequestID   string
	RunID       string
	PayloadHash string
	Result      string
	CreatedAt   string
}

// ImpactCandidate is one feature examined during impact review.
type ImpactCandidate struct {
	ID                string
	RunID             string
	FeatureID         string
	ContentDigest     string
	FoundVia          string
	InspectedAt       string
	Disposition       string
	DispositionReason string
	DecidedAt         string
}

// RunFilter narrows run searches.
type RunFilter struct {
	FeatureID string
	Worktree  string
	Statuses  []string
	Limit     int
}

// InsertRun stores a new run with its feature pins and manifest.
func (tx *Tx) InsertRun(run Run, features []RunFeature, manifest []ManifestItem) error {
	_, err := tx.tx.Exec(`INSERT INTO run
		(id, project_id, workflow_key, version, digest, status, current_step, worktree,
		 base_ref, base_sha, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		run.ID, run.ProjectID, run.WorkflowKey, run.Version, run.Digest, run.Status,
		run.CurrentStep, run.Worktree, run.BaseRef, run.BaseSHA, run.CreatedAt, run.UpdatedAt)
	if err != nil {
		return err
	}
	for _, f := range features {
		if _, err := tx.tx.Exec(`INSERT INTO run_feature (run_id, feature_id, spec_revision) VALUES (?,?,?)`,
			run.ID, f.FeatureID, f.SpecRevision); err != nil {
			return err
		}
	}
	for _, m := range manifest {
		if _, err := tx.tx.Exec(`INSERT OR REPLACE INTO manifest_item (run_id, kind, ref_id, revision, digest) VALUES (?,?,?,?,?)`,
			run.ID, m.Kind, m.RefID, m.Revision, m.Digest); err != nil {
			return err
		}
	}
	return nil
}

// GetRun loads one run row.
func (tx *Tx) GetRun(id string) (*Run, error) {
	row := tx.tx.QueryRow(`SELECT id, project_id, workflow_key, version, digest, status,
		current_step, worktree, base_ref, base_sha, created_at, updated_at, COALESCE(completed_at,'')
		FROM run WHERE id = ?`, id)
	return scanRun(row)
}

func scanRun(row *sql.Row) (*Run, error) {
	var run Run
	var completed sql.NullString
	err := row.Scan(&run.ID, &run.ProjectID, &run.WorkflowKey, &run.Version, &run.Digest,
		&run.Status, &run.CurrentStep, &run.Worktree, &run.BaseRef, &run.BaseSHA,
		&run.CreatedAt, &run.UpdatedAt, &completed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	run.CompletedAt = completed.String
	return &run, nil
}

// ListRuns searches runs by feature, worktree and status.
func (tx *Tx) ListRuns(filter RunFilter) ([]Run, error) {
	var (
		where []string
		args  []any
	)
	if filter.FeatureID != "" {
		where = append(where, `id IN (SELECT run_id FROM run_feature WHERE feature_id = ?)`)
		args = append(args, filter.FeatureID)
	}
	if filter.Worktree != "" {
		where = append(where, `worktree = ?`)
		args = append(args, filter.Worktree)
	}
	if len(filter.Statuses) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(filter.Statuses)), ",")
		where = append(where, fmt.Sprintf("status IN (%s)", placeholders))
		for _, s := range filter.Statuses {
			args = append(args, s)
		}
	}
	query := `SELECT id, project_id, workflow_key, version, digest, status,
		current_step, worktree, base_ref, base_sha, created_at, updated_at, COALESCE(completed_at,'')
		FROM run`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY created_at DESC, id DESC"
	if filter.Limit > 0 {
		query += fmt.Sprintf(" LIMIT %d", filter.Limit)
	}
	rows, err := tx.tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var runs []Run
	for rows.Next() {
		var run Run
		var completed sql.NullString
		if err := rows.Scan(&run.ID, &run.ProjectID, &run.WorkflowKey, &run.Version, &run.Digest,
			&run.Status, &run.CurrentStep, &run.Worktree, &run.BaseRef, &run.BaseSHA,
			&run.CreatedAt, &run.UpdatedAt, &completed); err != nil {
			return nil, err
		}
		run.CompletedAt = completed.String
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

// RunFeatures lists the features pinned by a run in stable ID order.
func (tx *Tx) RunFeatures(runID string) ([]RunFeature, error) {
	rows, err := tx.tx.Query(`SELECT run_id, feature_id, spec_revision FROM run_feature
		WHERE run_id = ? ORDER BY feature_id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunFeature
	for rows.Next() {
		var f RunFeature
		if err := rows.Scan(&f.RunID, &f.FeatureID, &f.SpecRevision); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// UpdateRunFeaturePin moves a run's pin for one feature forward to a new
// canonical revision. The update is guarded to only move forward: an older
// publication never walks a pin back.
func (tx *Tx) UpdateRunFeaturePin(runID, featureID string, revision int) error {
	_, err := tx.tx.Exec(`UPDATE run_feature SET spec_revision = ?
		WHERE run_id = ? AND feature_id = ? AND spec_revision < ?`,
		revision, runID, featureID, revision)
	return err
}

// UpdateRunProgress records a status and step change.
func (tx *Tx) UpdateRunProgress(runID, status, currentStep string, completedAt string) error {
	_, err := tx.tx.Exec(`UPDATE run SET status = ?, current_step = ?, updated_at = ?,
		completed_at = CASE WHEN ? = '' THEN NULL ELSE ? END WHERE id = ?`,
		status, currentStep, nowUTC(), completedAt, completedAt, runID)
	return err
}

// NextAttemptGeneration returns the next generation for a run step.
func (tx *Tx) NextAttemptGeneration(runID, stepID string) (int64, error) {
	var maxGen sql.NullInt64
	err := tx.tx.QueryRow(`SELECT MAX(generation) FROM attempt WHERE run_id = ? AND step_id = ?`,
		runID, stepID).Scan(&maxGen)
	if err != nil {
		return 0, err
	}
	return maxGen.Int64 + 1, nil
}

// InsertAttempt stores a new attempt.
func (tx *Tx) InsertAttempt(att Attempt) error {
	_, err := tx.tx.Exec(`INSERT INTO attempt (id, run_id, step_id, generation, started_at)
		VALUES (?,?,?,?,?)`, att.ID, att.RunID, att.StepID, att.Generation, att.StartedAt)
	return err
}

// EndAttempt closes an attempt with its result summary.
func (tx *Tx) EndAttempt(id, resultSummary string) error {
	_, err := tx.tx.Exec(`UPDATE attempt SET ended_at = ?, result_summary = ? WHERE id = ?`,
		nowUTC(), resultSummary, id)
	return err
}

// LatestAttempt returns the newest attempt for a run step.
func (tx *Tx) LatestAttempt(runID, stepID string) (*Attempt, error) {
	row := tx.tx.QueryRow(`SELECT id, run_id, step_id, generation, started_at,
		COALESCE(ended_at,''), COALESCE(result_summary,'')
		FROM attempt WHERE run_id = ? AND step_id = ?
		ORDER BY generation DESC LIMIT 1`, runID, stepID)
	var att Attempt
	var ended, summary sql.NullString
	err := row.Scan(&att.ID, &att.RunID, &att.StepID, &att.Generation, &att.StartedAt, &ended, &summary)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	att.EndedAt, att.ResultSummary = ended.String, summary.String
	return &att, nil
}

// EndLiveAttempts closes every unfinished attempt for a run step, marking
// them superseded. It returns the number of attempts closed.
func (tx *Tx) EndLiveAttempts(runID, stepID string) (int, error) {
	res, err := tx.tx.Exec(`UPDATE attempt SET ended_at = ?, result_summary = '{"superseded":true}'
		WHERE run_id = ? AND step_id = ? AND ended_at IS NULL`, nowUTC(), runID, stepID)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// StepGenerations maps step ID to its latest attempt generation.
func (tx *Tx) StepGenerations(runID string) (map[string]int64, error) {
	rows, err := tx.tx.Query(`SELECT step_id, MAX(generation) FROM attempt
		WHERE run_id = ? GROUP BY step_id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var step string
		var gen int64
		if err := rows.Scan(&step, &gen); err != nil {
			return nil, err
		}
		out[step] = gen
	}
	return out, rows.Err()
}

// CompletedSteps lists steps that have a finished attempt.
func (tx *Tx) CompletedSteps(runID string) (map[string]string, error) {
	rows, err := tx.tx.Query(`SELECT step_id, MAX(ended_at) FROM attempt
		WHERE run_id = ? AND ended_at IS NOT NULL GROUP BY step_id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var step, ended string
		if err := rows.Scan(&step, &ended); err != nil {
			return nil, err
		}
		out[step] = ended
	}
	return out, rows.Err()
}

// NextGeneration increments and returns a named monotonic counter.
func (tx *Tx) NextGeneration(name string) (int64, error) {
	if _, err := tx.tx.Exec(`INSERT OR IGNORE INTO counter (name, value) VALUES (?, 0)`, name); err != nil {
		return 0, err
	}
	if _, err := tx.tx.Exec(`UPDATE counter SET value = value + 1 WHERE name = ?`, name); err != nil {
		return 0, err
	}
	var value int64
	if err := tx.tx.QueryRow(`SELECT value FROM counter WHERE name = ?`, name).Scan(&value); err != nil {
		return 0, err
	}
	return value, nil
}

// ListAttempts returns every attempt of a run ordered by step then
// generation, so a view can render each step's full attempt history.
func (tx *Tx) ListAttempts(runID string) ([]Attempt, error) {
	rows, err := tx.tx.Query(`SELECT id, run_id, step_id, generation, started_at,
		COALESCE(ended_at,''), COALESCE(result_summary,'')
		FROM attempt WHERE run_id = ? ORDER BY step_id, generation`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Attempt
	for rows.Next() {
		var att Attempt
		var ended, summary sql.NullString
		if err := rows.Scan(&att.ID, &att.RunID, &att.StepID, &att.Generation, &att.StartedAt, &ended, &summary); err != nil {
			return nil, err
		}
		att.EndedAt, att.ResultSummary = ended.String, summary.String
		out = append(out, att)
	}
	return out, rows.Err()
}

// LiveAttempt returns the unfinished attempt of a run step.
func (tx *Tx) LiveAttempt(runID, stepID string) (*Attempt, error) {
	row := tx.tx.QueryRow(`SELECT id, run_id, step_id, generation, started_at,
		COALESCE(ended_at,''), COALESCE(result_summary,'')
		FROM attempt WHERE run_id = ? AND step_id = ? AND ended_at IS NULL
		ORDER BY generation DESC LIMIT 1`, runID, stepID)
	var att Attempt
	var ended, summary sql.NullString
	err := row.Scan(&att.ID, &att.RunID, &att.StepID, &att.Generation, &att.StartedAt, &ended, &summary)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	att.EndedAt, att.ResultSummary = ended.String, summary.String
	return &att, nil
}

// InsertClaim inserts a fresh feature claim. It fails when a claim already
// exists, so concurrent starts serialize on the primary key.
func (tx *Tx) InsertClaim(c Claim) error {
	_, err := tx.tx.Exec(`INSERT INTO active_feature_claim
		(feature_id, run_id, generation, lease_expires_at, heartbeat_at, worktree)
		VALUES (?,?,?,?,?,?)`,
		c.FeatureID, c.RunID, c.Generation, c.LeaseExpires, c.HeartbeatAt, c.Worktree)
	return err
}

// TakeoverClaim reassigns an expired or orphaned claim to a new run.
func (tx *Tx) TakeoverClaim(featureID, runID, worktree string, generation int64, leaseExpires, now string) error {
	_, err := tx.tx.Exec(`UPDATE active_feature_claim SET
		run_id = ?, generation = ?, lease_expires_at = ?, heartbeat_at = ?, worktree = ?
		WHERE feature_id = ?`,
		runID, generation, leaseExpires, now, worktree, featureID)
	return err
}

// GetClaim loads one feature claim.
func (tx *Tx) GetClaim(featureID string) (*Claim, error) {
	row := tx.tx.QueryRow(`SELECT feature_id, run_id, generation, lease_expires_at, heartbeat_at, worktree
		FROM active_feature_claim WHERE feature_id = ?`, featureID)
	var c Claim
	err := row.Scan(&c.FeatureID, &c.RunID, &c.Generation, &c.LeaseExpires, &c.HeartbeatAt, &c.Worktree)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// PutClaim inserts or replaces a feature claim.
func (tx *Tx) PutClaim(c Claim) error {
	_, err := tx.tx.Exec(`INSERT INTO active_feature_claim
		(feature_id, run_id, generation, lease_expires_at, heartbeat_at, worktree)
		VALUES (?,?,?,?,?,?)
		ON CONFLICT(feature_id) DO UPDATE SET
			run_id = excluded.run_id,
			generation = excluded.generation,
			lease_expires_at = excluded.lease_expires_at,
			heartbeat_at = excluded.heartbeat_at,
			worktree = excluded.worktree`,
		c.FeatureID, c.RunID, c.Generation, c.LeaseExpires, c.HeartbeatAt, c.Worktree)
	return err
}

// ClaimsForRun lists every claim held by a run.
func (tx *Tx) ClaimsForRun(runID string) ([]Claim, error) {
	rows, err := tx.tx.Query(`SELECT feature_id, run_id, generation, lease_expires_at, heartbeat_at, worktree
		FROM active_feature_claim WHERE run_id = ? ORDER BY feature_id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Claim
	for rows.Next() {
		var c Claim
		if err := rows.Scan(&c.FeatureID, &c.RunID, &c.Generation, &c.LeaseExpires, &c.HeartbeatAt, &c.Worktree); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ListClaims returns every active feature claim in stable feature order.
func (tx *Tx) ListClaims() ([]Claim, error) {
	rows, err := tx.tx.Query(`SELECT feature_id, run_id, generation, lease_expires_at, heartbeat_at, worktree
		FROM active_feature_claim ORDER BY feature_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Claim
	for rows.Next() {
		var c Claim
		if err := rows.Scan(&c.FeatureID, &c.RunID, &c.Generation, &c.LeaseExpires, &c.HeartbeatAt, &c.Worktree); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// HeartbeatClaims renews the lease of every claim held by a run.
func (tx *Tx) HeartbeatClaims(runID string, leaseExpiry string) error {
	_, err := tx.tx.Exec(`UPDATE active_feature_claim SET lease_expires_at = ?, heartbeat_at = ?
		WHERE run_id = ?`, leaseExpiry, nowUTC(), runID)
	return err
}

// ReleaseClaims drops every claim held by a run.
func (tx *Tx) ReleaseClaims(runID string) error {
	_, err := tx.tx.Exec(`DELETE FROM active_feature_claim WHERE run_id = ?`, runID)
	return err
}

// UpsertCheckpoint stores the run checkpoint.
func (tx *Tx) UpsertCheckpoint(cp Checkpoint) error {
	_, err := tx.tx.Exec(`INSERT INTO checkpoint
		(run_id, generation, remote, branch, base_sha, working_sha, dirty,
		 last_accepted_inputs, test_progress, next_action, saved_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(run_id) DO UPDATE SET
			generation = excluded.generation,
			remote = excluded.remote,
			branch = excluded.branch,
			base_sha = excluded.base_sha,
			working_sha = excluded.working_sha,
			dirty = excluded.dirty,
			last_accepted_inputs = excluded.last_accepted_inputs,
			test_progress = excluded.test_progress,
			next_action = excluded.next_action,
			saved_at = excluded.saved_at`,
		cp.RunID, cp.Generation, cp.Remote, cp.Branch, cp.BaseSHA, cp.WorkingSHA,
		cp.Dirty, cp.LastAcceptedInputs, cp.TestProgress, cp.NextAction, cp.SavedAt)
	return err
}

// GetCheckpoint loads the run checkpoint.
func (tx *Tx) GetCheckpoint(runID string) (*Checkpoint, error) {
	row := tx.tx.QueryRow(`SELECT run_id, generation, remote, branch, base_sha, working_sha, dirty,
		last_accepted_inputs, test_progress, next_action, saved_at
		FROM checkpoint WHERE run_id = ?`, runID)
	var cp Checkpoint
	err := row.Scan(&cp.RunID, &cp.Generation, &cp.Remote, &cp.Branch, &cp.BaseSHA, &cp.WorkingSHA,
		&cp.Dirty, &cp.LastAcceptedInputs, &cp.TestProgress, &cp.NextAction, &cp.SavedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &cp, nil
}

// AddFileRef registers a temporary run file path and digest.
func (tx *Tx) AddFileRef(ref FileRef) error {
	_, err := tx.tx.Exec(`INSERT OR REPLACE INTO run_file_ref (run_id, path, digest, kind) VALUES (?,?,?,?)`,
		ref.RunID, ref.Path, ref.Digest, ref.Kind)
	return err
}

// ListFileRefs lists the registered run files.
func (tx *Tx) ListFileRefs(runID string) ([]FileRef, error) {
	rows, err := tx.tx.Query(`SELECT run_id, path, digest, kind FROM run_file_ref
		WHERE run_id = ? ORDER BY path`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FileRef
	for rows.Next() {
		var ref FileRef
		if err := rows.Scan(&ref.RunID, &ref.Path, &ref.Digest, &ref.Kind); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

// InsertBlocker stores a new blocker.
func (tx *Tx) InsertBlocker(b Blocker) error {
	_, err := tx.tx.Exec(`INSERT INTO blocker (id, run_id, kind, message, status, created_at)
		VALUES (?,?,?,?,?,?)`, b.ID, b.RunID, b.Kind, b.Message, b.Status, b.CreatedAt)
	return err
}

// GetBlocker loads one blocker.
func (tx *Tx) GetBlocker(id string) (*Blocker, error) {
	row := tx.tx.QueryRow(`SELECT id, run_id, kind, message, status, resolution, created_at, resolved_at
		FROM blocker WHERE id = ?`, id)
	var b Blocker
	err := row.Scan(&b.ID, &b.RunID, &b.Kind, &b.Message, &b.Status, &b.Resolution, &b.CreatedAt, &b.ResolvedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// OpenBlockers lists unresolved blockers for a run.
func (tx *Tx) OpenBlockers(runID string) ([]Blocker, error) {
	rows, err := tx.tx.Query(`SELECT id, run_id, kind, message, status, resolution, created_at, resolved_at
		FROM blocker WHERE run_id = ? AND status = 'open' ORDER BY created_at, id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanBlockers(rows)
}

// AllBlockers lists every blocker for a run.
func (tx *Tx) AllBlockers(runID string) ([]Blocker, error) {
	rows, err := tx.tx.Query(`SELECT id, run_id, kind, message, status, resolution, created_at, resolved_at
		FROM blocker WHERE run_id = ? ORDER BY created_at, id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanBlockers(rows)
}

func scanBlockers(rows *sql.Rows) ([]Blocker, error) {
	var out []Blocker
	for rows.Next() {
		var b Blocker
		if err := rows.Scan(&b.ID, &b.RunID, &b.Kind, &b.Message, &b.Status, &b.Resolution, &b.CreatedAt, &b.ResolvedAt); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ResolveBlockerRow closes a blocker with its resolution.
func (tx *Tx) ResolveBlockerRow(id, resolution string) error {
	_, err := tx.tx.Exec(`UPDATE blocker SET status = 'resolved', resolution = ?, resolved_at = ?
		WHERE id = ? AND status = 'open'`, resolution, nowUTC(), id)
	return err
}

// LogEvent appends an audit event.
func (tx *Tx) LogEvent(runID, kind, payload string) error {
	_, err := tx.tx.Exec(`INSERT INTO event (run_id, kind, payload, created_at) VALUES (?,?,?,?)`,
		runID, kind, payload, nowUTC())
	return err
}

// Event is one appended audit event.
type Event struct {
	ID        int64
	RunID     string
	Kind      string
	Payload   string
	CreatedAt string
}

// ListEvents returns the audit events of a run, newest first, capped at
// limit (0 returns every event).
func (tx *Tx) ListEvents(runID string, limit int) ([]Event, error) {
	query := `SELECT id, run_id, kind, payload, created_at FROM event WHERE run_id = ?
		ORDER BY id DESC`
	if limit > 0 {
		query += fmt.Sprintf(" LIMIT %d", limit)
	}
	rows, err := tx.tx.Query(query, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.RunID, &e.Kind, &e.Payload, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// InsertPendingWrite stores a publication ledger entry. An empty RunID is
// stored as NULL, since the column references the run table.
func (tx *Tx) InsertPendingWrite(pw PendingWrite) error {
	var runID any
	if pw.RunID != "" {
		runID = pw.RunID
	}
	_, err := tx.tx.Exec(`INSERT INTO pending_write
		(id, run_id, project_id, kind, proposal_ref, paths, expected_digests, change_digest, status, created_at)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		pw.ID, runID, pw.ProjectID, pw.Kind, pw.ProposalRef, pw.Paths, pw.ExpectedDigests,
		pw.ChangeDigest, pw.Status, pw.CreatedAt)
	return err
}

// GetPendingWrite loads one ledger entry.
func (tx *Tx) GetPendingWrite(id string) (*PendingWrite, error) {
	row := tx.tx.QueryRow(`SELECT id, COALESCE(run_id,''), project_id, kind, proposal_ref, paths,
		expected_digests, change_digest, status, created_at, acknowledged_at
		FROM pending_write WHERE id = ?`, id)
	return scanPendingWrite(row)
}

func scanPendingWrite(row *sql.Row) (*PendingWrite, error) {
	var pw PendingWrite
	var runID sql.NullString
	err := row.Scan(&pw.ID, &runID, &pw.ProjectID, &pw.Kind, &pw.ProposalRef, &pw.Paths,
		&pw.ExpectedDigests, &pw.ChangeDigest, &pw.Status, &pw.CreatedAt, &pw.AcknowledgedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	pw.RunID = runID.String
	return &pw, nil
}

// ListPendingWrites lists ledger entries for a run or project.
func (tx *Tx) ListPendingWrites(runID, projectID string, includeAcknowledged bool) ([]PendingWrite, error) {
	var (
		where []string
		args  []any
	)
	if runID != "" {
		where = append(where, "run_id = ?")
		args = append(args, runID)
	}
	if projectID != "" {
		where = append(where, "project_id = ?")
		args = append(args, projectID)
	}
	if !includeAcknowledged {
		where = append(where, "status = 'pending'")
	}
	query := `SELECT id, COALESCE(run_id,''), project_id, kind, proposal_ref, paths,
		expected_digests, change_digest, status, created_at, acknowledged_at FROM pending_write`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY created_at, id"
	rows, err := tx.tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingWrite
	for rows.Next() {
		var pw PendingWrite
		var rw sql.NullString
		if err := rows.Scan(&pw.ID, &rw, &pw.ProjectID, &pw.Kind, &pw.ProposalRef, &pw.Paths,
			&pw.ExpectedDigests, &pw.ChangeDigest, &pw.Status, &pw.CreatedAt, &pw.AcknowledgedAt); err != nil {
			return nil, err
		}
		pw.RunID = rw.String
		out = append(out, pw)
	}
	return out, rows.Err()
}

// AckPendingWrite marks a ledger entry acknowledged.
func (tx *Tx) AckPendingWrite(id string) error {
	_, err := tx.tx.Exec(`UPDATE pending_write SET status = 'acknowledged', acknowledged_at = ?
		WHERE id = ? AND status = 'pending'`, nowUTC(), id)
	return err
}

// SupersedePendingWrite marks a ledger entry superseded.
func (tx *Tx) SupersedePendingWrite(id string) error {
	_, err := tx.tx.Exec(`UPDATE pending_write SET status = 'superseded' WHERE id = ?`, id)
	return err
}

// GetReceipt loads an idempotency receipt.
func (tx *Tx) GetReceipt(requestID string) (*Receipt, error) {
	row := tx.tx.QueryRow(`SELECT request_id, run_id, payload_hash, result, created_at
		FROM request_receipt WHERE request_id = ?`, requestID)
	var r Receipt
	err := row.Scan(&r.RequestID, &r.RunID, &r.PayloadHash, &r.Result, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// InsertReceipt stores an idempotency receipt with its result payload.
func (tx *Tx) InsertReceipt(r Receipt) error {
	_, err := tx.tx.Exec(`INSERT INTO request_receipt (request_id, run_id, payload_hash, result, created_at)
		VALUES (?,?,?,?,?)`, r.RequestID, r.RunID, r.PayloadHash, r.Result, r.CreatedAt)
	return err
}

// InsertImpactCandidate stores one examined candidate.
func (tx *Tx) InsertImpactCandidate(c ImpactCandidate) error {
	_, err := tx.tx.Exec(`INSERT OR IGNORE INTO impact_candidate
		(id, run_id, feature_id, content_digest, found_via, inspected_at)
		VALUES (?,?,?,?,?,?)`,
		c.ID, c.RunID, c.FeatureID, c.ContentDigest, c.FoundVia, c.InspectedAt)
	return err
}

// InsertImpactCandidateNew stores one examined candidate and reports
// whether the row is new. A repeated (run, feature, content digest) visit
// keeps the earlier disposition, while a changed content digest opens a new
// register entry that starts unresolved.
func (tx *Tx) InsertImpactCandidateNew(c ImpactCandidate) (bool, error) {
	res, err := tx.tx.Exec(`INSERT OR IGNORE INTO impact_candidate
		(id, run_id, feature_id, content_digest, found_via, inspected_at)
		VALUES (?,?,?,?,?,?)`,
		c.ID, c.RunID, c.FeatureID, c.ContentDigest, c.FoundVia, c.InspectedAt)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// GetImpactCandidate loads one register entry by ID.
func (tx *Tx) GetImpactCandidate(id string) (*ImpactCandidate, error) {
	row := tx.tx.QueryRow(`SELECT id, run_id, feature_id, content_digest, found_via, inspected_at,
		disposition, disposition_reason, decided_at
		FROM impact_candidate WHERE id = ?`, id)
	return scanImpactCandidate(row)
}

// GetImpactCandidateByKey loads the register entry of a feature visit keyed
// by content digest.
func (tx *Tx) GetImpactCandidateByKey(runID, featureID, contentDigest string) (*ImpactCandidate, error) {
	row := tx.tx.QueryRow(`SELECT id, run_id, feature_id, content_digest, found_via, inspected_at,
		disposition, disposition_reason, decided_at
		FROM impact_candidate WHERE run_id = ? AND feature_id = ? AND content_digest = ?`,
		runID, featureID, contentDigest)
	return scanImpactCandidate(row)
}

func scanImpactCandidate(row *sql.Row) (*ImpactCandidate, error) {
	var c ImpactCandidate
	err := row.Scan(&c.ID, &c.RunID, &c.FeatureID, &c.ContentDigest, &c.FoundVia,
		&c.InspectedAt, &c.Disposition, &c.DispositionReason, &c.DecidedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// CountUnresolvedImpact counts register entries without a disposition.
func (tx *Tx) CountUnresolvedImpact(runID string) (int, error) {
	var n int
	err := tx.tx.QueryRow(`SELECT COUNT(*) FROM impact_candidate
		WHERE run_id = ? AND disposition = ''`, runID).Scan(&n)
	return n, err
}

// ImpactDispositionEntry is one recorded review decision.
type ImpactDispositionEntry struct {
	ID          string
	RunID       string
	CandidateID string
	Disposition string
	Reason      string
	DecidedAt   string
}

// InsertImpactDispositionEntry appends the review history of a run.
func (tx *Tx) InsertImpactDispositionEntry(e ImpactDispositionEntry) error {
	_, err := tx.tx.Exec(`INSERT INTO impact_disposition
		(id, run_id, candidate_id, disposition, reason, decided_at)
		VALUES (?,?,?,?,?,?)`,
		e.ID, e.RunID, e.CandidateID, e.Disposition, e.Reason, e.DecidedAt)
	return err
}

// ListImpactCandidates lists the impact register of a run.
func (tx *Tx) ListImpactCandidates(runID string) ([]ImpactCandidate, error) {
	rows, err := tx.tx.Query(`SELECT id, run_id, feature_id, content_digest, found_via, inspected_at,
		disposition, disposition_reason, decided_at
		FROM impact_candidate WHERE run_id = ? ORDER BY inspected_at, id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ImpactCandidate
	for rows.Next() {
		var c ImpactCandidate
		if err := rows.Scan(&c.ID, &c.RunID, &c.FeatureID, &c.ContentDigest, &c.FoundVia,
			&c.InspectedAt, &c.Disposition, &c.DispositionReason, &c.DecidedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpdateImpactDisposition records a candidate disposition.
func (tx *Tx) UpdateImpactDisposition(id, disposition, reason string) error {
	res, err := tx.tx.Exec(`UPDATE impact_candidate SET disposition = ?, disposition_reason = ?, decided_at = ?
		WHERE id = ?`, disposition, reason, nowUTC(), id)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if n == 0 && err == nil {
		return ErrNotFound
	}
	return err
}

// ListManifest lists the records pinned by a run.
func (tx *Tx) ListManifest(runID string) ([]ManifestItem, error) {
	rows, err := tx.tx.Query(`SELECT run_id, kind, ref_id, revision, digest FROM manifest_item
		WHERE run_id = ? ORDER BY kind, ref_id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ManifestItem
	for rows.Next() {
		var m ManifestItem
		if err := rows.Scan(&m.RunID, &m.Kind, &m.RefID, &m.Revision, &m.Digest); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// UpdateManifestItem refreshes one pinned manifest entry against the
// current canonical content.
func (tx *Tx) UpdateManifestItem(runID, kind, refID string, revision int, digest string) error {
	_, err := tx.tx.Exec(`UPDATE manifest_item SET revision = ?, digest = ?
		WHERE run_id = ? AND kind = ? AND ref_id = ?`,
		revision, digest, runID, kind, refID)
	return err
}

// RunsByComponent returns run IDs whose manifest pins the component.
func (tx *Tx) RunsByComponent(component string) ([]string, error) {
	rows, err := tx.tx.Query(`SELECT DISTINCT run_id FROM manifest_item WHERE kind = 'component' AND ref_id = ?`,
		component)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func nowUTC() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}
