# Phase 2 gate transcript — Catalog

Date: 2026-12-10T18:56:42Z

## Gate checks
- unimplemented query returns exactly draft, fully-specified and revised
- fresh clone with no run database returns the same IDs/statuses/revisions at the same SHA
- a fabricated SQLite completion record cannot override file statuses
- malformed docs identify offending paths
- branch-only edits appear exclusively in the requested worktree view
- factory-validate binary: exit 1 on violations, exit 0 clean, worktree hand-edit caught

```
=== RUN   TestListFeaturesUnimplementedPreset
--- PASS: TestListFeaturesUnimplementedPreset (0.12s)
=== RUN   TestListFeaturesReadyPreset
--- PASS: TestListFeaturesReadyPreset (0.11s)
=== RUN   TestListFeaturesFilters
=== RUN   TestListFeaturesFilters/component
=== RUN   TestListFeaturesFilters/title_substring
=== RUN   TestListFeaturesFilters/explicit_statuses
=== RUN   TestListFeaturesFilters/invalid_status
=== RUN   TestListFeaturesFilters/empty_result_after_successful_scan
--- PASS: TestListFeaturesFilters (0.12s)
=== RUN   TestListFeaturesPagination
--- PASS: TestListFeaturesPagination (0.12s)
=== RUN   TestListFeaturesWorktreeViewShowsUnpublishedEdits
--- PASS: TestListFeaturesWorktreeViewShowsUnpublishedEdits (0.13s)
=== RUN   TestGetRecordKinds
=== RUN   TestGetRecordKinds/feature
=== RUN   TestGetRecordKinds/component
=== RUN   TestGetRecordKinds/exception_carries_scope_and_expiry
=== RUN   TestGetRecordKinds/delivery
=== RUN   TestGetRecordKinds/not_found
--- PASS: TestGetRecordKinds (0.13s)
=== RUN   TestSearchMemory
--- PASS: TestSearchMemory (0.12s)
=== RUN   TestCatalogErrorsNameOffendingPaths
=== RUN   TestCatalogErrorsNameOffendingPaths/missing-status
=== RUN   TestCatalogErrorsNameOffendingPaths/duplicate-id
=== RUN   TestCatalogErrorsNameOffendingPaths/contradictory-revision
=== RUN   TestCatalogErrorsNameOffendingPaths/bad-frontmatter
=== RUN   TestCatalogErrorsNameOffendingPaths/bad-yaml
--- PASS: TestCatalogErrorsNameOffendingPaths (0.46s)
=== RUN   TestSnapshotReadsFixtureBytes
--- PASS: TestSnapshotReadsFixtureBytes (0.12s)
PASS
ok  	github.com/cfagiani/personal-software-factory/internal/catalog	1.529s
=== RUN   TestCleanCatalogPasses
--- PASS: TestCleanCatalogPasses (0.16s)
=== RUN   TestSubstantiveEditWithoutBumpFails
--- PASS: TestSubstantiveEditWithoutBumpFails (0.15s)
=== RUN   TestEditorialChangeWithRationalePasses
--- PASS: TestEditorialChangeWithRationalePasses (0.16s)
=== RUN   TestWhitespaceOnlyLayoutChangePasses
--- PASS: TestWhitespaceOnlyLayoutChangePasses (0.16s)
=== RUN   TestIllegalStatusTransitionFails
--- PASS: TestIllegalStatusTransitionFails (0.16s)
=== RUN   TestImplementedWithoutDeliveryEvidenceFails
--- PASS: TestImplementedWithoutDeliveryEvidenceFails (0.14s)
=== RUN   TestDeletingAcceptedDocumentFails
--- PASS: TestDeletingAcceptedDocumentFails (0.16s)
=== RUN   TestVerifiedCommitUnreachableFails
--- PASS: TestVerifiedCommitUnreachableFails (0.19s)
PASS
ok  	github.com/cfagiani/personal-software-factory/internal/validate	1.369s
=== RUN   TestPhase2Gate_UnimplementedPreset
--- PASS: TestPhase2Gate_UnimplementedPreset (0.12s)
=== RUN   TestPhase2Gate_FreshCloneWithoutRunDatabase
--- PASS: TestPhase2Gate_FreshCloneWithoutRunDatabase (0.25s)
=== RUN   TestPhase2Gate_RunDatabaseCannotOverrideCatalog
--- PASS: TestPhase2Gate_RunDatabaseCannotOverrideCatalog (0.12s)
=== RUN   TestPhase2Gate_MalformedDocumentsNamePaths
--- PASS: TestPhase2Gate_MalformedDocumentsNamePaths (0.14s)
=== RUN   TestPhase2Gate_BranchOnlyEditsStayInWorktreeView
--- PASS: TestPhase2Gate_BranchOnlyEditsStayInWorktreeView (0.22s)
=== RUN   TestPhase2Gate_ValidateBinary
=== RUN   TestPhase2Gate_ValidateBinary/placeholder_evidence_fails
=== RUN   TestPhase2Gate_ValidateBinary/clean_tree_passes
=== RUN   TestPhase2Gate_ValidateBinary/worktree_hand_edit_fails
--- PASS: TestPhase2Gate_ValidateBinary (0.67s)
=== RUN   TestPhase2Gate_MCPToolSurface
--- PASS: TestPhase2Gate_MCPToolSurface (0.10s)
PASS
ok  	github.com/cfagiani/personal-software-factory/integration	1.725s
```
