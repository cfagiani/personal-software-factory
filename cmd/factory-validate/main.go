// Command factory-validate checks hand-edited catalog documents.
//
// It compares the merge-base (or an explicit base ref) with a proposed
// tree — a Git ref or the working tree — and fails when a substantive
// document edit kept its revision and status, when a feature status
// transition violates the feature state machine, or when an implemented
// feature lacks matching delivery evidence on the canonical branch.
//
// The exit code is 1 when any violation is found and 2 when validation
// cannot run, which makes it suitable as a mandatory GitHub Actions check
// on a protected canonical branch. An agent instruction file alone cannot
// enforce the document contract; this entry point does.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/cfagiani/personal-software-factory/internal/gitstore"
	"github.com/cfagiani/personal-software-factory/internal/validate"
)

func main() {
	var (
		repoDir   = flag.String("repo", ".", "repository to validate")
		baseRef   = flag.String("base", "", "base ref (default: merge-base of proposed and canonical)")
		proposed  = flag.String("proposed", "HEAD", "proposed tree: a Git ref or 'worktree'")
		canonical = flag.String("canonical", "", "canonical ref for delivery evidence (default: project config)")
	)
	flag.Parse()

	ctx := context.Background()
	if err := run(ctx, *repoDir, *baseRef, *proposed, *canonical); err != nil {
		fmt.Fprintf(os.Stderr, "factory-validate: %v\n", err)
		os.Exit(2)
	}
}

func run(ctx context.Context, repoDir, baseRef, proposedSpec, canonicalRef string) error {
	repo, err := gitstore.Discover(ctx, repoDir)
	if err != nil {
		return err
	}

	result, err := validate.Compare(ctx, repo, validate.Options{
		BaseRef:   baseRef,
		Proposed:  proposedSpec,
		Canonical: canonicalRef,
	})
	if err != nil {
		return err
	}

	fmt.Printf("factory-validate: base=%s proposed=%s (%s)\n",
		validate.ShortSHA(result.BaseCommit), validate.ShortSHA(result.ProposedCommit), proposedSpec)
	if len(result.Violations) == 0 {
		fmt.Println("factory-validate: no violations found")
		return nil
	}
	for _, v := range result.Violations {
		fmt.Printf("VIOLATION %s: %s\n", v.Path, v.Message)
	}
	fmt.Printf("factory-validate: %d violation(s)\n", len(result.Violations))
	os.Exit(1)
	return nil
}
