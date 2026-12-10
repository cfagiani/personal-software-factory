---
schema_version: 1
id: B-product-brief
title: Export service product brief
lifecycle: accepted
revision: 2
---

## Goals

Provide reliable asynchronous export jobs for workspace data.

## Users

Workspace owners schedule exports; analysts consume the results.

## Scope and constraints

- Exports run on the export worker component.
- Cancellation must be observable and prompt.