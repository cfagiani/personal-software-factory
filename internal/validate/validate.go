// Package validate implements the direct-edit catalog validation used by
// the factory-validate entry point and by GitHub Actions. It compares a
// base tree with a proposed tree and reports violations of the document
// contract: substantive edits without revision bumps, illegal status
// transitions, deleted accepted documents and implemented features
// without integrated delivery evidence.
package validate

import (
	"context"
	"fmt"
	"strings"

	v1 "github.com/cfagiani/personal-software-factory/contracts/v1"
	"github.com/cfagiani/personal-software-factory/internal/catalog"
	"github.com/cfagiani/personal-software-factory/internal/gitstore"
)

// Violation is one contract breach found in the proposed tree.
type Violation struct {
	Path    string
	Message string
}

// Options parameterize a validation run.
type Options struct {
	// BaseRef is the comparison base. Empty selects the merge-base of the
	// proposed tree and the canonical ref (falling back to canonical).
	BaseRef string
	// Proposed is a Git ref or the special value "worktree".
	Proposed string
	// Canonical is the ref delivery evidence must be reachable from.
	// Empty falls back to the project configuration's canonical branch.
	Canonical string
}

// Result is the outcome of one validation run.
type Result struct {
	BaseCommit     string
	ProposedCommit string
	Violations     []Violation
}

// Compare validates the proposed tree against the base tree.
func Compare(ctx context.Context, repo *gitstore.Repo, opts Options) (*Result, error) {
	cfg, _, cfgErr := repo.LoadProjectConfig(ctx)
	canonicalRef := opts.Canonical
	if canonicalRef == "" {
		if cfgErr == nil && cfg != nil {
			canonicalRef = cfg.CanonicalBranch
		} else {
			canonicalRef = "main"
		}
	}
	proposedSpec := opts.Proposed
	if proposedSpec == "" {
		proposedSpec = "HEAD"
	}

	var proposedFiles map[string][]byte
	var proposedCommit string
	var err error
	if proposedSpec == "worktree" {
		proposedFiles, proposedCommit, err = repo.WalkFactory(ctx)
		if err != nil {
			return nil, err
		}
	} else {
		snap, serr := repo.Snapshot(ctx, proposedSpec)
		if serr != nil {
			return nil, fmt.Errorf("resolve proposed tree %q: %w", proposedSpec, serr)
		}
		proposedFiles, proposedCommit = snap.Files, snap.Commit
	}

	baseRef := opts.BaseRef
	if baseRef == "" {
		if proposedSpec != "worktree" {
			if mb, mbErr := repo.GitOutput(ctx, "merge-base", proposedSpec, canonicalRef); mbErr == nil && mb != "" {
				baseRef = mb
			}
		}
		if baseRef == "" {
			baseRef = canonicalRef
		}
	}
	baseSnap, err := repo.Snapshot(ctx, baseRef)
	if err != nil {
		return nil, fmt.Errorf("resolve base tree %q: %w", baseRef, err)
	}

	baseTree := catalog.ParseFiles(baseSnap.Files, baseSnap.Commit, baseRef, v1.ViewCanonical)
	propTree := catalog.ParseFiles(proposedFiles, proposedCommit, proposedSpec, v1.ViewCanonical)

	result := &Result{BaseCommit: baseSnap.Commit, ProposedCommit: proposedCommit}

	// Malformed documents in the proposed tree.
	for _, e := range propTree.Errors {
		result.Violations = append(result.Violations, Violation{Path: e.Path, Message: e.Message})
	}

	// Feature documents.
	for _, rec := range propTree.Features {
		baseRec := baseTree.FeatureByID(rec.ID)
		if baseRec == nil {
			continue // new or previously invalid document; parse check above applies
		}
		if !catalog.AllowedFeatureTransition(baseRec.Status, rec.Status) {
			result.Violations = append(result.Violations, Violation{Path: rec.Path,
				Message: fmt.Sprintf("status transition %s → %s is not permitted for feature %s",
					baseRec.Status, rec.Status, rec.ID)})
		}
		if BodyChanged(baseRec.Body, rec.Body) {
			editorial := rec.ChangeType == v1.ChangeEditorial && strings.TrimSpace(rec.ChangeRationale) != ""
			if !editorial && rec.SpecRevision == baseRec.SpecRevision && rec.Status == baseRec.Status {
				result.Violations = append(result.Violations, Violation{Path: rec.Path,
					Message: fmt.Sprintf("substantive body edit of %s kept spec_revision %d and status %s; bump spec_revision or record change_type: editorial with a rationale",
						rec.ID, rec.SpecRevision, rec.Status)})
			}
			if !editorial && rec.Status == v1.FeatureRevised && rec.SpecRevision == baseRec.SpecRevision {
				result.Violations = append(result.Violations, Violation{Path: rec.Path,
					Message: fmt.Sprintf("feature %s moved to revised without incrementing spec_revision", rec.ID)})
			}
		}
	}

	// Artifact documents.
	for _, rec := range propTree.Artifacts {
		baseRec := baseTree.ArtifactByID(rec.ID)
		if baseRec == nil {
			continue
		}
		if BodyChanged(baseRec.Body, rec.Body) {
			editorial := rec.ChangeType == v1.ChangeEditorial && strings.TrimSpace(rec.ChangeRationale) != ""
			if !editorial && rec.Revision == baseRec.Revision && rec.Lifecycle == baseRec.Lifecycle {
				result.Violations = append(result.Violations, Violation{Path: rec.Path,
					Message: fmt.Sprintf("substantive body edit of %s kept revision %d and lifecycle %s; bump revision or record change_type: editorial with a rationale",
						rec.ID, rec.Revision, rec.Lifecycle)})
			}
		}
	}

	// Deleted accepted documents must be superseded, not removed.
	for _, rec := range baseTree.Features {
		if propTree.FeatureByID(rec.ID) == nil && rec.Status != v1.FeatureDraft {
			result.Violations = append(result.Violations, Violation{Path: rec.Path,
				Message: fmt.Sprintf("feature %s (%s) was deleted; supersede it instead of removing the document", rec.ID, rec.Status)})
		}
	}
	for _, rec := range baseTree.Artifacts {
		if propTree.ArtifactByID(rec.ID) == nil && rec.Lifecycle == v1.LifecycleAccepted {
			result.Violations = append(result.Violations, Violation{Path: rec.Path,
				Message: fmt.Sprintf("accepted document %s was deleted; supersede it instead of removing the file", rec.ID)})
		}
	}

	// Implemented features need delivery evidence integrated on canonical.
	result.Violations = append(result.Violations, checkDeliveryEvidence(ctx, repo, propTree, canonicalRef)...)
	return result, nil
}

// checkDeliveryEvidence verifies that every implemented feature in the
// proposed tree is covered by a delivery record whose verified commit is
// reachable from the canonical branch.
func checkDeliveryEvidence(ctx context.Context, repo *gitstore.Repo, tree *catalog.CatalogSnapshot, canonicalRef string) []Violation {
	var violations []Violation
	canonicalSHA, cerr := repo.ResolveCommit(ctx, canonicalRef)
	canonicalOK := cerr == nil

	for _, rec := range tree.Features {
		if rec.Status != v1.FeatureImplemented {
			continue
		}
		var delivery *v1.DeliveryRecord
		for _, d := range tree.Deliveries {
			for _, f := range d.Features {
				if f.FeatureID == rec.ID && f.ImplementedRevision == rec.SpecRevision {
					delivery = d
					break
				}
			}
			if delivery != nil {
				break
			}
		}
		if delivery == nil {
			violations = append(violations, Violation{Path: rec.Path,
				Message: fmt.Sprintf("feature %s is implemented but no delivery record covers revision %d",
					rec.ID, rec.SpecRevision)})
			continue
		}
		if delivery.VerifiedCommit == "" {
			violations = append(violations, Violation{Path: delivery.Path,
				Message: fmt.Sprintf("delivery %s has no verified_commit", delivery.ChangeID)})
			continue
		}
		if !repo.RefExists(ctx, delivery.VerifiedCommit) {
			violations = append(violations, Violation{Path: delivery.Path,
				Message: fmt.Sprintf("delivery %s references unknown commit %s", delivery.ChangeID, delivery.VerifiedCommit)})
			continue
		}
		if canonicalOK {
			if _, err := repo.GitOutput(ctx, "merge-base", "--is-ancestor", delivery.VerifiedCommit, canonicalSHA); err != nil {
				violations = append(violations, Violation{Path: delivery.Path,
					Message: fmt.Sprintf("delivery %s: verified commit %s is not reachable from canonical %s",
						delivery.ChangeID, shortSHA(delivery.VerifiedCommit), canonicalRef)})
			}
		}
	}
	return violations
}

// BodyChanged compares document bodies ignoring pure whitespace and layout.
func BodyChanged(a, b string) bool {
	return normalizeBody(a) != normalizeBody(b)
}

func normalizeBody(s string) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, strings.TrimRight(l, " \t"))
	}
	s = strings.Join(out, "\n")
	for strings.Contains(s, "\n\n\n") {
		s = strings.ReplaceAll(s, "\n\n\n", "\n\n")
	}
	return strings.TrimSpace(s)
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// ShortSHA exposes the display shortening of a commit SHA.
func ShortSHA(sha string) string { return shortSHA(sha) }
