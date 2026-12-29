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
happens to start in. This holds especially in plugin mode, where the
server process is launched by the host and its working directory says
nothing about the target repository — the `repo` argument is the only
thing that locates it. Linked worktrees share the run database through the
Git common directory, so a run started in one worktree is visible from
every worktree of the repository.

## Content digests

Content digests are the sha256 hex of the raw bytes — no prefix, no
normalization. macOS: `shasum -a 256 <file>`; Linux: `sha256sum <file>`.
The digest pinned by `save_checkpoint` and the digest submitted to
interview steps must both match the file's current bytes. File-writing
tools may normalize trailing whitespace and newlines, so verify the bytes
after writing any document intended for publication.

Verification snippets must run on the host shell, which is not necessarily
bash: keep them POSIX-sh compatible (no bash-only array syntax such as
`declare -A`) or run them explicitly under `bash`, and sanity-check that
a loop actually iterated (print a count) before trusting its output.

## Bootstrap

`factory_info` reporting `configured: false` means `factory/project.yaml`
is missing. The configuration is plain YAML committed with Git — it is
**not** publishable through `propose_change` ("project configuration, not
a publishable document"), so it never travels through the change-set
ledger:

```yaml
schema_version: 1
project_id: 3f1a9c2e-8b4d-4e6a-9c1d-2a5e7f0b1c3d  # any UUID, required
canonical_branch: main                             # the branch carrying the catalog, required
remote: origin/main                                # optional; publication then goes through the remote merge process
```

Prefer the `configure_project` tool: it generates the UUID, defaults
`canonical_branch` to the current branch (this works even before the
first commit — an unborn branch such as `main` counts), commits the
file and returns the resolved `factory_info`. It is idempotent per
`request_id` and refuses to overwrite an existing configuration unless
`replace: true` is passed. Pass `canonical_branch` explicitly when HEAD
is detached or the current branch is not the branch that will carry the
catalog. If you write the file by hand instead, `project_id` must be a
UUID and the file must be committed with Git before `start_run` works.
Once the project is configured, start the project-definition workflow
instead of guessing at catalog content.

## Start every session

1. Call `factory_info` with the current worktree's absolute path as `repo`.
   It reports the resolved project, canonical branch, state database,
   worktree root and runs directory. If it says `configured: false`, the
   repository is not a factory project yet: bootstrap it (see Bootstrap
   above), then route the user to the project definition workflow instead
   of guessing.
2. Call `get_run`/`find_runs` for this worktree when the user says
   "continue" — an unfinished run outranks any new work.

## Intent routing

| User request | Tool sequence |
|---|---|
| "What's the status?" / "what needs attention?" | `show_board`: summarize blocked runs first, then active, then recent. |
| "Show me run X" / "how is run X doing?" | Resolve X via `find_runs` when ambiguous, then `show_run` for the full picture. |
| "List all unimplemented features" | `list_features` with preset `unimplemented` on canonical. Group by status; show IDs, titles and spec revisions; include drafts. Report catalog errors distinctly from zero matches. |
| "What can I build now?" | `show_catalog` for the buildable verdict with unmet dependencies and live claims; `list_features` with preset `ready` plus `get_context` when you need the query-level detail. |
| "Define this project" | `start_run` workflow `project-definition`, then walk its steps. |
| "Build feature X" | Resolve X unambiguously (`list_features`/`get_record`). A draft routes to definition first. Then `start_run` workflow `feature-implementation` for X. |
| "Revise behavior X to Y" | `start_run` workflow `feature-revision` for the root feature. Present the proposed root diff, impacted specs and blockers for review before coordinated planning. |
| "Continue in this worktree" | `find_runs` filtered by worktree and status active/paused; reconcile pending writes (`list_pending_writes`, `ack_write`); claim the current step and continue. Ask the user to pick by ID when several runs match. |
| "What else did this revision change?" | `get_run` + `get_context`: root feature, dependent revisions, implementation-only repairs, unaffected dispositions, integration SHA, outstanding work. |

## Views

`show_board`, `show_run` and `show_catalog` are read-only presentation
tools: each returns Markdown text plus structured content describing the
current state, and MCP Apps–capable hosts render the same data as an
embedded view. They never change state, and every call carries `repo` like
every other tool.

- Call `show_board` when the user asks for the overall status — what is
  blocked, what is in flight, what finished recently.
- Call `show_run` for one specific run: when the user asks for its detail,
  at approval and blocker gates where the owner needs the full picture
  (steps, blockers, verification, pending writes), or after resuming a run
  to re-orient.
- Call `show_catalog` when the user asks what can be built or for feature
  status: every feature with its lifecycle state, unmet dependencies,
  active claims and the buildable verdict.
- Do not call a `show_*` tool after every workflow step: the step tools
  already report what advanced. Views answer presentation questions, not
  workflow transitions.
- Never assume the client renders a view. Interpret the returned Markdown
  as the canonical fallback and answer from it; the embedded view and the
  local dashboard present the same data and add nothing beyond it.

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

While a run is paused by an open blocker, every mutating call fails with
`BLOCKED_BY_RUN` — resolve the blocker first. After `resolve_blocker` the
earlier claim is no longer live: claim the step again (generation 0
claims afresh) before `save_checkpoint` or `submit_result`, or the call
fails with `STALE_CLAIM`. The approval gates follow exactly this
ordering: pause → resolve with the recorded approval → re-claim →
submit with the blocker ID.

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

### Baseline publication

The artifact steps (`write-brief`, `generate-architecture`,
`reconcile-components`, `enumerate-features`) only generate and checkpoint
draft content under the run directory — nothing reaches the canonical
branch yet. `publish-baseline` then does exactly this, in order:

1. Update the front matter of the artifacts the owner accepted at review
   — `lifecycle: draft` becomes `lifecycle: accepted` (feature seeds stay
   `status: draft`) — keeping stable IDs and revision history.
2. Publish the brief, both architecture documents, every component, the
   decisions and the seeds together in **one** docs-only change set, linked
   to the run with `run_id`. Stage the approved drafts with `content_path`
   so the server reads their exact bytes (see Publications).
3. Verify every returned record digest against the source files, then
   `confirm_publication` with the captured `change_digest`, then `ack_write`
   the operation once the canonical branch carries it.
4. Read the canonical head **after** publication and submit `publish-baseline`
   with that `canonical_commit`, the `architecture_paths` and the `seed_ids`.
   The server re-reads the canonical branch and refuses completion unless the
   baseline is complete and every architecture reference resolves — a chat
   summary, a template-only file or a checkpoint cannot satisfy this gate.

Active runs on `project-definition@1` keep their shipped v1 definition;
only new runs pin v2.

## Feature implementation (feature-implementation@1)

Steps: `define` → `plan` → `implement` → `verify` → `close`.

- `define`: the feature must be fully-specified or revised at the claimed
  canonical revision, with criterion IDs in the spec body.
- `plan`: write the plan under the runs directory, register it with
  `save_checkpoint` (kind `plan`), and it must mention every acceptance
  criterion; submit with the canonical commit.
- `implement`: work in the run's worktree on a branch that is not the
  canonical branch — keep the current branch when it already is one,
  otherwise create `feature/<feature-id>` from the pinned canonical commit
  first; checkpoint the branch name with the working SHA and submit it
  exactly as checkpointed.
- `verify`: run the criterion tests at a clean commit; record every
  criterion outcome (pass/fail/manual) with evidence; the verified commit
  must resolve.
- `close`: integrate onto the canonical branch first — in a repository
  with a remote pointing at GitHub, push the feature branch and raise a
  pull request (`gh pr create`) merging it into the canonical branch; the
  PR merge is the integration — otherwise integrate by ordinary
  fast-forward merge. Then publish the delivery record and the feature's
  status update in one change set, and submit with that operation. Stale
  evidence is refused: a newer accepted spec blocks the closeout.

### Retrofitted catalogs

The step instructions assume the agent is about to write new code. For a
catalog bootstrapped onto an existing codebase, where the feature is
already implemented: `implement` checkpoints the current canonical HEAD
(the implementation predates the run — there is nothing new to branch),
and `verify` runs the criterion tests at a clean commit and records the
existing evidence. The delivery record then attests what was verified,
not what was written in this run.

### Specifying a draft feature mid-run

`define` should publish the fully-specified spec **at the pinned
revision** whenever possible: the direct-edit contract permits a
substantive body edit when the status changes (draft → fully-specified),
and publishing at the pinned revision keeps any in-flight run closable.
Reserve `spec_revision` bumps for `feature-revision` runs.

If the run's own publication nevertheless advances the canonical revision
of a feature it claims — for example a fully-specified spec published at
a bumped revision — the run is **re-pinned when that publication is
acknowledged** (`ack_write`): the acknowledgment moves the run's pin
forward to the canonical revision, so the run stays closable. A run never
re-pins because of another publication, and a pin never moves backward.

### Unrecoverable runs: `cancel_run`

`cancel_run(run_id, reason?, request_id)` is the escape hatch for an
unrecoverable run: it ends the live attempt, releases the run's feature
claims immediately — so a fresh run for the same feature starts without
waiting out the 15-minute claim lease — and cleans the run directory once
no publication of the run is pending. Only `active` and `paused` runs can
be cancelled; `completed`/`cancelled` runs are refused, and a repeated
request replays from the receipt. Prefer cancelling over abandoning a run
in a dangling state.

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
- `implement`: one integration worktree and branch per run, always a
  branch that is not the canonical branch — keep the current branch when
  it already is one, otherwise create `feature/<root-feature-id>`; bring
  transferred commits in by ordinary reviewed Git integration; record
  conflicts as blockers.
- `verify-closeout`: run feature and cross-feature tests at the same
  integration SHA. A failed feature keeps the whole change set open (pause
  with a verification blocker). Integrate onto the canonical branch — in a
  repository with a remote pointing at GitHub, push the branch and raise a
  pull request (`gh pr create`) merging it into the canonical branch, the
  PR merge being the integration; otherwise fast-forward merge. Once
  integrated, publish one delivery record plus all implemented status
  updates in one change set and submit. Stale evidence — a newer accepted
  spec for any delivered feature — can never advance a feature; replan
  instead.

## Publications

- `propose_change` prepares a docs-only change set (paths under `factory/`,
  `.md`/`.json` only; updates carry `expected_digest` of the current
  content). Each record carries inline `content` or a `content_path`
  naming a file to stage: relative paths resolve under the run directory
  (run-linked proposals) or the worktree root, absolute paths are used as
  given. Never re-type document content into the call — stage the file
  you wrote, so the server hashes its exact bytes and the digests match
  your source.
- Verify before confirming: after `propose_change` and before
  `confirm_publication`, check every returned record digest against the
  intended source (`shasum -a 256` / `sha256sum` on the staged file, or
  the `expected_digests` the ledger reports). On a mismatch, fix the
  source or the payload and re-propose — never confirm a mismatched
  change set. A confirm mismatch error carries the expected `change_digest`
  and the proposed per-record digests; `list_pending_writes` reports both
  for every pending operation.
- Capture the full `propose_change` response — `change_digest` plus the
  per-record digests — before confirming. If `change_digest` is lost,
  replay `propose_change` with the same `request_id` and payload (the
  idempotent receipt returns the cached result) or read the expected value
  from the confirm error details or `list_pending_writes`. Never
  reimplement the server's digest computation client-side: shell JSON
  construction and Go's encoding differ and produce wrong values.
- `confirm_publication` publishes exactly the confirmed digest. Pass the
  digests you captured as `record_digests` (path → digest): when they
  disagree with the ledger, the mismatch error names the differing record
  paths with both digests instead of leaving you to diff by hand.
- `confirm_publication` also enforces the direct-edit contract against the
  change set's own records before anything reaches canonical: feature
  status transitions, revision bumps for substantive body edits, and
  delivery evidence for implemented features (a covering delivery record
  whose verified commit is reachable from canonical). A violating change
  set is rejected with `INVALID_REQUEST` listing the violations; the
  proposal stays intact for repair or re-propose. Inconsistencies that
  pre-exist elsewhere in the catalog never block a confirmation —
  `factory-validate` remains the whole-tree audit tool.
- Link every publication that belongs to a run with `run_id` so run cleanup
  and ledger checks can find it.
- `ack_write` acknowledges one operation after the canonical branch
  confirms it. Replaying an acknowledgment after a lost reply reconciles
  against the recorded Git commit — safe to repeat.
- `integrate_publication(operation_id, push?, request_id)` closes the
  publication loop of a repository that publishes through a remote, where
  `confirm_publication` only pushes the proposal branch and stays pending:
  it fast-forwards the canonical branch onto the confirmed proposal, pushes
  the canonical branch (`push: false` integrates locally only) and
  acknowledges the ledger entry in the same call — no manual merge, push
  and `ack_write`. The merge is fast-forward only: it never forces, never
  creates a merge commit and never switches the canonical branch out from
  under the operator, and it refuses while the canonical worktree is dirty.
  A canonical that moved ahead by hand fails with `CONFLICT` and leaves
  canonical, remote and ledger untouched. Re-integrating an operation the
  canonical already carries (merged by hand, lost acknowledgment, or a
  local-only repository where confirmation publishes directly) answers
  from the recorded state instead of merging twice. Unconfirmed operations
  fail with `PUBLICATION_PENDING` pointing back at `confirm_publication`.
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
| `PUBLICATION_PENDING` | The catalog does not show the publication yet | Confirm the publication on the canonical branch — in a remote-backed repository `integrate_publication` confirms and acknowledges in one call; retry the submit. |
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
9. Implement on the run's feature branch (`feature/F-a`, created when the
   worktree sat on the canonical branch); checkpoint; submit `implement`.
10. Verify at the integration SHA; integrate onto canonical through the
    GitHub pull request (fast-forward merge when there is no GitHub
    remote); publish delivery + status updates in one change set; submit
    `verify-closeout`; `ack_write`. The delivered features vanish from the
    unimplemented list.