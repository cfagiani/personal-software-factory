---
description: Show factory run status for this worktree
---

Show the factory status for this worktree: $ARGUMENTS

Pass the current project root as the `repo` argument on every factory tool call. Call factory_info, find_runs (active and paused runs for this worktree) and list_pending_writes. For each run show its status, current step, open blockers and pinned features; for each pending publication show the operation ID, change set and whether the canonical branch already confirms it. Point out anything that needs my confirmation.