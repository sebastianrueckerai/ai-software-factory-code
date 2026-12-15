package agentdoc_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// checkDriver loads the baked check plugin under node and calls its tool
// in the repository it is given, once, or CHECK_TEST_CALLS times at once,
// the first call's answer the result. The check tool's 600 s timer fires
// after CHECK_TEST_TIMEOUT_MS only, the one test that provokes a timeout;
// every other run keeps the real 600 s, and every delay asked is reported.
const checkDriver = `import { pathToFileURL } from "node:url"
const [plugin, repo] = process.argv.slice(2)
const timers = []
const fast = Number(process.env.CHECK_TEST_TIMEOUT_MS) || null
const later = globalThis.setTimeout
globalThis.setTimeout = (fn, ms, ...rest) => { timers.push(ms); return later(fn, ms === 600000 && fast ? fast : ms, ...rest) }
const hooks = await (await import(pathToFileURL(plugin))).default({})
const tool = hooks.tool.check
const calls = Array.from({ length: Number(process.env.CHECK_TEST_CALLS) || 1 }, () =>
  tool.execute({}, { directory: repo, worktree: repo, abort: new AbortController().signal, metadata() {} }))
const [result, ...others] = await Promise.all(calls)
console.log(JSON.stringify({ result, others, timers, description: tool.description, args: tool.args }))
`

type checkRun struct {
	Result      json.RawMessage `json:"result"`
	Others      []string        `json:"others"`
	Timers      []int           `json:"timers"`
	Description string          `json:"description"`
	Args        map[string]any  `json:"args"`
	took        time.Duration
}

// answer is the text the model reads: a plain string, or the output of
// a result with a title and metadata.
func (r checkRun) answer(t *testing.T) (string, checkMeta) {
	t.Helper()
	var s string
	if json.Unmarshal(r.Result, &s) == nil {
		return s, checkMeta{}
	}
	var res struct {
		Title    string    `json:"title"`
		Output   string    `json:"output"`
		Metadata checkMeta `json:"metadata"`
	}
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatalf("the tool's result %s: %v", r.Result, err)
	}
	if res.Title != res.Metadata.Command {
		t.Errorf("the result's title %q, want its command %q", res.Title, res.Metadata.Command)
	}
	return res.Output, res.Metadata
}

type checkMeta struct {
	Command string `json:"command"`
	Exit    *int   `json:"exit"`
}

// runCheckTool runs the plugin's check tool as the sandbox's opencode
// loads it, from the baked home, in repo with the command the session
// start resolves for it from mapCheck, and env on top.
func runCheckTool(t *testing.T, repo, mapCheck string, env ...string) checkRun {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	bake := t.TempDir()
	if err := factoryd.AgentDocBake(filepath.Join("..", ".."), bake); err != nil {
		t.Fatal(err)
	}
	driver := filepath.Join(t.TempDir(), "driver.mjs")
	if err := os.WriteFile(driver, []byte(checkDriver), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(node, driver, filepath.Join(bake, "plugins", "check.js"), repo)
	cmd.Env = append(append(os.Environ(), "CHECK_COMMAND="+checkCommandOf(repo, mapCheck)), env...)
	start := time.Now()
	out, err := cmd.Output()
	if err != nil {
		stderr := ""
		if e, ok := err.(*exec.ExitError); ok {
			stderr = string(e.Stderr)
		}
		t.Fatalf("node: %v\n%s", err, stderr)
	}
	var run checkRun
	if err := json.Unmarshal(out, &run); err != nil {
		t.Fatalf("the driver's line %q: %v", out, err)
	}
	run.took = time.Since(start)
	return run
}

// checkRepo is a repository whose root holds a check file with script.
func checkRepo(t *testing.T, script string) string {
	t.Helper()
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "check"), []byte("#!/usr/bin/env bash\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return repo
}

var tookLine = regexp.MustCompile(`^exit (\d+) after \d+s$`)

// A check past its 600 s answers the timeout and the last lines at once,
// and the processes it started end with it: a SIGTERM first, which runs
// their cleanup.
func TestCheckToolTimesOut(t *testing.T) {
	repo := checkRepo(t, "trap 'echo cleaned > cleaned' TERM\necho started\nsleep 30 &\necho $! > sleeper\necho waiting\nwait\n")
	run := runCheckTool(t, repo, "", "CHECK_TEST_TIMEOUT_MS=300")
	answer, meta := run.answer(t)
	if want := "timed out after 600s\nstarted\nwaiting\nfix the cause and run check again"; answer != want {
		t.Fatalf("answer = %q, want %q", answer, want)
	}
	if meta.Exit != nil {
		t.Errorf("metadata exit %d, want none", *meta.Exit)
	}
	if run.took > 10*time.Second {
		t.Errorf("the timed-out check answered after %s", run.took)
	}
	b, err := os.ReadFile(filepath.Join(repo, "sleeper"))
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	fmt.Sscan(string(b), &pid)
	// a sleep the signal ended stays a zombie where the pod's first process
	// reaps no orphan: it runs no more, and kill still finds it
	runs := func() bool {
		if syscall.Kill(pid, 0) != nil {
			return false
		}
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		return err != nil || !strings.HasPrefix(string(stat)[strings.LastIndexByte(string(stat), ')')+1:], " Z ")
	}
	for deadline := time.Now().Add(5 * time.Second); runs(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the check's sleep %d outlived its timeout", pid)
		}
	}
	if b, err := os.ReadFile(filepath.Join(repo, "cleaned")); err != nil || string(b) != "cleaned\n" {
		t.Errorf("the check's TERM trap left %q, %v; want it run", b, err)
	}
}

// checkCommandOf is the command a session start resolves: the repository's own check file, else the map's.
func checkCommandOf(dir, mapCheck string) string {
	if fi, err := os.Stat(filepath.Join(dir, "check")); err == nil && fi.Mode().IsRegular() {
		return "bash check changed"
	}
	return mapCheck
}

// A root check file runs bash check changed, whatever the map names, under a
// 600 s timer. Its answer is the exit, the output's lines and what to do next.
func TestCheckToolAnswersTheExitAndTheLastLines(t *testing.T) {
	for name, tc := range map[string]struct {
		script, mapCheck string
		exit             int
		lines            []string
	}{
		"passes": {"echo \"mode: $1\"\necho all green\n", "go test ./...", 0,
			[]string{"mode: changed", "all green", "passed: end the session with your last message"}},
		"fails": {"echo '--- FAIL: TestSum'\necho '    sum_test.go:9: 2+2 = 5' >&2\necho FAIL\nexit 1\n", "", 1,
			[]string{"--- FAIL: TestSum", "    sum_test.go:9: 2+2 = 5", "FAIL", "fix the cause and run check again"}},
	} {
		run := runCheckTool(t, checkRepo(t, tc.script), tc.mapCheck)
		answer, meta := run.answer(t)
		lines := strings.Split(answer, "\n")
		if m := tookLine.FindStringSubmatch(lines[0]); m == nil || m[1] != fmt.Sprint(tc.exit) || !slices.Equal(lines[1:], tc.lines) {
			t.Errorf("%s: answer = %q", name, answer)
		}
		if meta.Command != "bash check changed" || meta.Exit == nil || *meta.Exit != tc.exit {
			t.Errorf("%s: metadata = %+v, want bash check changed and exit %d", name, meta, tc.exit)
		}
		if !slices.Contains(run.Timers, 600000) {
			t.Errorf("%s: timers %v, want one of 600000 ms", name, run.Timers)
		}
	}
}
