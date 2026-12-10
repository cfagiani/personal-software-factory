---
schema_version: 1
id: A-interfaces
title: Export service interface contracts
lifecycle: accepted
revision: 1
---

## I-job-cancellation

- Producer: export-worker
- Consumer: scheduler
- Contract: Cancel(jobID) marks a queued job cancelled and stops retries.
- Failure behavior: cancellation of an unknown job is a no-op success.
- Data owner: job queue.
