# Phase 6 gate transcript — Revision line

Date: 2026-12-10T21:21:12Z

Scope committed: multi-feature ownership (`contracts/v1/runs.go`
ClaimFeatures contracts, `internal/foreman/ownership.go`, new `claim_features`
MCP tool in `internal/mcp/server.go`), the feature-revision semantic checks
(`internal/foreman/stepchecks.go`: baseline capture, root revision, impact
search, dispositions, closure, ownership, batched spec publication,
coordinated plan and the revision closeout), the blocker-submission output
relaxation in the kernel (`mutate` and `submitPreflight`), and the release
scenario gate (`integration/phase6_test.go`).

## Revision semantic checks
- select-baseline: the root must exist and not be a draft (draft elaboration
  routes to the definition line); the claimed baseline and implemented
  revisions must match the canonical branch; an implemented root must cite
  delivery evidence that resolves in the catalog
- revise-root-spec: the revised root must increment the canonical
  spec_revision by exactly one (STALE_SPEC otherwise, "rebaseline if the
  canonical moved") and show a non-empty behavioral diff
- impact-search: candidates_examined must be non-empty and every examined ID
  must exist in the canonical catalog
- disposition: every record is validated; no_impact and blocked require a
  reason tied to the behavior under review; unknown classifications are
  rejected
- impact-closure: the queue must be empty, every register candidate carries
  a disposition (CountUnresolvedImpact == 0) and no candidate remains
  blocked (BLOCKED_BY_RUN names the candidate)
- resolve-ownership: the affected set (root plus the latest
  spec_change_required/implementation_only dispositions) must each be
  claimed by this run; a live claim of another run blocks with
  BLOCKED_BY_RUN and names the owner; transfers must be a subset of the
  collected claims
- publish-specs: the recorded ledger entry must exist and carry every
  revised feature document; the root must publish together with the
  dependents; each revised feature must already list as `revised` on the
  canonical branch (PUBLICATION_PENDING otherwise) and every non-root
  revision must be dispositioned needs-spec-change
- coordinated-plan: affected features must stay inside the accepted change
  set, the checkpointed plan file (refactored `planFileRef` now also returns
  the digest) must exist, `plan_digest` must match the registered digest and
  the plan body must cover every affected feature ID and acceptance
  criterion
- implement: reuses the feature-line check (checkpointed working SHA)
- verify-closeout: verified and integrated commits must resolve, the
  integration commit must be reachable from the canonical branch (never the
  calling worktree's HEAD), the delivery record must come from the run's
  ledger entry (canonical or its proposal commit), its verified commit must
  equal the integrated SHA, and each delivered feature may only advance
  when its delivered spec_revision still matches the canonical one —
  stale evidence fails with STALE_SPEC ("a newer specification was
  accepted") and can never mark a feature implemented; the delivery must
  carry every revised feature and its status update

## Ownership design (claim_features)
- one atomic collection of a run's affected claims: every claim is inspected
  first, so a live claim of another run blocks the whole collection with
  BLOCKED_BY_RUN reporting all blockers at once, and nothing is taken while
  blocked
- `transfer` explicitly takes the listed claims (generation+1 fencing); the
  original run keeps its history, branch and SHA; the claim worktree follows
  the collecting run
- features must exist on the canonical branch (NOT_FOUND otherwise) and the
  run must be active; the whole operation is idempotent through the receipt
  store (replay returns the cached result with `request_reused`)

## Kernel change
Blocker submissions now skip the required-output validation in both the
preflight and `mutate`. The Phase 5 rule ("required outputs still apply")
forced placeholder outputs on paused runs; the revision line pauses on steps
where no meaningful output exists yet (ownership blocked before any claim
was collected). Completing submissions are unchanged.

## Release scenario gate
`TestPhase6Gate_RevisionRelease` seeds A, B, C, D implemented plus E draft,
with A depending on C, C on B and B on A (the A–C cycle), D sharing
component C-core with A, and delivery evidence CH-a for the implemented
root. The revision run works from a linked worktree while the canonical
checkout stays clean for publications. Checked at each checkpoint:
- impact discovery from the root returns exactly {A, B, C, D} — C found
  transitively through B, D through the shared component, E excluded; the
  cycle terminates because revisiting unchanged content re-keys the register
  by (feature, digest) and reopens nothing
- dispositions recorded for all four candidates (A/B/C needs-spec-change,
  D no_impact with a reason); closure requires the empty queue and zero
  unresolved candidates
- claiming [A, B, C] while B is held by another active run fails with
  BLOCKED_BY_RUN and takes nothing; the run pauses with an ownership
  blocker; after the owner's explicit confirmation the collection retried
  with `transfer: [B]` moves the claim (generation 2) and the original run
  stays active with its history
- the three revised specs publish together; `list_features` with the
  unimplemented preset returns exactly A, B, C and E, with A revised at
  revision 2
- the coordinated plan covers every affected feature and criterion, pinned
  to the checkpointed digest
- C fails verification: the run pauses, all three revised specs remain on
  the unimplemented list; a fresh server process (agent restart) resumes
  the paused run from state alone
- after the repair, the closeout publishes the delivery record and all
  status updates in one change set; the run completes, the unimplemented
  list returns only E, and the acknowledgment removes the run directory
  (the spec publication was acknowledged earlier, so the ledger owed only
  the closeout)
- second revision cycle with a concurrent accepted edit: a new run
  revises A to 3 (B follows, C and D dispositioned no_impact), publishes
  the specs and implements; before its closeout the owner commits a further
  accepted edit to B (revision 4) directly on canonical; the proposed
  closeout carrying B at revision 3 is refused with STALE_SPEC naming the
  newer specification, the run stays active at verify-closeout, and both
  A and B remain on the unimplemented list (B revised at 4)

## Unit tests
```
=== RUN   TestClaimFeaturesBlocksAndTransfers
--- PASS: TestClaimFeaturesBlocksAndTransfers (0.15s)
PASS
ok  	github.com/cfagiani/personal-software-factory/internal/foreman	0.288s
```
The unit test covers the blocked collection (atomicity: the unclaimed
feature is left alone), the explicit transfer with generation fencing, the
original run keeping its history, receipt replay and unknown-feature
NOT_FOUND.

## Phase gates over real processes
The gate launches `factory-mcp` subprocesses over stdio: one from the
canonical checkout and one from the revision worktree, plus a restart to
prove state-only resumption.

```
=== RUN   TestPhase6Gate_RevisionRelease
--- PASS: TestPhase6Gate_RevisionRelease (1.82s)
PASS
ok  	github.com/cfagiani/personal-software-factory/integration	1.993s
```

`go vet ./...` clean, `gofmt -l .` empty. Full suite: all packages pass.