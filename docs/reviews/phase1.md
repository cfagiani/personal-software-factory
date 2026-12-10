# Phase 1 gate transcript — Go runtime

Date: 2026-12-10T18:38:20Z
Toolchain: go version go1.26.3 darwin/arm64, git 2.54.0

## Gate: SDK client initializes two processes from different linked worktrees.
They discover the same project/common directory and different worktree roots; protocol stdout is clean.

```
=== RUN   TestPhase1Gate_TwoLinkedWorktreesShareProject
--- PASS: TestPhase1Gate_TwoLinkedWorktreesShareProject (0.52s)
=== RUN   TestPhase1Gate_StdoutProtocolClean
--- PASS: TestPhase1Gate_StdoutProtocolClean (0.07s)
PASS
ok  	github.com/cfagiani/personal-software-factory/integration	0.725s
```

## Unit tests (discovery, config resolution)

```
=== RUN   TestDiscoverLinkedWorktreeSharesCommonDir
--- PASS: TestDiscoverLinkedWorktreeSharesCommonDir (0.09s)
=== RUN   TestLoadProjectConfigPrefersWorktreeThenHead
--- PASS: TestLoadProjectConfigPrefersWorktreeThenHead (0.05s)
=== RUN   TestLoadProjectConfigValidates
=== RUN   TestLoadProjectConfigValidates/bad_schema
=== RUN   TestLoadProjectConfigValidates/bad_uuid
=== RUN   TestLoadProjectConfigValidates/missing_branch
--- PASS: TestLoadProjectConfigValidates (0.00s)
    --- PASS: TestLoadProjectConfigValidates/bad_schema (0.00s)
    --- PASS: TestLoadProjectConfigValidates/bad_uuid (0.00s)
    --- PASS: TestLoadProjectConfigValidates/missing_branch (0.00s)
=== RUN   TestLoadProjectConfigMissing
--- PASS: TestLoadProjectConfigMissing (0.03s)
PASS
ok  	github.com/cfagiani/personal-software-factory/internal/gitstore	0.264s
```
