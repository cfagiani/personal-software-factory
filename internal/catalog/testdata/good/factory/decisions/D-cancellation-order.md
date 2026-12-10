---
schema_version: 1
id: D-cancellation-order
title: Cancellation stops scheduled retries
lifecycle: accepted
revision: 1
features: [F-export-cancel]
---

Cancelling a parent job also cancels every retry scheduled for it. The
decision was recorded during the export cancellation change set.
