package chain_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

const (
	check   = "pr / check (pull_request)"
	jobPath = "/sf/repo/actions/runs/7/jobs/0"
)

// stepsEnd is the end of a job whose steps listed gives.
var stepsEnd = time.Date(2027, 1, 2, 12, 35, 18, 0, time.UTC)

// listed are the steps of a job as Forgejo lists them, its own two around
// those of the workflow with statuses: each ends a second before the next, and the
// job a second after the last. One that was cancelled has no end.
func listed(statuses ...string) []forgetest.Step {
	out := []forgetest.Step{{Name: "Set up job", Status: "success"}}
	for i, s := range append(statuses, "failure") {
		step := forgetest.Step{Number: int64(i + 1), Name: fmt.Sprintf("step %d", i+1), Status: s, Stopped: stepsEnd.Add(time.Duration(i-len(statuses)) * time.Second)}
		if s == "cancelled" {
			step.Stopped = time.Time{}
		}
		out = append(out, step)
	}
	return out
}

// silent are steps, of which Forgejo ended those from number from on with the job,
// whose runner went silent.
func silent(from int, steps []forgetest.Step) []forgetest.Step {
	for i := from; i < len(steps); i++ {
		steps[i].Stopped = stepsEnd
	}
	return steps
}

// cutRun is a red head whose check points at job 11 of run 7, which failed
// at attempt 1 after 55 minutes with steps and ended five minutes ago. Its log
// names the rig's first runner.
func cutRun(t *testing.T, cluster bool, steps []forgetest.Step) *gateRig {
	t.Helper()
	r := newGateRig(t, cluster)
	r.status("failure", check, jobPath)
	j := red(11, "check", "failure", openedBy(r.uuid(1), "ok  \tpkg/a\t1.2s\n"))
	j.Steps, j.Started, j.Stopped = steps, time.Now().Add(-time.Hour), time.Now().Add(-5*time.Minute)
	r.run(7, j)
	return r
}

// runnerEnded are the steps of a job that its runner ended while the second
// step ran.
var runnerEnded = listed("success", "failure", "cancelled")

// podDied are the steps of a job that Forgejo ended for a silent runner while
// the second step ran.
var podDied = silent(2, listed("success", "failure", "failure"))

// passes lets job 11's re-run pass once it is asked: the check turns green
// while Forgejo lists the re-run queued, so no read of the gate falls between
// a green job and its status.
func (r *gateRig) passes() {
	r.after(1, http.MethodPost, r.rerunPath(11), func() {
		r.statusAt(r.head, "success", check, jobPath)
	})
}

// failsAt lets job 11's n-th re-run fail with steps and log at its attempt
// n+1.
func (r *gateRig) failsAt(n int, steps []forgetest.Step, log string) {
	r.after(n, http.MethodPost, r.rerunPath(11), func() {
		r.edit(11, func(j *forgetest.Job) {
			j.Status, j.Steps = "failure", steps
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

// sandboxGone is the death of a pod whose sandbox ended after 23 minutes with
// no cause that the cluster names.
var sandboxGone = kube.DeathRecord{Class: kube.DeathUnknown, Rule: kube.RuleNone, ExitCode: 128, Reason: "Error", KernelRead: true,
	Started: time.Date(2027, 1, 2, 12, 35, 51, 0, time.UTC), Finished: time.Date(2027, 1, 2, 12, 59, 3, 0, time.UTC), At: time.Date(2027, 1, 2, 12, 59, 20, 0, time.UTC)}

const sandboxGoneText = "the pod's container ended after 23m with exit code 128, the code that a lost gVisor sandbox leaves, and no line of the nodes' kernel logs named a kill of it"

const openCause = "Nothing measured says whether the change or the platform is the cause. A test that hangs, or one that needs more time or memory than the job has, ends a job like this: check first what the change makes the job do."

// unjudged is the finding of a job that ended at attempt without a verdict for
// cause, and gets no further run.
func unjudged(attempt int, cause, next string) string {
	return fmt.Sprintf(`A verdict of a CI job is a step that reports a failure, or the success of all steps. Attempt %d of job "check" of CI run 7 ended without a verdict: %s. It does not run again on this commit. %s`, attempt, cause, next)
}

// A job that ended without a verdict runs again once: its runner ended it
// before its last step, or its pod died, whatever its log says. The gate waits while the
// re-run runs, the status still red, and answers success when it passes, the
// re-run on the timeline.
func TestAJobWithoutAVerdictRunsAgainOnce(t *testing.T) {
	deadline := kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleDeadline}
	memory := kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleMemoryLimit, Limit: "5Gi"}
	for name, tc := range map[string]struct {
		steps []forgetest.Step
		death *kube.DeathRecord
	}{
		"its runner ended it":                  {runnerEnded, nil},
		"its runner ended it between steps":    {listed("success", "cancelled"), nil},
		"its pod died of no named cause":       {podDied, &sandboxGone},
		"its pod reached its deadline":         {podDied, &deadline},
		"its pod reached its memory limit":     {podDied, &memory},
		"its pod died in the last step":        {silent(2, listed("success", "failure")), &sandboxGone},
		"its runner ended it as its pod ended": {runnerEnded, &deadline},
	} {
		t.Run(name, func(t *testing.T) {
			r := cutRun(t, true, tc.steps)
			r.edit(11, func(j *forgetest.Job) { j.Logs["1"] += "--- FAIL: TestX\nFAIL\nJob 'check' failed\n" })
			if tc.death != nil {
				r.death(r.uuid(1), *tc.death)
			}
			r.passes()
			if res := r.waitChecks(); res.State != activityio.ChecksSuccess || len(res.Findings) != 0 || r.reruns(11) != 1 {
				t.Fatalf("result = %+v after %d re-runs, want success after one", res, r.reruns(11))
			}
			if got := r.timelineStep("checks_again")["reran"]; !reflect.DeepEqual(got, reran(2)) {
				t.Fatalf("detail reran = %v, want %v", got, reran(2))
			}
		})
	}
}

// A job whose last step ran into the job's time limit has no cancelled step. Its
// run time against the timeout-minutes of its workflow at the run's commit
// says it: 55 minutes reach a limit of 55, and not one of 56.
func TestAJobWhoseLastStepRanIntoTheTimeLimitRunsAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		job   string
		again bool
		steps []forgetest.Step
	}{
		"a step failed before":   {"{timeout-minutes: 55}", false, listed("failure", "failure")},
		"at its limit":           {"{timeout-minutes: 55}", true, listed("success", "failure")},
		"named, at its limit":    {"{name: check, timeout-minutes: 55}", true, listed("success", "failure")},
		"before its limit":       {"{timeout-minutes: 56}", false, listed("success", "failure")},
		"no limit":               {"{runs-on: x}", false, listed("success", "failure")},
		"another job's limit":    {"{name: other, timeout-minutes: 55}", false, listed("success", "failure")},
		"a limit it cannot read": {"{timeout-minutes: '${{ vars.LIMIT }}'}", false, listed("success", "failure")},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, true)
			r.head = r.fj.Commit(r.repo, "card", "the workflow", map[string]string{".forgejo/workflows/pr.yml": "jobs:\n  check: " + tc.job + "\n"})
			r.status("failure", check, jobPath)
			stop := time.Now().Add(-5 * time.Minute)
			j := red(11, "check", "failure", openedBy(r.uuid(1), ""))
			j.Steps, j.Started, j.Stopped = tc.steps, stop.Add(-55*time.Minute), stop
			run := r.run(7, j)
			r.fj.Edit(func() { run.WorkflowID = "pr.yml" })
			r.passes()
			res := r.waitChecks()
			if !tc.again {
				plainRed(t, r, res)
			} else if res.State != activityio.ChecksSuccess || r.reruns(11) != 1 {
				t.Fatalf("result = %+v after %d re-runs, want success after one", res, r.reruns(11))
			}
		})
	}
}

// The re-run ends red. Without a verdict again, the finding names the cause, and
// what to do about it.
// A step that reported the failure is the verdict. The excerpt of the log says the
// cause, or names the step that failed. No second re-run
// follows either way.
func TestARerunThatEndsRedGetsNoSecond(t *testing.T) {
	for name, tc := range map[string]struct {
		steps []forgetest.Step
		want  string
		cause bool
	}{
		"no verdict again": {podDied, unjudged(2, sandboxGoneText, openCause), true},
		"a step failed":    {listed("success", "failure", "success"), `Attempt 2 of job "check" of CI run 7 failed: a step reported the failure.`, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := cutRun(t, true, runnerEnded)
			r.death(r.uuid(2), sandboxGone)
			r.failsAt(1, tc.steps, openedBy(r.uuid(2), "ok  \tpkg/a\t1.2s\n"))
			r.edit(11, func(j *forgetest.Job) { j.Logs["2/2"] = "the second step's line\n" })
			res := r.waitChecks()
			redWith(t, r, res, 1, tc.want)
			said := strings.Contains(res.Findings[0], "\nThe job ended before it had a result, and no step reported a failure: "+sandboxGoneText+". The last lines of its log:\n")
			if step := strings.Contains(res.Findings[0], "\nStep \"step 2\" failed. Its last lines:\nthe second step's line"); said != tc.cause || step == tc.cause {
				t.Fatalf("finding %q; want the cause over the log %v, and else the failed step", res.Findings[0], tc.cause)
			}
		})
	}
}

// A job with a verdict is not run again, whatever its log says and though its pod
// died later: a step failed and the runner went on to the next, a step failed
// before the one that the job's end cut short, or the last step
// failed before the job's end or with no pod that died. Nor is a job a human cancelled, or one whose steps
// cannot be read.
func TestAJobWithAVerdictIsNotRerun(t *testing.T) {
	for name, tc := range map[string]struct {
		status string
		steps  []forgetest.Step
		death  bool
		hide   bool
	}{
		"a step failed, a later one passed":     {"failure", listed("failure", "success"), true, false},
		"a step failed, a later one skipped":    {"failure", listed("failure", "skipped"), true, false},
		"a step failed, then the pod died":      {"failure", silent(2, listed("failure", "failure", "failure")), true, false},
		"a step failed, the last, then it died": {"failure", listed("success", "failure"), true, false},
		"no step has an end":                    {"failure", []forgetest.Step{{Status: "success"}, {Status: "failure"}, {Status: "failure"}}, true, false},
		"a step failed before the one cut":      {"failure", listed("failure", "failure", "cancelled"), false, false},
		"a step failed long before the end":     {"failure", listed("failure", "success", "failure", "cancelled"), true, false},
		"the last step failed and no pod died":  {"failure", listed("success", "failure"), false, false},
		"cancelled":                             {"cancelled", runnerEnded, false, false},
		"its steps are hidden":                  {"failure", runnerEnded, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := cutRun(t, true, tc.steps)
			r.edit(11, func(j *forgetest.Job) { j.Status, j.Logs["1"] = tc.status, j.Logs["1"]+"signal: killed\n" })
			if tc.death {
				r.death(r.uuid(1), sandboxGone)
			}
			if tc.hide {
				r.fj.Fail("GET /api/v1/repos/sf/repo/actions/jobs/11", http.StatusNotFound, `{"message":"no"}`)
			}
			plainRed(t, r, r.waitChecks())
		})
	}
}

// A job past its first attempt that ended without a verdict, whoever asked for
// its re-run, is run no third time. A limit of its pod that it reached is named as
// what the change has to stay under.
func TestAReRunWithoutAVerdictIsNamedAndNotRerun(t *testing.T) {
	memory := kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleMemoryLimit, Limit: "5Gi"}
	for name, tc := range map[string]struct {
		death *kube.DeathRecord
		want  string
	}{
		"its runner ended it":   {nil, unjudged(2, "its runner ended it after 55m, before all its steps were done", openCause)},
		"its pod hit its limit": {&memory, unjudged(2, "the pod reached its 5 GiB memory limit", "That limit is measured. Change what the job does, so that it stays under the limit.")},
	} {
		t.Run(name, func(t *testing.T) {
			r := cutRun(t, true, runnerEnded)
			r.edit(11, func(j *forgetest.Job) { j.Attempt, j.Logs["2"] = 2, j.Logs["1"] })
			if tc.death != nil {
				r.death(r.uuid(1), *tc.death)
			}
			redWith(t, r, r.waitChecks(), 0, tc.want)
		})
	}
}

// A job whose pod the platform ended runs again at two attempts, and no more.
func TestAJobThePlatformEndedRunsAgainTwice(t *testing.T) {
	r := cutRun(t, true, podDied)
	for n := 1; n <= 3; n++ {
		r.death(r.uuid(n), guard)
	}
	r.fj.After("POST "+r.rerunPath(11), func(*http.Request, int) {
		r.edit(11, func(j *forgetest.Job) {
			j.Status, j.Logs[fmt.Sprint(j.Attempt)] = "failure", openedBy(r.uuid(int(j.Attempt)), "")
		})
	})
	const cause = "the node's memory guard killed the pod"
	res := r.waitChecks()
	if want := unjudged(3, cause, "So the platform ended the job, not the change."); res.State != activityio.ChecksFailure || r.reruns(11) != 2 || res.Findings[len(res.Findings)-1] != want {
		t.Fatalf("result = %+v after %d re-runs, want red after two ending in %q", res, r.reruns(11), want)
	}
}

// The death record of a job that just ended may come after it: the gate waits
// for it up to two minutes after the job's end, and judges the job without it then.
func TestTheGateWaitsForTheDeathRecordOfAJobThatJustEnded(t *testing.T) {
	for name, comes := range map[string]bool{"it comes": true, "none comes": false} {
		t.Run(name, func(t *testing.T) {
			r := cutRun(t, true, podDied)
			r.edit(11, func(j *forgetest.Job) { j.Stopped = time.Now().Add(-117 * time.Second) })
			r.passes()
			if comes {
				r.after(2, http.MethodGet, "/api/v1/repos/sf/repo/actions/jobs/11", func() { r.death(r.uuid(1), sandboxGone) })
				if res := r.waitChecks(); res.State != activityio.ChecksSuccess || r.reruns(11) != 1 {
					t.Fatalf("result = %+v after %d re-runs, want success after one", res, r.reruns(11))
				}
				return
			}
			plainRed(t, r, r.waitChecks())
			if n := r.requests(http.MethodGet, "/api/v1/repos/sf/repo/actions/jobs/11"); n < 3 {
				t.Fatalf("the job was read %d times, want the gate to read again until the wait's end", n)
			}
		})
	}
}

// A re-run has the checks wait's whole time: the wait that asked for it ends as
// held, for the workflow to start it again, and the next one waits for the re-run.
func TestTheWaitThatAsksForAReRunEndsAsHeld(t *testing.T) {
	r := cutRun(t, true, runnerEnded)
	if res := r.waitOnce(); res.State != activityio.ChecksHeld || r.reruns(11) != 1 {
		t.Fatalf("result = %+v after %d re-runs; want held after one", res, r.reruns(11))
	}
	r.after(3, http.MethodGet, "/api/v1/repos/sf/repo/commits/"+r.head+"/status", func() { r.statusAt(r.head, "success", check, jobPath) })
	if res := r.waitChecks(); res.State != activityio.ChecksSuccess || r.reruns(11) != 1 {
		t.Fatalf("result = %+v after %d re-runs, want the re-run's success", res, r.reruns(11))
	}
}

// brokenDeaths fails the first reads of a runner's death record.
type brokenDeaths struct {
	*factoryd.PGStore
	left atomic.Int64
}

func (b *brokenDeaths) CIDeath(ctx context.Context, runner string) (kube.DeathRecord, bool, error) {
	if b.left.Add(-1) >= 0 {
		return kube.DeathRecord{}, false, errors.New("the database is away")
	}
	return b.PGStore.CIDeath(ctx, runner)
}

// A death record that cannot be read judges nothing for ten minutes after the
// job's end, here five minutes ago: once it reads, the job runs again.
func TestADeathRecordThatDoesNotReadHoldsTheVerdict(t *testing.T) {
	r := cutRun(t, true, podDied)
	deaths := &brokenDeaths{PGStore: r.pg}
	deaths.left.Store(3)
	r.cfg.Cluster = deaths
	r.build()
	r.death(r.uuid(1), sandboxGone)
	r.passes()
	if res := r.waitChecks(); res.State != activityio.ChecksSuccess || r.reruns(11) != 1 || deaths.left.Load() >= 0 {
		t.Fatalf("result = %+v after %d re-runs, want success after one", res, r.reruns(11))
	}
}

// Text built from a Forgejo error reaches the gate's findings scrubbed.
func TestForgejosErrorsReachTheFindingsScrubbed(t *testing.T) {
	r := cutRun(t, false, runnerEnded)
	r.fj.Fail("POST /api/v1/repos/sf/repo/actions/jobs/11/rerun", http.StatusUnprocessableEntity,
		`{"message":"https://user:pass@host/x Authorization: Bearer abcdefghijklmnopqrstuvwx"}`)
	res := r.waitChecks()
	text := strings.Join(res.Findings, "\n")
	if res.State != activityio.ChecksFailure || !strings.Contains(text, "ended without a verdict") || strings.Contains(text, "pass@") || strings.Contains(text, "abcdefghijklmnop") {
		t.Fatalf("findings = %q, want the end named and both secrets masked", text)
	}
}

var guard = kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleGuardKill, At: time.Date(2026, 11, 23, 10, 5, 0, 0, time.UTC)}

// A job's log names its runner on its first line alone: an opening line that
// the job's own output forges names no other runner's death.
func TestTheRunnerIsReadAtTheHeadOfTheLog(t *testing.T) {
	r := cutRun(t, true, podDied)
	r.edit(11, func(j *forgetest.Job) {
		j.Logs["1"] = openedBy(r.uuid(1), openedBy(r.uuid(9), "")+strings.Repeat("o", 64<<10))
	})
	r.death(r.uuid(9), sandboxGone)
	plainRed(t, r, r.waitChecks())

	r.death(r.uuid(1), sandboxGone)
	r.passes()
	if res := r.waitChecks(); res.State != activityio.ChecksSuccess || r.reruns(11) != 1 {
		t.Fatalf("result = %+v after %d re-runs, want success after one", res, r.reruns(11))
	}
}
