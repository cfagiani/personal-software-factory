package integration

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/cfagiani/personal-software-factory/internal/testutil"
)

// --- project repository fixtures --------------------------------------------

const projectYAML = `schema_version: 1
project_id: 3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d
canonical_branch: main
`

// seedProject writes factory/project.yaml and commits it on main.
func seedProject(t *testing.T, root string) {
	t.Helper()
	testutil.WriteFile(t, root, "factory/project.yaml", projectYAML)
	testutil.CommitAll(t, root, "configure factory project")
}

// newProjectRepo builds a configured repository without any catalog content.
func newProjectRepo(t *testing.T) string {
	t.Helper()
	root := testutil.NewRepo(t)
	seedProject(t, root)
	return root
}

// --- catalog fixture tree ----------------------------------------------------

// seedCatalogRepo creates a repository with the full good fixture tree and
// returns its root.
func seedCatalogRepo(t *testing.T) string {
	t.Helper()
	root := testutil.NewRepo(t)
	copyTree(t, filepath.Join(catalogTestdata(t), "good", "factory"), filepath.Join(root, "factory"))
	testutil.WriteFile(t, root, "factory/project.yaml", projectYAML)
	testutil.CommitAll(t, root, "seed catalog")
	return root
}

func catalogTestdata(t *testing.T) string {
	t.Helper()
	root := testutil.RepoRoot(t)
	return filepath.Join(root, "internal", "catalog", "testdata")
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(src, path)
		if relErr != nil {
			return relErr
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copy tree: %v", err)
	}
}

// fileDigest returns the sha256 hex digest of a file on disk.
func fileDigest(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// --- notes service baseline fixtures ------------------------------------------
//
// The baseline documents of a small notes service. The project-definition and
// revision scenarios build on them.

const coreBrief = `---
schema_version: 1
id: B-core-brief
title: Notes service product brief
lifecycle: accepted
revision: 1
---

## Goals

A small notes service that workspace owners use to keep track of tasks.

## Users

Workspace owners create notes and read them back.

## Scope and constraints

- Notes live on the core component C-core.
- Saving goes through the user interface contract I-core.
`

func coreOverview(ghost bool) string {
	over := `---
schema_version: 1
id: A-core-overview
title: Notes service architecture overview
lifecycle: accepted
revision: 1
---

## System boundary

The notes service accepts note updates from workspace owners and serves
them back.

## External actors

Workspace owners interact through the user interface contract I-core.

## Runtime units

C-core stores and serves notes.

## Data ownership

C-core owns note state end to end.

## End-to-end use case

An owner saves a note through I-core and reads it back from C-core.
`
	if ghost {
		over += "\nThe analytics component C-ghost aggregates usage statistics.\n"
	}
	return over
}

const coreInterfaces = `---
schema_version: 1
id: A-core-interfaces
title: Notes service interface contracts
lifecycle: accepted
revision: 1
---

## I-core

- Producer: C-core
- Consumer: workspace owners
- Contract: SaveNote(text) stores a note and returns its identifier.
- Failure behavior: an empty note is rejected with an error.
- Data owner: C-core.
`

const coreComponent = `---
schema_version: 1
id: C-core
title: Core component
lifecycle: accepted
revision: 1
interfaces: [I-core]
---

Stores and serves notes.

- Path globs: cmd/notes/**, internal/notes/**
- Dependencies: none
`

func seedFile(id, title string) string {
	return fmt.Sprintf(`---
schema_version: 1
id: %s
title: %s
status: draft
spec_revision: 1
---

## Outcome

%s delivers its outcome to workspace owners.
`, id, title, id)
}

// baselineOpts selects which baseline documents a project starts with; each
// omission must make the baseline completion check fail.
type baselineOpts struct {
	omitBrief      bool
	omitOverview   bool
	omitInterfaces bool
	omitComponent  bool
	omitSeeds      bool
	ghostRef       bool
}

// writeBaseline commits the baseline documents of the notes service onto the
// canonical branch.
func writeBaseline(t *testing.T, root string, opts baselineOpts) {
	t.Helper()
	if !opts.omitBrief {
		testutil.WriteFile(t, root, "factory/brief.md", coreBrief)
	}
	if !opts.omitOverview {
		testutil.WriteFile(t, root, "factory/architecture/overview.md", coreOverview(opts.ghostRef))
	}
	if !opts.omitInterfaces {
		testutil.WriteFile(t, root, "factory/architecture/interfaces.md", coreInterfaces)
	}
	if !opts.omitComponent {
		testutil.WriteFile(t, root, "factory/components/C-core.md", coreComponent)
	}
	if !opts.omitSeeds {
		testutil.WriteFile(t, root, "factory/features/F-alpha.md", seedFile("F-alpha", "Alpha notes"))
		testutil.WriteFile(t, root, "factory/features/F-beta.md", seedFile("F-beta", "Beta notes"))
		testutil.WriteFile(t, root, "factory/features/F-gamma.md", seedFile("F-gamma", "Gamma notes"))
	}
	testutil.CommitAll(t, root, "publish baseline documents")
}
