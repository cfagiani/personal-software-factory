package publication_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/publication"
	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

const projectID = "3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d"

// newPubRepo builds a temporary repository with one catalog document and a
// publication service over it.
func newPubRepo(t *testing.T) (string, *publication.Service, *gitstore.Repo) {
	t.Helper()
	root := testutil.NewRepo(t)
	testutil.WriteFile(t, root, "factory/features/F-seed.md", `---
schema_version: 1
id: F-seed
title: Seed feature
status: draft
spec_revision: 1
---

## Outcome
Seed.
`)
	testutil.CommitAll(t, root, "seed document")

	repo, err := gitstore.Discover(context.Background(), root)
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	cfg := &v1.ProjectConfig{SchemaVersion: 1, ProjectID: projectID, CanonicalBranch: "main"}
	return root, publication.New(repo, cfg), repo
}

func TestPrepareCreatesProposalCommit(t *testing.T) {
	root, pub, repo := newPubRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)

	existing := "factory/features/F-seed.md"
	newDoc := "factory/decisions/D-retry-window.md"
	newContent := "---\nschema_version: 1\nid: D-retry-window\nlifecycle: accepted\nrevision: 1\n---\n\n# Decision\n\nRetries stop after cancellation.\n"

	sha, digests, actions, err := pub.Prepare(ctx, "cs-1", "op-1", base, []v1.RecordChange{
		{Path: existing, Content: "---\nschema_version: 1\nid: F-seed\nstatus: fully-specified\n---\n\nUpdated.\n",
			ExpectedDigest: snapshotDigest(t, repo, existing)},
		{Path: newDoc, Content: newContent},
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if sha == "" || sha == base {
		t.Fatalf("proposal SHA wrong: %q (base %q)", sha, base)
	}
	if actions[existing] != "updated" || actions[newDoc] != "created" {
		t.Errorf("actions wrong: %+v", actions)
	}
	if digests[newDoc] != publication.Digest(newContent) {
		t.Error("new digest does not match content")
	}
	if !repo.RefExists(ctx, publication.ProposalRefFor("cs-1")) {
		t.Error("proposal ref was not pinned")
	}
	// The operation ID must be greppable for later reconciliation.
	msg := testutil.Git(t, root, "log", "--format=%B", "-1", sha)
	if !strings.Contains(msg, "op-1") || !strings.Contains(msg, "cs-1") {
		t.Errorf("commit message must carry operation and change set IDs:\n%s", msg)
	}
	// The dedicated worktree lives under the shared git directory.
	dir := pub.WorktreeDir("cs-1")
	if _, err := os.Stat(filepath.Join(dir, newDoc)); err != nil {
		t.Errorf("proposal worktree missing the new document: %v", err)
	}
}

func TestPrepareReplayIsIdempotent(t *testing.T) {
	root, pub, repo := newPubRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	records := []v1.RecordChange{{
		Path:    "factory/decisions/D-x.md",
		Content: "# Decision\n\nSomething decided.\n",
	}}

	first, _, _, err := pub.Prepare(ctx, "cs-r", "op-r", base, records)
	if err != nil {
		t.Fatalf("first prepare: %v", err)
	}
	second, _, actions, err := pub.Prepare(ctx, "cs-r", "op-r", base, records)
	if err != nil {
		t.Fatalf("replay prepare: %v", err)
	}
	if first != second {
		t.Errorf("replay created a new commit: %q vs %q", first, second)
	}
	if actions["factory/decisions/D-x.md"] != "created" {
		t.Errorf("replay actions wrong: %+v", actions)
	}
	// Exactly one proposal commit exists on the ref.
	count := testutil.Git(t, root, "rev-list", "--count", publication.ProposalRefFor("cs-r"), "^"+base)
	if count != "1" {
		t.Errorf("proposal commit count = %s, want 1", count)
	}
	_ = repo
}

func TestPrepareDifferentContentConflicts(t *testing.T) {
	root, pub, _ := newPubRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	records := []v1.RecordChange{{Path: "factory/decisions/D-y.md", Content: "# First\n"}}
	if _, _, _, err := pub.Prepare(ctx, "cs-c", "op-c", base, records); err != nil {
		t.Fatalf("first prepare: %v", err)
	}
	_, _, _, err := pub.Prepare(ctx, "cs-c", "op-c", base,
		[]v1.RecordChange{{Path: "factory/decisions/D-y.md", Content: "# Different\n"}})
	var de *v1.Error
	if !errors.As(err, &de) || de.Code != v1.CodeConflict {
		t.Errorf("expected CONFLICT for changed content under the same change set, got %v", err)
	}
}

func TestValidateRecordsRejectsNonDocs(t *testing.T) {
	cases := map[string][]v1.RecordChange{
		"empty":         {},
		"outside tree":  {{Path: "src/main.go", Content: "package main"}},
		"project file":  {{Path: "factory/project.yaml", Content: "schema_version: 1\n"}},
		"bad extension": {{Path: "factory/notes.txt", Content: "hello"}},
		"duplicate": {
			{Path: "factory/a.md", Content: "a"},
			{Path: "factory/a.md", Content: "b"},
		},
		"bad digest": {{Path: "factory/a.md", Content: "a", ExpectedDigest: "nope"}},
	}
	for name, records := range cases {
		t.Run(name, func(t *testing.T) {
			if publication.ValidateRecords(records) == nil {
				t.Error("expected validation error")
			}
		})
	}
	if publication.ValidateRecords([]v1.RecordChange{{Path: "factory/features/F.md", Content: "x"}}) != nil {
		t.Error("valid record rejected")
	}
}

func TestPublishFastForwardInCleanWorktree(t *testing.T) {
	root, pub, repo := newPubRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	sha, _, _, err := pub.Prepare(ctx, "cs-ff", "op-ff", base, []v1.RecordChange{
		{Path: "factory/decisions/D-ff.md", Content: "# Fast forward\n"},
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	published, pending, err := pub.Publish(ctx, "cs-ff", sha, base)
	if err != nil || pending {
		t.Fatalf("publish: pending=%v err=%v", pending, err)
	}
	if published != sha {
		t.Errorf("canonical = %q, want proposal %q", published, sha)
	}
	if got := testutil.Git(t, root, "rev-parse", "main"); got != sha {
		t.Errorf("main = %q, want %q", got, sha)
	}
	if _, err := os.Stat(filepath.Join(root, "factory", "decisions", "D-ff.md")); err != nil {
		t.Errorf("fast-forward did not update the checked-out worktree: %v", err)
	}
	_ = repo
}

func TestPublishCompareAndSwapWhenBranchUnoccupied(t *testing.T) {
	root, pub, repo := newPubRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	// Detach the main worktree so the canonical branch is not checked out.
	testutil.Git(t, root, "checkout", "--detach", "main")
	sha, _, _, err := pub.Prepare(ctx, "cs-cas", "op-cas", base, []v1.RecordChange{
		{Path: "factory/decisions/D-cas.md", Content: "# CAS\n"},
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	published, pending, err := pub.Publish(ctx, "cs-cas", sha, base)
	if err != nil || pending {
		t.Fatalf("publish: pending=%v err=%v", pending, err)
	}
	if published != sha {
		t.Errorf("canonical = %q, want %q", published, sha)
	}
	if got := testutil.Git(t, root, "rev-parse", "refs/heads/main"); got != sha {
		t.Errorf("main ref = %q, want %q", got, sha)
	}
	_ = repo
}

func TestPublishStaleFailsSafely(t *testing.T) {
	root, pub, repo := newPubRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	sha, _, _, err := pub.Prepare(ctx, "cs-stale", "op-stale", base, []v1.RecordChange{
		{Path: "factory/decisions/D-stale.md", Content: "# Stale\n"},
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	// Someone else publishes first: the canonical branch moves.
	testutil.WriteFile(t, root, "other.txt", "concurrent change\n")
	testutil.CommitAll(t, root, "concurrent publication")
	moved := testutil.HeadSHA(t, root)

	_, _, err = pub.Publish(ctx, "cs-stale", sha, base)
	var de *v1.Error
	if !errors.As(err, &de) || de.Code != v1.CodeStaleSpec {
		t.Fatalf("expected STALE_SPEC, got %v", err)
	}
	if got := testutil.Git(t, root, "rev-parse", "main"); got != moved {
		t.Errorf("canonical branch was modified by a stale publication: %q != %q", got, moved)
	}
	if _, err := os.Stat(filepath.Join(root, "factory", "decisions", "D-stale.md")); !os.IsNotExist(err) {
		t.Error("stale publication leaked its document into the checked-out worktree")
	}
	_ = repo
}

func TestPublishDirtyCanonicalWorktreeBlocks(t *testing.T) {
	root, pub, _ := newPubRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	sha, _, _, err := pub.Prepare(ctx, "cs-dirty", "op-dirty", base, []v1.RecordChange{
		{Path: "factory/decisions/D-dirty.md", Content: "# Dirty\n"},
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}

	testutil.WriteFile(t, root, "uncommitted.txt", "work in progress\n")

	_, _, err = pub.Publish(ctx, "cs-dirty", sha, base)
	var de *v1.Error
	if !errors.As(err, &de) || de.Code != v1.CodeConflict {
		t.Fatalf("expected CONFLICT for a dirty canonical worktree, got %v", err)
	}
	if got := testutil.Git(t, root, "rev-parse", "main"); got != base {
		t.Errorf("canonical branch moved despite the dirty worktree: %q != %q", got, base)
	}
	// The uncommitted work survives untouched.
	if testutil.ReadFile(t, filepath.Join(root, "uncommitted.txt")) != "work in progress\n" {
		t.Error("publication touched the uncommitted worktree content")
	}
}

func TestPublishRemoteModePushesProposalBranch(t *testing.T) {
	root, pub, repo := newPubRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)

	// A local bare repository acts as the remote; no network involved.
	remote := t.TempDir()
	testutil.Git(t, remote, "init", "-q", "--bare", "-b", "main", ".")
	testutil.Git(t, root, "remote", "add", "origin", remote)

	sha, _, _, err := pub.Prepare(ctx, "cs-remote", "op-remote", base, []v1.RecordChange{
		{Path: "factory/decisions/D-remote.md", Content: "# Remote\n"},
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	published, pending, err := pub.Publish(ctx, "cs-remote", sha, base)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if !pending || published != "" {
		t.Errorf("remote mode must stay pending: published=%q pending=%v", published, pending)
	}
	// The canonical branch is untouched; the proposal branch reached the remote.
	if got := testutil.Git(t, root, "rev-parse", "main"); got != base {
		t.Errorf("canonical branch moved in remote mode: %q", got)
	}
	lsRemote := testutil.Git(t, root, "ls-remote", remote, "refs/heads/factory-proposal/cs-remote")
	if !strings.Contains(lsRemote, sha) {
		t.Errorf("proposal branch was not pushed: %q", lsRemote)
	}
	_ = repo
}

func TestCanonicalCommitForFindsOperation(t *testing.T) {
	root, pub, _ := newPubRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	sha, _, _, err := pub.Prepare(ctx, "cs-ack", "op-ack-42", base, []v1.RecordChange{
		{Path: "factory/decisions/D-ack.md", Content: "# Ack\n"},
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if _, found, err := pub.CanonicalCommitFor(ctx, "op-ack-42"); err != nil || found {
		t.Errorf("operation must not be on canonical before publish: found=%v err=%v", found, err)
	}
	if _, _, err := pub.Publish(ctx, "cs-ack", sha, base); err != nil {
		t.Fatalf("publish: %v", err)
	}
	commit, found, err := pub.CanonicalCommitFor(ctx, "op-ack-42")
	if err != nil || !found {
		t.Fatalf("canonical commit not found after publish: found=%v err=%v", found, err)
	}
	if commit != sha {
		t.Errorf("found commit %q, want %q", commit, sha)
	}
}

func TestDropProposalReleasesWorktreeAndRef(t *testing.T) {
	root, pub, repo := newPubRepo(t)
	ctx := context.Background()
	base := testutil.HeadSHA(t, root)
	if _, _, _, err := pub.Prepare(ctx, "cs-drop", "op-drop", base, []v1.RecordChange{
		{Path: "factory/decisions/D-drop.md", Content: "# Drop\n"},
	}); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	dir := pub.WorktreeDir("cs-drop")
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("publication worktree missing: %v", err)
	}
	if err := pub.DropProposal(ctx, "cs-drop"); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("worktree survived the drop: %v", err)
	}
	if repo.RefExists(ctx, publication.ProposalRefFor("cs-drop")) {
		t.Error("proposal ref survived the drop")
	}
	// Dropping twice is not an error.
	if err := pub.DropProposal(ctx, "cs-drop"); err != nil {
		t.Errorf("second drop: %v", err)
	}
}

// snapshotDigest reads a file at HEAD and returns its sha256 digest.
func snapshotDigest(t *testing.T, repo *gitstore.Repo, path string) string {
	t.Helper()
	data, err := repo.ShowFile(context.Background(), "HEAD", path)
	if err != nil {
		t.Fatalf("show %s: %v", path, err)
	}
	return publication.Digest(string(data))
}
