# Host wiring

The factory ships as a plugin per host. One `make plugins` command builds
three installable packages under `dist/plugins/` — Claude Code, Codex and
OpenCode — each carrying the `factory-mcp` server, its launcher, the
factory skill and (for OpenCode) the `/factory-*` commands.

The server is registered **once per host**, not per project. Plugin hosts
launch the server outside any project, so the server runs in plugin mode:
**every tool call must carry the `repo` input as an absolute path** to the
worktree you are working in (or any directory inside it). Linked worktrees
of a clone share their run state through the Git common directory, which
lives in the repository — installing, updating or uninstalling the plugin
never touches run state.

## View support matrix

The `show_board`, `show_run` and `show_catalog` tools work with every
client: each returns a Markdown text block plus a structured payload, so a
host that ignores the UI metadata still gets a fully usable view. Embedded
MCP Apps rendering is an optional layer on top. This matrix records what
has actually been verified per host.

| Host | Version | Packaging route | MCP Apps rendering | View→server calls | Message actions | Text fallback |
|---|---|---|---|---|---|---|
| Claude Code | 2.1.233 | plugin | n/a — text-only by design | n/a | n/a (copy-prompt only) | tested (protocol) |
| OpenCode | 2.4.5 | plugin | not verified | not verified | not verified | tested (protocol) |
| Codex | unverified | plugin | not verified | not verified | not verified | tested (protocol) |

"Tested (protocol)" means the integration suite drives the real
`factory-mcp` server over stdio and asserts the Markdown content and the
structured payload — the same path a text-only client takes. MCP Apps
rendering, view→server refresh calls and message actions require a real
MCP Apps host; they are **not verified against a desktop host yet** and are
marked accordingly. Until a host is verified, the Markdown text remains the
canonical view.

The local dashboard (`factory-mcp dashboard --dir <repo>`) is a separate
loopback-only presentation path that serves the same pages and JSON
payloads directly to a browser; it is not an MCP host and is covered by its
own tests.

## Building the packages

```sh
make plugins    # cross-compiles the release binaries, then assembles dist/plugins/
```

The package version comes from the `ServerVersion` constant in
`internal/mcp/server.go`. Rebuild after changing the server or the skill;
each host reads its package from `dist/plugins/` in place.

## Claude Code

Verified against Claude Code 2.1.233 (December 11, 2026): marketplace
validation, install, connection, uninstall and reinstall at a higher
version all pass with a temporary config directory.

Claude stays a text-only client by design: there is no Claude-specific
MCP Apps package, second server entry or UI-only configuration. The
`show_board`, `show_run` and `show_catalog` tools deliver their views to
Claude as Markdown text (plus structured content), through the same
plugin installation as every other tool.

### Install

```sh
claude plugin marketplace add <factory-repo>/dist/plugins/claude
claude plugin install factory@factory-local
```

### Confirm

```sh
claude plugin list          # factory@factory-local — enabled
claude mcp list             # plugin:factory:factory — ✔ Connected
```

`claude plugin details factory@factory-local` shows the component
inventory: the factory skill and the factory MCP server.

### Update

Rebuild, then reinstall — the local marketplace reads
`dist/plugins/claude` in place, so the reinstall picks up the new build:

```sh
make plugins
claude plugin uninstall factory@factory-local
claude plugin install factory@factory-local
```

Run state lives in each repository's Git common directory and survives the
reinstall.

### Uninstall

```sh
claude plugin uninstall factory@factory-local
claude plugin marketplace remove factory-local   # optional
```

Uninstalling removes the server, the skill and the MCP registration;
repositories and their run state are untouched.

## OpenCode

Verified against OpenCode v2.4.5 (December 11, 2026): plugin load from an
absolute config path, the MCP server, the skill and the five
commands, and removal — all with an isolated config directory. The tool
surface has grown since that verification; see the view support matrix
above for the current state.

### Install

Add the package to the `plugins` array of your global config
(`~/.config/opencode/opencode.json`):

```json
{
  "plugins": ["/absolute/path/to/<factory-repo>/dist/plugins/opencode"]
}
```

No dependency installation is needed: OpenCode resolves the package's
`@opencode/plugin` dependency itself. The package pins the plugin API at
2.4.5; if you upgrade OpenCode across versions, re-pin and rebuild.
Restart the service so it reloads the config:

```sh
opencode service restart
```

### Confirm

```sh
opencode api GET /api/mcp       # "factory" — connected
opencode api GET /api/skill     # the factory skill is listed
opencode api GET /api/command   # /factory-list /factory-start /factory-revise
                                # /factory-resume /factory-status
```

Note: `opencode mcp list` shows config-declared servers only, not the one
the plugin registers; use the API or the service log
(`mcp connected server=factory tools=25`) instead.

### Update and uninstall

Rebuild with `make plugins` and restart the service to update. To
uninstall, remove the package from the `plugins` array and restart: the
server, the skill and the commands disappear with it.

## Codex

**Unverified.** Codex was not installed when this was written; the package
is built per the Agent Plugins specification and the steps below come from
the vendor docs, tested against nothing.

### Install

The package is a portable Agent Plugins plugin with a local marketplace at
`dist/plugins/codex/.agents/plugins/marketplace.json`:

```sh
codex plugin marketplace add <factory-repo>/dist/plugins/codex
```

Per the vendor docs, local plugin install and testing happen in the
ChatGPT desktop app. To enable the plugin for the CLI, add to
`~/.codex/config.toml`:

```toml
[plugins."factory@factory-local"]
enabled = true
```

The MCP server starts through `./server/factory-mcp` relative to the
plugin root; the launcher picks the right binary for the platform and
starts the server in plugin mode.

### Uninstall

Remove the plugin in the desktop app and remove the marketplace entry.

## Migrating from manual registration

If you wired the factory up before plugins existed, remove the old
registration — the plugin replaces all of it:

- **Claude Code:** `claude mcp remove --scope user factory` removes the
  old server registration.
- **OpenCode:** delete the `mcp.servers.factory` block from
  `~/.config/opencode/opencode.json`.
- **Codex:** delete the `[mcp_servers.factory]` block from
  `~/.codex/config.toml`.
- **Copied skills:** delete `.claude/skills/factory/` (and any
  `.opencode/skills/factory/` copy) from your project repositories; the
  plugin carries the skill.
- **Copied commands:** delete the `factory-*.md` command files you copied
  for OpenCode; the plugin registers them.
- **AGENTS.md:** remove the factory entry you appended to each project.
  The skill is self-contained and routes feature and project requests by
  itself; `skills/factory/AGENTS.md` remains only as the optional template
  for the manual setup below.

Run state lives in each repository's Git common directory, so migration
never touches it.

## Usage model

Open the host in the worktree you want to work in and ask in ordinary
language. Every factory call carries that worktree's absolute path as its
`repo` input — in plugin mode the server rejects a missing or relative
`repo` with an error that says so. `factory_info` resolves the project and
the state locations for that repository, and run state is shared across
linked worktrees through the Git common directory. From then on every
operation — list, start, revise, resume, status — happens in the agent UI;
no shell interaction is required.

## Manual registration (fallback)

If you prefer no plugin, register the server by hand:

```sh
make install    # installs factory-mcp into ~/.local/bin
```

- **Claude Code:** `claude mcp add --scope user factory -- factory-mcp`,
  approved once by opening `claude`, then copy `skills/factory` to
  `.claude/skills/factory` in each project repository.
- **OpenCode:** merge the `mcp` block of `hosts/opencode/opencode.json`
  into your global config; optionally copy `hosts/opencode/commands/*.md`
  to your global commands directory.
- **Codex:** merge `hosts/codex/config.toml` into `~/.codex/config.toml`.

Manual registration runs the server outside plugin mode: an omitted `repo`
falls back to the server's default directory. Append the entry below its
separator in `skills/factory/AGENTS.md` to each project's `AGENTS.md` to
route requests through the tools.