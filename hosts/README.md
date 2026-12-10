# Host wiring

The factory server is one Go binary speaking MCP over stdio. Every host
uses the same tool contracts; only the registration files differ.

## 1. Install the binary

```sh
make install            # builds and installs to ~/.local/bin/factory-mcp
# or: make release      # cross-compiles dist/ + SHA256SUMS, copy by hand
```

The registration templates below call `factory-mcp` from PATH. If your
shell does not have `~/.local/bin` on PATH, replace the command with the
absolute binary path in each registration file.

## 2. Register per host

### OpenCode

1. Copy `hosts/opencode/opencode.json` to the project repository as
   `opencode.json` (or merge the `mcp` block into an existing config).
2. Optional shortcuts: copy `hosts/opencode/commands/*.md` to the project's
   `.opencode/commands/` for `/factory-list`, `/factory-start`,
   `/factory-revise`, `/factory-resume` and `/factory-status`.
3. Confirm discovery: `opencode mcp list` must show `factory connected`.

OpenCode also discovers the skill through its `.claude/skills`
compatibility source (step 3 below), so no extra skill registration is
needed.

### Claude Code

1. Copy `hosts/claude-code/.mcp.json` to the project repository root.
   `claude mcp list` then shows the server as pending approval; open
   `claude` once in the project to approve it (a one-time, interactive
   trust decision).
2. The skill is discovered from `.claude/skills/factory/` (step 3).

### Codex

Merge `hosts/codex/config.toml` into `~/.codex/config.toml` and set `cwd`
to the project worktree. Codex reads guidance from the repository's
`AGENTS.md` (step 4).

## 3. Install the skill (Claude Code and OpenCode)

Copy the portable skill into the project repository:

```sh
mkdir -p .claude/skills
cp -R <factory-repo>/skills/factory .claude/skills/factory
```

One location serves both hosts: Claude Code discovers `.claude/skills`
natively; OpenCode discovers it through its compatibility sources. For
OpenCode-only setups, `.opencode/skills/factory/` or a `skills` config
entry pointing at the factory repository works equally well.

## 4. Project entry

Append `skills/factory/AGENTS.md` (the entry below its separator) to the
project repository's `AGENTS.md`. OpenCode and Codex read it natively; it
routes feature and project requests through the factory tools and the
skill.

## 5. Usage model

Launch the host inside the worktree you want to work in: `factory_info`
resolves the project from the launching directory, and run state is shared
across linked worktrees through the Git common directory. From then on
every operation — list, start, revise, resume, status — happens in the
agent UI in ordinary language; no shell interaction is required.