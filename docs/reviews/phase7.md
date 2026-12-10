# Phase 7 gate transcript — Host packaging

Date: 2026-12-10T21:35:00Z

Scope committed: the portable agent skill (`skills/factory/SKILL.md`,
`skills/factory/AGENTS.md`), host registration templates and optional
OpenCode shortcuts (`hosts/`), the CI workflows (`.github/workflows/ci.yml`,
`.github/workflows/catalog.yml`), the `make install` target, and this
transcript.

## Packaging

```
$ make release
dist/factory-mcp-darwin-arm64   (12,965,826 bytes)
dist/factory-mcp-linux-amd64    (13,688,994 bytes)
dist/SHA256SUMS
$ cd dist && shasum -a 256 -c SHA256SUMS
factory-mcp-darwin-arm64: OK
factory-mcp-linux-amd64: OK
$ make install PREFIX=<tmp>   # installs bin/factory-mcp into <tmp>/bin
```

`make install` defaults to `~/.local/bin`, the location the host
registration templates assume on PATH.

## Race tests

```
ok  github.com/cfagiani/personal-software-factory/integration      14.668s
ok  github.com/cfagiani/personal-software-factory/internal/catalog  5.082s
ok  github.com/cfagiani/personal-software-factory/internal/foreman 10.976s
ok  github.com/cfagiani/personal-software-factory/internal/gitstore 1.706s
ok  github.com/cfagiani/personal-software-factory/internal/impact   1.262s
ok  github.com/cfagiani/personal-software-factory/internal/publication 5.862s
ok  github.com/cfagiani/personal-software-factory/internal/validate  4.575s
ok  github.com/cfagiani/personal-software-factory/workflows          1.245s
```

`go test -race ./... -count=1`: all packages pass, no data races.

## Host versions tested

- OpenCode v2.4.5
- Claude Code 2.1.233
- Codex CLI: not installed on this machine (the config.toml adapter ships
  untested against a live host)
- go1.26.3 darwin/arm64, git 2.54.0

## OpenCode (verified end to end)

A throwaway factory project was seeded (project.yaml, one draft seed F-gate,
the skill copied to `.claude/skills/factory/`, `AGENTS.md` entry,
registration with the built binary and a `factory_*` allow rule):

```
$ opencode mcp list
✓ factory  connected
```

Note: the CLI rejects JSONC comments in the registration file, so the
template ships as plain `opencode.json`.

Read path — `opencode run` in natural language, no shell interaction:

```
> Use the factory MCP tools only: call factory_info, then list_features
  with the unimplemented preset...
**Project ID:** 7d2e4f1a-3b8c-4d5e-9f0a-1b2c3d4e5f60
**Canonical branch:** main
| F-gate | Gate seed feature | draft | 1 | — |
```

Write path — starting a run through the agent:

```
> Start a feature-implementation run for F-gate ..., claim its first step...
Run ID: e2dd7866-0f65-4f87-94e1-58a594fd9374 (active)
Step: define — current, claim generation 1, lease issued
```

The agent even routed correctly on its own, noting the draft seed can only
advance through `define`.

Second worktree — `opencode run` from a linked worktree of the same
repository discovered the same project and common directory and saw the
active run, correctly scoped: zero runs pinned to the second worktree,
the run anchored in the checkout that started it.

## Claude Code (discovery verified; approval is the user's step)

The project `.mcp.json` registration is discovered by the health check:

```
$ claude mcp list
factory: /.../bin/factory-mcp  - ⏸ Pending approval (run `claude` to approve)
```

The trust decision is interactive by design; approving it once in the
project completes the wiring. The same binary and tool contracts serve the
host, and the run resumption across worktrees and agent restarts is proven
by the phase 3/5/6 integration gates against this exact stdio server.

## CI

- `.github/workflows/ci.yml`: build, vet, test and race for the factory
  module itself.
- `.github/workflows/catalog.yml`: the catalog contract check for a factory
  project repository — installs `factory-validate` and fails on substantive
  edits that kept revision/status, invalid status transitions, or implemented
  features without delivery evidence. Skipped where `factory/project.yaml`
  is absent; adopt it in the project repository (plan §9.3).

## Remaining interactive gate (user)

1. Open the project in OpenCode and drive list/start/revise/resume/status
   in ordinary language (or via the `/factory-*` shortcuts); the tool path
   is proven above, the TUI flow is the owner's confirmation.
2. Open the project in Claude Code once and approve the `factory` MCP
   server.
3. Optionally register `hosts/codex/config.toml` once a Codex CLI is
   installed; no host was available here to test it.