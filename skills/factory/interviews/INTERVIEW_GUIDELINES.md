# Interview guidelines

Shared behavior for every factory requirements-discovery interview. An
interview profile (for example `PROJECT_BRIEF.md` or `ARCHITECTURE.md` in
this directory) extends these guidelines with its areas to explore; the
profile never overrides them. The workflow step instructions name which
documents to follow.

The durable source of truth stays the Markdown catalog under `factory/`.
An interview produces temporary discovery material and an explicit owner
approval — never repository documents by itself.

## Preparation

Before asking anything:

1. Read the relevant existing repository artifacts (`get_context`,
   `get_record`, `list_features`, `search_memory`).
2. Identify information already established.
3. Identify missing, ambiguous, outdated or contradictory information.
4. Determine which questions are important enough to ask.
5. Never ask the owner to repeat information already documented. For an
   existing project the interview is incremental: ask about changes and
   gaps, not about what the catalog already says.

## Behavior

- Start with a concise explanation of the interview's purpose.
- Ask one focused question at a time, or a small group of closely related
  questions.
- Prefer open-ended questions where they provide useful information.
- Ask follow-up questions when an answer is incomplete or ambiguous.
- Explain why a question matters when the reason might not be obvious.
- Challenge assumptions respectfully when they create meaningful risks.
- Avoid forcing decisions prematurely.
- Make reasonable recommendations when useful, while distinguishing
  recommendations from owner decisions.
- Let the owner defer decisions when appropriate; record the deferral as
  an open question instead of pressing.
- Keep the discussion focused on the activity's scope.

Do not blindly follow a predetermined list of questions: use the profile
as a guide and adapt to the project and the answers.

## Classify discovery information

Keep a clear distinction between:

- **Confirmed requirements:** explicitly stated or accepted by the owner.
- **Preferences:** desired approaches that may not be mandatory.
- **Constraints:** technical, business, regulatory, financial or
  operational limitations.
- **Assumptions:** information inferred but not confirmed.
- **Recommendations:** suggested approaches that have not yet been
  accepted.
- **Decisions:** choices explicitly made by the owner.
- **Open questions:** information that remains unresolved.
- **Out of scope:** capabilities or concerns explicitly excluded.

Never silently turn assumptions or recommendations into confirmed
requirements.

## Temporary discovery material

Maintain the interview's working information in temporary Markdown files
under the run's directory — the per-run subdirectory of the `runs_dir`
that `factory_info` reports (`<runs_dir>/<run_id>/`). That location is
local, untracked, associated with this run, and outside every publication
change set.

Register every revision of the material with `save_checkpoint`
(kind `discovery`) so the digests are pinned and an interrupted interview
resumes from the material instead of asking the owner to repeat work. On
resume, read the run state (`get_run`, `get_context`), locate the
material, verify it belongs to this run, and continue from it. If the
material is missing, do not silently assume the interview was completed:
recover what is possible from the existing catalog and ask the owner to
resume or repeat the affected discovery.

The material must be sufficient to:

- Resume an interrupted interview.
- Generate a consolidated review for the owner.
- Identify unresolved questions.
- Map approved information to the repository's existing artifact types.

It does not need to mirror the final repository structure or become a
permanent artifact. The SQLite state database tracks only workflow
progress and gate metadata — never the discovery content itself.

## Review and approval

At the conclusion of discovery:

1. Summarize the findings.
2. Identify assumptions, recommendations, unresolved questions and
   potential conflicts.
3. Explain the proposed changes to the existing project artifacts.
4. Ask the owner to explicitly approve the consolidated results before
   generating durable repository changes.

Approval is an explicit workflow gate, not an inference from the owner
continuing the conversation. Pause the review step with a `question`
blocker carrying the approval request; when the owner approves,
`resolve_blocker` with a resolution that records the explicit approval,
then claim the step again and submit it with that blocker ID as its
output. When the owner requests changes, revise the discovery material,
checkpoint it, present the updated summary and ask again. Never publish
partial or unapproved discovery content, and never treat interview
approval as a substitute for the publication confirmation process.
