import { execFile } from "node:child_process";
import { readFileSync } from "node:fs";
import { dirname, extname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

const text = (name) =>
  readFileSync(
    join(dirname(fileURLToPath(import.meta.url)), "..", "tool-text", name + ".md"),
    "utf8",
  ).trim();
const execute = promisify(execFile);

// timeout bounds one codemap run
const timeout = 60000;

// codemap answers on its output: exit 0 a result, exit 1 a refusal the
// model reads; exit 2 is a usage error on its error output. A run past
// timeout is killed and answers what to read instead. opencode does not
// hold a call to the schema, so a missing path or symbol fails here.
async function codemap(argv, ctx, key) {
  if (typeof argv.at(-1) !== "string" || argv.at(-1) === "")
    throw new Error(`${argv[0]} needs ${key}`);
  const timer = new AbortController();
  const id = setTimeout(() => timer.abort(), timeout);
  try {
    return (
      await execute("codemap", argv, {
        cwd: ctx.directory,
        signal: AbortSignal.any([ctx.abort, timer.signal]),
      })
    ).stdout;
  } catch (err) {
    if (timer.signal.aborted)
      return `${argv[0]} timed out after ${timeout / 1000} s: grep it, and read ranges with offset and limit.`;
    if (err.code === 1) return err.stdout;
    throw new Error(`codemap ${argv.join(" ")}: ${err.stderr?.trim() || err.message}`);
  } finally {
    clearTimeout(id);
  }
}

const flag = (name, value) => (value == null ? [] : ["-" + name, String(value)]);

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
    execute: (a, ctx) =>
      codemap(
        ["outline", ...flag("detail", a.detail), ...flag("from", a.from), "--", a.path],
        ctx,
        "path",
      ),
  },
  uses: {
    description: text("uses"),
    args: {
      symbol: { type: "string" },
      depth: { type: "integer", minimum: 1, maximum: 3 },
      from: { type: "integer", minimum: 1 },
    },
    execute: (a, ctx) =>
      codemap(
        ["uses", ...flag("depth", a.depth), ...flag("from", a.from), "--", a.symbol],
        ctx,
        "symbol",
      ),
  },
};

// the files outline reads
const code = new Set([".go", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".py"]);

// lines counts a file's lines as read numbers them; a file it cannot read
// has none.
function lines(file) {
  try {
    const body = readFileSync(file, "utf8");
    return body.split("\n").length - (body.endsWith("\n") ? 1 : 0);
  } catch {
    return 0;
  }
}

export default async ({ directory }) => {
  const outlined =
    JSON.parse(process.env.OPENCODE_CONFIG_CONTENT || "{}").permission?.outline !== "deny";
  return {
    tool: tools,
    "tool.definition": async (input, output) => {
      const tool = tools[input.toolID];
      if (tool)
        output.jsonSchema = { ...output.jsonSchema, required: Object.keys(tool.args).slice(0, 1) };
    },
    // a whole read of a long code file in the tree names outline under the
    // text, which stays as read gave it
    "tool.execute.after": async (input, output) => {
      const { filePath, offset, limit } = input.args ?? {};
      if (
        input.tool !== "read" ||
        !outlined ||
        limit != null ||
        offset > 1 ||
        !code.has(extname(filePath ?? ""))
      )
        return;
      const file = resolve(directory, filePath);
      const path = relative(directory, file);
      if (path.startsWith("../")) return;
      const n = lines(file);
      if (n > 300)
        output.output += `\n${path} has ${n} lines. outline gives its declarations with line ranges.`;
    },
  };
};
