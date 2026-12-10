# Phase 4 gate transcript — Publication and impact

Date: 2026-12-10T21:48:00Z

Scope committed: docs-only change-set publication with compare-and-swap
(`internal/publication`, `internal/gitstore` publication helpers), graph and
lexical impact discovery (`internal/impact`), impact register, manifest
refresh and disposition recording (`internal/foreman/publication.go`,
`internal/runstore` additions), four new MCP tools (`analyze_impact`,
`record_impact_disposition`, `propose_change`, `confirm_publication`),
contracts in `contracts/v1/impact.go` and `contracts/v1/publication.go`.

## Gate checks
- a decision published from worktree A is detected by B's active run through
  `analyze_impact` before B's verification, without A's feature branch ever
  being merged (A's branch tip unchanged, B's HEAD unchanged, canonical
  carries the decision commit)
- a stale publication fails safely: canonical moved after proposal →
  STALE_SPEC, nothing applied, no document leaked into the worktree;
  recovery by re-proposing against the new base publishes cleanly
- replaying a confirmation after a lost acknowledgment recognizes the
  accepted Git commit (Reconciled, no second publication); the following
  `ack_write` completes and releases the proposal ref and worktree

## Publication design
- proposals are committed in a dedicated publication worktree under
  `<common>/factory/publication/<change-set-id>` (detached at the expected
  base) and kept reachable through `refs/factory/proposal/<change-set-id>`
  until acknowledged; the commit message carries the operation ID so the
  canonical history can be reconciled later
- docs-only contract enforced at validation: unique paths under `factory/`,
  `.md`/`.json` only, `factory/project.yaml` rejected, digests must be
  sha256 hex
- compare-and-swap at two levels: per record (`expected_digest` must match
  the current canonical content; empty digest means create-only) and for the
  whole change set (`expected_base_sha` at propose, canonical head re-checked
  at confirm)
- publish: fast-forward merge in the checked-out canonical worktree when it
  is clean (dirty worktree → CONFLICT, left untouched), compare-and-swap
  `git update-ref` when the branch is unoccupied; a repository with a remote
  pushes the proposal branch and returns pending
- `Prepare` is idempotent per change set: replaying identical content reuses
  the proposal commit; different content under the same change set →
  CONFLICT. All Git work happens outside SQLite transactions.
- commit identity is resolved from the repository's git config; a missing
  identity fails with INVALID_REQUEST and actionable guidance.

## Impact design
- discovery seeds: root features, shared components/interfaces/decisions,
  `depends_on` in both directions, artifact `features` expansion (one level,
  cycles terminate), plus lexical token matching (stopword-filtered, ≥4
  chars) over titles and bodies of documents changed since the accepted-since
  commit
- strongest evidence wins (root > graph > lexical); every candidate carries
  a human-readable reason
- register entries are keyed (run, feature, content digest): re-visiting a
  feature under unchanged content keeps its disposition; a proposed new
  digest opens a fresh unresolved entry
- dispositions require a reason and are appended to the run's history; the
  four kinds are spec_change_required, implementation_only, no_impact,
  blocked
- `analyze_impact` also refreshes the run manifest against current canonical
  content (StartRun now pins content digests at start) and reports the
  observed drift; without a run ID discovery stays stateless

## Unit tests
```
=== RUN   TestGraphDiscoverySharesInterfaceAndDecision
--- PASS: TestGraphDiscoverySharesInterfaceAndDecision (0.00s)
=== RUN   TestComponentSeedFindsUsers
--- PASS: TestComponentSeedFindsUsers (0.00s)
=== RUN   TestLexicalDiscovery
--- PASS: TestLexicalDiscovery (0.00s)
=== RUN   TestStrongestEvidenceWins
--- PASS: TestStrongestEvidenceWins (0.00s)
=== RUN   TestUnknownSeedsAreIgnored
--- PASS: TestUnknownSeedsAreIgnored (0.00s)
=== RUN   TestDigestMatchesFileContent
--- PASS: TestDigestMatchesFileContent (0.00s)
=== RUN   TestCycleTerminates
--- PASS: TestCycleTerminates (0.00s)
PASS
ok  	github.com/cfagiani/personal-software-factory/internal/impact	0.102s
=== RUN   TestPrepareCreatesProposalCommit
--- PASS: TestPrepareCreatesProposalCommit (0.16s)
=== RUN   TestPrepareReplayIsIdempotent
--- PASS: TestPrepareReplayIsIdempotent (0.15s)
=== RUN   TestPrepareDifferentContentConflicts
--- PASS: TestPrepareDifferentContentConflicts (0.14s)
=== RUN   TestValidateRecordsRejectsNonDocs
--- PASS: TestValidateRecordsRejectsNonDocs (0.00s)
=== RUN   TestPublishFastForwardInCleanWorktree
--- PASS: TestPublishFastForwardInCleanWorktree (0.16s)
=== RUN   TestPublishCompareAndSwapWhenBranchUnoccupied
--- PASS: TestPublishCompareAndSwapWhenBranchUnoccupied (0.16s)
=== RUN   TestPublishStaleFailsSafely
--- PASS: TestPublishStaleFailsSafely (0.16s)
=== RUN   TestPublishDirtyCanonicalWorktreeBlocks
--- PASS: TestPublishDirtyCanonicalWorktreeBlocks (0.15s)
=== RUN   TestPublishRemoteModePushesProposalBranch
--- PASS: TestPublishRemoteModePushesProposalBranch (0.21s)
=== RUN   TestCanonicalCommitForFindsOperation
--- PASS: TestCanonicalCommitForFindsOperation (0.17s)
=== RUN   TestDropProposalReleasesWorktreeAndRef
--- PASS: TestDropProposalReleasesWorktreeAndRef (0.15s)
PASS
ok  	github.com/cfagiani/personal-software-factory/internal/publication	1.688s
=== RUN   TestProposeChangeCreatesAndUpdates
--- PASS: TestProposeChangeCreatesAndUpdates (0.19s)
=== RUN   TestProposeChangeRejectsStaleContent
--- PASS: TestProposeChangeRejectsStaleContent (0.13s)
=== RUN   TestProposeChangeStaleBase
--- PASS: TestProposeChangeStaleBase (0.11s)
=== RUN   TestProposeChangeIdempotentRetry
--- PASS: TestProposeChangeIdempotentRetry (0.18s)
=== RUN   TestProposeChangeOperationConflict
--- PASS: TestProposeChangeOperationConflict (0.18s)
=== RUN   TestConfirmPublicationPublishes
--- PASS: TestConfirmPublicationPublishes (0.24s)
=== RUN   TestConfirmPublicationWrongDigest
--- PASS: TestConfirmPublicationWrongDigest (0.18s)
=== RUN   TestConfirmPublicationStaleCanonical
--- PASS: TestConfirmPublicationStaleCanonical (0.21s)
=== RUN   TestConfirmPublicationLostAckReplay
--- PASS: TestConfirmPublicationLostAckReplay (0.25s)
=== RUN   TestAnalyzeImpactRegistersCandidates
--- PASS: TestAnalyzeImpactRegistersCandidates (0.30s)
=== RUN   TestAnalyzeImpactStateless
--- PASS: TestAnalyzeImpactStateless (0.10s)
=== RUN   TestAnalyzeImpactRefreshesManifest
--- PASS: TestAnalyzeImpactRefreshesManifest (0.18s)
=== RUN   TestRecordImpactDispositionValidation
--- PASS: TestRecordImpactDispositionValidation (0.13s)
PASS
ok  	github.com/cfagiani/personal-software-factory/internal/foreman	2.507s
```

## Phase gates over real processes and worktrees
The three gate tests launch `factory-mcp` subprocesses over stdio from two
linked worktrees; the lost-ack scenario kills a process between confirmation
and acknowledgment.

```
=== RUN   TestPhase4Gate_DecisionDetectedAcrossWorktrees
--- PASS: TestPhase4Gate_DecisionDetectedAcrossWorktrees (0.97s)
=== RUN   TestPhase4Gate_StalePublicationFailsSafely
--- PASS: TestPhase4Gate_StalePublicationFailsSafely (0.37s)
=== RUN   TestPhase4Gate_LostAckReplay
--- PASS: TestPhase4Gate_LostAckReplay (0.32s)
PASS
ok  	github.com/cfagiani/personal-software-factory/integration	1.814s
```

`go vet ./...` clean. Full suite: all packages pass.

## Defects found and fixed during the phase
1. `pending_write.run_id` references the run table; inserting the empty
   string for unlinked proposals violated the foreign key. Empty run IDs are
   now stored as NULL.
2. The operation-ID conflict check ran before the request receipt check, so
   an idempotent retry of a successful proposal conflicted with itself. The
   receipt and ledger checks now share one read-only transaction that runs
   before any Git work, keeping retries cheap and rejected proposals
   artifact-free.
3. `IsCleanWorktree` originally ignored untracked files; publication now
   requires a strictly clean canonical worktree, the conservative reading.
4. The initial graph walk tried to reverse-map reason strings to neighbour
   IDs; it was replaced with direct edge pairs, which is simpler and cannot
   mis-attribute a reason.
