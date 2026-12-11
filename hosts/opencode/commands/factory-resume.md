---
description: Resume the active factory run in this worktree
---

Continue factory work in this worktree: $ARGUMENTS

Pass the current project root as the `repo` argument on every factory tool call. Find runs for this worktree with find_runs (status active or paused). If several match, ask me to pick by ID. Reconcile outstanding publications first (list_pending_writes, ack_write where Git confirms), then get_context for the run, claim its current step and continue from the recorded state. Never start a new workflow while an unfinished run owns the features I am asking about.