---
name: factory
description: Route feature and project requests through the local software factory — catalog queries, project definition, feature implementation, feature revision, impact analysis and publications. Use when the user asks about a project's features, specifications, revisions, deliveries or what can be built, or wants to start, continue or resume factory work in a repository run by the factory. Not for ordinary coding, debugging or refactoring that does not involve the factory catalog or runs.
---

# Local software factory

The `factory` MCP server turns a Git repository into a software factory:
Markdown documents under `factory/` are the durable catalog, SQLite run state
lives in the Git common directory, and every workflow transition is an
idempotent tool call. All workflow and persistence logic lives in the Go
binary — never edit run state or `factory/` documents by hand and never
bypass the tools with raw Git writes: specs change through runs and
publications, statuses only through verified delivery evidence.

One server instance is registered once per host and serves every
repository: **every factory tool call must carry the `repo` argument — an
absolute path to the worktree you are working in, or any directory inside
it**. Never a relative path, and never the directory the host or the server
happens to start in. Linked worktrees share the run database through the
Git common directory, so a run started in one worktree is visible from
every worktree of the repository.

## Start every session

1. Call `factory_info` with the current worktree's absolute path as `repo`.
   It reports the resolved project, canonical branch, state database,
   worktree root and runs directory. If it says `configured: false`, the
   repository is not a factory project yet: route the user to the project
   definition workflow instead of guessing.
2. Call `get_run`/`find_runs` for this worktree when the user says
   "continue" — an unfinished run outranks any new work.

## Intent routing

| User request | Tool sequence |
|---|---|
| "List all unimplemented features" | `list_features` with preset `unimplemented` on canonical. Group by status; show IDs, titles and spec revisions; include drafts. Report catalog errors distinctly from zero matches. |
| "What can I build now?" | `list_features` with preset `ready`; then `get_context` to mark unmet prerequisites (`depends_on`), ownership conflicts (live claims) and open blockers. |
| "Define this project" | `start_run` workflow `project-definition`, then walk its steps. |
| "Build feature X" | Resolve X unambiguously (`list_features`/`get_record`). A draft routes to definition first. Then `start_run` workflow `feature-implementation` for X. |
| "Revise behavior X to Y" | `start_run` workflow `feature-revision` for the root feature. Present the proposed root diff, impacted specs and blockers for review before coordinated planning. |
| "Continue in this worktree" | `find_runs` filtered by worktree and status active/paused; reconcile pending writes (`list_pending_writes`, `ack_write`); claim the current step and continue. Ask the user to pick by ID when several runs match. |
| "What else did this revision change?" | `get_run` + `get_context`: root feature, dependent revisions, implementation-only repairs, unaffected dispositions, integration SHA, outstanding work. |

## Run mechanics

Every run step follows the same loop:

1. `claim_step` — generation 0 claims afresh; a positive generation renews
   and fails with `STALE_CLAIM` when the claim went stale. Keep the
   returned generation.
2. Do the step's work. Checkpoint recoverable state with `save_checkpoint`
   (plan files must live under the reported runs directory; the server
   pins their digests).
3. `submit_result` with the step's required outputs and the claimed
   generation. The server validates the outputs against the pinned workflow
   definition and the workflow semantics before it advances.
4. A step that cannot finish yet pauses with a blocker instead of working
   around it: submit the same call with a `blocker` (`question`,
   `conflict`, `ownership`, `verification` or `publication`). Later,
   `resolve_blocker` resumes the run with a recorded resolution.

`get_context` assembles the run's features, reference lists, durable
artifacts with digests, pinned revisions, unresolved impact counts and
candidate features with match reasons — use it before planning or
dispositioning instead of re-reading every document.

## Project definition (project-definition@2)

Steps: `interview-brief` → `review-brief` → `interview-architecture` →
`review-architecture` → `write-brief` → `generate-architecture` →
`reconcile-components` → `enumerate-features` → `publish-baseline`.

The interviews are requirements discovery, guided by
`skills/factory/interviews/INTERVIEW_GUIDELINES.md` plus the
`PROJECT_BRIEF.md` / `ARCHITECTURE.md` profiles: read the existing
catalog first, ask only about gaps and changes, classify findings
(confirmed requirement, preference, constraint, assumption,
recommendation, decision, open question, out of scope) and keep the
working discovery material in a Markdown file under the run's directory
(`factory_info` reports it), registering every revision with
`save_checkpoint` (kind `discovery`) so an interrupted interview resumes
from the material. Never write `factory/` documents before approval.

Each `review-*` step is an explicit approval gate: present the
consolidated discovery, pause with a `question` blocker, and advance only
after the owner approves and the blocker is resolved with a recorded
resolution — continuing the conversation is not approval. The server
refuses a review submission without the resolved approval blocker and an
interview submission whose discovery file is not checkpointed.

After approval, `write-brief` and `generate-architecture` translate only
what the owner approved into the catalog documents (update, never
duplicate; assumptions never become requirements). The baseline step
fails until brief, both architecture documents, every referenced
component/interface and the seeds all exist on the canonical branch with
resolvable references. Review with the owner, then publish the baseline
in one docs-only change set and submit — interview approval never
replaces the publication confirmation. When the run completes and its
publications are acknowledged, the run directory — including the
temporary discovery material — is discarded automatically.

Active runs on `project-definition@1` keep their shipped v1 definition;
only new runs pin v2.

## Feature implementation (feature-implementation@1)

Steps: `define` → `plan` → `implement` → `verify` → `close`.

- `define`: the feature must be fully-specified or revised at the claimed
  canonical revision, with criterion IDs in the spec body.
- `plan`: write the plan under the runs directory, register it with
  `save_checkpoint` (kind `plan`), and it must mention every acceptance
  criterion; submit with the canonical commit.
- `implement`: work in the run's worktree/branch; checkpoint the working
  SHA; submit it exactly as checkpointed.
- `verify`: run the criterion tests at a clean commit; record every
  criterion outcome (pass/fail/manual) with evidence; the verified commit
  must resolve.
- `close`: integrate onto the canonical branch first, then publish the
  delivery record and the feature's status update in one change set, and
  submit with that operation. Stale evidence is refused: a newer accepted
  spec blocks the closeout.

## Feature revision (feature-revision@1)

Steps: `select-baseline` → `revise-root-spec` → `impact-search` →
`disposition` → `impact-closure` → `resolve-ownership` → `publish-specs` →
`coordinated-plan` → `implement` → `verify-closeout`.

- `select-baseline`: capture root feature ID, current spec revision,
  implemented revision and delivery evidence (they must match canonical).
  A request that only elaborates a draft routes to definition.
- `revise-root-spec`: edit the root document in the run's proposal
  worktree — preserve stable criterion IDs, add new ones for new
  obligations, record removals explicitly. The revision must increment the
  canonical revision by exactly one; show the behavioral diff.
- `impact-search`: `analyze_impact` for the run discovers candidates
  transitively (depends_on both directions, shared components/interfaces,
  decisions, lexical matches). Submit every examined candidate ID.
- `disposition`: `record_impact_disposition` per candidate —
  `spec_change_required`, `implementation_only`, `no_impact` (reason tied
  to the behavior under review) or `blocked` (the explicit question or
  conflicting run). Then submit the recorded list.
- `impact-closure`: re-run `analyze_impact` until unchanged content stops
  reopening dispositions (cycles terminate by content digest), then submit
  with an empty queue and every candidate dispositioned. A blocked
  candidate blocks closure — resolve it first.
- `resolve-ownership`: `claim_features` collects the claims of all affected
  features atomically. A live claim of another run fails with
  `BLOCKED_BY_RUN` and takes nothing: pause with an ownership blocker, ask
  the owner, and retry with `transfer: [...]` only after explicit
  confirmation. The transferred run keeps its history, branch and SHA;
  never overwrite its worktree.
- `publish-specs`: show the owner the diffs, then publish all revised spec
  documents in one docs-only change set linked to the run. Submit with the
  operation ID and the revised feature IDs; the catalog must immediately
  list them as revised (unimplemented).
- `coordinated-plan`: after publication, write one ordered plan covering
  every affected feature and every acceptance criterion (including
  at-risk existing ones), checkpoint it under the runs directory, and
  submit the plan digest and affected IDs.
- `implement`: one integration worktree and branch per run; bring
  transferred commits in by ordinary reviewed Git integration; record
  conflicts as blockers.
- `verify-closeout`: run feature and cross-feature tests at the same
  integration SHA. A failed feature keeps the whole change set open (pause
  with a verification blocker). Once integrated, publish one delivery
  record plus all implemented status updates in one change set and submit.
  Stale evidence — a newer accepted spec for any delivered feature — can
  never advance a feature; replan instead.

## Publications

- `propose_change` prepares a docs-only change set (paths under `factory/`,
  `.md`/`.json` only; updates carry `expected_digest` of the current
  content). `confirm_publication` publishes exactly the confirmed digest.
- Link every publication that belongs to a run with `run_id` so run cleanup
  and ledger checks can find it.
- `ack_write` acknowledges one operation after the canonical branch
  confirms it. Replaying an acknowledgment after a lost reply reconciles
  against the recorded Git commit — safe to repeat.
- Keep one operation ID per logical change set and reuse it on retries.

## Errors and recovery

| Code | Meaning | Recovery |
|---|---|---|
| `INVALID_REQUEST` | Malformed or missing outputs | Fix the call; check required outputs of the pinned workflow. |
| `NOT_FOUND` | Unknown feature/record/operation | Re-query the catalog; the ID may have changed. |
| `CONFLICT` | Same request ID, different payload | Reuse the original request ID with the original payload, or pick a new ID for new work. |
| `STALE_SPEC` | Canonical moved past the pinned revision | Rebaseline: re-read canonical, replan, re-verify. Never force. |
| `STALE_CLAIM` | Step claim went stale | `claim_step` again (generation 0 supersedes; a positive generation renews only a live attempt). |
| `BLOCKED_BY_RUN` | Another active run owns a feature | Pause with an ownership blocker; ask the owner to finish it or transfer explicitly. |
| `IMPACT_REVIEW_REQUIRED` | Impact candidates await disposition | `record_impact_disposition` for each, then closure. |
| `CANONICAL_REF_UNAVAILABLE` | Canonical branch unreadable | Fetch/repair the repository; do not retry blindly. |
| `PUBLICATION_PENDING` | The catalog does not show the publication yet | Confirm the publication on the canonical branch; retry the submit. |
| `CATALOG_ERROR` | A catalog document is malformed | Report the offending paths to the owner; fix the documents. |

Every mutating tool takes a `request_id` and is idempotent: retrying the
same ID with the same payload returns the cached result
(`request_reused: true`); the same ID with a different payload is a
`CONFLICT`. Generate a fresh request ID for genuinely new calls.

## Example — "revise cancellation to stop scheduled retries"

Every call below carries the worktree root as its `repo` argument.

1. `list_features`/`search_memory` to resolve the root feature (F-a).
2. `start_run` `feature-revision` for F-a with a fresh `request_id`.
3. `claim_step` `select-baseline`; capture revisions and delivery evidence
   from `get_record`; `submit_result`.
4. Edit `factory/features/F-a.md` in the worktree; submit `revise-root-spec`
   with the incremented revision and the behavioral diff.
5. `analyze_impact`; `record_impact_disposition` per candidate; submit
   `impact-search` and `disposition`; re-analyze until closed; submit
   `impact-closure`.
6. `claim_features` for the affected set (transfer only with the owner's
   explicit confirmation); submit `resolve-ownership`.
7. Show the owner the diffs; `propose_change` + `confirm_publication` for
   all revised specs; submit `publish-specs`; `ack_write`.
8. Checkpoint the coordinated plan; submit `coordinated-plan`.
9. Implement on the run's branch; checkpoint; submit `implement`.
10. Verify at the integration SHA; publish delivery + status updates in one
    change set; submit `verify-closeout`; `ack_write`. The delivered
    features vanish from the unimplemented list.