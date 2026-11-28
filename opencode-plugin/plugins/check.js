import { spawn } from "node:child_process"
import { readFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"

const description = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "..", "tool-text", "check.md"), "utf8").trim()
const timeout = 600000
// the bash tool's bounds: an answer within them reaches the model whole
const maxLines = 2000
const maxBytes = 51200
const passed = "passed: end the session with your last message"
const failed = "fix the cause and run check again"

// tail is text's last lines within lines and bytes; a last line longer than
// bytes keeps its end.
function tail(text, lines, bytes) {
  const all = text.replace(/\n+$/, "").split("\n")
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
  return kept.join("\n")
}

// run runs command in dir in its own process group, which a timeout or an
// abort kills whole, its errors on its output's pipe in the order they come;
// a pipe a leftover holds open is let go 2 s after the shell's exit.
function run(command, dir, abort) {
  return new Promise((resolve) => {
    const start = Date.now()
    const child = spawn("bash", ["-c", "exec 2>&1\n" + command], { cwd: dir, detached: true, stdio: ["ignore", "pipe", "pipe"] })
    let out = ""
    let timedOut = false
    const add = (chunk) => {
      out += chunk
      if (out.length > 4 * maxBytes) out = out.slice(-2 * maxBytes)
    }
    for (const s of [child.stdout, child.stderr]) {
      s.setEncoding("utf8")
      s.on("data", add)
    }
    const kill = () => {
      try {
        process.kill(-child.pid, "SIGKILL")
      } catch {}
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
      abort?.removeEventListener("abort", kill)
      child.stdout.destroy()
      child.stderr.destroy()
      resolve({ code, signal, timedOut, out, took: Math.round((Date.now() - start) / 1000) })
    }
    child.on("error", (err) => {
      out += String(err)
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
        const r = await run(command, ctx.directory, ctx.abort)
        const head = r.timedOut ? `timed out after ${timeout / 1000}s` : `${r.signal ? `killed by ${r.signal}` : `exit ${r.code}`} after ${r.took}s`
        const verdict = !r.timedOut && r.code === 0 ? passed : failed
        const room = maxBytes - Buffer.byteLength(head) - Buffer.byteLength(verdict) - 2
        const output = [head, tail(r.out, maxLines - 2, room), verdict].filter((line) => line !== "").join("\n")
        return { title: command, output, metadata: { command, exit: r.timedOut ? null : r.code } }
      },
    },
  },
})
