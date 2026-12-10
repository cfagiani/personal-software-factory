---
schema_version: 1
id: C-export-worker
title: Export worker component
lifecycle: accepted
revision: 1
interfaces: [I-job-cancellation]
---

Drains the export job queue, produces result files and honours cancellation.

- Path globs: cmd/export-worker/**, internal/export/**
- Dependencies: C-job-queue
