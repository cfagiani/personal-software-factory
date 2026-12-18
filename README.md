# Personal software factory

A local software factory for Git repositories, driven by AI coding agents
over [MCP](https://modelcontextprotocol.io). One Go binary, `factory-mcp`,
turns a repository into a factory floor:

- **The catalog is the repository.** Markdown and JSON documents under
  `factory/` — product brief, architecture documents, components, interface
  contracts, feature specifications, decisions, delivery records — are the
  durable source of truth, read straight from the canonical Git branch. A
  fresh clone without any local state sees the identical catalog.
- **Runs are state machines.** Project definition, feature implementation
  and feature revision runs advance through versioned workflow steps. State
  lives in a SQLite database inside the Git common directory, so every linked
  worktree shares it and a crashed or restarted agent resumes exactly where
  it left off.
- **Every transition is an idempotent tool call.** Each mutating tool takes
  a request ID; retries replay the cached result, and conflicting payloads
  are rejected. Step claims are generation-fenced, so a zombie process can
  never advance a run it no longer owns.
- **Catalog changes publish safely.** Specifications and delivery records
  reach the canonical branch as docs-only change sets: propose, confirm,
  acknowledge — with content digests and compare-and-swap safety against
  concurrent edits, and reconciliation when an acknowledgment is lost.
- **Revisions propagate.** Changing an accepted behavior triggers impact
  analysis: transitive discovery through feature dependencies, shared
  components and interfaces, and lexical matches, with every candidate
  dispositioned before a coordinated plan may proceed.
- **One server per host.** The server is registered once and serves every
  repository: each tool call names its repository through the `repo`
  input. Plugin installs launch the server outside any project and require
  an absolute `repo` on every call; manual registrations additionally fall
  back to the server's default directory. Repositories are discovered
  lazily, so the server starts fine outside any worktree.

The server speaks MCP over stdio (protocol on stdout, diagnostics on
stderr) and exposes twenty tools:

| Area | Tools |
|---|---|
| Catalog | `factory_info`, `configure_project`, `list_features`, `get_record`, `search_memory`, `get_context` |
| Runs | `start_run`, `find_runs`, `get_run`, `claim_step`, `claim_features`, `save_checkpoint`, `submit_result`, `resolve_blocker` |
| Publications | `propose_change`, `confirm_publication`, `ack_write`, `list_pending_writes` |
| Impact | `analyze_impact`, `record_impact_disposition` |

Workflows are versioned YAML definitions embedded in the binary
(`workflows/`): `project-definition@2`, `feature-implementation@1` and
`feature-revision@1`; the superseded `project-definition@1` stays shipped
so active runs keep their pinned definition. Project definition begins
with conversational requirements-discovery interviews (shared guidelines
and per-topic profiles under `skills/factory/interviews/`): discovery
material is temporary and untracked under the run directory, durable
documents are generated only after an explicit owner approval gate, and
the temporary material is discarded once the run completes. Semantic
checks gate each step's submission against the pinned workflow, the
catalog and the run's own history — stale specifications, unmerged
closeouts, unapproved discovery and invalid status transitions are
refused, never papered over.

## Repository layout

```
cmd/factory-mcp        MCP server entry point (stdio transport)
cmd/factory-validate   CI validator for catalog contract violations
contracts/v1           typed, versioned tool contracts (inputs, outputs, errors)
internal/mcp           tool registration and argument binding
internal/catalog       catalog documents, queries, Git-backed snapshots
internal/gitstore      Git discovery, worktrees, refs and commits
internal/foreman       run state machine and per-workflow semantic checks
internal/runstore      SQLite run state store (receipts, claims, ledger)
internal/impact        transitive impact analysis and disposition register
internal/publication   docs-only change set publication and acknowledgment
internal/validate      catalog contract rules (revisions, transitions, evidence)
internal/testutil      test helpers: temp repos, worktrees, binary builds
workflows/             versioned workflow definitions (embedded YAML)
skills/factory         portable agent skill, interview profiles, AGENTS.md entry
packaging/             plugin packaging sources: launcher and host manifests
hosts/                 manual-registration templates and wiring instructions
integration/           end-to-end tests against real Git repositories
docs/reviews/          review records from the implementation gates
```

`make plugins` generates the installable host packages (Claude Code, Codex,
OpenCode) into `dist/plugins/` from `packaging/` and the release binaries.

## Building and testing

Requires Go 1.26+ and Git. Release targets are macOS arm64 and Linux amd64.

```sh
make build     # compile bin/factory-mcp
make test      # unit and integration tests
make race      # the full suite under the race detector
make release   # cross-compiled binaries + SHA256SUMS in dist/
make plugins   # host plugin packages in dist/plugins/ (builds release first)
make install   # install to ~/.local/bin
```

The integration tests build real temporary repositories and linked
worktrees and drive the server over its stdio transport; they are organized
by what they verify — project discovery, catalog queries, run lifecycle,
publication safety, and the three workflow lines.

## Installing into a host

The factory is meant to run inside an AI coding host (Claude Code, Codex,
OpenCode) as a plugin: `make plugins` builds the packages and
**[hosts/README.md](hosts/README.md)** documents the install, update and
uninstall steps per host, the migration off older manual registrations and
the manual-registration fallback. `skills/factory/SKILL.md` is the portable
skill that routes user requests through the tools.
