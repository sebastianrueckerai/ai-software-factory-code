package chain_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// mainCheck is the red job check of a main run on the n-th runner, which ran 55
// minutes with steps and ended an hour ago.
func mainCheck(n int, steps []forgetest.Step) forgetest.Job {
	stop := time.Now().Add(-time.Hour)
	return forgetest.Job{Name: "check", Status: "failure", Attempt: 1, Steps: steps, Started: stop.Add(-55 * time.Minute), Stopped: stop,
		Logs: map[string]string{"1": openedBy(mainRunner(n), "ok  \tpkg/a\t1.2s\n"), "2": openedBy(mainRunner(n+1), "ok  \tpkg/b\t1.2s\n")}}
}

func (r *verdictRig) died(n int, rec kube.DeathRecord) {
	r.t.Helper()
	if err := r.store.PutPodDeath(r.t.Context(), kube.PodDeath{Kind: "ci", Runner: mainRunner(n), Record: rec}); err != nil {
		r.t.Fatal(err)
	}
}

// again ends run's first job red once more with steps.
func (r *verdictRig) again(run *forgetest.Run, status string, steps []forgetest.Step) {
	r.forge.Edit(func() { run.Status, run.Jobs[0].Status, run.Jobs[0].Steps = status, "failure", steps })
}

// A main run whose red job ended without a verdict is not red: the job runs
// again, and nothing pauses, no alert opens and no card is filed, neither then nor
// at its green.
func TestAMainRunWithoutAVerdictRunsAgainAndPausesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		steps []forgetest.Step
		death *kube.DeathRecord
	}{
		"its runner ended it": {runnerEnded, nil},
		"its pod died":        {podDied, &sandboxGone},
	} {
		t.Run(name, func(t *testing.T) {
			r := newVerdictRig(t, demoProject())
			if tc.death != nil {
				r.died(1, *tc.death)
			}
			run := r.run(verdictDemo, r.push(verdictDemo), "failure", mainCheck(1, tc.steps))
			quiet := func(when string, head string) {
				t.Helper()
				open, resolved := r.alerts(alerts.AlertChainRed, verdictDemo)
				_, paused := r.pause(verdictDemo)
				if _, got := r.head(verdictDemo); paused || len(open)+len(resolved) != 0 || len(r.mainFixes(verdictDemo)) != 0 || got != head ||
					!slices.Equal(r.reruns(), []string{jobRerunPath(run.Jobs[0])}) {
					t.Fatalf("%s: paused %v, alerts %d, repair cards %d, head %s, reruns %q; want one re-run alone and the head %s",
						when, paused, len(open)+len(resolved), len(r.mainFixes(verdictDemo)), got, r.reruns(), head)
				}
			}
			r.tick()
			r.tick()
			quiet("while it runs again", "pending")
			r.setJobs(run, "success", map[string]string{"check": "success"})
			r.tick()
			quiet("green", "success")
		})
	}
}

// Past its bound the job makes main red: the queue pauses with no third run. A
// pod that died again is a human's card that names the cause. A runner that ended
// the job again, or a pod at its own limit, is the repair card of an agent, whose log has the cause over it and
// which names no failed step. A failed step is the repair card of any red.
func TestAMainJobPastItsBoundMakesMainRed(t *testing.T) {
	const noStep = "The job ended before it had a result, and no step reported a failure: its runner ended it after 55m, before all its steps were done. The last lines of its log:\n"
	memory := kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleMemoryLimit, Limit: "5Gi"}
	for name, tc := range map[string]struct {
		steps  []forgetest.Step
		death  *kube.DeathRecord
		source string
		has    string
		hasNot string
	}{
		"its pod died again":        {podDied, &sandboxGone, kernel.SourceRerun, "- check, attempt 2: " + sandboxGoneText + ".", "failed in step"},
		"its pod hit its limit":     {podDied, &memory, kernel.SourceMainFix, "no step reported a failure: the pod reached its 5 GiB memory limit. The last", "failed in step"},
		"its runner ended it again": {runnerEnded, nil, kernel.SourceMainFix, noStep, "failed in step"},
		"a step failed":             {listed("success", "failure", "success"), nil, kernel.SourceMainFix, `Job check failed in step "step 2".`, "without a verdict"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newVerdictRig(t, demoProject())
			run := r.run(verdictDemo, r.push(verdictDemo), "failure", mainCheck(1, runnerEnded))
			r.tick()
			if tc.death != nil {
				r.died(2, *tc.death)
			}
			r.again(run, "failure", tc.steps)
			r.tick()
			r.tick()
			p, paused := r.pause(verdictDemo)
			cards := r.cards(verdictDemo, tc.source)
			if !paused || len(r.reruns()) != 1 || len(cards) != 1 || p.FixTask != cards[0].ID {
				t.Fatalf("paused %v on %q, reruns %q, cards %+v; want the pause on one %s card and no third run", paused, p.FixTask, r.reruns(), cards, tc.source)
			}
			if got := cards[0].Objective; !strings.Contains(got, tc.has) || strings.Contains(got, tc.hasNot) {
				t.Fatalf("the card says\n%s\nwant %q and not %q", got, tc.has, tc.hasNot)
			}
		})
	}
}

// A red job with a verdict beside one without makes main red at once: the queue
// pauses, and the one re-run of a red main takes both.
func TestAMainRunWithOneVerdictIsRedAtOnce(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	lint := forgetest.Job{Name: "lint", Status: "failure", Attempt: 1, Steps: listed("failure", "success"), Logs: map[string]string{"1": "x.go:3: unused\n"}}
	run := r.run(verdictDemo, r.push(verdictDemo), "failure", mainCheck(1, runnerEnded), lint)
	r.tick()
	if _, paused := r.pause(verdictDemo); !paused || !slices.Equal(r.reruns(), []string{jobRerunPath(run.Jobs[0]), jobRerunPath(run.Jobs[1])}) {
		t.Fatalf("paused %v, reruns %q; want the pause and both jobs once", paused, r.reruns())
	}
}

// A job without a verdict whose re-run Forgejo refuses pauses main on the
// human's card, which says so. The run still counts against its commit: a test that
// hangs ends a job like this too.
func TestAMainJobWithoutAVerdictWhoseReRunIsRefusedAsksAHuman(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	r.died(1, sandboxGone)
	run := r.run(verdictDemo, r.push(verdictDemo), "failure", mainCheck(1, podDied))
	r.fail(http.MethodPost, jobRerunPath(run.Jobs[0]), http.StatusForbidden, `{"message":"no"}`)
	r.tick()
	cards := r.cards(verdictDemo, kernel.SourceRerun)
	if _, paused := r.pause(verdictDemo); !paused || len(cards) != 1 || !strings.Contains(cards[0].Objective, "but Forgejo refused it") || !strings.Contains(cards[0].Objective, "- check, attempt 1: "+sandboxGoneText) {
		t.Fatalf("paused %v, cards %+v; want the pause on one human card that names the refusal and the cause", paused, cards)
	}
	if verdict, _, err := r.poller.CommitVerdict(t.Context(), verdictDemo, run.CommitSHA); err != nil || verdict != "failure" {
		t.Fatalf("the commit's verdict is %s, %v; want failure", verdict, err)
	}
}

// A run that Forgejo left blocked behind a job whose pod died runs that job again
// by the same rule, though its other jobs wait. One whose job's end Forgejo did not
// write is left to the repair of main.
func TestABlockedMainRunWithoutAVerdictRunsAgain(t *testing.T) {
	for name, tc := range map[string]struct{ noEnd bool }{"its end is written": {false}, "no end is written": {true}} {
		t.Run(name, func(t *testing.T) {
			r := newVerdictRig(t, demoProject())
			r.died(1, sandboxGone)
			j := mainCheck(1, podDied)
			j.NoEnd = tc.noEnd
			if tc.noEnd {
				j.Started = time.Time{}
			}
			run := r.run(verdictDemo, r.push(verdictDemo), "blocked", j, forgetest.Job{Name: "image", Status: "blocked", Attempt: 1, Needs: []string{"check"}})
			answer := factoryd.RunIsRed
			r.poller.RedMain = func(ctx context.Context, _ kernel.Project, runs []forge.ActionRun, _ string, read func(context.Context, forge.ActionRun) factoryd.RedRead) error {
				answer = read(ctx, runs[0])
				return nil
			}
			r.tick()
			if (answer == factoryd.RunGoesOn) == tc.noEnd || (run.Jobs[0].Attempt == 2) == tc.noEnd {
				t.Fatalf("answer %v, attempt %d; want the job run again %v", answer, run.Jobs[0].Attempt, !tc.noEnd)
			}
		})
	}
}

// A red run that is not read yet may be red: the queue pauses with no card. Once it
// is read, its job without a verdict runs again, and its green ends the pause. What
// cannot be read for ten minutes after the run's end is red.
func TestAMainRunThatIsNotReadYetPausesWithNoCard(t *testing.T) {
	for name, tc := range map[string]struct {
		fault func(r *verdictRig, run *forgetest.Run) (heal func())
		late  bool
	}{
		"its death record is not written": {func(r *verdictRig, _ *forgetest.Run) func() { return func() { r.died(1, sandboxGone) } }, false},
		"its jobs do not read": {func(r *verdictRig, run *forgetest.Run) func() {
			r.died(1, sandboxGone)
			path := fmt.Sprintf("/api/v1/repos/%s/actions/runs/%d/jobs", verdictDemo, run.ID)
			r.fail(http.MethodGet, path, http.StatusInternalServerError, `{"message":"boom"}`)
			return func() { r.heal(http.MethodGet, path) }
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newVerdictRig(t, demoProject())
			j := mainCheck(1, podDied)
			j.Stopped = time.Now()
			run := r.run(verdictDemo, r.push(verdictDemo), "failure", j)
			r.forge.Edit(func() { run.Stopped = time.Now() })
			heal := tc.fault(r, run)
			r.tick()
			if p, paused := r.pause(verdictDemo); !paused || p.FixTask != "" || p.RunID != run.ID || len(r.reruns()) != 0 {
				t.Fatalf("pause %+v (%v), reruns %q; want the pause with no card and no re-run", p, paused, r.reruns())
			}
			if tc.late {
				r.past()
				r.tick()
				if p, _ := r.pause(verdictDemo); p.FixTask == "" {
					t.Fatalf("pause %+v long after the run's end, want its card", p)
				}
				return
			}
			heal()
			r.tick()
			if p, paused := r.pause(verdictDemo); !paused || p.FixTask != "" || !slices.Equal(r.reruns(), []string{jobRerunPath(run.Jobs[0])}) {
				t.Fatalf("pause %+v (%v), reruns %q; want one re-run and no card", p, paused, r.reruns())
			}
			r.setJobs(run, "success", map[string]string{"check": "success"})
			r.tick()
			if _, paused := r.pause(verdictDemo); paused {
				t.Fatal("the green run left the pause")
			}
		})
	}
}

// A job after the roll of staging whose pod died does not run again alone, since
// it would judge an image that was taken back: the repair of main starts at
// staging.
func TestAMainJobAfterTheRollWithoutAVerdictRunsAgainFromStaging(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	r.died(1, sandboxGone)
	smoke := mainCheck(1, podDied)
	smoke.Name, smoke.Needs = "smoke", []string{"staging"}
	run := r.run(verdictDemo, r.push(verdictDemo), "failure",
		forgetest.Job{Name: "staging", Status: "success", Attempt: 1, Started: smoke.Started, Stopped: smoke.Started}, smoke)
	r.tick()
	if _, paused := r.pause(verdictDemo); !paused || !slices.Equal(r.reruns(), []string{jobRerunPath(run.Jobs[0])}) {
		t.Fatalf("paused %v, reruns %q; want the pause and staging alone", paused, r.reruns())
	}
}

// brokenProjects lists no project.
type brokenProjects struct{}

func (brokenProjects) Projects(context.Context) ([]kernel.Project, error) {
	return nil, errors.New("the database is away")
}

// A list of the projects that does not read holds a red run unread for ten minutes
// after its end, and no longer.
func TestAMainRunWhoseProjectDoesNotReadIsRedAfterTenMinutes(t *testing.T) {
	for ago, want := range map[time.Duration]factoryd.RedRead{9 * time.Minute: factoryd.RunIsUnread, 11 * time.Minute: factoryd.RunIsRed} {
		r := newVerdictRig(t, demoProject())
		run := r.run(verdictDemo, r.push(verdictDemo), "failure", mainCheck(1, runnerEnded))
		r.forge.Edit(func() { run.Stopped = time.Now().Add(-ago) })
		got := factoryd.RunGoesOn
		r.poller.RedMain = func(ctx context.Context, _ kernel.Project, runs []forge.ActionRun, _ string, read func(context.Context, forge.ActionRun) factoryd.RedRead) error {
			projects := r.poller.Projects
			r.poller.Projects = brokenProjects{}
			got = read(ctx, runs[0])
			r.poller.Projects = projects
			return nil
		}
		r.tick()
		if got != want {
			t.Errorf("%s after its end the run reads as %v, want %v", ago, got, want)
		}
	}
}
