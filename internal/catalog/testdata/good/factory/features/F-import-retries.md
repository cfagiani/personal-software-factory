---
schema_version: 1
id: F-import-retries
title: Import retries honour cancellation
status: fully-specified
spec_revision: 1
components: [C-import-worker]
depends_on: [F-job-queue]
interfaces: [I-job-cancellation]
decisions: [D-cancellation-order]
---

## Outcome
Import retries respect job cancellation like exports do.

## Acceptance criteria
- AC-1: A cancelled import never starts a retry.
