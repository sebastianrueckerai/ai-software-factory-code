package factoryd

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// codemapDriver loads the baked codemap plugin under node, calls one tool
// once in the directory it is given, and runs the tool.definition hook
// over the schema opencode builds from a plain args object: every key
// required. The tool's 60 s timer fires after CODEMAP_TEST_TIMEOUT_MS
// where that is set.
const codemapDriver = `import { pathToFileURL } from "node:url"
const [plugin, dir, name, args] = process.argv.slice(2)
const fast = Number(process.env.CODEMAP_TEST_TIMEOUT_MS) || null
const later = globalThis.setTimeout
globalThis.setTimeout = (fn, ms, ...rest) => later(fn, ms === 60000 && fast ? fast : ms, ...rest)
const hooks = await (await import(pathToFileURL(plugin))).default({ directory: dir, worktree: dir })
const tool = hooks.tool[name]
const schema = { description: tool.description, jsonSchema: { type: "object", properties: tool.args, required: Object.keys(tool.args) } }
await hooks["tool.definition"]({ toolID: name }, schema)
let result = null, error = null
try {
  result = await tool.execute(JSON.parse(args), { directory: dir, worktree: dir, abort: new AbortController().signal, metadata() {} })
} catch (err) {
  error = err.message
}
console.log(JSON.stringify({ result, error, description: schema.description, required: schema.jsonSchema.required }))
`

type codemapRun struct {
	Result      *string  `json:"result"`
	Error       *string  `json:"error"`
	Description string   `json:"description"`
	Required    []string `json:"required"`
}

// runCodemapTool calls the plugin's tool name with args in a fresh
// directory, a stub codemap first on PATH that prints its directory and
// its arguments, says what is wrong on its error output for exit 2, and
// exits with exit; with CODEMAP_SLEEP in env it writes its pid there and
// sleeps instead.
func runCodemapTool(t *testing.T, name, args string, exit int, env ...string) (codemapRun, string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	bake := t.TempDir()
	if err := AgentDocBake(filepath.Join("..", ".."), bake); err != nil {
		t.Fatal(err)
	}
	bin, dir := t.TempDir(), t.TempDir()
	stub := "#!/usr/bin/env bash\n[ -n \"$CODEMAP_SLEEP\" ] && { echo $$ > \"$CODEMAP_SLEEP\"; exec sleep 30; }\n" +
		"echo \"in $PWD\"\necho \"$*\"\n[ \"$CODEMAP_EXIT\" = 2 ] && echo 'flag provided but not defined: -x' >&2\nexit \"$CODEMAP_EXIT\"\n"
	if err := os.WriteFile(filepath.Join(bin, "codemap"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(t.TempDir(), "driver.mjs")
	if err := os.WriteFile(driver, []byte(codemapDriver), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, driver, filepath.Join(bake, "plugins", "codemap.js"), dir, name, args)
	cmd.Env = append(os.Environ(), append([]string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "CODEMAP_EXIT=" + strconv.Itoa(exit)}, env...)...)
	out, err := cmd.Output()
	if err != nil {
		stderr := ""
		if e, ok := err.(*exec.ExitError); ok {
			stderr = string(e.Stderr)
		}
		t.Fatalf("node: %v\n%s", err, stderr)
	}
	var run codemapRun
	if err := json.Unmarshal(out, &run); err != nil {
		t.Fatalf("the driver's line %q: %v", out, err)
	}
	return run, dir
}

// Each tool runs codemap in the session's directory with its flags, then
// -- and the path or symbol, a flag only for an argument sent, and answers
// its output; the schema requires the path or the symbol alone, and the
// text is the pinned one.
func TestCodemapToolsRunTheBinary(t *testing.T) {
	for _, c := range []struct{ name, args, argv, required string }{
		{"outline", `{"path": "a.go", "detail": "code", "from": 3}`, "outline -detail code -from 3 -- a.go", "path"},
		{"outline", `{"path": "internal/", "detail": null}`, "outline -- internal/", "path"},
		{"uses", `{"symbol": "a.go:5", "depth": 2}`, "uses -depth 2 -- a.go:5", "symbol"},
		{"uses", `{"symbol": "Store.Add", "from": 40}`, "uses -from 40 -- Store.Add", "symbol"},
	} {
		run, dir := runCodemapTool(t, c.name, c.args, 0)
		if run.Error != nil || run.Result == nil || *run.Result != "in "+dir+"\n"+c.argv+"\n" {
			t.Errorf("%s(%s) = %v, %v; want codemap %s run in %s", c.name, c.args, run.Result, run.Error, c.argv, dir)
		}
		if want, _ := prompts.ToolText(c.name); run.Description != want || !slices.Equal(run.Required, []string{c.required}) {
			t.Errorf("%s: description %q, required %q; want %q and %s alone", c.name, run.Description, run.Required, want, c.required)
		}
	}
}

// A refusal, exit 1, is the answer the model reads, a path that starts
// with a dash among them; a usage error, exit 2, fails the call with what
// codemap said, and a call without its path or symbol, which opencode does
// not hold to the schema, fails naming it.
func TestCodemapToolsAnswerARefusalAndFailOnUsage(t *testing.T) {
	run, dir := runCodemapTool(t, "outline", `{"path": "nope.go"}`, 1)
	if run.Error != nil || run.Result == nil || *run.Result != "in "+dir+"\noutline -- nope.go\n" {
		t.Errorf("exit 1 = %v, %v; want the output as the answer", run.Result, run.Error)
	}
	run, dir = runCodemapTool(t, "outline", `{"path": "-x"}`, 1)
	if run.Error != nil || run.Result == nil || *run.Result != "in "+dir+"\noutline -- -x\n" {
		t.Errorf("a path -x = %v, %v; want it after -- and the output as the answer", run.Result, run.Error)
	}
	run, _ = runCodemapTool(t, "uses", `{"symbol": "-x"}`, 2)
	if run.Result != nil || run.Error == nil || !strings.Contains(*run.Error, "flag provided but not defined: -x") {
		t.Errorf("exit 2 = %v, %v; want a failure naming the error output", run.Result, run.Error)
	}
	for name, want := range map[string]string{"outline": "outline needs path", "uses": "uses needs symbol"} {
		run, _ = runCodemapTool(t, name, `{"from": 2}`, 0)
		if run.Result != nil || run.Error == nil || *run.Error != want {
			t.Errorf("%s without its first argument = %v, %v; want the failure %q", name, run.Result, run.Error, want)
		}
	}
}

// readHintDriver loads the baked codemap plugin under node in the
// directory it is given and runs its tool.execute.after hook over a read
// with args whose result is the text "BODY".
const readHintDriver = `import { pathToFileURL } from "node:url"
const [plugin, dir, args] = process.argv.slice(2)
const hooks = await (await import(pathToFileURL(plugin))).default({ directory: dir, worktree: dir })
const output = { title: "", output: "BODY", metadata: {} }
await hooks["tool.execute.after"]({ tool: "read", sessionID: "s", callID: "c", args: JSON.parse(args) }, output)
console.log(JSON.stringify(output.output))
`

// A codemap past the tool's 60 s is killed, and the tool answers what to
// read instead.
func TestCodemapToolsTimeOut(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	run, _ := runCodemapTool(t, "uses", `{"symbol": "main"}`, 0, "CODEMAP_SLEEP="+pidFile, "CODEMAP_TEST_TIMEOUT_MS=300")
	if want := "uses timed out after 60 s: grep it, and read ranges with offset and limit."; run.Error != nil || run.Result == nil || *run.Result != want {
		t.Errorf("a codemap past its timeout = %v, %v; want the answer %q", run.Result, run.Error, want)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("the timed-out codemap %d is still there: %v", pid, err)
	}
}

// readHint is what the model reads after a read with args in a directory
// that holds files, each with its line count, under the session config.
func readHint(t *testing.T, config, args string, files map[string]int) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	bake, dir := t.TempDir(), t.TempDir()
	if err := AgentDocBake(filepath.Join("..", ".."), bake); err != nil {
		t.Fatal(err)
	}
	for name, lines := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Repeat("x\n", lines)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	driver := filepath.Join(t.TempDir(), "driver.mjs")
	if err := os.WriteFile(driver, []byte(readHintDriver), 0o600); err != nil {
		t.Fatal(err)
	}
	args = strings.ReplaceAll(args, "DIR", dir)
	cmd := exec.Command(node, driver, filepath.Join(bake, "plugins", "codemap.js"), dir, args)
	cmd.Env = append(os.Environ(), "OPENCODE_CONFIG_CONTENT="+config)
	out, err := cmd.Output()
	if err != nil {
		stderr := ""
		if e, ok := err.(*exec.ExitError); ok {
			stderr = string(e.Stderr)
		}
		t.Fatalf("node: %v\n%s", err, stderr)
	}
	var text string
	if err := json.Unmarshal(out, &text); err != nil {
		t.Fatalf("the driver's line %q: %v", out, err)
	}
	return text
}

// A whole read of a code file over 300 lines ends with the line that
// names outline, its path the one outline takes; a file of 300 lines, a
// ranged read, a text file, a file outside the tree and a session that
// denies outline read the result unchanged.
func TestReadOfALongCodeFileNamesOutline(t *testing.T) {
	allowed := `{"permission":{"skill":"deny"}}`
	files := map[string]int{"a.go": 301, "b.ts": 301, "c.py": 400, "short.go": 300, "notes.md": 301}
	for _, c := range []struct{ config, args, want string }{
		{allowed, `{"filePath": "DIR/a.go"}`, "BODY\na.go has 301 lines. outline gives its declarations with line ranges."},
		{allowed, `{"filePath": "b.ts", "offset": 1}`, "BODY\nb.ts has 301 lines. outline gives its declarations with line ranges."},
		{allowed, `{"filePath": "DIR/c.py"}`, "BODY\nc.py has 400 lines. outline gives its declarations with line ranges."},
		{"", `{"filePath": "DIR/a.go"}`, "BODY\na.go has 301 lines. outline gives its declarations with line ranges."},
		{allowed, `{"filePath": "DIR/short.go"}`, "BODY"},
		{allowed, `{"filePath": "DIR/a.go", "offset": 100}`, "BODY"},
		{allowed, `{"filePath": "DIR/a.go", "limit": 50}`, "BODY"},
		{allowed, `{"filePath": "DIR/notes.md"}`, "BODY"},
		{allowed, `{"filePath": "DIR/../a.go"}`, "BODY"},
		{`{"permission":{"outline":"deny"}}`, `{"filePath": "DIR/a.go"}`, "BODY"},
	} {
		if got := readHint(t, c.config, c.args, files); got != c.want {
			t.Errorf("config %s, read %s = %q, want %q", c.config, c.args, got, c.want)
		}
	}
}
