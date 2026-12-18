import { execFile } from "node:child_process";
import { readFileSync } from "node:fs";
import { dirname, extname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";

/**
 * @typedef {object} ToolContext what the harness hands a tool call
 * @property {string} directory
 * @property {AbortSignal} abort
 */

/**
 * @typedef {object} CodemapArgs the arguments a model gives a codemap tool, each possibly absent
 * @property {string} [path]
 * @property {string} [symbol]
 * @property {string} [detail]
 * @property {number} [depth]
 * @property {number} [from]
 */

/**
 * @typedef {object} Tool
 * @property {string} description
 * @property {Record<string, object>} args
 * @property {(a: CodemapArgs, ctx: ToolContext) => Promise<string>} execute
 */

/**
 * @typedef {Error & { code?: number | string, stdout?: string, stderr?: string }} ExecFailure
 */

/** @param {string} name */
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
/**
 * @param {string[]} flags the command and its flags, before the target
 * @param {string | undefined} target
 * @param {ToolContext} ctx
 * @param {string} key
 * @returns {Promise<string>}
 */
async function codemap(flags, target, ctx, key) {
  if (typeof target !== "string" || target === "") throw new Error(`${flags[0]} needs ${key}`);
  const argv = [...flags, "--", target];
  const timer = new AbortController();
  const id = setTimeout(() => timer.abort(), timeout);
  try {
    return (
      await execute("codemap", argv, {
        cwd: ctx.directory,
        signal: AbortSignal.any([ctx.abort, timer.signal]),
      })
    ).stdout;
  } catch (error) {
    const err = /** @type {ExecFailure} */ (error);
    if (timer.signal.aborted)
      return `${argv[0]} timed out after ${timeout / 1000} s: grep it, and read ranges with offset and limit.`;
    if (err.code === 1) return err.stdout ?? "";
    throw new Error(`codemap ${argv.join(" ")}: ${err.stderr?.trim() || err.message}`);
  } finally {
    clearTimeout(id);
  }
}

/**
 * @param {string} name
 * @param {string | number | null | undefined} value
 * @returns {string[]}
 */
const flag = (name, value) => (value == null ? [] : ["-" + name, String(value)]);

// opencode requires every key of a plain args object; tool.definition
// leaves the first required alone.
/** @type {Record<string, Tool>} */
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
        ["outline", ...flag("detail", a.detail), ...flag("from", a.from)],
        a.path,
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
        ["uses", ...flag("depth", a.depth), ...flag("from", a.from)],
        a.symbol,
        ctx,
        "symbol",
      ),
  },
};

// the files outline reads
const code = new Set([".go", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".py"]);

// lines counts a file's lines as read numbers them; a file it cannot read
// has none.
/** @param {string} file */
function lines(file) {
  try {
    const body = readFileSync(file, "utf8");
    return body.split("\n").length - (body.endsWith("\n") ? 1 : 0);
  } catch {
    return 0;
  }
}

/**
 * @typedef {object} ReadArgs
 * @property {string} [filePath]
 * @property {number} [offset]
 * @property {number | null} [limit]
 */

/** @param {{ directory: string }} project */
export default async ({ directory }) => {
  const outlined =
    JSON.parse(process.env.OPENCODE_CONFIG_CONTENT || "{}").permission?.outline !== "deny";
  return {
    tool: tools,
    /**
     * @param {{ toolID: string }} input
     * @param {{ jsonSchema?: Record<string, unknown> }} output
     */
    "tool.definition": async (input, output) => {
      const tool = tools[input.toolID];
      if (tool)
        output.jsonSchema = { ...output.jsonSchema, required: Object.keys(tool.args).slice(0, 1) };
    },
    // a whole read of a long code file in the tree names outline under the
    // text, which stays as read gave it
    /**
     * @param {{ tool: string, args?: ReadArgs }} input
     * @param {{ output: string }} output
     */
    "tool.execute.after": async (input, output) => {
      const { filePath, offset, limit } = input.args ?? {};
      if (
        input.tool !== "read" ||
        !outlined ||
        limit != null ||
        (offset ?? 0) > 1 ||
        !code.has(extname(filePath ?? ""))
      )
        return;
      const file = resolve(directory, filePath ?? "");
      const path = relative(directory, file);
      if (path.startsWith("../")) return;
      const n = lines(file);
      if (n > 300)
        output.output += `\n${path} has ${n} lines. outline gives its declarations with line ranges.`;
    },
  };
};
