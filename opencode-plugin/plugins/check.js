import { spawn } from "node:child_process"
import { randomUUID } from "node:crypto"
import { createWriteStream, readFileSync, rmSync } from "node:fs"
import { tmpdir } from "node:os"
import { dirname, join } from "node:path"
import { finished } from "node:stream"
import { fileURLToPath } from "node:url"

const description = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "..", "tool-text", "check.md"), "utf8").trim()
const timeout = 600000
// the bash tool's bounds: an answer within them reaches the model whole
const maxLines = 2000
const maxBytes = 51200
const passed = "passed: end the session with your last message"
const failed = "fix the cause and run check again"

// tail is text's last lines within lines and bytes, and whether it cut any;
// a last line longer than bytes keeps its end.
function tail(text, lines, bytes) {
  const whole = text.replace(/\n+$/, "")
  const all = whole.split("\n")
  const kept = []
  let size = 0
  for (let i = all.length - 1; i >= 0 && kept.length < lines; i--) {
    const n = Buffer.byteLength(all[i]) + (kept.length > 0 ? 1 : 0)
    if (size + n > bytes) {
      if (kept.length === 0) {
        const b = Buffer.from(all[i])
        let from = b.length - bytes
        while (from < b.length && (b[from] & 0xc0) === 0x80) from++
        kept.push(b.subarray(from).toString())
      }
      break
    }
    kept.unshift(all[i])
    size += n
  }
  const cut = kept.join("\n")
  return { text: cut, cut: cut.length < whole.length }
}

// run runs command in dir in its own process group, which a timeout or an
// abort ends whole, SIGTERM first and SIGKILL 3 s later, its errors on its
// output's pipe in the order they come. The whole output streams to file,
// outside the workspace, and a write that fails is kept as saveError; a
// pipe a leftover holds open is let go 2 s after the shell's exit.
function run(command, dir, abort, file) {
  return new Promise((resolve) => {
    const start = Date.now()
    const child = spawn("bash", ["-c", "exec 2>&1\n" + command], { cwd: dir, detached: true, stdio: ["ignore", "pipe", "pipe"] })
    const saved = createWriteStream(file)
    let saveError = null
    saved.on("error", (err) => {
      saveError ??= err
    })
    let out = ""
    let dropped = false
    let timedOut = false
    const add = (chunk) => {
      saved.write(chunk)
      out += chunk
      if (out.length > 4 * maxBytes) {
        out = out.slice(-2 * maxBytes)
        dropped = true
      }
    }
    for (const s of [child.stdout, child.stderr]) {
      s.setEncoding("utf8")
      s.on("data", add)
    }
    const signal = (name) => {
      try {
        process.kill(-child.pid, name)
      } catch {}
    }
    let killer = null
    const kill = () => {
      signal("SIGTERM")
      killer ??= setTimeout(() => signal("SIGKILL"), 3000)
      killer.unref()
    }
    // the group has no member left, none to kill
    const gone = () => {
      try {
        process.kill(-child.pid, 0)
        return false
      } catch {
        return true
      }
    }
    const timer = setTimeout(() => {
      timedOut = true
      kill()
    }, timeout)
    abort?.addEventListener("abort", kill, { once: true })
    let settled = false
    const done = (code, signal) => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      if (killer && gone()) clearTimeout(killer)
      abort?.removeEventListener("abort", kill)
      child.stdout.destroy()
      child.stderr.destroy()
      const took = Math.round((Date.now() - start) / 1000)
      finished(saved, () => resolve({ code, signal, timedOut, out, dropped, took, saveError }))
      saved.end()
    }
    child.on("error", (err) => {
      add(String(err))
      done(null, null)
    })
    child.on("exit", (code, signal) => setTimeout(() => done(code, signal), 2000).unref())
    child.on("close", done)
  })
}

export default async () => ({
  tool: {
    check: {
      description,
      args: {},
      async execute(_args, ctx) {
        const command = process.env.CHECK_COMMAND
        if (!command) return "check: this repository names no check command: run its tests the way its CI does"
        const file = join(tmpdir(), `check-${randomUUID()}.log`)
        const r = await run(command, ctx.directory, ctx.abort, file)
        // a start that failed has neither exit nor signal: its error, the run function's only output, names why
        const head = r.timedOut ? `timed out after ${timeout / 1000}s`
          : r.code === null && r.signal === null ? `the command failed to start: ${r.out.trim()}`
          : `${r.signal ? `killed by ${r.signal}` : `exit ${r.code}`} after ${r.took}s`
        const verdict = !r.timedOut && r.code === 0 ? passed : failed
        // the lines beside the output's, each with its newline
        const room = (lines) => maxBytes - lines.reduce((n, line) => n + Buffer.byteLength(line) + 1, 0)
        let around = [head, verdict]
        let t = tail(r.out, maxLines - around.length, room(around))
        if (t.cut || r.dropped) {
          const saved = r.saveError ? `Full output could not be saved: ${r.saveError.message}` : `Full output saved to: ${file}`
          around = [head, "...output truncated...", saved, verdict]
          t = tail(r.out, maxLines - around.length, room(around))
        }
        if (!(t.cut || r.dropped) || r.saveError) rmSync(file, { force: true })
        const output = [...around.slice(0, -1), t.text, verdict].filter((line) => line !== "").join("\n")
        return { title: command, output, metadata: { command, exit: r.timedOut ? null : r.code } }
      },
    },
  },
})
