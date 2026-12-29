package chain_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const onMain = " (also failing on main: ci / check (push))"

// steps are a job's steps as Forgejo lists them: set-up, test, lint and
// complete, the middle two failed.
var steps = []forgetest.Step{{Number: 0, Name: "Set up job", Status: "success"}, {Number: 1, Name: "test", Status: "failure"},
	{Number: 2, Name: "lint", Status: "failure"}, {Number: 3, Name: "Complete job", Status: "success"}}

// stepJob is a red job of attempt 1 whose step logs are keyed "1/<step>".
func stepJob(id int64, logs map[string]string) forgetest.Job {
	j := forgetest.Job{ID: id, Name: "check", Status: "failure", Attempt: 1, Steps: steps, Logs: map[string]string{"1": "whole log\n"}}
	for k, v := range logs {
		j.Logs[k] = v
	}
	return j
}

// mainRig is a card whose head and main both fail the check: the head in
// job 11 of run 7, main in job 21 of run 8, each with its step logs.
func mainRig(t *testing.T, head, main map[string]string) *gateRig {
	t.Helper()
	r := newGateRig(t, false)
	r.status("failure", check, jobPath)
	r.run(7, stepJob(11, head))
	mainSHA := r.fj.Branch(r.repo, "main")
	r.statusAt(mainSHA, "failure", "ci / check (push)", "/sf/repo/actions/runs/8/jobs/0")
	r.fj.AddRun(r.repo, forgetest.Run{Index: 8, Status: "failure", CommitSHA: mainSHA}, stepJob(21, main))
	return r
}

func failing(tests ...string) string {
	var lines []string
	for _, n := range tests {
		lines = append(lines, "--- FAIL: "+n+" (0.00s)")
	}
	return logLines(append(lines, "FAIL\texample.com/p\t1s")...)
}

// Any failure of the head that main's job does not share, or a head whose
// failures are not known, leaves the finding unmarked.
func TestAHeadFailingOtherwiseOrUnknownIsNotMarked(t *testing.T) {
	var many []string
	for i := range 51 {
		many = append(many, fmt.Sprintf("TestN%d", i))
	}
	same := map[string]string{"1/1": failing("TestA"), "1/2": "x.go:3: unused\n"}
	for name, tc := range map[string]struct {
		head  map[string]string
		setup func(r *gateRig)
	}{
		"a test main passes":           {map[string]string{"1/1": failing("TestA", "TestC"), "1/2": "x.go:3: unused\n"}, nil},
		"a step log missing":           {map[string]string{"1/1": failing("TestA")}, nil},
		"no failed step wrote a line":  {map[string]string{"1/1": "", "1/2": ""}, nil},
		"a step past the entries' cap": {map[string]string{"1/1": failing(many...), "1/2": "x.go:3: unused\n"}, nil},
		"steps of another attempt": {same, func(r *gateRig) {
			r.fj.Handle("GET /api/v1/repos/sf/repo/actions/jobs/11", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id": 11, "attempt": 2, "steps": [{"number": 1, "name": "test", "status": "failure"}, {"number": 2, "name": "x", "status": "success"}]}`)
			})
		}},
		"steps not readable": {same, func(r *gateRig) {
			r.fj.Fail("GET /api/v1/repos/sf/repo/actions/jobs/11", http.StatusInternalServerError, `{"message": "boom"}`)
		}},
	} {
		r := mainRig(t, tc.head, same)
		if tc.setup != nil {
			tc.setup(r)
		}
		if res := r.headChecks(); res.State != activityio.ChecksFailure || len(res.Findings) != 1 || strings.HasSuffix(res.Findings[0], onMain) {
			t.Fatalf("%s: result %+v, want the finding unmarked", name, res)
		}
	}
}

// A head that fails only what the commit that paused the queue fails too gets
// no verdict while main is red, also when a newer run of main reported nothing
// yet: its card shows why, and the wait ends as main_red, to start again. Once
// the pause ended the head is judged. A head that fails otherwise is judged at
// once, and so is the repair card's own.
func TestAHeadThatFailsLikeARedMainWaitsForIt(t *testing.T) {
	const why = "waits on main, which is red: card #40 is on it"
	same := map[string]string{"1/1": failing("TestA"), "1/2": "x.go:3: unused\n"}
	for name, tc := range map[string]struct {
		head map[string]string
		own  bool
		want gateresults.ChecksState
	}{
		"the same failure":      {head: same, want: activityio.ChecksMainRed},
		"another failure":       {head: map[string]string{"1/1": failing("TestB"), "1/2": "x.go:3: unused\n"}, want: activityio.ChecksFailure},
		"the repair card's own": {head: same, own: true, want: activityio.ChecksFailure},
	} {
		t.Run(name, func(t *testing.T) {
			r := mainRig(t, tc.head, same)
			r.edit(11, func(j *forgetest.Job) { j.Logs["1"] = testRed })
			bad := r.fj.Branch(r.repo, "main")
			r.fj.Commit(r.repo, "main", "newer", map[string]string{"y.go": "package y\n"})
			ctx := t.Context()
			if err := r.pg.CreateTask(ctx, kernel.Task{ID: "t-fix", Kind: "agent", Track: "direct", Status: "running", Repository: r.repo, Source: kernel.SourceMainFix, IssueNumber: 40}); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pg.DB().ExecContext(ctx, `UPDATE tasks SET status = 'in-review' WHERE id = $1`, r.task); err != nil {
				t.Fatal(err)
			}
			fix := "t-fix"
			if tc.own {
				fix = r.task
			}
			if _, err := r.pg.PauseQueue(ctx, cases.QueuePause{Project: r.repo, RunID: 8, SHA: bad, Since: time.Now(), FixTask: fix}); err != nil {
				t.Fatal(err)
			}
			held := tc.want == activityio.ChecksMainRed
			// an idle connection's goroutine would keep the bubble's clock still
			r.f.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
			r.cfg.ChecksPoll = 20 * time.Second
			r.build()
			synctest.Test(t, func(t *testing.T) {
				time.AfterFunc(30*time.Second, func() {
					if c, _, err := r.pg.Task(context.Background(), r.task); err != nil || held && c.QueueReason != why {
						t.Errorf("the waiting card says %q, %v, want %q", c.QueueReason, err, why)
					}
				})
				start := time.Now()
				res := r.waitStage()
				if took := time.Since(start); res.State != tc.want || held != (took > 2*time.Minute) {
					t.Errorf("result %+v after %s, want %s, held %v", res, took, tc.want, held)
				}
				time.Sleep(time.Minute)
			})
			if err := r.pg.ClearQueuePause(ctx, r.repo); err != nil {
				t.Fatal(err)
			}
			if res := r.waitStage(); res.State != activityio.ChecksFailure {
				t.Fatalf("after the pause: %+v, want the head judged", res)
			}
		})
	}
}

// waitStage runs the checks stage's wait on the card's head.
func (r *gateRig) waitStage() activityio.ChecksResult {
	r.t.Helper()
	val, err := r.activity(context.Background(), stepnames.ActivityWaitChecks, r.task, r.head, true)
	var res activityio.ChecksResult
	if err != nil || val.Get(&res) != nil {
		r.t.Fatalf("WaitChecks: %v", err)
	}
	return res
}

// The red head of a card that the factory holds gets no verdict, though main is green and the
// head fails alone: main lacks the work it builds on until the hold ends. The
// card shows the hold, and after its end the head is judged. A human's hold says
// nothing of main, so the head is judged at once.
func TestAHeldCardsRedHeadWaitsForTheEndOfItsHold(t *testing.T) {
	r := mainRig(t, map[string]string{"1/1": failing("TestB")}, map[string]string{"1/1": failing("TestA")})
	r.edit(11, func(j *forgetest.Job) { j.Logs["1"] = testRed })
	ctx := t.Context()
	if _, err := r.pg.DB().ExecContext(ctx, `UPDATE tasks SET status = 'in-review', hold_at = now(), hold_by = 'factoryd', hold_reason = 'its work came off main' WHERE id = $1`, r.task); err != nil {
		t.Fatal(err)
	}
	r.f.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	r.cfg.ChecksPoll = 20 * time.Second
	r.build()
	synctest.Test(t, func(t *testing.T) {
		time.AfterFunc(30*time.Second, func() {
			if c, _, err := r.pg.Task(context.Background(), r.task); err != nil || c.QueueReason != "on hold: its work came off main" {
				t.Errorf("the held card says %q, %v", c.QueueReason, err)
			}
		})
		if res := r.waitStage(); res.State != activityio.ChecksMainRed {
			t.Errorf("result %+v, want the wait to start again", res)
		}
		time.Sleep(time.Minute)
	})
	if ended, err := r.pg.EndCardHold(ctx, r.task, ""); err != nil || !ended {
		t.Fatalf("end the hold: %v, %v", ended, err)
	}
	if res := r.waitStage(); res.State != activityio.ChecksFailure {
		t.Fatalf("after the hold: %+v, want the head judged", res)
	}
	if _, err := r.pg.DB().ExecContext(ctx, `UPDATE tasks SET hold_at = now(), hold_by = 'sebastian', hold_reason = 'r' WHERE id = $1`, r.task); err != nil {
		t.Fatal(err)
	}
	if res := r.waitStage(); res.State != activityio.ChecksFailure {
		t.Fatalf("on a human's hold: %+v, want the head judged", res)
	}
}
