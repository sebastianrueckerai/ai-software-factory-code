package agentdoc_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"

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
	if err := factoryd.AgentDocBake(filepath.Join("..", ".."), bake); err != nil {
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

// Each tool runs codemap in the session's directory with its flags, then -- and the path or
// symbol, a flag only for an argument sent, and answers its output. The schema requires the
// path or the symbol alone.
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

// A refusal, exit 1, is the answer the model reads. A usage error, exit 2, fails the call with
// what codemap said, and so does a call without its path or symbol.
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
