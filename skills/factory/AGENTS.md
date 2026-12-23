# Factory project entry

Append this entry to the project repository's `AGENTS.md` (or keep it as the
whole file for a factory-only repository).

---

## Software factory

This repository is run through the local software factory. Route feature and
project requests through the `factory` MCP server and the `factory` skill
(the complete routing rules live in the skill itself). Pass this
repository's worktree root as an absolute path as the `repo` argument on
every factory tool call — one server instance serves every repository on the
host:

- Start with `factory_info`; if it reports `configured: false`, bootstrap
  the repository with `configure_project` (it writes and commits
  `factory/project.yaml`), then walk the `project-definition` workflow
  instead of guessing.
- "Continue"/"resume" means: find the active run for this worktree
  (`find_runs`), reconcile pending writes (`list_pending_writes`,
  `ack_write`), claim the current step and continue.
- Never edit `factory/` documents or run state by hand for workflow work:
  specs change through runs and publications, statuses only through
  verified delivery evidence.
- Publications are docs-only change sets: `propose_change` →
  `confirm_publication` → `ack_write`, one operation ID per change set. In
  a repository that publishes through a remote, `integrate_publication`
  fast-forwards the canonical branch, pushes it and acknowledges the ledger
  in one call (fast-forward only, never forced).
- When a step cannot finish, pause the run with a blocker instead of
  working around it; recover per the skill's error table.