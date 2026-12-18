package agentdoc_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// checkDriver loads the baked check plugin under node and calls its tool
// once in the repository it is given. The check tool's 600 s timer fires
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
const aborter = new AbortController()
const abortAfter = Number(process.env.CHECK_TEST_ABORT_MS) || null
if (abortAfter) later(() => aborter.abort(), abortAfter)
const result = await tool.execute({}, { directory: repo, worktree: repo, abort: aborter.signal, metadata() {} })
console.log(JSON.stringify({ result, timers }))
`

type checkRun struct {
	Result json.RawMessage `json:"result"`
	Timers []int           `json:"timers"`
	took   time.Duration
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
// start resolves for it, and env on top.
func runCheckTool(t *testing.T, repo string, env ...string) checkRun {
	t.Helper()
	var run checkRun
	start := time.Now()
	runPlugin(t, "check.js", checkDriver, &run, append([]string{"CHECK_COMMAND=" + checkCommandOf(repo)}, env...), repo)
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
	run := runCheckTool(t, repo, "CHECK_TEST_TIMEOUT_MS=300")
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

// checkCommandOf is the command a session start resolves: the repository's own check file, else none.
func checkCommandOf(dir string) string {
	if fi, err := os.Stat(filepath.Join(dir, "check")); err == nil && fi.Mode().IsRegular() {
		return "bash check changed"
	}
	return ""
}

// A root check file runs bash check changed under a 600 s timer. Its answer
// is the exit, the output's lines and what to do next.
func TestCheckToolAnswersTheExitAndTheLastLines(t *testing.T) {
	for name, tc := range map[string]struct {
		script string
		exit   int
		lines  []string
	}{
		"passes": {"echo \"mode: $1\"\necho all green\n", 0,
			[]string{"mode: changed", "all green", "passed: end the session with your last message"}},
		"fails": {"echo '--- FAIL: TestSum'\necho '    sum_test.go:9: 2+2 = 5' >&2\necho FAIL\nexit 1\n", 1,
			[]string{"--- FAIL: TestSum", "    sum_test.go:9: 2+2 = 5", "FAIL", "fix the cause and run check again"}},
	} {
		run := runCheckTool(t, checkRepo(t, tc.script))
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

// A script whose modes line names fix runs bash check fix before the check, its output unseen by the
// model; a script without the mode runs the check alone.
func TestCheckToolRunsFixOnlyWhereTheScriptHasTheMode(t *testing.T) {
	body := "echo \"$1\" >>calls\n[ \"$1\" = fix ] && echo fixed-a-file\necho \"mode: $1\"\n"
	for name, tc := range map[string]struct {
		modes string
		calls string
	}{
		"with fix":    {"# modes: static changed test fix\n", "fix\nchanged\n"},
		"without fix": {"# modes: static changed test\n", "changed\n"},
		"no modes":    {"", "changed\n"},
	} {
		repo := checkRepo(t, tc.modes+body)
		answer, _ := runCheckTool(t, repo).answer(t)
		if want := "mode: changed\npassed: end the session with your last message"; !strings.HasSuffix(answer, want) || strings.Contains(answer, "fixed-a-file") {
			t.Errorf("%s: answer = %q, want the check's output alone, ending %q", name, answer, want)
		}
		if calls, _ := os.ReadFile(filepath.Join(repo, "calls")); string(calls) != tc.calls {
			t.Errorf("%s: the script ran with %q, want %q", name, calls, tc.calls)
		}
	}
}

// A fix that fails or runs past its time does not stop the check: its output stays unseen and the check's verdict is the answer.
func TestCheckToolRunsTheCheckAfterAFixThatFailsOrTimesOut(t *testing.T) {
	for name, tc := range map[string]struct {
		fix string
		env []string
	}{
		"fails":     {"echo fix-broke\nexit 3\n", nil},
		"times out": {"echo fix-hangs\nsleep 30 &\nwait\n", []string{"CHECK_TEST_TIMEOUT_MS=300"}},
	} {
		repo := checkRepo(t, "# modes: static changed fix\nif [ \"$1\" = fix ]; then\n"+tc.fix+"fi\necho \"mode: $1\"\n")
		answer, meta := runCheckTool(t, repo, tc.env...).answer(t)
		if want := "mode: changed\npassed: end the session with your last message"; !strings.HasSuffix(answer, want) || strings.Contains(answer, "fix-") {
			t.Errorf("%s: answer = %q, want the check's output alone, ending %q", name, answer, want)
		}
		if meta.Exit == nil || *meta.Exit != 0 {
			t.Errorf("%s: metadata = %+v, want the check's exit 0", name, meta)
		}
	}
}

// An abort during fix ends the call at once: the check does not start.
func TestCheckToolDoesNotRunTheCheckAfterAnAbortDuringFix(t *testing.T) {
	repo := checkRepo(t, "# modes: static changed fix\nif [ \"$1\" = fix ]; then\nsleep 30 &\nwait\nfi\necho \"$1\" >>calls\n")
	run := runCheckTool(t, repo, "CHECK_TEST_ABORT_MS=300")
	if run.took > 10*time.Second {
		t.Errorf("the aborted call answered after %s", run.took)
	}
	if calls, err := os.ReadFile(filepath.Join(repo, "calls")); err == nil {
		t.Errorf("the check ran after the abort: %q", calls)
	}
}
