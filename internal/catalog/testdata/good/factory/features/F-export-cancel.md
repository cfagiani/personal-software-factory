---
schema_version: 1
id: F-export-cancel
title: Cancel a queued export
status: revised
spec_revision: 3
implemented_revision: 2
components: [C-export-worker]
depends_on: [F-job-queue]
interfaces: [I-job-cancellation]
decisions: [D-cancellation-order]
---

## Outcome
A user can stop an export before processing starts.

## Behavior
Cancellation also prevents an already scheduled retry from starting.

## Acceptance criteria
- AC-1: Cancelling a queued export leaves it cancelled.
- AC-2: A retry scheduled before cancellation never starts the export.
