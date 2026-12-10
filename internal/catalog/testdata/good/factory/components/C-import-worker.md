---
schema_version: 1
id: C-import-worker
title: Import worker component
lifecycle: accepted
revision: 1
interfaces: [I-job-cancellation]
---

Drains the import job queue. Shares the job cancellation retry interface.

- Path globs: internal/import/**
