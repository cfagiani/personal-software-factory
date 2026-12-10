---
schema_version: 1
id: F-job-queue
title: Job queue with retry support
status: implemented
spec_revision: 2
implemented_revision: 2
components: [C-export-worker]
---

## Outcome
Export and import jobs are queued durably and retried on failure.

## Acceptance criteria
- AC-1: A failed job is retried up to the configured limit.
- AC-2: Queue state survives a worker restart.
