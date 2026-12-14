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

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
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

// The tool takes no argument and carries the pinned description.
func TestCheckToolTakesNothing(t *testing.T) {
	run := runCheckTool(t, checkRepo(t, "exit 0\n"), "")
	want, _ := prompts.ToolText("check")
	if run.Description != want || len(run.Args) != 0 {
		t.Fatalf("description %q, args %v; want %q and none", run.Description, run.Args, want)
	}
}

// A root check file runs bash check changed, whatever the map names, in
// the foreground under a 600 s timer; its exit 0 answers the exit, the
// output and the pass line.
func TestCheckToolPassesOnTheCheckFile(t *testing.T) {
	run := runCheckTool(t, checkRepo(t, "echo \"mode: $1\"\necho all green\n"), "go test ./...")
	answer, meta := run.answer(t)
	lines := strings.Split(answer, "\n")
	if len(lines) != 4 || !tookLine.MatchString(lines[0]) || tookLine.FindStringSubmatch(lines[0])[1] != "0" ||
		!slices.Equal(lines[1:], []string{"mode: changed", "all green", "passed: end the session with your last message"}) {
		t.Fatalf("answer = %q", answer)
	}
	if meta.Command != "bash check changed" || meta.Exit == nil || *meta.Exit != 0 {
		t.Errorf("metadata = %+v, want bash check changed and exit 0", meta)
	}
	if !slices.Contains(run.Timers, 600000) {
		t.Errorf("timers %v, want one of 600000 ms", run.Timers)
	}
}

// A failing check answers its exit and its last lines, and the fix line.
func TestCheckToolFailsWithItsLastLines(t *testing.T) {
	run := runCheckTool(t, checkRepo(t, "echo '--- FAIL: TestSum'\necho '    sum_test.go:9: 2+2 = 5' >&2\necho FAIL\nexit 1\n"), "")
	answer, meta := run.answer(t)
	lines := strings.Split(answer, "\n")
	if len(lines) != 5 || !tookLine.MatchString(lines[0]) || tookLine.FindStringSubmatch(lines[0])[1] != "1" ||
		!slices.Equal(lines[1:], []string{"--- FAIL: TestSum", "    sum_test.go:9: 2+2 = 5", "FAIL", "fix the cause and run check again"}) {
		t.Fatalf("answer = %q", answer)
	}
	if meta.Exit == nil || *meta.Exit != 1 {
		t.Errorf("metadata = %+v, want exit 1", meta)
	}
}

// Without a check file the map's command runs.
func TestCheckToolRunsTheMapsCommand(t *testing.T) {
	repo := t.TempDir()
	for name, text := range map[string]string{
		"go.mod":      "module m\n\ngo 1.21\n",
		"sum.go":      "package m\n\nfunc Sum(a, b int) int { return a + b }\n",
		"sum_test.go": "package m\n\nimport \"testing\"\n\nfunc TestSum(t *testing.T) {\n\tif Sum(2, 2) != 4 {\n\t\tt.Fatal(Sum(2, 2))\n\t}\n}\n",
	} {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	answer, meta := runCheckTool(t, repo, "go test ./...").answer(t)
	lines := strings.Split(answer, "\n")
	if len(lines) != 3 || tookLine.FindStringSubmatch(lines[0]) == nil || tookLine.FindStringSubmatch(lines[0])[1] != "0" ||
		!strings.HasPrefix(lines[1], "ok  \tm\t") || lines[2] != "passed: end the session with your last message" {
		t.Fatalf("answer = %q", answer)
	}
	if meta.Command != "go test ./..." {
		t.Errorf("metadata = %+v, want the map's command", meta)
	}
}

// With neither a check file nor a map's command the tool refuses, naming
// what to do instead.
func TestCheckToolRefusesWithoutACommand(t *testing.T) {
	answer, meta := runCheckTool(t, t.TempDir(), "").answer(t)
	if want := "check: this repository names no check command: run its tests the way its CI does"; answer != want || meta != (checkMeta{}) {
		t.Fatalf("answer = %q, %+v; want %q alone", answer, meta, want)
	}
}

// A check that runs longer than a fraction of a second still has its full 600 s. The
// timeout belongs to the check, not to whatever else the driver accelerates.
func TestCheckToolKeepsItsTimeoutWhileTheCheckRuns(t *testing.T) {
	run := runCheckTool(t, checkRepo(t, "sleep 1\necho done\n"), "")
	answer, meta := run.answer(t)
	if want := "exit 0 after 1s\ndone\npassed: end the session with your last message"; answer != want {
		t.Fatalf("answer = %q, want %q", answer, want)
	}
	if meta.Exit == nil || *meta.Exit != 0 {
		t.Errorf("metadata exit %v, want 0", meta.Exit)
	}
	if run.took < time.Second {
		t.Errorf("the check answered after %s, want it ran its second", run.took)
	}
}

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

// A long output is cut as the bash tool cuts it: at most 2000 lines and 51200 bytes. The
// answer holds the output's first and last lines, around the line that marks the cut.
func TestCheckToolCutsALongOutput(t *testing.T) {
	whole := func(answer string) (lines []string, saved string) {
		t.Helper()
		lines = strings.Split(answer, "\n")
		path, ok := strings.CutPrefix(lines[1], "Full output saved to: ")
		if len(lines) < 4 || !ok || filepath.Dir(path) != filepath.Clean(os.TempDir()) {
			t.Fatalf("answer opens %q, want the exit and the saved file under %s", lines[:min(2, len(lines))], os.TempDir())
		}
		t.Cleanup(func() { os.Remove(path) })
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return lines, string(b)
	}
	// 1996 lines of room: the first 998 and the last 998 of 3000
	answer, _ := runCheckTool(t, checkRepo(t, "for i in $(seq 1 3000); do echo \"line $i\"; done\nexit 2\n"), "").answer(t)
	lines, saved := whole(answer)
	var all strings.Builder
	for i := 1; i <= 3000; i++ {
		fmt.Fprintf(&all, "line %d\n", i)
	}
	if len(lines) != 2000 || tookLine.FindStringSubmatch(lines[0]) == nil || tookLine.FindStringSubmatch(lines[0])[1] != "2" ||
		lines[2] != "line 1" || lines[999] != "line 998" || lines[1000] != "...output truncated..." ||
		lines[1001] != "line 2003" || lines[1998] != "line 3000" || lines[1999] != "fix the cause and run check again" {
		t.Fatalf("the answer holds %d lines: %q … %q … %q", len(lines), lines[:3], lines[998:1002], lines[len(lines)-2:])
	}
	if saved != all.String() {
		t.Errorf("the saved file holds %d bytes, want the whole output's %d", len(saved), all.Len())
	}
	// 100 lines of 2000 bytes: each half of the room the other four lines
	// leave, about 25,500 bytes, holds 12 of them, 24,011 bytes with the
	// newlines between them; 13, 26,012 bytes, would not fit
	answer, _ = runCheckTool(t, checkRepo(t, "for i in $(seq -w 1 100); do printf '%s%01997d\\n' $i 0; done\nexit 2\n"), "").answer(t)
	lines, saved = whole(answer)
	if len(answer) > 51200 || len(lines) != 28 || lines[2] != "001"+strings.Repeat("0", 1997) || lines[13] != "012"+strings.Repeat("0", 1997) ||
		lines[14] != "...output truncated..." || lines[15] != "089"+strings.Repeat("0", 1997) || lines[26] != "100"+strings.Repeat("0", 1997) || len(saved) != 100*2001 {
		t.Fatalf("the answer holds %d bytes in %d lines, the first output line %.8q, the file %d bytes", len(answer), len(lines), lines[2], len(saved))
	}
}

// A second call while a check runs is refused with the state and the
// action, and the first answers as it would alone.
func TestCheckToolRunsOneCheckAtATime(t *testing.T) {
	run := runCheckTool(t, checkRepo(t, "sleep 1\necho done\n"), "", "CHECK_TEST_CALLS=2")
	answer, _ := run.answer(t)
	if lines := strings.Split(answer, "\n"); len(lines) != 3 || lines[1] != "done" || lines[2] != "passed: end the session with your last message" ||
		!slices.Equal(run.Others, []string{"check: a check is running: wait for its answer"}) {
		t.Fatalf("answers %q and %q", answer, run.Others)
	}
}

// A cut output whose file cannot be written names no file: the answer says
// the whole output could not be saved, and why.
func TestCheckToolSaysWhenTheOutputCannotBeSaved(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	answer, _ := runCheckTool(t, checkRepo(t, "for i in $(seq 1 3000); do echo \"line $i\"; done\nexit 2\n"), "", "TMPDIR="+missing).answer(t)
	lines := strings.Split(answer, "\n")
	if len(lines) != 2000 || !strings.HasPrefix(lines[1], "Full output could not be saved: ENOENT: no such file or directory, open '"+missing+"/check-") ||
		lines[2] != "line 1" || lines[1000] != "...output truncated..." || lines[1001] != "line 2003" || lines[1999] != "fix the cause and run check again" {
		t.Fatalf("the answer holds %d lines: %q … %q", len(lines), lines[:min(4, len(lines))], lines[len(lines)-1])
	}
}

// A command whose process cannot start (no bash, a directory gone)
// names that state and its error, not an exit it never had.
func TestCheckToolSaysWhenItCannotStart(t *testing.T) {
	answer, meta := runCheckTool(t, filepath.Join(t.TempDir(), "gone"), "true").answer(t)
	lines := strings.Split(answer, "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "the command failed to start: Error: spawn") ||
		lines[1] != strings.TrimPrefix(lines[0], "the command failed to start: ") || lines[2] != "fix the cause and run check again" {
		t.Fatalf("answer = %q", answer)
	}
	if meta.Command != "true" || meta.Exit != nil {
		t.Errorf("metadata = %+v, want true and no exit", meta)
	}
}

// An output that fits leaves no file behind: the answer names none.
func TestCheckToolSavesNothingWhole(t *testing.T) {
	before, _ := filepath.Glob(filepath.Join(os.TempDir(), "check-*.log"))
	answer, _ := runCheckTool(t, checkRepo(t, "echo short\n"), "").answer(t)
	after, _ := filepath.Glob(filepath.Join(os.TempDir(), "check-*.log"))
	if strings.Contains(answer, "Full output saved") || len(after) != len(before) {
		t.Fatalf("answer %q, files %d before and %d after", answer, len(before), len(after))
	}
}

// checkCommandOf is the command a session start resolves: the repository's own check file, else the map's.
func checkCommandOf(dir, mapCheck string) string {
	if fi, err := os.Stat(filepath.Join(dir, "check")); err == nil && fi.Mode().IsRegular() {
		return "bash check changed"
	}
	return mapCheck
}
