---
description: Start the right factory workflow for a request
---

Route this request through the factory skill and start the appropriate run: $ARGUMENTS

Pass the current project root as the `repo` argument on every factory tool call. Resolve the feature unambiguously first (list_features / get_record). Choose the workflow: project-definition for an unconfigured repository or a draft elaboration, feature-implementation for building one feature, feature-revision for changing accepted behavior. Call start_run with a fresh request_id, claim the first step and report the run ID, current step and what happens next.