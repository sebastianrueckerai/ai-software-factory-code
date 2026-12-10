package chain_test

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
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
func redWith(t *testing.T, r *gateRig, res factoryd.ChecksResult, reruns int, note string) {
	t.Helper()
	if res.State != factoryd.ChecksFailure || len(res.Findings) != 2 || res.Findings[1] != note {
		t.Fatalf("result = %+v, want failure ending in %q", res, note)
	}
	if n := r.reruns(11); n != reruns {
		t.Fatalf("%d re-runs asked, want %d", n, reruns)
	}
}

// plainRed asserts a red verdict with its check's finding alone and no re-run.
func plainRed(t *testing.T, r *gateRig, res factoryd.ChecksResult) {
	t.Helper()
	if res.State != factoryd.ChecksFailure || len(res.Findings) != 1 || r.reruns(11) != 0 {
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
		if res := r.waitChecks(); res.State != factoryd.ChecksSuccess || len(res.Findings) != 0 {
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
// failed for itself: no re-run. So is a job already past its first attempt
// (a human's re-run), a job a human cancelled, a test whose own indented
// output prints a kill marker, and a job whose log cannot be read.
func TestAJobThatEndedItselfIsNotRerun(t *testing.T) {
	for name, tc := range map[string]struct {
		status  string
		attempt int64
		log     string
	}{
		"a test failure":      {"failure", 1, "--- FAIL: TestX\nFAIL\tpkg/x\t600.244s\nFAIL\n2026-11-11T09:00:02.0000000Z \U0001F3C1  Job failed\nJob 'test' failed\n"},
		"a lint failure":      {"failure", 1, "x.go:3: unused\n2026-11-11T09:00:02.0000000Z \U0001F3C1  Job failed\n"},
		"a bare FAIL":         {"failure", 1, "ok  \tpkg/a\t1s\nFAIL\tpkg/b\t2s\n"},
		"attempt two":         {"failure", 2, killed},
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

// A real test failure is red at the first read of the status, with no
// re-run, even while a sibling job still runs.
func TestAFailingTestIsRedAtOnceBesideARunningSibling(t *testing.T) {
	r := newGateRig(t, false)
	r.status("failure", check, jobPath)
	sibling := red(14, "image-build", "running", "")
	r.run(7, red(11, "check", "failure", "--- FAIL: TestX\n    x_test.go:9: got 1, want 2\nFAIL\n"), sibling)
	plainRed(t, r, r.waitChecks())
	if n := r.requests(http.MethodGet, r.statusPath()); n != 1 {
		t.Fatalf("the head's status read %d times, want once: the verdict came at the first read", n)
	}
}

// A killed job is re-run once however many failing checks point at its
// run; a status of another system's target names no run.
func TestAKilledJobIsRerunOnceForEveryCheckOfItsRun(t *testing.T) {
	r := killedRun(t, false, killed)
	r.status("failure", "pr / check-2 (pull_request)", "/sf/repo/actions/runs/7/jobs/0")
	r.status("failure", "external", "https://ci.example/builds/7")
	r.after(1, http.MethodPost, r.rerunPath(11), func() {
		for _, c := range []string{check, "pr / check-2 (pull_request)", "external"} {
			r.statusAt(r.head, "success", c, "")
		}
	})
	if res := r.waitChecks(); res.State != factoryd.ChecksSuccess || r.reruns(11) != 1 {
		t.Fatalf("result = %+v, re-runs %d, want success after one re-run", res, r.reruns(11))
	}
}

// Without a re-run on offer (404 or 403 on the rerun, or a run Forgejo
// does not list) the check is red, naming the kill and the missing re-run.
// A run not listed whose log cannot be read either is red as it stands.
func TestAKillWithoutARerunOnOfferIsNamed(t *testing.T) {
	const none = `job "check" of CI run 7 was killed (signal: killed) and no re-run was offered: forgejo has no rerun API, or the project's Actions token lacks the right`
	unlisted := func(f *forgetest.Forgejo) {
		f.Handle("GET /api/v1/repos/sf/repo/actions/runs", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"workflow_runs":[],"total_count":0}`)
		})
	}
	for name, tc := range map[string]struct {
		setup func(*forgetest.Forgejo)
		want  string
	}{
		"rerun 404": {func(f *forgetest.Forgejo) {
			f.Fail("POST /api/v1/repos/sf/repo/actions/jobs/11/rerun", http.StatusNotFound, `{"message":"not found"}`)
		}, none},
		"rerun 403": {func(f *forgetest.Forgejo) {
			f.Fail("POST /api/v1/repos/sf/repo/actions/jobs/11/rerun", http.StatusForbidden, `{"message":"forbidden"}`)
		}, none},
		"run unlisted": {unlisted, `check "pr / check (pull_request)" was killed (signal: killed) and no re-run was offered: CI run 7 is not readable (forgejo lists no run 7)`},
	} {
		t.Run(name, func(t *testing.T) {
			r := killedRun(t, false, killed)
			tc.setup(r.fj)
			if res := r.waitChecks(); res.State != factoryd.ChecksFailure || len(res.Findings) != 2 || res.Findings[1] != tc.want {
				t.Fatalf("result = %+v, want failure ending in %q", res, tc.want)
			}
		})
	}
	r := newGateRig(t, false)
	r.status("failure", check, jobPath)
	r.run(7, red(11, "check", "failure", ""))
	unlisted(r.fj)
	plainRed(t, r, r.waitChecks())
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
			if res.State != factoryd.ChecksFailure || !strings.Contains(text, "killed") || strings.Contains(text, "pass@") || strings.Contains(text, "abcdefghijklmnop") {
				t.Fatalf("findings = %q, want the kill named and both secrets masked", text)
			}
		})
	}
}

// A re-run asked for while Forgejo still lists the killed attempt, failed
// or already running under its old number, is not asked again: the gate
// waits for the attempt it asked for.
func TestARerunIsNotAskedTwiceWhileForgejoListsTheOldAttempt(t *testing.T) {
	r := killedRun(t, false, killed)
	r.fj.Handle("POST /api/v1/repos/sf/repo/actions/jobs/11/rerun", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	})
	polls := func(n int) {
		for reads := r.requests(http.MethodGet, r.statusPath()); r.requests(http.MethodGet, r.statusPath()) < reads+n; {
			time.Sleep(5 * time.Millisecond)
		}
	}
	r.after(1, http.MethodPost, r.rerunPath(11), func() {
		polls(3)
		r.edit(11, func(j *forgetest.Job) { j.Status = "running" })
		polls(3)
		r.statusAt(r.head, "success", check, jobPath)
	})
	if res := r.waitChecks(); res.State != factoryd.ChecksSuccess || r.reruns(11) != 1 {
		t.Fatalf("result = %+v, re-runs %d, want success after exactly one re-run", res, r.reruns(11))
	}
}

// A card of a repository that is no project's reads no job: its red check
// stands as it is, and its merge request names no test.
func TestACardOfNoProjectReadsNoJob(t *testing.T) {
	r := newGateRigIn(t, false, "sf/other")
	r.status("failure", check, "/sf/other/actions/runs/7/jobs/0")
	r.run(7, red(11, "check", "failure", killed))
	plainRed(t, r, r.waitChecks())
	entries(t, r.requestApproval(true), 0)
	if n := r.requests(http.MethodGet, "/api/v1/repos/sf/other/actions/jobs/11/logs"); n != 0 {
		t.Fatalf("logs read %d times, want none", n)
	}
}

var guard = factoryd.DeathRecord{Class: factoryd.DeathPlatform, Rule: factoryd.RuleGuardKill, At: time.Date(2026, 11, 23, 10, 5, 0, 0, time.UTC)}

// A job killed when the platform ended its pod is re-run at attempts 1 and
// 2 with the platform's note; at attempt 3 it is red and says no further
// re-run follows. A red job with no kill marker is not re-run, whatever
// its runner's record says.
func TestAPlatformKillIsRerunTwice(t *testing.T) {
	r := newGateRig(t, true)
	r.status("failure", check, jobPath)
	r.run(7, red(11, "check", "failure", openedBy(r.uuid(1), killed)))
	for n := 1; n <= 3; n++ {
		r.death(r.uuid(n), guard)
	}
	r.failsAt(1, openedBy(r.uuid(2), killed))
	r.failsAt(2, openedBy(r.uuid(3), killed))
	logs := captureLog(t)
	redWith(t, r, r.waitChecks(), 2,
		`job "check" of CI run 7: the platform ended its pod again (the node's memory guard killed the pod) at attempt 3: no further re-run follows`)
	note := `job "check" of CI run 7: the platform ended its pod (the node's memory guard killed the pod), so a re-run follows`
	if n := strings.Count(logs.String(), note); n != 2 {
		t.Fatalf("the platform's note logged %d times, want 2:\n%s", n, logs)
	}
	if got := r.timelineStep("checks")["reran"]; !reflect.DeepEqual(got, reran(2, 3)) {
		t.Fatalf("detail reran = %v, want %v", got, reran(2, 3))
	}

	r = newGateRig(t, true)
	r.status("failure", check, jobPath)
	r.run(7, red(11, "check", "failure", openedBy(r.uuid(1), "--- FAIL: TestX\nFAIL\n")))
	r.death(r.uuid(1), guard)
	plainRed(t, r, r.waitChecks())
}

// A job killed by its own pod's limit is not re-run, and its note names
// the limit and its value when the record holds one. A pod that reached
// its deadline says its time limit.
func TestAnOwnLimitKillIsNotRerun(t *testing.T) {
	for name, tc := range map[string]struct {
		rec  factoryd.DeathRecord
		log  string
		want string
	}{
		"deadline": {factoryd.DeathRecord{Class: factoryd.DeathOwnLimit, Rule: factoryd.RuleDeadline}, "=== RUN   TestSlow\n",
			`job "check" of CI run 7 was killed (the runner died: its log holds no closing line and no FAIL line): the pod reached its time limit, which is the job's own use, so no re-run follows`},
		"memory": {factoryd.DeathRecord{Class: factoryd.DeathOwnLimit, Rule: factoryd.RuleMemoryLimit, Limit: "5Gi"}, killed,
			`job "check" of CI run 7 was killed (signal: killed): the pod reached its 5 GiB memory limit, which is the job's own use, so no re-run follows`},
		"storage": {factoryd.DeathRecord{Class: factoryd.DeathOwnLimit, Rule: factoryd.RuleStorageLimit, Resource: "tmp", Limit: "4Gi"}, killed,
			`job "check" of CI run 7 was killed (signal: killed): the pod passed its 4 GiB storage limit, which is the job's own use, so no re-run follows`},
		"memory, no value": {factoryd.DeathRecord{Class: factoryd.DeathOwnLimit, Rule: factoryd.RuleMemoryLimit}, killed,
			`job "check" of CI run 7 was killed (signal: killed): the pod reached its memory limit, which is the job's own use, so no re-run follows`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, true)
			r.status("failure", check, jobPath)
			r.run(7, red(11, "check", "failure", openedBy(r.uuid(1), tc.log)))
			r.death(r.uuid(1), tc.rec)
			redWith(t, r, r.waitChecks(), 0, tc.want)
		})
	}
}

// A killed job whose runner's record names no cause (class unknown), whose
// log names no runner, or whose record cannot be read keeps the one
// re-run: killed again at attempt 2, it is red with that note.
func TestAKillWithoutACauseKeepsTheOneRerun(t *testing.T) {
	unknown := factoryd.DeathRecord{Class: factoryd.DeathUnknown, Rule: factoryd.RuleNone}
	const again = `job "check" of CI run 7 was killed again (signal: killed) at attempt 2, its one re-run: no second re-run follows`
	for name, setup := range map[string]func(r *gateRig) (first, second string){
		"a record of class unknown": func(r *gateRig) (string, string) {
			r.death(r.uuid(1), unknown)
			r.death(r.uuid(2), unknown)
			return openedBy(r.uuid(1), killed), openedBy(r.uuid(2), killed)
		},
		"a log that names no runner": func(r *gateRig) (string, string) {
			return "Runner ci-job-42 (version:v13.2.1) received task 7 of job check, triggered by event: push\n" + killed, killed
		},
		"a store that cannot be read": func(r *gateRig) (string, string) {
			closed, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, "chainchecks"))
			if err != nil {
				t.Fatal(err)
			}
			closed.Close()
			r.cfg.Cluster = closed
			r.build()
			return openedBy(r.uuid(1), killed), openedBy(r.uuid(2), killed)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, true)
			first, second := setup(r)
			r.status("failure", check, jobPath)
			r.run(7, red(11, "check", "failure", first))
			r.failsAt(1, second)
			redWith(t, r, r.waitChecks(), 1, again)
		})
	}
}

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
	r.death(r.uuid(9), factoryd.DeathRecord{Class: factoryd.DeathOwnLimit, Rule: factoryd.RuleMemoryLimit})
	r.passes()
	logs := captureLog(t)
	if res := r.waitChecks(); res.State != factoryd.ChecksSuccess || r.reruns(11) != 1 {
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
	r.death(r.uuid(1), factoryd.DeathRecord{Class: factoryd.DeathOwnLimit, Rule: factoryd.RuleMemoryLimit})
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
	if res := r.waitChecks(); res.State != factoryd.ChecksSuccess || r.reruns(11) != 1 {
		t.Fatalf("an unreadable head: result = %+v, re-runs %d, want success after the one re-run", res, r.reruns(11))
	}
	if !strings.Contains(logs.String(), "head of the log of job check") {
		t.Fatalf("log:\n%s\nwant the head's failed read", logs)
	}
}

// A killed job whose record is not written yet waits for it: one written
// within the wait names the cause.
func TestARecordWrittenWithinTheWaitNamesTheCause(t *testing.T) {
	t.Parallel()
	r := killedRun(t, true, "")
	r.edit(11, func(j *forgetest.Job) { j.Logs["1"] = openedBy(r.uuid(1), killed) })
	go func() {
		time.Sleep(time.Second)
		r.death(r.uuid(1), factoryd.DeathRecord{Class: factoryd.DeathOwnLimit, Rule: factoryd.RuleMemoryLimit, Limit: "5Gi"})
	}()
	began := time.Now()
	redWith(t, r, r.waitChecks(), 0,
		`job "check" of CI run 7 was killed (signal: killed): the pod reached its 5 GiB memory limit, which is the job's own use, so no re-run follows`)
	if took := time.Since(began); took < time.Second {
		t.Fatalf("the verdict came after %s, before the record was written", took)
	}
}

// The killed jobs of one pass wait together for their records, 30 s at
// most: a job whose record never comes keeps its one re-run, and an
// attempt whose wait ran out waits no more in the passes after it.
func TestARecordThatNeverComesIsWaitedForOnce(t *testing.T) {
	t.Parallel()
	r := newGateRig(t, true)
	r.status("failure", check, jobPath)
	r.status("failure", "pr / lint (pull_request)", "/sf/repo/actions/runs/9/jobs/0")
	human := red(11, "check", "failure", "")
	human.Attempt, human.Logs["2"] = 2, openedBy(r.uuid(1), killed)
	r.run(7, human)
	r.fj.AddRun(r.repo, forgetest.Run{Index: 9, Status: "failure", CommitSHA: r.head}, red(31, "lint", "failure", openedBy(r.uuid(2), killed)))
	r.after(1, http.MethodPost, r.rerunPath(31), func() {
		for reads := r.requests(http.MethodGet, r.statusPath()); r.requests(http.MethodGet, r.statusPath()) < reads+3; {
			time.Sleep(5 * time.Millisecond)
		}
		r.statusAt(r.head, "success", "pr / lint (pull_request)", "/sf/repo/actions/runs/9/jobs/0")
	})
	began := time.Now()
	res := r.waitChecks()
	took := time.Since(began)
	plainRed(t, r, res)
	if n := r.reruns(31); n != 1 {
		t.Fatalf("job 31 re-run %d times, want once", n)
	}
	if took < 30*time.Second || took > 45*time.Second {
		t.Fatalf("the wait took %s; want one wait of 30 s across the jobs and the passes", took)
	}
}
