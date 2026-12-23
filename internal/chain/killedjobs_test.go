package chain_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

const (
	check   = "pr / check (pull_request)"
	jobPath = "/sf/repo/actions/runs/7/jobs/0"
	killed  = "go vet ./...\nsignal: killed\n"
)

// killedRun is a red head whose check points at job 11 of run 7, failed at
// attempt 1 with log.
func killedRun(t *testing.T, cluster bool, log string) *gateRig {
	t.Helper()
	r := newGateRig(t, cluster)
	r.status("failure", check, jobPath)
	r.run(7, red(11, "check", "failure", log))
	return r
}

// passes lets job 11's re-run pass once it is asked: the check turns green
// while Forgejo lists the re-run queued, so no read of the gate falls between
// a green job and its status.
func (r *gateRig) passes() {
	r.after(1, http.MethodPost, r.rerunPath(11), func() {
		r.statusAt(r.head, "success", check, jobPath)
	})
}

// failsAt lets job 11's n-th re-run fail with log at its attempt n+1.
func (r *gateRig) failsAt(n int, log string) {
	r.after(n, http.MethodPost, r.rerunPath(11), func() {
		r.edit(11, func(j *forgetest.Job) {
			j.Status = "failure"
			j.Logs[fmt.Sprint(j.Attempt)] = log
		})
	})
}

func (r *gateRig) reruns(id int64) int { return r.requests(http.MethodPost, r.rerunPath(id)) }

// redWith asserts a red verdict whose second finding is note, after reruns
// re-runs of job 11.
func redWith(t *testing.T, r *gateRig, res activityio.ChecksResult, reruns int, note string) {
	t.Helper()
	if res.State != activityio.ChecksFailure || len(res.Findings) != 2 || res.Findings[1] != note {
		t.Fatalf("result = %+v, want failure ending in %q", res, note)
	}
	if n := r.reruns(11); n != reruns {
		t.Fatalf("%d re-runs asked, want %d", n, reruns)
	}
}

// plainRed asserts a red verdict with its check's finding alone and no re-run.
func plainRed(t *testing.T, r *gateRig, res activityio.ChecksResult) {
	t.Helper()
	if res.State != activityio.ChecksFailure || len(res.Findings) != 1 || r.reruns(11) != 0 {
		t.Fatalf("result = %+v, re-runs %d, want failure with the plain finding and no re-run", res, r.reruns(11))
	}
}

func reran(attempts ...int) []any {
	var out []any
	for _, a := range attempts {
		out = append(out, map[string]any{"job": "check", "run": 7.0, "attempt": float64(a)})
	}
	return out
}

// A job killed at its first attempt, by a kill marker or by a runner that
// died with its log cut, is re-run once; the gate waits while the re-run
// runs, the status still red, and answers success when it passes, the
// re-run in the step's detail.
func TestAKilledJobIsRerunOnceAndPasses(t *testing.T) {
	cut := "2026-11-11T09:00:00.0000000Z ok  \tpkg/a\t1.2s\n2026-11-11T09:00:01.0000000Z ok  \tpkg/b\t3.4s\n"
	for name, log := range map[string]string{"a kill marker": killed, "a runner that died": cut} {
		r := killedRun(t, false, log)
		r.passes()
		if res := r.waitChecks(); res.State != activityio.ChecksSuccess || len(res.Findings) != 0 {
			t.Fatalf("%s: result = %+v, want success", name, res)
		}
		if n := r.reruns(11); n != 1 {
			t.Fatalf("%s: %d re-runs asked, want 1", name, n)
		}
		if got := r.timelineStep("checks")["reran"]; !reflect.DeepEqual(got, reran(2)) {
			t.Fatalf("%s: detail reran = %v, want %v", name, got, reran(2))
		}
	}
}

// The re-run ends red: killed again, by any marker or a cut log, or by a
// test. No second re-run follows; the finding names the kill or reads as a
// test failure.
func TestARerunThatEndsRedGetsNoSecond(t *testing.T) {
	again := func(marker string) string {
		return `job "check" of CI run 7 was killed again (` + marker + `) at attempt 2, its one re-run: no second re-run follows`
	}
	for name, tc := range map[string]struct{ log, want string }{
		"killed again": {killed, again("signal: killed")},
		"oom":          {"OOMKilled\n", again("OOMKilled")},
		"exit 137":     {"exit code 137\n", again("exit code 137")},
		"runner died":  {"2026-11-11T09:00:00.0000000Z ok  \tpkg/a\t1.2s\n", again("the runner died: its log holds no closing line and no FAIL line")},
		"real failure": {"--- FAIL: TestX\nFAIL\n", `job "check" of CI run 7 failed again at attempt 2, its re-run: a test failure, not a kill`},
	} {
		t.Run(name, func(t *testing.T) {
			r := killedRun(t, false, killed)
			r.failsAt(1, tc.log)
			redWith(t, r, r.waitChecks(), 1, tc.want)
		})
	}
}

// A red job whose log ends with the runner's closing line or a FAIL line
// failed for itself: no re-run. So is a job a human cancelled, a test
// whose own indented output prints a kill marker, and a job whose log
// cannot be read.
func TestAJobThatEndedItselfIsNotRerun(t *testing.T) {
	for name, tc := range map[string]struct {
		status  string
		attempt int64
		log     string
	}{
		"a test failure":      {"failure", 1, "--- FAIL: TestX\nFAIL\tpkg/x\t600.244s\nFAIL\n2026-11-11T09:00:02.0000000Z \U0001F3C1  Job failed\nJob 'test' failed\n"},
		"a lint failure":      {"failure", 1, "x.go:3: unused\n2026-11-11T09:00:02.0000000Z \U0001F3C1  Job failed\n"},
		"a bare FAIL":         {"failure", 1, "ok  \tpkg/a\t1s\nFAIL\tpkg/b\t2s\n"},
		"cancelled":           {"cancelled", 1, killed},
		"a test printing one": {"failure", 1, "--- FAIL: TestExec\n    exec_test.go:9: signal: killed\n    exec_test.go:10: exit status 137\nFAIL\n"},
		"an unreadable log":   {"failure", 1, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, false)
			r.status("failure", check, jobPath)
			j := red(11, "check", tc.status, "")
			j.Attempt = tc.attempt
			if tc.log != "" {
				j.Logs[fmt.Sprint(tc.attempt)] = tc.log
			}
			r.run(7, j)
			plainRed(t, r, r.waitChecks())
		})
	}
}

// A red job past its first attempt, whoever asked for its re-run, is run
// no third time, and the finding names its second try.
func TestAJobRedAgainAtItsReRunIsNamedAndNotRerun(t *testing.T) {
	r := newGateRig(t, false)
	r.status("failure", check, jobPath)
	j := red(11, "check", "failure", "")
	j.Attempt, j.Logs["2"] = 2, killed
	r.run(7, j)
	redWith(t, r, r.waitChecks(), 0, `job "check" of CI run 7 failed again at attempt 2, its re-run`)
}

// Text built from a Forgejo error reaches the gate's findings scrubbed.
func TestForgejosErrorsReachTheFindingsScrubbed(t *testing.T) {
	leak := `{"message":"https://user:pass@host/x Authorization: Bearer abcdefghijklmnopqrstuvwx"}`
	for name, setup := range map[string]func(*forgetest.Forgejo){
		"the rerun fails": func(f *forgetest.Forgejo) {
			f.Fail("POST /api/v1/repos/sf/repo/actions/jobs/11/rerun", http.StatusUnprocessableEntity, leak)
		},
		"the runs fail": func(f *forgetest.Forgejo) {
			f.Fail("GET /api/v1/repos/sf/repo/actions/runs", http.StatusUnprocessableEntity, leak)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := killedRun(t, false, killed)
			setup(r.fj)
			res := r.waitChecks()
			text := strings.Join(res.Findings, "\n")
			if res.State != activityio.ChecksFailure || !strings.Contains(text, "killed") || strings.Contains(text, "pass@") || strings.Contains(text, "abcdefghijklmnop") {
				t.Fatalf("findings = %q, want the kill named and both secrets masked", text)
			}
		})
	}
}

var guard = kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleGuardKill, At: time.Date(2026, 11, 23, 10, 5, 0, 0, time.UTC)}

// A log longer than the tail the gate reads names its runner on its head's
// first line: the gate reads the head for it and never trusts the tail,
// whose first line here is a forged opening line of another runner. A head
// that cannot be read names no runner, and the kill keeps its one re-run.
func TestTheRunnerIsReadAtTheHeadOfALongLog(t *testing.T) {
	long := func(r *gateRig) string {
		forged := openedBy(r.uuid(9), "")
		tail := forged + strings.Repeat("o", 64<<10-len(forged)-len("signal: killed\n")-1) + "\nsignal: killed\n"
		return openedBy(r.uuid(1), "ok  \tpkg/a\t1.2s\n") + tail
	}
	r := newGateRig(t, true)
	r.status("failure", check, jobPath)
	r.run(7, red(11, "check", "failure", long(r)))
	r.death(r.uuid(1), guard)
	r.death(r.uuid(9), kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleMemoryLimit})
	r.passes()
	logs := captureLog(t)
	if res := r.waitChecks(); res.State != activityio.ChecksSuccess || r.reruns(11) != 1 {
		t.Fatalf("result = %+v, re-runs %d, want success after one re-run", res, r.reruns(11))
	}
	note := `job "check" of CI run 7: the platform ended its pod (the node's memory guard killed the pod), so a re-run follows`
	if !strings.Contains(logs.String(), note) || r.requests(http.MethodGet, "/api/v1/repos/sf/repo/actions/jobs/11/logs") != 2 {
		t.Fatalf("log reads %d, log:\n%s\nwant the tail and the head read, and the platform's note", r.requests(http.MethodGet, "/api/v1/repos/sf/repo/actions/jobs/11/logs"), logs)
	}

	r = newGateRig(t, true)
	r.status("failure", check, jobPath)
	log := long(r)
	r.run(7, red(11, "check", "failure", log))
	r.death(r.uuid(1), kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleMemoryLimit})
	r.fj.Handle("GET /api/v1/repos/sf/repo/actions/jobs/11/logs", func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Range") == "" {
			http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusPartialContent)
		fmt.Fprint(w, log[len(log)-64<<10:])
	})
	r.passes()
	logs = captureLog(t)
	if res := r.waitChecks(); res.State != activityio.ChecksSuccess || r.reruns(11) != 1 {
		t.Fatalf("an unreadable head: result = %+v, re-runs %d, want success after the one re-run", res, r.reruns(11))
	}
	if !strings.Contains(logs.String(), "head of the log of job check") {
		t.Fatalf("log:\n%s\nwant the head's failed read", logs)
	}
}
