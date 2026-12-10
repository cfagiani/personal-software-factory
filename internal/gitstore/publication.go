package gitstore

import (
	"context"
	"fmt"
	"strings"
)

// DocChange is one factory document change between two commits.
type DocChange struct {
	Path   string
	Status string // A, M or D
}

// CommitsTouchingFactory lists the commits reachable from targetSHA but not
// from baseSHA that changed anything under factory/. canonicalBranch names
// the canonical branch for error context only.
func (r *Repo) CommitsTouchingFactory(ctx context.Context, canonicalBranch, baseSHA, targetSHA string) ([]string, error) {
	out, err := r.GitOutput(ctx, "rev-list", baseSHA+".."+targetSHA, "--", "factory")
	if err != nil {
		return nil, canonicalUnavailable("refs/heads/"+canonicalBranch, err)
	}
	var shas []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			shas = append(shas, line)
		}
	}
	return shas, nil
}

// DiffFactoryDocs lists the factory document changes between two commits.
func (r *Repo) DiffFactoryDocs(ctx context.Context, canonicalBranch, baseSHA, targetSHA string) ([]DocChange, error) {
	out, err := r.GitOutput(ctx, "diff", "--name-status", baseSHA, targetSHA, "--", "factory")
	if err != nil {
		return nil, canonicalUnavailable("refs/heads/"+canonicalBranch, err)
	}
	var changes []DocChange
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		status := fields[0]
		if len(status) > 1 { // rename/copy: R100<TAB>old<TAB>new
			status = status[:1]
		}
		path := fields[len(fields)-1]
		switch status {
		case "A", "M", "D":
			changes = append(changes, DocChange{Path: path, Status: status})
		}
	}
	return changes, nil
}

// WorktreeEntry is one entry of git worktree list.
type WorktreeEntry struct {
	Path   string
	Branch string // empty when detached
	Head   string
}

// Worktrees lists every worktree of the repository.
func (r *Repo) Worktrees(ctx context.Context) ([]WorktreeEntry, error) {
	out, err := r.GitOutput(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, fmt.Errorf("list worktrees: %w", err)
	}
	var entries []WorktreeEntry
	var cur WorktreeEntry
	flush := func() {
		if cur.Path != "" {
			entries = append(entries, cur)
		}
		cur = WorktreeEntry{}
	}
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur.Path = strings.TrimPrefix(line, "worktree ")
		case strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch "):
			cur.Branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		case line == "detached":
			// detached HEAD keeps Branch empty
		}
	}
	flush()
	return entries, nil
}

// WorktreeForBranch finds the worktree with the given branch checked out.
func (r *Repo) WorktreeForBranch(ctx context.Context, branch string) (*WorktreeEntry, bool, error) {
	entries, err := r.Worktrees(ctx)
	if err != nil {
		return nil, false, err
	}
	for i := range entries {
		if entries[i].Branch == branch {
			return &entries[i], true, nil
		}
	}
	return nil, false, nil
}

// IsCleanWorktree reports whether the worktree has no staged, unstaged or
// untracked changes. Publication checks that the canonical worktree is
// clean before a fast-forward merge, so the conservative definition wins.
func (r *Repo) IsCleanWorktree(ctx context.Context, dir string) (bool, error) {
	out, err := gitOutput(ctx, dir, "status", "--porcelain")
	if err != nil {
		return false, fmt.Errorf("status of %s: %w", dir, err)
	}
	return strings.TrimSpace(out) == "", nil
}

// HeadOfRef resolves a ref to its commit SHA.
func (r *Repo) HeadOfRef(ctx context.Context, ref string) (string, error) {
	out, err := r.GitOutput(ctx, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("ref %s: %w", ref, err)
	}
	return strings.TrimSpace(out), nil
}
