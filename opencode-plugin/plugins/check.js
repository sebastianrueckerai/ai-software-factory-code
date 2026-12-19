import { spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { createWriteStream, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { finished } from "node:stream";
import { fileURLToPath } from "node:url";

const description = readFileSync(
  join(dirname(fileURLToPath(import.meta.url)), "..", "tool-text", "check.md"),
  "utf8",
).trim();
const timeout = 600000;
// the bash tool's bounds: an answer within them reaches the model whole
const maxLines = 2000;
const maxBytes = 51200;
const passed = "passed: end the session with your last message";
const failed = "fix the cause and run check again";

/**
 * @typedef {object} CheckContext what the harness hands a tool call
 * @property {string} directory
 * @property {AbortSignal} [abort]
 */

/**
 * @typedef {object} RunResult
 * @property {number | null} code
 * @property {NodeJS.Signals | null} signal
 * @property {boolean} timedOut
 * @property {string} first
 * @property {string} out
 * @property {boolean} dropped
 * @property {number} took
 * @property {Error | null} saveError
 */

/**
 * @typedef {object} CheckAnswer
 * @property {string} title
 * @property {string} output
 * @property {{ command: string, exit: number | null }} metadata
 */

// edge is text's first lines, or its last, within lines and bytes, and
// whether it cut any; a line longer than bytes keeps its start, or its end.
/**
 * @param {string} text
 * @param {number} lines
 * @param {number} bytes
 * @param {boolean} last
 * @returns {{ text: string, cut: boolean }}
 */
function edge(text, lines, bytes, last) {
  const whole = text.replace(/\n+$/, "");
  const all = whole.split("\n");
  if (last) all.reverse();
  const kept = [];
  let size = 0;
  for (const line of all) {
    if (kept.length === lines) break;
    const n = Buffer.byteLength(line) + (kept.length > 0 ? 1 : 0);
    if (size + n > bytes) {
      if (kept.length === 0) {
        const b = Buffer.from(line);
        let at = last ? b.length - bytes : bytes;
        while (at > 0 && at < b.length && (b[at] & 0xc0) === 0x80) at += last ? 1 : -1;
        kept.push((last ? b.subarray(at) : b.subarray(0, at)).toString());
      }
      break;
    }
    kept.push(line);
    size += n;
  }
  if (last) kept.reverse();
  const cut = kept.join("\n");
  return { text: cut, cut: cut.length < whole.length };
}

// run runs command in dir in its own process group, which a timeout or an
// abort ends whole, SIGTERM first and SIGKILL 3 s later, its errors on its
// output's pipe in the order they come. The whole output streams to file,
// outside the workspace, and a write that fails is kept as saveError; a
// pipe a leftover holds open is let go 2 s after the shell's exit. first
// is the output's start and out its end, dropped when out lost its start.
/**
 * @param {string} command
 * @param {string} dir
 * @param {AbortSignal | undefined} abort
 * @param {string} file
 * @returns {Promise<RunResult>}
 */
function run(command, dir, abort, file) {
  return new Promise((resolve) => {
    const start = Date.now();
    const child = spawn("bash", ["-c", "exec 2>&1\n" + command], {
      cwd: dir,
      detached: true,
      stdio: ["ignore", "pipe", "pipe"],
    });
    const saved = createWriteStream(file);
    /** @type {Error | null} */
    let saveError = null;
    saved.on("error", (err) => {
      saveError ??= err;
    });
    let out = "";
    let first = "";
    let dropped = false;
    let timedOut = false;
    /** @param {string} chunk */
    const add = (chunk) => {
      saved.write(chunk);
      if (first.length < maxBytes) first += chunk.slice(0, maxBytes - first.length);
      out += chunk;
      if (out.length > 4 * maxBytes) {
        out = out.slice(-2 * maxBytes);
        dropped = true;
      }
    };
    for (const s of [child.stdout, child.stderr]) {
      s.setEncoding("utf8");
      s.on("data", add);
    }
    /** @param {NodeJS.Signals | 0} name */
    const signal = (name) => {
      const pid = child.pid;
      if (pid === undefined) return;
      try {
        process.kill(-pid, name);
      } catch {}
    };
    /** @type {NodeJS.Timeout | null} */
    let killer = null;
    const kill = () => {
      signal("SIGTERM");
      killer ??= setTimeout(() => signal("SIGKILL"), 3000);
      killer.unref();
    };
    // the group has no member left, none to kill
    const gone = () => {
      const pid = child.pid;
      if (pid === undefined) return true;
      try {
        process.kill(-pid, 0);
        return false;
      } catch {
        return true;
      }
    };
    const timer = setTimeout(() => {
      timedOut = true;
      kill();
    }, timeout);
    abort?.addEventListener("abort", kill, { once: true });
    let settled = false;
    /**
     * @param {number | null} code
     * @param {NodeJS.Signals | null} signal
     */
    const done = (code, signal) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      if (killer && gone()) clearTimeout(killer);
      abort?.removeEventListener("abort", kill);
      child.stdout.destroy();
      child.stderr.destroy();
      const took = Math.round((Date.now() - start) / 1000);
      finished(saved, () =>
        resolve({ code, signal, timedOut, first, out, dropped, took, saveError }),
      );
      saved.end();
    };
    child.on("error", (err) => {
      add(String(err));
      done(null, null);
    });
    child.on("exit", (code, signal) => setTimeout(() => done(code, signal), 2000).unref());
    child.on("close", done);
  });
}

// hasFixMode tells whether the check script of dir names the mode fix in its modes line.
/** @param {string} dir */
function hasFixMode(dir) {
  try {
    const line = readFileSync(join(dir, "check"), "utf8").match(/^# modes:(.*)$/m);
    return line !== null && line[1].trim().split(/\s+/).includes("fix");
  } catch {
    return false;
  }
}

export default async () => {
  let running = false;
  return {
    tool: {
      check: {
        description,
        args: {},
        /**
         * @param {object} _args
         * @param {CheckContext} ctx
         */
        async execute(_args, ctx) {
          const command = process.env.CHECK_COMMAND;
          if (!command)
            return "check: this repository names no check command: run its tests the way its CI does";
          if (running) return "check: a check is running: wait for its answer";
          running = true;
          try {
            return await check(command, ctx);
          } finally {
            running = false;
          }
        },
      },
    },
  };
};

// check runs command and answers its exit, its output and the verdict. An
// output past the bounds answers its first lines, where a failure starts,
// and its last, each in half the room, and the file that holds it whole.
/**
 * @param {string} command
 * @param {CheckContext} ctx
 * @returns {Promise<string | CheckAnswer>}
 */
async function check(command, ctx) {
  const file = join(tmpdir(), `check-${randomUUID()}.log`);
  if (hasFixMode(ctx.directory)) {
    await run("bash check fix", ctx.directory, ctx.abort, file);
    rmSync(file, { force: true });
    if (ctx.abort?.aborted) return "check: aborted before the check started";
  }
  const r = await run(command, ctx.directory, ctx.abort, file);
  // a start that failed has neither exit nor signal: its error, the run function's only output, names why
  const head = r.timedOut
    ? `timed out after ${timeout / 1000}s`
    : r.code === null && r.signal === null
      ? `the command failed to start: ${r.out.trim()}`
      : `${r.signal ? `killed by ${r.signal}` : `exit ${r.code}`} after ${r.took}s`;
  const verdict = !r.timedOut && r.code === 0 ? passed : failed;
  // the lines beside the output's, each with its newline
  /** @param {string[]} lines */
  const room = (lines) => maxBytes - lines.reduce((n, line) => n + Buffer.byteLength(line) + 1, 0);
  const all = edge(r.out, maxLines - 2, room([head, verdict]), true);
  let lines = [head, all.text, verdict];
  if (all.cut || r.dropped) {
    const saved = r.saveError
      ? `Full output could not be saved: ${r.saveError.message}`
      : `Full output saved to: ${file}`;
    const marker = "...output truncated...";
    /** @type {[number, number]} */
    const half = [
      Math.floor((maxLines - 4) / 2),
      Math.floor(room([head, saved, marker, verdict]) / 2),
    ];
    lines = [
      head,
      saved,
      edge(r.first, ...half, false).text,
      marker,
      edge(r.out, ...half, true).text,
      verdict,
    ];
  }
  if (!(all.cut || r.dropped) || r.saveError) rmSync(file, { force: true });
  const output = lines.filter((line) => line !== "").join("\n");
  return { title: command, output, metadata: { command, exit: r.timedOut ? null : r.code } };
}
