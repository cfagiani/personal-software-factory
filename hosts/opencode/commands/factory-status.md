---
description: Show factory run status for this worktree
---

Show the factory status for this worktree: $ARGUMENTS

Pass the current project root as the `repo` argument on every factory tool call. Call `factory_info`, then `show_board` for the run board (blocked, active and recently finished runs, each with its step, first blocker and next action). Drill into any run that needs attention with `show_run` for its full step track, blockers, verification and pending writes. Reconcile outstanding publications with `list_pending_writes` (and `ack_write` once the canonical branch confirms them). For each pending publication show the operation ID, change set and whether the canonical branch already confirms it. Point out anything that needs my confirmation.
