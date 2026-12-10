# Phase 5 gate transcript — Project and feature lines

Date: 2026-12-10T20:42:02Z

Scope committed: workflow semantic validation in the foreman kernel
(`internal/foreman/stepchecks.go`), the submission preflight
(`submitPreflight` in `internal/foreman/foreman.go`), context assembly
(`contracts/v1/context.go`, `internal/foreman/context.go`, new `get_context`
MCP tool), canonical reachability helper (`gitstore.Repo.IsAncestor`),
post-acknowledgment run-file cleanup (`cleanupRunDirIfIdle`, wired into
`AckWrite`), receipt-race retry hardening, and the Phase 5 gate tests
(`integration/phase5_test.go`).

## Gate checks — baseline completion
- a complete baseline (brief, both architecture documents, a component and
  three seeds, every architecture reference resolving) completes the
  `publish-baseline` step and the run
- removing each required document in turn fails completion with NOT_FOUND:
  brief, overview, interfaces, components, seeds
- an architecture document referencing a component that does not exist
  (`C-ghost`) fails completion with the unresolved reference named

## Gate checks — feature line
- a seeded three-feature project builds F-alpha end to end through the tool
  surface: define (readiness against the published fully-specified revision),
  plan (checkpointed plan file covering both acceptance criteria, pinned to
  the canonical commit), implement (checkpointed working SHA), verify
  (criterion evidence at the integrated commit), close
- the closeout publishes the delivery record and the feature's status update
  in one change set (`propose_change` + `confirm_publication`), then submits
  against the recorded operation; the run completes and the feature vanishes
  from the `unimplemented` list while the other two seeds remain
- F-beta reaches verify on a feature branch that was never merged: its
  closeout is refused with INVALID_REQUEST ("not on the canonical branch;
  integrate before closing"), the run stays active at `close`, and F-beta
  remains on the `unimplemented` list

## Semantic checks design
- the kernel still validates required output keys; `stepchecks.go` adds what
  the workflows mean:
  - define: the feature must be fully-specified or revised at the canonical
    branch, at the claimed revision, with criterion IDs in the spec body
  - plan: the plan file registered with a checkpoint must exist and mention
    every acceptance criterion; the canonical commit must resolve
  - implement: the checkpointed working SHA must match the claimed SHA
  - verify: every acceptance criterion needs a recorded outcome (pass/fail/
    manual) and the verified commit must resolve
  - close: the pinned spec revision must still be current,
    implemented_revision must equal it, the verify step's verified commit
    must be reachable from the canonical branch (resolved by ref, never by
    the calling worktree's HEAD), and the delivery publication must be
    recorded under the claimed operation with the delivery path
  - publish-baseline: the claimed canonical commit must be the canonical
    head, all required documents must exist, and every catalog reference
    (`C-`, `I-`, `D-`, `S-`, `E-`, `A-`, `CH-`, `F-` tokens) in the
    architecture documents must resolve
- all checks run in a read-only preflight before the submission
  transaction: generation fence, required outputs, then workflow semantics.
  The checks read the catalog, Git objects and run files, never inside the
  SQLite transaction. When a request receipt already exists the preflight
  stands aside so `mutate` replays the cached result.
- blocker submissions carry no meaningful outputs and skip the semantic
  checks (required outputs still apply).

## Context design
- `get_context` assembles features with their reference lists, the grouped
  durable artifacts (architecture, components, standards, decisions,
  changes) with content digests, run-pinned spec revisions, the unresolved
  impact classification count and candidate features with match reasons
- the feature scope narrows from explicit IDs to the run's features to the
  whole catalog; canonical snapshots stay cached by commit SHA

## Defects found and fixed during the phase
1. The close check initially tested reachability against `HEAD` of the
   calling worktree. A run launched in a feature worktree would have
   considered its own unmerged branch as canonical. Reachability is now
   judged against the configured canonical branch resolved by ref.
2. `cleanupRunDir` skipped cleanup while a publication was pending, but
   nothing re-ran it after the acknowledgment, so a completed run's
   temporary files could outlive the run forever. `AckWrite` now cleans the
   run directory once the run is finished and no pending write remains.
3. The concurrent-start gate flaked once under package-parallel load: the
   loser of a receipt race retried only three times with no backoff and could
   surface the race as a hard error. The retry loop now backs off up to eight
   times (bounded, milliseconds); the gate ran clean repeatedly afterwards.

## Unit tests
```
=== RUN   TestSubmitResultValidatesOutputsAndAdvances
--- PASS: TestSubmitResultValidatesOutputsAndAdvances (0.15s)
=== RUN   TestBlockerPausesAndResumes
--- PASS: TestBlockerPausesAndResumes (0.11s)
=== RUN   TestRunCompletesReleasesClaimsAndCleans
--- PASS: TestRunCompletesReleasesClaimsAndCleans (0.23s)
=== RUN   TestGetContextAssemblesRunContext
--- PASS: TestGetContextAssemblesRunContext (0.16s)
PASS
ok  	github.com/cfagiani/personal-software-factory/internal/foreman	0.786s
```

`TestRunCompletesReleasesClaimsAndCleans` now drives the full line with real
Git state: a specified feature, a checkpointed plan covering AC-1, a real
code commit as the checkpointed working SHA, criterion evidence at that
commit, a recorded delivery publication, run completion, the run directory
surviving while the delivery is pending and vanishing after its
acknowledgment.

## Phase gates over real processes
The gate tests launch `factory-mcp` subprocesses over stdio; the feature
line gate runs F-beta's server from a second linked worktree.

```
=== RUN   TestPhase5Gate_BaselineCompletion
=== RUN   TestPhase5Gate_BaselineCompletion/complete_baseline
=== RUN   TestPhase5Gate_BaselineCompletion/brief_removed
=== RUN   TestPhase5Gate_BaselineCompletion/overview_removed
=== RUN   TestPhase5Gate_BaselineCompletion/interfaces_removed
=== RUN   TestPhase5Gate_BaselineCompletion/components_removed
=== RUN   TestPhase5Gate_BaselineCompletion/seeds_removed
=== RUN   TestPhase5Gate_BaselineCompletion/unresolved_reference
--- PASS: TestPhase5Gate_BaselineCompletion (1.70s)
=== RUN   TestPhase5Gate_FeatureLine
--- PASS: TestPhase5Gate_FeatureLine (0.60s)
PASS
ok  	github.com/cfagiani/personal-software-factory/integration	2.463s
```

`go vet ./...` clean, `gofmt -l .` empty. Full suite: all packages pass.