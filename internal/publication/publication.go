// Package publication prepares and applies docs-only change sets on the
// canonical branch. A proposal is committed in a dedicated publication
// worktree under the shared git directory and kept reachable through a
// factory proposal ref until the run acknowledges it. Local-only mode
// publishes by fast-forward merge in the checked-out canonical worktree or
// by compare-and-swap ref update when the branch is unoccupied; a dirty
// canonical worktree or a moved canonical ref blocks publication and is
// left untouched.
package publication

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
)

// ProposalRefPrefix names the refs that keep proposals reachable.
const ProposalRefPrefix = "refs/factory/proposal/"

// Service applies publications for one configured project.
type Service struct {
	repo *gitstore.Repo
	cfg  *v1.ProjectConfig
}

// New builds a publication service.
func New(repo *gitstore.Repo, cfg *v1.ProjectConfig) *Service {
	return &Service{repo: repo, cfg: cfg}
}

// ProposalRefFor returns the ref that keeps a proposal reachable.
func ProposalRefFor(changeSetID string) string {
	return ProposalRefPrefix + changeSetID
}

// ChangeSetIDFor extracts the change set ID from a proposal ref.
func ChangeSetIDFor(ref string) (string, bool) {
	if !strings.HasPrefix(ref, ProposalRefPrefix) {
		return "", false
	}
	id := strings.TrimPrefix(ref, ProposalRefPrefix)
	if id == "" || strings.ContainsAny(id, "/ ") {
		return "", false
	}
	return id, true
}

// ValidateRecords enforces the docs-only contract: unique paths under
// factory/, document extensions only, and well-formed expected digests.
func ValidateRecords(records []v1.RecordChange) *v1.Error {
	if len(records) == 0 {
		return v1.NewError(v1.CodeInvalidRequest, "at least one record change is required")
	}
	seen := map[string]bool{}
	for _, rec := range records {
		path := strings.TrimSpace(rec.Path)
		if path == "" {
			return v1.NewError(v1.CodeInvalidRequest, "record path is required")
		}
		if seen[path] {
			return v1.NewError(v1.CodeInvalidRequest, "duplicate record path %q", path)
		}
		seen[path] = true
		if !strings.HasPrefix(path, "factory/") || strings.Contains(path, "..") {
			return v1.NewError(v1.CodeInvalidRequest,
				"publication is docs-only: %q is outside factory/", path)
		}
		if path == "factory/project.yaml" {
			return v1.NewError(v1.CodeInvalidRequest,
				"factory/project.yaml is project configuration, not a publishable document")
		}
		switch filepath.Ext(path) {
		case ".md", ".json":
		default:
			return v1.NewError(v1.CodeInvalidRequest,
				"%q is not a catalog document (.md or .json)", path)
		}
		if d := rec.ExpectedDigest; d != "" && !isHexDigest(d) {
			return v1.NewError(v1.CodeInvalidRequest,
				"expected_digest for %q must be a sha256 hex digest", path)
		}
	}
	return nil
}

// Prepare creates or idempotently reuses the proposal commit for a change
// set. The commit message carries the operation ID so the canonical history
// can be reconciled later. It returns the proposal SHA, the sha256 digest of
// each new content and whether each record was created or updated.
func (s *Service) Prepare(ctx context.Context, changeSetID, operationID, baseSHA string,
	records []v1.RecordChange) (proposalSHA string, digests map[string]string,
	actions map[string]string, err error) {
	if err := ValidateRecords(records); err != nil {
		return "", nil, nil, err
	}
	digests = map[string]string{}
	actions = map[string]string{}
	for _, rec := range records {
		digests[rec.Path] = Digest(rec.Content)
	}

	ref := ProposalRefFor(changeSetID)
	if s.repo.RefExists(ctx, ref) {
		// Replay: reuse the existing proposal when it carries exactly this
		// content; otherwise require an explicit new change set.
		existing, rerr := s.repo.HeadOfRef(ctx, ref)
		if rerr != nil {
			return "", nil, nil, rerr
		}
		ok, derr := s.proposalMatches(ctx, existing, records, digests)
		if derr != nil {
			return "", nil, nil, derr
		}
		if !ok {
			return "", nil, nil, v1.NewError(v1.CodeConflict,
				"change set %s was already proposed with different content; "+
					"refresh the diff and propose a new change set", changeSetID)
		}
		for _, rec := range records {
			actions[rec.Path] = s.actionAt(ctx, existing+"^", rec.Path)
		}
		return existing, digests, actions, nil
	}

	dir := s.WorktreeDir(changeSetID)
	// A leftover worktree from a failed attempt belongs to this change set;
	// a foreign directory is never touched.
	if _, statErr := os.Stat(dir); statErr == nil {
		registered, rerr := s.worktreeRegistered(ctx, dir)
		if rerr != nil {
			return "", nil, nil, rerr
		}
		if !registered {
			return "", nil, nil, v1.NewError(v1.CodeInternal,
				"publication directory %s exists but is not a factory worktree", dir)
		}
		if out, rerr := gitRun(ctx, s.repo.WorktreeRoot, "worktree", "remove", "--force", dir); rerr != nil {
			return "", nil, nil, fmt.Errorf("remove stale publication worktree: %w: %s", rerr, out)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", nil, nil, fmt.Errorf("create publication directory: %w", err)
	}
	if out, rerr := gitRun(ctx, s.repo.WorktreeRoot, "worktree", "add", "--detach", dir, baseSHA); rerr != nil {
		return "", nil, nil, fmt.Errorf("create publication worktree: %w: %s", rerr, out)
	}

	if err := s.requireIdentity(ctx, dir); err != nil {
		return "", nil, nil, err
	}

	for _, rec := range records {
		target := filepath.Join(dir, filepath.FromSlash(rec.Path))
		actions[rec.Path] = "created"
		if _, statErr := os.Stat(filepath.Join(dir, filepath.FromSlash(rec.Path))); statErr == nil {
			actions[rec.Path] = "updated"
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return "", nil, nil, fmt.Errorf("mkdir for %s: %w", rec.Path, err)
		}
		if err := os.WriteFile(target, []byte(rec.Content), 0o644); err != nil {
			return "", nil, nil, fmt.Errorf("write %s: %w", rec.Path, err)
		}
	}

	addArgs := append([]string{"add", "-A", "--"}, recordPaths(records)...)
	if out, rerr := gitRun(ctx, dir, addArgs...); rerr != nil {
		return "", nil, nil, fmt.Errorf("stage proposal: %w: %s", rerr, out)
	}
	msg := fmt.Sprintf("factory docs: change set %s", changeSetID)
	body := fmt.Sprintf("operation-id: %s", operationID)
	if out, rerr := gitRun(ctx, dir, "commit", "-m", msg, "-m", body); rerr != nil {
		return "", nil, nil, fmt.Errorf("commit proposal: %w: %s", rerr, out)
	}
	sha, rerr := headOf(ctx, dir)
	if rerr != nil {
		return "", nil, nil, rerr
	}
	if out, rerr := gitRun(ctx, dir, "update-ref", ref, sha); rerr != nil {
		return "", nil, nil, fmt.Errorf("pin proposal ref: %w: %s", rerr, out)
	}
	return sha, digests, actions, nil
}

// proposalMatches reports whether the existing proposal commit carries
// exactly the intended content for every record.
func (s *Service) proposalMatches(ctx context.Context, proposalSHA string,
	records []v1.RecordChange, digests map[string]string) (bool, error) {
	for _, rec := range records {
		data, err := s.repo.ShowFile(ctx, proposalSHA, rec.Path)
		if err != nil {
			// A missing file matches only an empty intended content.
			if rec.Content == "" && rec.ExpectedDigest == "" {
				continue
			}
			return false, nil
		}
		if Digest(string(data)) != digests[rec.Path] {
			return false, nil
		}
	}
	return true, nil
}

// actionAt reports whether the path exists at the given commit.
func (s *Service) actionAt(ctx context.Context, commit, path string) string {
	if commit == "" {
		return "created"
	}
	_, err := s.repo.ShowFile(ctx, commit, path)
	if err != nil {
		return "created"
	}
	return "updated"
}

// Publish applies the proposal commit to the canonical branch and returns
// the new canonical SHA. pending is true when the repository has a remote
// and the proposal was pushed as a branch awaiting the normal merge process.
func (s *Service) Publish(ctx context.Context, changeSetID, proposalSHA, expectedBase string) (canonicalSHA string, pending bool, err error) {
	branch := s.cfg.CanonicalBranch
	refName := "refs/heads/" + branch
	current, rerr := s.repo.HeadOfRef(ctx, refName)
	if rerr != nil {
		return "", false, gitstore.CanonicalError(refName, map[string]any{"cause": rerr.Error()})
	}
	if current != expectedBase {
		return "", false, v1.NewError(v1.CodeStaleSpec,
			"canonical branch %s moved since the proposal was prepared", branch).
			WithDetails(map[string]any{
				"expected_base": expectedBase,
				"current":       current,
				"proposal":      proposalSHA,
			})
	}

	remotes, rerr := gitRun(ctx, s.repo.WorktreeRoot, "remote")
	if rerr != nil {
		return "", false, fmt.Errorf("list remotes: %w", rerr)
	}
	if strings.TrimSpace(remotes) != "" {
		remote := strings.SplitN(strings.TrimSpace(remotes), "\n", 2)[0]
		remote = strings.TrimSpace(remote)
		ref := ProposalRefFor(changeSetID)
		out, perr := gitRun(ctx, s.repo.WorktreeRoot, "push", remote,
			ref+":refs/heads/factory-proposal/"+changeSetID)
		if perr != nil {
			return "", false, fmt.Errorf("push proposal branch: %w: %s", perr, out)
		}
		return "", true, nil
	}

	wt, found, werr := s.repo.WorktreeForBranch(ctx, branch)
	if werr != nil {
		return "", false, werr
	}
	if found {
		clean, cerr := s.repo.IsCleanWorktree(ctx, wt.Path)
		if cerr != nil {
			return "", false, cerr
		}
		if !clean {
			return "", false, v1.NewError(v1.CodeConflict,
				"canonical worktree %s has uncommitted changes; publication is blocked and left untouched",
				wt.Path).WithDetails(map[string]any{"worktree": wt.Path})
		}
		out, merr := gitRun(ctx, wt.Path, "merge", "--ff-only", proposalSHA)
		if merr != nil {
			return "", false, v1.NewError(v1.CodeStaleSpec,
				"proposal cannot fast-forward the canonical branch; it fails safely").
				WithDetails(map[string]any{"git": strings.TrimSpace(out)})
		}
	} else {
		// Compare-and-swap: the update only succeeds while the branch still
		// points at the expected base.
		out, uerr := gitRun(ctx, s.repo.WorktreeRoot,
			"update-ref", refName, proposalSHA, expectedBase)
		if uerr != nil {
			now, _ := s.repo.HeadOfRef(ctx, refName)
			return "", false, v1.NewError(v1.CodeStaleSpec,
				"compare-and-swap update of %s failed", refName).
				WithDetails(map[string]any{"expected_base": expectedBase, "current": now, "git": strings.TrimSpace(out)})
		}
	}

	published, rerr := s.repo.HeadOfRef(ctx, refName)
	if rerr != nil {
		return "", false, rerr
	}
	return published, false, nil
}

// Integrate fast-forwards the canonical branch onto a proposal commit and
// optionally pushes the updated branch to the remote. It closes the
// publication loop of a confirmed change set without any manual Git steps.
// The merge is fast-forward only: when the canonical branch carries commits
// the proposal lacks, the call fails with CONFLICT and leaves the repository
// untouched. Nothing is forced, no merge commit is ever created, and the
// canonical branch must be checked out in a registered worktree — the branch
// is never switched under the operator.
func (s *Service) Integrate(ctx context.Context, proposalSHA string, push bool) (canonicalSHA string, pushed bool, err error) {
	branch := s.cfg.CanonicalBranch
	refName := "refs/heads/" + branch
	current, rerr := s.repo.HeadOfRef(ctx, refName)
	if rerr != nil {
		return "", false, gitstore.CanonicalError(refName, map[string]any{"cause": rerr.Error()})
	}
	// Fast-forward gate: the proposal must contain the full canonical
	// history before anything is merged.
	if out, merr := gitRun(ctx, s.repo.WorktreeRoot,
		"merge-base", "--is-ancestor", current, proposalSHA); merr != nil {
		return "", false, v1.NewError(v1.CodeConflict,
			"proposal is not a fast-forward of canonical branch %s; canonical moved and the integration fails safely", branch).
			WithDetails(map[string]any{
				"canonical": current,
				"proposal":  proposalSHA,
				"git":       strings.TrimSpace(out),
			})
	}
	wt, found, werr := s.repo.WorktreeForBranch(ctx, branch)
	if werr != nil {
		return "", false, werr
	}
	if !found {
		return "", false, v1.NewError(v1.CodeConflict,
			"canonical branch %s is not checked out in any worktree; check it out before integrating", branch)
	}
	clean, cerr := s.repo.IsCleanWorktree(ctx, wt.Path)
	if cerr != nil {
		return "", false, cerr
	}
	if !clean {
		return "", false, v1.NewError(v1.CodeConflict,
			"canonical worktree %s has uncommitted changes; integration is blocked and left untouched",
			wt.Path).WithDetails(map[string]any{"worktree": wt.Path})
	}
	out, merr := gitRun(ctx, wt.Path, "merge", "--ff-only", proposalSHA)
	if merr != nil {
		return "", false, v1.NewError(v1.CodeStaleSpec,
			"proposal cannot fast-forward the canonical branch; integration fails safely").
			WithDetails(map[string]any{"git": strings.TrimSpace(out)})
	}
	published, rerr := s.repo.HeadOfRef(ctx, refName)
	if rerr != nil {
		return "", false, rerr
	}
	if push {
		remotes, rerr := gitRun(ctx, s.repo.WorktreeRoot, "remote")
		if rerr != nil {
			return published, false, fmt.Errorf("list remotes: %w", rerr)
		}
		if remote := strings.TrimSpace(strings.SplitN(strings.TrimSpace(remotes), "\n", 2)[0]); remote != "" {
			if out, perr := gitRun(ctx, wt.Path, "push", remote, branch); perr != nil {
				return published, false, fmt.Errorf("push %s to %s: %w: %s", branch, remote, perr, out)
			}
			pushed = true
		}
	}
	return published, pushed, nil
}

// CanonicalCommitFor reports the canonical commit whose message carries the
// operation ID, if any.
func (s *Service) CanonicalCommitFor(ctx context.Context, operationID string) (string, bool, error) {
	out, err := s.repo.GitOutput(ctx, "log", "--format=%H",
		"--grep="+operationID, s.cfg.CanonicalBranch)
	if err != nil {
		return "", false, gitstore.CanonicalError("refs/heads/"+s.cfg.CanonicalBranch,
			map[string]any{"cause": err.Error()})
	}
	sha := strings.TrimSpace(strings.Split(out, "\n")[0])
	return sha, sha != "", nil
}

// DropProposal removes a proposal's worktree and ref once the publication
// is acknowledged. Missing pieces are not errors.
func (s *Service) DropProposal(ctx context.Context, changeSetID string) error {
	dir := s.WorktreeDir(changeSetID)
	if _, statErr := os.Stat(dir); statErr == nil {
		registered, rerr := s.worktreeRegistered(ctx, dir)
		if rerr != nil {
			return rerr
		}
		if registered {
			if out, rerr := gitRun(ctx, s.repo.WorktreeRoot, "worktree", "remove", "--force", dir); rerr != nil {
				return fmt.Errorf("remove publication worktree: %w: %s", rerr, out)
			}
		}
	}
	ref := ProposalRefFor(changeSetID)
	if s.repo.RefExists(ctx, ref) {
		if out, rerr := gitRun(ctx, s.repo.WorktreeRoot, "update-ref", "-d", ref); rerr != nil {
			return fmt.Errorf("delete proposal ref: %w: %s", rerr, out)
		}
	}
	return nil
}

// WorktreeDir returns the dedicated publication worktree directory of a
// change set under the shared git directory.
func (s *Service) WorktreeDir(changeSetID string) string {
	return filepath.Join(s.repo.CommonDir, "factory", "publication", changeSetID)
}

// Digest returns the sha256 hex digest of content.
func Digest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// requireIdentity fails with actionable guidance when Git has no commit
// identity configured for this repository.
func (s *Service) requireIdentity(ctx context.Context, dir string) error {
	for _, key := range []string{"user.name", "user.email"} {
		out, rerr := gitRun(ctx, dir, "config", "--get", key)
		if rerr != nil || strings.TrimSpace(out) == "" {
			return v1.NewError(v1.CodeInvalidRequest,
				"git identity %s is not configured; set it before publishing", key)
		}
	}
	return nil
}

func (s *Service) worktreeRegistered(ctx context.Context, dir string) (bool, error) {
	entries, err := s.repo.Worktrees(ctx)
	if err != nil {
		return false, err
	}
	want := filepath.Clean(dir)
	for _, e := range entries {
		if filepath.Clean(e.Path) == want {
			return true, nil
		}
	}
	return false, nil
}

func recordPaths(records []v1.RecordChange) []string {
	paths := make([]string, 0, len(records))
	for _, rec := range records {
		paths = append(paths, rec.Path)
	}
	return paths
}

func isHexDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func gitRun(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func headOf(ctx context.Context, dir string) (string, error) {
	out, err := gitRun(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("resolve HEAD in %s: %w: %s", dir, err, out)
	}
	return strings.TrimSpace(out), nil
}
