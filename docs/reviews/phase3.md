# Phase 3 gate transcript — Foreman kernel

Date: 2026-12-10T19:35:17Z

Scope committed: workflow definitions (three versioned YAMLs + embed
loader), `contracts/v1/runs.go`, `internal/runstore` (schema v1,
transactions, claims, checkpoints, receipts, pending-write ledger),
`internal/foreman` (start/claim/checkpoint/submit/resolve/find/get,
idempotent receipts, generation fencing, blocker pause/resume), run tools
registered on the MCP server, foreman wired into `cmd/factory-mcp`.

## Gate checks
- concurrent start/retry with the same request ID produces exactly one run
- a different request ID on the same feature is blocked by the running owner
- stale claim generations fail with STALE_CLAIM (claim and submit)
- a server process killed between steps resumes from SQLite without prior
  chat context (find_runs/get_run/claim_step/submit_result continue from
  the checkpoint)
- required outputs validated against the pinned workflow before side effects
- blocker pauses the run; resolving resumes at the same step
- completion releases feature claims and cleans the temporary run directory
- pending-write ledger: ack before Git confirmation fails with
  PUBLICATION_PENDING and keeps the entry pending; after a canonical commit
  carrying the operation ID, ack reconciles with the canonical SHA

## Workflow definitions
- `project-definition@1` (5 steps), `feature-implementation@1` (5 steps),
  `feature-revision@1` (10 steps); embedded with sha256 digests; runs pin
  key, version and digest; unknown keys/versions and duplicate step IDs are
  rejected at parse time.

## Kernel behaviour verified by unit tests
```
=== RUN   TestStartRunPinsRevisionsAndManifest
--- PASS: TestStartRunPinsRevisionsAndManifest (0.11s)
=== RUN   TestStartRunUnknownFeature
--- PASS: TestStartRunUnknownFeature (0.10s)
=== RUN   TestStartRunProjectMismatch
--- PASS: TestStartRunProjectMismatch (0.08s)
=== RUN   TestStartRunIdempotencyAndConflict
--- PASS: TestStartRunIdempotencyAndConflict (0.12s)
=== RUN   TestStartRunBlockedByOtherRun
--- PASS: TestStartRunBlockedByOtherRun (0.12s)
=== RUN   TestClaimStepGenerationFencing
--- PASS: TestClaimStepGenerationFencing (0.10s)
=== RUN   TestSubmitResultValidatesOutputsAndAdvances
--- PASS: TestSubmitResultValidatesOutputsAndAdvances (0.11s)
=== RUN   TestBlockerPausesAndResumes
--- PASS: TestBlockerPausesAndResumes (0.11s)
=== RUN   TestCheckpointStoresStateAndFiles
--- PASS: TestCheckpointStoresStateAndFiles (0.13s)
=== RUN   TestRunCompletesReleasesClaimsAndCleans
--- PASS: TestRunCompletesReleasesClaimsAndCleans (0.14s)
=== RUN   TestPendingWriteLedgerAndAck
--- PASS: TestPendingWriteLedgerAndAck (0.14s)
=== RUN   TestFindRunsFilters
--- PASS: TestFindRunsFilters (0.11s)
PASS
ok  	github.com/cfagiani/personal-software-factory/internal/foreman	1.469s
=== RUN   TestLoadShippedDefinitions
--- PASS: TestLoadShippedDefinitions (0.00s)
=== RUN   TestLoadPinsVersion
--- PASS: TestLoadPinsVersion (0.00s)
=== RUN   TestStepOrderAndLookup
--- PASS: TestStepOrderAndLookup (0.00s)
=== RUN   TestParseRejectsBadDefinitions
--- PASS: TestParseRejectsBadDefinitions (0.00s)
=== RUN   TestShippedInstructionsAreComplete
--- PASS: TestShippedInstructionsAreComplete (0.00s)
PASS
ok  	github.com/cfagiani/personal-software-factory/workflows	0.082s
```

## Phase gates over real processes and worktrees
The three gate tests launch `factory-mcp` subprocesses over stdio. Two
processes in different worktrees race on one feature; a third scenario kills
a process mid-run and resumes from a fresh process.

```
=== RUN   TestPhase3Gate_ConcurrentStartProducesOneRun
--- PASS: TestPhase3Gate_ConcurrentStartProducesOneRun (0.80s)
=== RUN   TestPhase3Gate_StaleClaimFails
--- PASS: TestPhase3Gate_StaleClaimFails (0.12s)
=== RUN   TestPhase3Gate_KillRestartResume
--- PASS: TestPhase3Gate_KillRestartResume (0.16s)
PASS
ok  	github.com/cfagiani/personal-software-factory/integration	1.320s
```

`go vet ./...` clean. Full suite: all packages pass.

## Defects found and fixed during the phase
1. Claims referenced the run row, so claims must be acquired after the run
   insert inside the same transaction (FK ordering).
2. `storeResult` only filled the receipt payload; the caller's output slot
   stayed zero on the fresh path. Results now write through the out pointer.
3. Run-directory cleanup opened a second transaction on the single-connection
   store and self-deadlocked; cleanup moved after the transaction commits.
4. `filepath.Clean("")` returns `"."`, so an empty worktree filter matched
   nothing; the filter now only cleans non-empty values.
5. The start-run idempotency hash included the launching worktree, so a
   retry from another worktree with the same request ID conflicted. The
   worktree is launch context, not request content, and was removed from the
   hash.
6. Concurrent first-creation of the state database from two processes hit
   SQLITE_BUSY; `runstore.Open` now enforces WAL explicitly and retries on
   busy errors with backoff.
