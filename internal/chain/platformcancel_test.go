package chain_test

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

var machineGone = kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleMachineGone, At: time.Date(2026, 12, 24, 9, 18, 44, 0, time.UTC)}

// cancelledRun is run 7 of the card's head as the CI spawner leaves it
// when job 11's build machine went: job 11 and job 12, which ran beside
// it, cancelled with their logs cut, job 13 green before.
func cancelledRun(r *gateRig) *forgetest.Run {
	r.status("failure", check, jobPath)
	ran := func(j forgetest.Job) forgetest.Job {
		j.Started, j.Stopped = time.Now().Add(-time.Minute), time.Now()
		return j
	}
	return r.run(7, ran(red(11, "check", "cancelled", openedBy(r.uuid(1), "#11 extracting sha256:84af\n"))),
		ran(red(12, "lint", "cancelled", openedBy(r.uuid(2), "ok  \tpkg/a\t1.2s\n"))),
		forgetest.Job{ID: 13, Name: "changes", Status: "success", Attempt: 1})
}

// A pull request's run the platform took down — every red job cancelled,
// one runner pod's death recorded with the platform's cause — runs its red
// jobs again, once each, with no red verdict: the gate waits for the
// re-run and answers its green, the re-runs in the step's detail.
func TestAPullRequestRunThePlatformCancelledRunsAgain(t *testing.T) {
	r := newGateRig(t, true)
	cancelledRun(r)
	r.death(r.uuid(1), machineGone)
	r.after(1, http.MethodPost, r.rerunPath(12), func() { r.statusAt(r.head, "success", check, jobPath) })
	if res := r.waitChecks(); res.State != activityio.ChecksSuccess {
		t.Fatalf("result = %+v, want success after the re-run", res)
	}
	if r.reruns(11) != 1 || r.reruns(12) != 1 || r.reruns(13) != 0 {
		t.Fatalf("re-runs 11: %d, 12: %d, 13: %d; want one each of the cancelled jobs", r.reruns(11), r.reruns(12), r.reruns(13))
	}
	want := []any{map[string]any{"job": "check", "run": 7.0, "attempt": 2.0}, map[string]any{"job": "lint", "run": 7.0, "attempt": 2.0}}
	if got := r.timelineStep("checks_again")["reran"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("detail reran = %v, want %v", got, want)
	}
}

// A cancel no platform death explains is a human's, and one at a second
// attempt has had its re-run: the run stays red, with no re-run.
func TestACancelledPullRequestRunWithoutThePlatformsCauseStaysRed(t *testing.T) {
	for name, tc := range map[string]struct {
		death   *kube.DeathRecord
		attempt int64
	}{
		"no record":           {nil, 1},
		"its own limit":       {&kube.DeathRecord{Class: kube.DeathOwnLimit, Rule: kube.RuleMemoryLimit}, 1},
		"the platform, again": {&machineGone, 2},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, true)
			cancelledRun(r)
			if tc.attempt > 1 {
				r.edit(11, func(j *forgetest.Job) { j.Attempt, j.Logs["2"] = 2, j.Logs["1"] })
			}
			if tc.death != nil {
				r.death(r.uuid(1), *tc.death)
			}
			if res := r.waitChecks(); res.State != activityio.ChecksFailure || r.reruns(11) != 0 || r.reruns(12) != 0 {
				t.Fatalf("result = %+v, re-runs %d %d; want red and none", res, r.reruns(11), r.reruns(12))
			}
		})
	}
}

// mainJobs are the jobs of a main run as the CI spawner leaves it when the
// image job's build machine went: image and its sibling checks cancelled
// with their logs cut, staging, which needs image, cancelled before it ran.
func (r *verdictRig) mainJobs() []forgetest.Job {
	opened := func(runner, body string) map[string]string {
		return map[string]string{"1": "2026-12-24T09:15:27.5431438Z Runner " + runner + " (version:v13.3.0) received task 29015 of job image, triggered by event: push\n" + body}
	}
	ran := time.Now().Add(-time.Minute)
	return []forgetest.Job{
		{Name: "checks", Status: "cancelled", Attempt: 1, Started: ran, Stopped: time.Now(), Logs: opened(mainRunner(1), "ok  \tpkg/a\t1.2s\n")},
		{Name: "image", Status: "cancelled", Attempt: 1, Started: ran, Stopped: time.Now(), Logs: opened(mainRunner(2), "#11 extracting sha256:c47c\n")},
		{Name: "staging", Status: "cancelled", Attempt: 1, Needs: []string{"image"}},
	}
}

func mainRunner(n int) string { return "f1c5767c-2b70-4f74-a53a-00000000000" + string(rune('0'+n)) }

// A main run the platform took down runs its red jobs again, with no
// repair card and no red alert: image's re-run takes staging with it.
// Taken down again at the re-run, the head files its repair card as any
// red head does.
func TestAMainRunThePlatformCancelledRunsAgainWithNoCard(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	run := r.run(verdictDemo, sha, "cancelled", r.mainJobs()...)
	death := func() {
		if err := r.store.PutPodDeath(r.t.Context(), kube.PodDeath{Kind: "ci", Runner: mainRunner(2), Record: machineGone}); err != nil {
			t.Fatal(err)
		}
	}
	death()
	r.tick()
	checks, image := run.Jobs[0], run.Jobs[1]
	if got := r.reruns(); !slices.Equal(got, []string{jobRerunPath(checks), jobRerunPath(image)}) {
		t.Fatalf("reruns %q, want checks and image, staging queued with image", got)
	}
	open, _ := r.alerts(alerts.AlertChainRed, verdictDemo)
	if cards := r.mainFixes(verdictDemo); len(cards) != 0 || len(open) != 0 {
		t.Fatalf("repair cards %+v, red alerts %+v; want none", cards, open)
	}
	r.tick()
	if _, got := r.head(verdictDemo); got != "pending" || len(r.reruns()) != 2 {
		t.Fatalf("head %s, reruns %q; want the re-run pending and nothing more", got, r.reruns())
	}
	r.setJobs(run, "cancelled", map[string]string{"checks": "cancelled", "image": "cancelled", "staging": "cancelled"})
	r.tick()
	if cards := r.mainFixes(verdictDemo); len(cards) != 1 || cards[0].SHA != sha || len(r.reruns()) != 2 {
		t.Fatalf("repair cards %+v, reruns %q; want the one repair card at the second loss", cards, r.reruns())
	}
}

// A main head whose run ended cancelled with no platform death behind it
// is red at once, as a failed run is: the merge queue pauses and the red jobs
// run again on the first tick, with no stall bound waited out.
func TestACancelledHeadIsRedAtOnce(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "cancelled", r.mainJobs()...)
	r.tick()
	if _, got := r.head(verdictDemo); got != "failure" {
		t.Fatalf("head %s, want failure", got)
	}
	if p, ok := r.pause(verdictDemo); !ok || p.SHA != sha || p.FixTask != "" || len(r.mainFixes(verdictDemo)) != 0 {
		t.Fatalf("pause %+v (%v), repair cards %d; want the queue paused on %s with no card", p, ok, len(r.mainFixes(verdictDemo)), sha)
	}
	if len(r.reruns()) != 2 || len(r.stallCards()) != 0 {
		t.Fatalf("reruns %q, stall cards %d; want checks and image once and no stall", r.reruns(), len(r.stallCards()))
	}
}

// A read the platform re-run needs that fails — a job log Forgejo answers
// with an error, a started job whose log names no runner yet — holds the
// red head: no card, no red alert and no judgement kept, and the next tick
// that reads runs the jobs again. Past factoryd.PlatformReadWait after the
// run's end, the head is judged on what was read: a red main, whose jobs run
// again once.
func TestAFailedReadHoldsTheMainPlatformRerun(t *testing.T) {
	for name, fault := range map[string]func(r *verdictRig, image *forgetest.Job) (heal func()){
		"a log read fails": func(r *verdictRig, image *forgetest.Job) func() {
			path := fmt.Sprintf("/api/v1/repos/%s/actions/jobs/%d/logs", verdictDemo, image.ID)
			r.fail("GET", path, 500, `{"message":"boom"}`)
			return func() { r.heal("GET", path) }
		},
		"no runner named yet": func(r *verdictRig, image *forgetest.Job) func() {
			log := image.Logs["1"]
			r.forge.Edit(func() { image.Logs["1"] = "" })
			return func() { r.forge.Edit(func() { image.Logs["1"] = log }) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, late := range []bool{false, true} {
				r := newVerdictRig(t, demoProject())
				sha := r.push(verdictDemo)
				run := r.run(verdictDemo, sha, "cancelled", r.mainJobs()...)
				if err := r.store.PutPodDeath(r.t.Context(), kube.PodDeath{Kind: "ci", Runner: mainRunner(2), Record: machineGone}); err != nil {
					t.Fatal(err)
				}
				heal := fault(r, run.Jobs[1])
				if late {
					r.past()
					r.tick()
					if _, ok := r.pause(verdictDemo); !ok || len(r.reruns()) != 2 {
						t.Fatalf("past the wait: paused %v, reruns %q; want the red main's one re-run", ok, r.reruns())
					}
					continue
				}
				r.tick()
				open, _ := r.alerts(alerts.AlertChainRed, verdictDemo)
				if cards := r.mainFixes(verdictDemo); len(cards) != 0 || len(open) != 0 || len(r.reruns()) != 0 {
					t.Fatalf("repair cards %d, red alerts %d, reruns %q; want the head held", len(cards), len(open), r.reruns())
				}
				heal()
				r.tick()
				if len(r.reruns()) != 2 || len(r.mainFixes(verdictDemo)) != 0 {
					t.Fatalf("after the read heals: reruns %q, repair cards %d; want the re-run and no card", r.reruns(), len(r.mainFixes(verdictDemo)))
				}
			}
		})
	}
}

// carry is the run id and status of the carry row of demo's pull request
// pr.
func (r *verdictRig) carry(pr int64) (int64, string) {
	r.t.Helper()
	var run int64
	var status string
	if err := r.store.DB().QueryRowContext(r.t.Context(), `SELECT run_id, status FROM chain_runs WHERE repository = $1 AND pr_number = $2`,
		verdictDemo, pr).Scan(&run, &status); err != nil {
		r.t.Fatalf("carry row of %d: %v", pr, err)
	}
	return run, status
}

// wantNoRed fails unless demo has no repair card, no red alert and no
// re-run asked.
func (r *verdictRig) wantNoRed() {
	r.t.Helper()
	open, _ := r.alerts(alerts.AlertChainRed, verdictDemo)
	if cards := r.mainFixes(verdictDemo); len(cards) != 0 || len(open) != 0 || len(r.reruns()) != 0 {
		r.t.Fatalf("repair cards %+v, red alerts %+v, reruns %q; want none", cards, open, r.reruns())
	}
}

// wantCovered fails unless a green chain at run covers exactly the cards
// ids.
func (r *verdictRig) wantCovered(run *forgetest.Run, ids ...string) {
	r.t.Helper()
	covered, err := r.store.ChainCovered(r.t.Context(), verdictDemo)
	if err != nil {
		r.t.Fatal(err)
	}
	want := map[string]int64{}
	for _, id := range ids {
		want[id] = run.Index
	}
	if !reflect.DeepEqual(covered, want) {
		r.t.Fatalf("covered %v, want %v", covered, want)
	}
}

// A run cancelled on a commit main left before the poller read it is a
// newer push's doing, not a verdict: it is no red, files no card and runs
// nothing again, its commit's verdict is pending, and its card rides the
// newer run, whose green covers it.
func TestACancelOnACommitMainLeftIsNoRed(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	r.run(verdictDemo, r.push(verdictDemo), "success")
	r.tick()
	first := r.push(verdictDemo)
	r.mergedAs("t-65", 65, first)
	cancelled := r.run(verdictDemo, first, "cancelled")
	second := r.push(verdictDemo)
	r.mergedAs("t-64", 64, second)
	newer := r.run(verdictDemo, second, "success")
	r.tick()
	r.wantNoRed()
	if sha, got := r.head(verdictDemo); sha != second || got != "success" {
		t.Fatalf("head %s %s, want %s success", sha, got, second)
	}
	for _, pr := range []int64{64, 65} {
		if run, status := r.carry(pr); run != newer.ID || status != "success" {
			t.Fatalf("carry row of %d: run %d %s, want run %d success", pr, run, status, newer.ID)
		}
	}
	r.wantCovered(newer, "t-64", "t-65")
	verdict, findings, err := r.poller.CommitVerdict(r.t.Context(), verdictDemo, first)
	want := []string{fmt.Sprintf("CI run %d cancelled for main's newer head %s", cancelled.Index, second[:7])}
	if err != nil || verdict != "pending" || !slices.Equal(findings, want) {
		t.Fatalf("verdict of %s: %s %q %v, want pending %q", first, verdict, findings, err, want)
	}
}

// The race of a merge 12 seconds after another: the head row holds the
// first commit's running run, then main moves on, and the run list shows
// that run cancelled before the newer push's run. The poller reads main's
// head after the run list, so it holds the head pending with no card;
// the newer run's green then covers both cards.
func TestACancelTheRunListShowsBeforeTheNewerRunIsNoRed(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	r.run(verdictDemo, r.push(verdictDemo), "success")
	r.tick()
	first := r.push(verdictDemo)
	r.mergedAs("t-65", 65, first)
	run := r.run(verdictDemo, first, "running")
	r.tick()
	if sha, got := r.head(verdictDemo); sha != first || got != "pending" {
		t.Fatalf("head %s %s, want %s pending", sha, got, first)
	}
	second := r.push(verdictDemo)
	r.mergedAs("t-64", 64, second)
	r.setJobs(run, "cancelled", nil)
	r.tick()
	r.wantNoRed()
	if sha, got := r.head(verdictDemo); sha != first || got != "pending" {
		t.Fatalf("head %s %s, want %s pending", sha, got, first)
	}
	newer := r.run(verdictDemo, second, "success")
	r.tick()
	r.wantNoRed()
	if sha, got := r.head(verdictDemo); sha != second || got != "success" {
		t.Fatalf("head %s %s, want %s success", sha, got, second)
	}
	r.wantCovered(newer, "t-64", "t-65")
}
