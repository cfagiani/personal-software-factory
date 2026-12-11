#!/bin/sh
# build.sh assembles the host plugin packages under dist/plugins/.
#
# The package version comes from the ServerVersion constant in
# internal/mcp/server.go — the version the binary reports — unless the
# FACTORY_VERSION environment variable overrides it. The two release
# binaries must already exist in dist/ (make release); they are copied
# into every package's server/ directory next to the launcher.
#
# The build is deterministic: running it twice produces the same file
# list. skills/factory is the only source of the skill; AGENTS.md is the
# manual-setup entry and is never packaged.
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
dist="$root/dist/plugins"

# --- version ---------------------------------------------------------------
version=${FACTORY_VERSION:-}
if [ -z "$version" ]; then
	version=$(sed -n 's/^[[:space:]]*ServerVersion[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' \
		"$root/internal/mcp/server.go" | head -n 1)
fi
if [ -z "$version" ]; then
	echo "build.sh: cannot determine the package version" >&2
	exit 1
fi

# --- release binaries --------------------------------------------------------
for platform in darwin-arm64 linux-amd64; do
	if [ ! -f "$root/dist/factory-mcp-$platform" ]; then
		echo "build.sh: missing dist/factory-mcp-$platform; run make release first" >&2
		exit 1
	fi
done

rm -rf "$dist"

# --- helpers -------------------------------------------------------------------

# render <source> <target> copies a packaging source, replacing __VERSION__.
render() {
	sed "s|__VERSION__|$version|g" "$1" > "$2"
}

# copy_skill <plugin-dir> copies the skill sources, minus the manual-setup
# AGENTS.md entry, into <plugin-dir>/skills/factory.
copy_skill() {
	mkdir -p "$1/skills"
	cp -R "$root/skills/factory" "$1/skills/factory"
	rm -f "$1/skills/factory/AGENTS.md"
}

# copy_server <plugin-dir> installs the launcher and the release binaries
# into <plugin-dir>/server with the executable bits set.
copy_server() {
	mkdir -p "$1/server"
	cp "$root/packaging/launcher/factory-mcp" "$1/server/factory-mcp"
	cp "$root/dist/factory-mcp-darwin-arm64" "$1/server/factory-mcp-darwin-arm64"
	cp "$root/dist/factory-mcp-linux-amd64" "$1/server/factory-mcp-linux-amd64"
	chmod 0755 "$1/server/factory-mcp" \
		"$1/server/factory-mcp-darwin-arm64" \
		"$1/server/factory-mcp-linux-amd64"
}

# --- Claude Code -----------------------------------------------------------------
# Marketplace root: dist/plugins/claude (.claude-plugin/marketplace.json).
claude_plugin="$dist/claude/plugins/factory"
mkdir -p "$dist/claude/.claude-plugin" "$claude_plugin/.claude-plugin"
cp "$root/packaging/claude/marketplace.json" "$dist/claude/.claude-plugin/marketplace.json"
render "$root/packaging/claude/plugin.json" "$claude_plugin/.claude-plugin/plugin.json"
cp "$root/packaging/claude/mcp.json" "$claude_plugin/.mcp.json"
copy_skill "$claude_plugin"
copy_server "$claude_plugin"

# --- Codex ------------------------------------------------------------------------
# Marketplace root: dist/plugins/codex (.agents/plugins/marketplace.json).
codex_plugin="$dist/codex/plugins/factory"
mkdir -p "$dist/codex/.agents/plugins" "$codex_plugin"
cp "$root/packaging/codex/marketplace.json" "$dist/codex/.agents/plugins/marketplace.json"
render "$root/packaging/codex/plugin.json" "$codex_plugin/plugin.json"
cp "$root/packaging/codex/mcp.json" "$codex_plugin/mcp.json"
copy_skill "$codex_plugin"
copy_server "$codex_plugin"

# --- OpenCode -------------------------------------------------------------------------
# Plugin directory: dist/opencode (package.json exports ./index.ts).
opencode_plugin="$dist/opencode"
mkdir -p "$opencode_plugin/commands"
render "$root/packaging/opencode/package.json" "$opencode_plugin/package.json"
cp "$root/packaging/opencode/index.ts" "$opencode_plugin/index.ts"
cp "$root/hosts/opencode/commands/"*.md "$opencode_plugin/commands/"
copy_skill "$opencode_plugin"
copy_server "$opencode_plugin"

echo "built plugin packages in dist/plugins (version $version)"