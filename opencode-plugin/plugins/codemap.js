import { execFile } from "node:child_process"
import { readFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"
import { promisify } from "node:util"

const text = (name) => readFileSync(join(dirname(fileURLToPath(import.meta.url)), "..", "tool-text", name + ".md"), "utf8").trim()
const execute = promisify(execFile)

// codemap answers on its output: exit 0 a result, exit 1 a refusal the
// model reads; exit 2 is a usage error on its error output.
async function codemap(argv, ctx) {
  try {
    return (await execute("codemap", argv, { cwd: ctx.directory, signal: ctx.abort })).stdout
  } catch (err) {
    if (err.code === 1) return err.stdout
    throw new Error(`codemap ${argv.join(" ")}: ${err.stderr?.trim() || err.message}`)
  }
}

const flag = (name, value) => (value == null ? [] : ["-" + name, String(value)])

// opencode requires every key of a plain args object; tool.definition
// leaves the first required alone.
const tools = {
  outline: {
    description: text("outline"),
    args: {
      path: { type: "string" },
      detail: { type: "string", enum: ["names", "signatures", "docs", "code"] },
      from: { type: "integer", minimum: 1 },
    },
    execute: (a, ctx) => codemap(["outline", ...flag("detail", a.detail), ...flag("from", a.from), a.path], ctx),
  },
  uses: {
    description: text("uses"),
    args: {
      symbol: { type: "string" },
      depth: { type: "integer", minimum: 1, maximum: 3 },
      from: { type: "integer", minimum: 1 },
    },
    execute: (a, ctx) => codemap(["uses", ...flag("depth", a.depth), ...flag("from", a.from), a.symbol], ctx),
  },
}

export default async () => ({
  tool: tools,
  "tool.definition": async (input, output) => {
    const tool = tools[input.toolID]
    if (tool) output.jsonSchema = { ...output.jsonSchema, required: Object.keys(tool.args).slice(0, 1) }
  },
})
