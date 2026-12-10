package gitstore

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Snapshot is the immutable file set of a repository tree at one resolved
// commit. Only files under factory/ are captured; that is the catalog's
// entire reading surface.
type Snapshot struct {
	// Commit is the full SHA of the resolved commit.
	Commit string
	// Files maps repository-relative paths (factory/...) to contents.
	Files map[string][]byte
}

// treeEntry is one blob of a ls-tree listing.
type treeEntry struct {
	oid  string
	path string
}

// ResolveCommit verifies that ref names an existing commit and returns its
// full SHA. A missing ref yields a CANONICAL_REF_UNAVAILABLE domain error.
func (r *Repo) ResolveCommit(ctx context.Context, ref string) (string, error) {
	sha, err := gitOutput(ctx, r.WorktreeRoot, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil || sha == "" {
		return "", canonicalUnavailable(ref, err)
	}
	return sha, nil
}

// IsAncestor reports whether the ancestor commit is reachable from the
// descendant ref, for example whether a verified commit reached the
// canonical branch.
func (r *Repo) IsAncestor(ctx context.Context, ancestor, descendant string) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "merge-base", "--is-ancestor", ancestor, descendant)
	cmd.Dir = r.WorktreeRoot
	out, err := cmd.CombinedOutput()
	if err != nil {
		// Exit status 1 means "not an ancestor"; other failures are real.
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
			return false, nil
		}
		return false, fmt.Errorf("merge-base %s %s: %w: %s", ancestor, descendant, err, out)
	}
	return true, nil
}

// HeadCommit returns the full SHA of HEAD, or "" in a repository without
// commits.
func (r *Repo) HeadCommit(ctx context.Context) string {
	sha, err := gitOutput(ctx, r.WorktreeRoot, "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil {
		return ""
	}
	return sha
}

// Snapshot reads the factory/ tree at ref through Git plumbing only:
// ls-tree for the file list and cat-file --batch for blob contents.
func (r *Repo) Snapshot(ctx context.Context, ref string) (*Snapshot, error) {
	sha, err := r.ResolveCommit(ctx, ref)
	if err != nil {
		return nil, err
	}
	tree, err := gitOutput(ctx, r.WorktreeRoot, "ls-tree", "-r", "-z", sha, "--", "factory")
	if err != nil {
		return nil, fmt.Errorf("list factory tree at %s: %w", sha, err)
	}
	var entries []treeEntry
	for _, rec := range strings.Split(tree, "\x00") {
		if rec == "" {
			continue
		}
		// Record format: "<mode> <type> <oid>\t<path>"
		meta, path, ok := strings.Cut(rec, "\t")
		if !ok {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 || fields[1] != "blob" {
			continue
		}
		entries = append(entries, treeEntry{oid: fields[2], path: path})
	}

	files := make(map[string][]byte, len(entries))
	if len(entries) > 0 {
		if err := r.readBlobs(ctx, entries, files); err != nil {
			return nil, err
		}
	}
	return &Snapshot{Commit: sha, Files: files}, nil
}

// readBlobs fills files with the contents of the given tree entries through
// a single cat-file --batch process. Responses arrive in request order.
func (r *Repo) readBlobs(ctx context.Context, entries []treeEntry, files map[string][]byte) error {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "cat-file", "--batch")
	cmd.Dir = r.WorktreeRoot
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cat-file --batch: %w", err)
	}

	go func() {
		defer stdin.Close()
		for _, e := range entries {
			fmt.Fprintf(stdin, "%s\n", e.oid)
		}
	}()

	reader := bufio.NewReader(stdout)
	for _, e := range entries {
		header, err := reader.ReadString('\n')
		if err != nil {
			return fmt.Errorf("cat-file batch header: %w", err)
		}
		fields := strings.Fields(header)
		if len(fields) != 3 {
			return fmt.Errorf("cat-file batch header %q", header)
		}
		if fields[1] == "missing" {
			continue
		}
		size, convErr := strconv.ParseInt(fields[2], 10, 64)
		if convErr != nil {
			return fmt.Errorf("cat-file batch size %q: %w", fields[2], convErr)
		}
		buf := make([]byte, size+1) // +1 for the trailing newline
		if _, err := io.ReadFull(reader, buf); err != nil {
			return fmt.Errorf("cat-file batch body: %w", err)
		}
		files[e.path] = buf[:size]
	}
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("cat-file --batch: %w", err)
	}
	return nil
}

// WalkFactory reads every file under factory/ from the working tree,
// including uncommitted edits. It returns the file contents keyed by
// repository-relative path plus the current HEAD commit ("" when the
// repository has no commits).
func (r *Repo) WalkFactory(ctx context.Context) (map[string][]byte, string, error) {
	root := filepath.Join(r.WorktreeRoot, "factory")
	files := map[string][]byte{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil // no factory/ directory yet
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(r.WorktreeRoot, path)
		if relErr != nil {
			return relErr
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		files[filepath.ToSlash(rel)] = data
		return nil
	})
	if err != nil {
		return nil, "", fmt.Errorf("walk factory tree: %w", err)
	}
	return files, r.HeadCommit(ctx), nil
}

// FileHistory returns the commits that touched path, newest first.
func (r *Repo) FileHistory(ctx context.Context, ref, path string) ([]string, error) {
	out, err := gitOutput(ctx, r.WorktreeRoot, "log", "--format=%H", ref, "--", path)
	if err != nil {
		return nil, fmt.Errorf("history of %s at %s: %w", path, ref, err)
	}
	if strings.TrimSpace(out) == "" {
		return nil, nil
	}
	return strings.Split(strings.TrimSpace(out), "\n"), nil
}

// canonicalUnavailable builds the domain error for an unreadable canonical
// ref, keeping freshness-dependent transitions pending.
func canonicalUnavailable(ref string, cause error) error {
	details := map[string]any{"ref": ref}
	if cause != nil {
		details["cause"] = cause.Error()
	}
	return newCanonicalError(ref, details)
}
