// OpenCode plugin for the personal software factory.
//
// Registers the factory MCP server (started through the packaged launcher,
// which puts the server into plugin mode), the factory skill and the
// /factory-* commands from their packaged copies.
import { Plugin, Skill } from "@opencode/plugin"
import { readFileSync, readdirSync } from "node:fs"
import { fileURLToPath } from "node:url"

const root = fileURLToPath(new URL(".", import.meta.url))

// parse splits a Markdown file into its single-line frontmatter description
// and the body below the closing ---.
function parse(file: string) {
  const text = readFileSync(file, "utf8")
  const match = text.match(/^---\n([\s\S]*?)\n---\n/)
  const description = match?.[1].match(/^description:\s*(.+)$/m)?.[1] ?? ""
  return { description, body: match ? text.slice(match[0].length) : text }
}

export default Plugin.define({
  id: "factory",
  async setup(ctx) {
    const skillPath = root + "skills/factory/SKILL.md"
    const skill = parse(skillPath)
    if (!skill.description) throw new Error("factory: skill description missing")

    await ctx.mcp.transform((editor) => {
      editor.set("factory", { type: "local", command: [root + "server/factory-mcp"], cwd: "~", pool: true })
    })

    await ctx.skill.transform((editor) => {
      editor.add({
        id: Skill.ID.make("factory"),
        name: Skill.Name.make("factory"),
        description: skill.description,
        path: Skill.Info.fields.path.make(skillPath),
        content: skill.body,
      })
    })

    await ctx.command.transform((editor) => {
      for (const file of readdirSync(root + "commands").filter((f) => f.endsWith(".md"))) {
        const command = parse(root + "commands/" + file)
        editor.add({
          name: file.slice(0, -3),
          description: command.description,
          execute: async ({ sessionID, prompt, delivery }) => {
            const text = command.body.includes("$ARGUMENTS")
              ? command.body.replaceAll("$ARGUMENTS", () => prompt.text)
              : command.body + "\n\n" + prompt.text
            await ctx.session.prompt({ ...prompt, sessionID, text, delivery })
          },
        })
      }
    })
  },
})
