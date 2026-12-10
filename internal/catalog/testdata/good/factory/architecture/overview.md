---
schema_version: 1
id: A-overview
title: Export service architecture overview
lifecycle: accepted
revision: 1
---

## System boundary

The export service accepts export requests, queues them and writes result
files. External actors: workspace owners (UI), the scheduler.

## Runtime units

- export-worker: drains the job queue and produces files
- import-worker: separate component, shares the retry interface

## Data ownership

The job queue owns job state; result files are owned by storage.
