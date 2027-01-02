package chain_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

const testRed = "--- FAIL: TestDial\n    connection refused\nFAIL\n"

// moved is a card of source whose recorded merge was merged ago and which
// ended ended ago, 0 for a card that is still open.
func moved(t *testing.T, s *factoryd.PGStore, source string, merged, ended time.Duration) {
	t.Helper()
	k := kernel.Task{ID: "t-move", Kind: "agent", Track: "direct", Status: "in-review", Source: source, Repository: codeRepo, IssueNumber: 900}
	file(t, s, k)
	exec := func(q string, args ...any) {
		if _, err := s.DB().ExecContext(t.Context(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	if ended != 0 {
		exec(`UPDATE tasks SET status = 'done', finished_at = $1 WHERE id = $2`, time.Now().Add(-ended), k.ID)
	}
	e := kernel.Event{Repository: codeRepo, TaskID: k.ID, Kind: kernel.EventPullRequestMerged, Actor: "factory", Via: kernel.ViaFactoryd, Detail: map[string]any{"pr": 1}}
	if source == kernel.SourcePart {
		e.Kind, e.Detail = kernel.EventPartStep, map[string]any{"step": kernel.PartMerged + "abc1234."}
	}
	if _, err := s.Record(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE events SET at = $1 WHERE task_id = $2`, time.Now().Add(-merged), k.ID)
}

// asked opens a case about the revert on card id ago.
func asked(t *testing.T, s *factoryd.PGStore, id string, ago time.Duration) {
	t.Helper()
	settled(t, s, id, "roll_revert", ago, 0)
}

// settled is a case of kind on card id, opened and answered so long ago, 0 for
// one that still waits.
func settled(t *testing.T, s *factoryd.PGStore, id, kind string, opened, answered time.Duration) {
	t.Helper()
	status, at := "at_human", any(nil)
	if answered != 0 {
		status, at = "resolved", time.Now().Add(-answered)
	}
	if _, err := s.DB().ExecContext(t.Context(), `INSERT INTO cases (task_id, kind, state_key, status, problem, opened_at, resolved_at) VALUES ($1, $2, 'k', $3, 'p', $4, $5)`,
		id, kind, status, time.Now().Add(-opened), at); err != nil {
		t.Fatal(err)
	}
}

// ranRed is a job that failed on its own words between 10 and 5 minutes ago.
func ranRed(id int64) forgetest.Job {
	j := red(id, "check", "failure", testRed)
	j.Started, j.Stopped = time.Now().Add(-10*time.Minute), time.Now().Add(-5*time.Minute)
	return j
}

// A check that failed while a part moved, the factory rolled or a move's pause
// held runs again once with no red verdict. One outside every window is an
// ordinary red at once, whatever moved before or after it.
func TestACheckThatFailedWhileTheClusterMovedRunsAgainOnce(t *testing.T) {
	const m = time.Minute
	for name, tc := range map[string]struct {
		move  func(t *testing.T, s *factoryd.PGStore)
		again bool
	}{
		"a part that is on its move":  {func(t *testing.T, s *factoryd.PGStore) { moved(t, s, kernel.SourcePart, 20*m, 0) }, true},
		"a part that merged after 5":  {func(t *testing.T, s *factoryd.PGStore) { moved(t, s, kernel.SourcePart, 6*m, 2*m) }, true},
		"a roll that ended before 7":  {func(t *testing.T, s *factoryd.PGStore) { moved(t, s, kernel.SourceRoll, 30*m, 7*m) }, true},
		"a part judged before it":     {func(t *testing.T, s *factoryd.PGStore) { moved(t, s, kernel.SourcePart, 30*m, 11*m) }, false},
		"a roll that merged after it": {func(t *testing.T, s *factoryd.PGStore) { moved(t, s, kernel.SourceRoll, 4*m, 0) }, false},
		"another card's merge":        {func(t *testing.T, s *factoryd.PGStore) { moved(t, s, kernel.SourceBump, 20*m, 0) }, false},
		"a roll that asks a human since 11": {func(t *testing.T, s *factoryd.PGStore) {
			moved(t, s, kernel.SourceRoll, 30*m, 0)
			asked(t, s, "t-move", 11*m)
		}, false},
		"a roll that asked before its merge": {func(t *testing.T, s *factoryd.PGStore) {
			moved(t, s, kernel.SourceRoll, 30*m, 0)
			asked(t, s, "t-move", 40*m)
		}, true},
		"a revert a human answered at 8": {func(t *testing.T, s *factoryd.PGStore) {
			moved(t, s, kernel.SourceRoll, 300*m, 0)
			settled(t, s, "t-move", "roll_revert", 200*m, 8*m)
		}, true},
		"a part with another case since before it": {func(t *testing.T, s *factoryd.PGStore) {
			moved(t, s, kernel.SourcePart, 30*m, 0)
			settled(t, s, "t-move", "other", 25*m, 0)
		}, true},
		"a part whose merge was recorded late": {func(t *testing.T, s *factoryd.PGStore) {
			moved(t, s, kernel.SourcePart, 4*m, 0)
			if _, err := s.DB().ExecContext(t.Context(), `UPDATE events SET detail = detail || jsonb_build_object('merged_at', $1::text) WHERE task_id = 't-move'`,
				time.Now().Add(-6*m).UTC().Format(time.RFC3339Nano)); err != nil {
				t.Fatal(err)
			}
		}, true},
		"nothing": {func(*testing.T, *factoryd.PGStore) {}, false},
		"a pause": {func(t *testing.T, s *factoryd.PGStore) {
			paused(t, s, 6*m)
		}, true},
		"a pause that ended before it": {func(t *testing.T, s *factoryd.PGStore) {
			paused(t, s, 60*m)
			lifted(t, s, 11*m)
		}, false},
		"a pause that waits for a human": {func(t *testing.T, s *factoryd.PGStore) {
			paused(t, s, 60*m)
			asked(t, s, "t-pause", 30*m)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, true)
			tc.move(t, r.pg)
			r.status("failure", check, jobPath)
			r.run(7, ranRed(11))
			r.passes()
			res := r.waitChecks()
			if tc.again && (res.State != activityio.ChecksSuccess || r.reruns(11) != 1) {
				t.Fatalf("result = %+v after %d re-runs, want success after one", res, r.reruns(11))
			}
			if !tc.again {
				plainRed(t, r, res)
			}
		})
	}
}

// Red again at its re-run, the check is red with its findings, though the part
// still moves: no second re-run follows.
func TestACheckRedAgainWhileTheClusterMovesIsRed(t *testing.T) {
	r := newGateRig(t, true)
	moved(t, r.pg, kernel.SourcePart, 20*time.Minute, 0)
	r.status("failure", check, jobPath)
	r.run(7, ranRed(11))
	r.failsAt(1, nil, testRed)
	redWith(t, r, r.waitChecks(), 1, `job "check" of CI run 7 failed again at attempt 2, its re-run: a step of it reported the failure`)
}

// A project's main that failed while a part moved runs again once, with no
// repair card and no red alert. Red again, it files its card.
func TestAMainRunThatFailedWhileTheClusterMovedRunsAgainWithNoCard(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	moved(t, r.store, kernel.SourcePart, 20*time.Minute, 0)
	sha := r.push(verdictDemo)
	run := r.run(verdictDemo, sha, "failure", ranRed(0))
	r.tick()
	open, _ := r.alerts(alerts.AlertChainRed, verdictDemo)
	if got := r.reruns(); !slices.Equal(got, []string{jobRerunPath(run.Jobs[0])}) || len(r.mainFixes(verdictDemo)) != 0 || len(open) != 0 {
		t.Fatalf("reruns %q, repair cards %d, red alerts %d; want one re-run alone", got, len(r.mainFixes(verdictDemo)), len(open))
	}
	r.setJobs(run, "failure", map[string]string{"check": "failure"})
	r.tick()
	if cards := r.mainFixes(verdictDemo); len(cards) != 1 || cards[0].SHA != sha || len(r.reruns()) != 1 {
		t.Fatalf("repair cards %+v, reruns %q; want one card and no second re-run", cards, r.reruns())
	}
}

// Forgejo goes away for nine reads of the head's status, more than the five
// attempts of the activity, and once more, as the check turned red, for three
// reads of its run. The one attempt waits through both, runs the job without a
// verdict again and answers its green.
func TestTheChecksWaitReadsAgainWhileForgejoIsAway(t *testing.T) {
	r := cutRun(t, true, runnerEnded)
	r.passes()
	down := `{"message":"down"}`
	r.fj.FailTimes("GET /api/v1/repos/"+r.repo+"/commits/"+r.head+"/status", 9, http.StatusBadGateway, down)
	r.fj.FailTimes("GET /api/v1/repos/"+r.repo+"/actions/runs", 3, http.StatusServiceUnavailable, down)
	if res := r.waitChecks(); res.State != activityio.ChecksSuccess || r.reruns(11) != 1 {
		t.Fatalf("result = %+v after %d re-runs, want success after one", res, r.reruns(11))
	}
}

// A red run beside one that still runs on the same head is red at once, and a
// green run beside it does not green it: its re-run red too, the card files.
func TestARedHeadWithARunStillRunningFilesItsCard(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	run := r.run(verdictDemo, sha, "failure", ranRed(0))
	r.run(verdictDemo, sha, "success", forgetest.Job{Name: "fast", Status: "success", Attempt: 1})
	r.run(verdictDemo, sha, "running", forgetest.Job{Name: "slow", Status: "running", Attempt: 1})
	r.tick()
	if _, ok := r.pause(verdictDemo); !ok || len(r.mainFixes(verdictDemo)) != 0 || len(r.reruns()) != 1 {
		t.Fatalf("paused %v, repair cards %d, reruns %q; want the queue paused on one re-run", ok, len(r.mainFixes(verdictDemo)), r.reruns())
	}
	r.setJobs(run, "failure", map[string]string{"check": "failure"})
	r.tick()
	if cards := r.mainFixes(verdictDemo); len(cards) != 1 || len(r.reruns()) != 1 {
		t.Fatalf("repair cards %+v, reruns %q; want one card and no second re-run", cards, r.reruns())
	}
}

// The one re-run of a red run waits until the dependencies answer, with no
// repair card. Past factoryd.PlatformReadWait it runs all the same.
func TestTheReRunWaitsForTheDependencies(t *testing.T) {
	for _, late := range []bool{false, true} {
		r := newVerdictRig(t, demoProject())
		moved(t, r.store, kernel.SourcePart, 20*time.Minute, 0)
		down := []string{"postgres: connection refused"}
		r.poller.Rollout = &factoryd.RolloutChecks{Probe: func(context.Context) []string { return down }}
		r.run(verdictDemo, r.push(verdictDemo), "failure", ranRed(0))
		if late {
			r.past()
		}
		r.tick()
		want := 0
		if late {
			want = 1
		}
		if len(r.reruns()) != want || len(r.mainFixes(verdictDemo)) != 0 {
			t.Fatalf("late %v, postgres down: reruns %q, repair cards %d; want %d and none", late, r.reruns(), len(r.mainFixes(verdictDemo)), want)
		}
		down = nil
		r.tick()
		if len(r.reruns()) != 1 || len(r.mainFixes(verdictDemo)) != 0 {
			t.Fatalf("late %v, postgres back: reruns %q, repair cards %d; want one and none", late, r.reruns(), len(r.mainFixes(verdictDemo)))
		}
	}
}

// Forgejo refuses the re-run of a run that failed while a part moved. Main is
// still red, so its card files at once. The verdict on the commit leaves the
// run out: the contexts the chain requires decide.
func TestARefusedReRunIsNoEvidenceAgainstACommit(t *testing.T) {
	for state, want := range map[string]string{"success": "success", "pending": "pending", "failure": "failure"} {
		r := newVerdictRig(t, demoProject("flux/demo"))
		moved(t, r.store, kernel.SourcePart, 20*time.Minute, 0)
		sha := r.push(verdictDemo)
		run := r.run(verdictDemo, sha, "failure", ranRed(0))
		r.fail("POST", jobRerunPath(run.Jobs[0]), http.StatusForbidden, `{"message":"no write"}`)
		r.status(verdictDemo, sha, "flux/demo", state, "applied")
		for range 2 {
			got, findings, err := r.poller.CommitVerdict(t.Context(), verdictDemo, sha)
			if err != nil || got != want {
				t.Fatalf("flux/demo %s: verdict %s, %q, %v; want %s", state, got, findings, err, want)
			}
		}
		r.tick()
		if cards := r.mainFixes(verdictDemo); len(cards) != 1 {
			t.Fatalf("flux/demo %s: %d repair cards, want one", state, len(cards))
		}
	}
}

// The record of a move may come after a verdict judged the red run of its merge:
// the next one asks again and runs the red job.
func TestAMoveRecordedAfterThePollStillRunsTheCheckAgain(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "failure", ranRed(0))
	if got, _, err := r.poller.CommitVerdict(t.Context(), verdictDemo, sha); err != nil || got != "failure" || len(r.reruns()) != 0 {
		t.Fatalf("verdict %s, %v, reruns %q before any move; want failure and none", got, err, r.reruns())
	}
	moved(t, r.store, kernel.SourcePart, 20*time.Minute, 0)
	if got, _, err := r.poller.CommitVerdict(t.Context(), verdictDemo, sha); err != nil || got != "pending" || len(r.reruns()) != 1 {
		t.Fatalf("verdict %s, %v, reruns %q; want pending on one re-run", got, err, r.reruns())
	}
}

// paused starts the pause of card t-pause of another repository, ago.
func paused(t *testing.T, s *factoryd.PGStore, ago time.Duration) {
	t.Helper()
	file(t, s, kernel.Task{ID: "t-pause", Kind: "agent", Track: "direct", Status: "in-review", Source: kernel.SourcePart, Repository: "sf/infra", IssueNumber: 901})
	if _, err := s.StartPause(t.Context(), "t-pause", "postgres", time.Now().Add(-ago)); err != nil {
		t.Fatal(err)
	}
}

// resumed ends the card of the pause, and with it the pause, ago.
func resumed(t *testing.T, s *factoryd.PGStore, ago time.Duration) {
	t.Helper()
	if _, err := s.DB().ExecContext(t.Context(), `UPDATE tasks SET status = 'done', finished_at = $1 WHERE id = 't-pause'`, time.Now().Add(-ago)); err != nil {
		t.Fatal(err)
	}
}

// lifted ends the pause ago, while its card goes on.
func lifted(t *testing.T, s *factoryd.PGStore, ago time.Duration) {
	t.Helper()
	if err := s.EndPause(t.Context(), "t-pause"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().ExecContext(t.Context(), `UPDATE factory_pause SET ended = $1`, time.Now().Add(-ago)); err != nil {
		t.Fatal(err)
	}
}

// waited is a job at attempt that Forgejo cancelled an hour ago, after a day
// with no runner.
func waited(id, attempt int64) forgetest.Job {
	return forgetest.Job{ID: id, Name: "check", Status: "cancelled", Attempt: attempt, Stopped: time.Now().Add(-time.Hour), Logs: map[string]string{}}
}

// A check that Forgejo cancelled because the pause of a part's move held it for
// a day never ran: it runs again once the pause ended, whatever its attempt,
// also when the pause waited for a human. A job that a runner took, one that
// waited with no pause, one whose run began after the pause, and one cancelled
// more than an hour after the pause are red: it would run again without end.
func TestACheckCancelledUnderAPauseRunsAgain(t *testing.T) {
	const h = time.Hour
	for name, tc := range map[string]struct {
		job   forgetest.Job
		pause func(t *testing.T, s *factoryd.PGStore)
		again bool
	}{
		"its first attempt": {waited(11, 1), func(t *testing.T, s *factoryd.PGStore) { paused(t, s, 30*h); resumed(t, s, h/2) }, true},
		"its re-run":        {waited(11, 2), func(t *testing.T, s *factoryd.PGStore) { paused(t, s, 30*h); resumed(t, s, h/2) }, true},
		"a pause that waited for a human": {waited(11, 1), func(t *testing.T, s *factoryd.PGStore) {
			paused(t, s, 60*h)
			asked(t, s, "t-pause", 50*h)
			resumed(t, s, h/2)
		}, true},
		"a pause that ended right before the cancel": {waited(11, 1), func(t *testing.T, s *factoryd.PGStore) { paused(t, s, 30*h); resumed(t, s, 3*h/2) }, true},
		"a pause that ended before its card":         {waited(11, 1), func(t *testing.T, s *factoryd.PGStore) { paused(t, s, 30*h); lifted(t, s, h/2) }, true},
		"such a pause before the run":                {waited(11, 1), func(t *testing.T, s *factoryd.PGStore) { paused(t, s, 40*h); lifted(t, s, 26*h) }, false},
		"a re-run no runner took after the pause":    {waited(11, 2), func(t *testing.T, s *factoryd.PGStore) { paused(t, s, 60*h); resumed(t, s, 5*h/2) }, false},
		"no pause":               {waited(11, 1), func(*testing.T, *factoryd.PGStore) {}, false},
		"a pause before the run": {waited(11, 1), func(t *testing.T, s *factoryd.PGStore) { paused(t, s, 40*h); resumed(t, s, 26*h) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, true)
			tc.pause(t, r.pg)
			r.status("failure", check, jobPath)
			run := r.run(7, tc.job)
			r.fj.Edit(func() { run.Status, run.Created = "cancelled", time.Now().Add(-25*h) })
			r.passes()
			res := r.waitChecks()
			if tc.again && (res.State != activityio.ChecksSuccess || r.reruns(11) != 1) {
				t.Fatalf("result = %+v after %d re-runs, want success after one", res, r.reruns(11))
			}
			if !tc.again {
				plainRed(t, r, res)
			}
		})
	}
}

// While the pause still stands, the cancelled check is no verdict on the card
// and gets no re-run. The card shows the pause, and its checks wait ends as held
// once the pause ended. The check runs again then.
func TestACheckCancelledUnderAStandingPauseWaitsForItsEnd(t *testing.T) {
	r := newGateRig(t, true)
	r.runner.Placer = &factoryd.Placer{Pauses: r.pg}
	if _, err := r.pg.DB().ExecContext(t.Context(), `UPDATE tasks SET status = 'in-review' WHERE id = $1`, r.task); err != nil {
		t.Fatal(err)
	}
	paused(t, r.pg, 30*time.Hour)
	r.status("failure", check, jobPath)
	run := r.run(7, waited(11, 1))
	r.fj.Edit(func() { run.Status, run.Created = "cancelled", time.Now().Add(-25*time.Hour) })
	r.passes()
	shown, early := make(chan string, 1), 0
	go func() {
		line := ""
		for end := time.Now().Add(20 * time.Second); line == "" && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			c, _, _ := r.pg.Task(context.Background(), r.task)
			line = c.QueueReason
		}
		early = r.reruns(11)
		_, _ = r.pg.DB().ExecContext(context.Background(), `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 't-pause'`)
		shown <- line
	}()
	res := r.waitChecks()
	if line := <-shown; line != "waits for the update of postgres, card #901: no session, check or merge starts until it ends" {
		t.Errorf("the card says %q", line)
	}
	if res.State != activityio.ChecksHeld || early != 0 {
		t.Fatalf("result = %+v, %d re-runs under the pause; want held and none", res, early)
	}
	if res = r.waitChecks(); res.State != activityio.ChecksSuccess || r.reruns(11) != 1 {
		t.Fatalf("result = %+v after %d re-runs, want success after one", res, r.reruns(11))
	}
}

// A project's main whose run was cancelled under the pause gets no repair card
// and no alert, and its run goes on once the pause ended.
func TestAMainRunCancelledUnderAPauseRunsAgainAfterIt(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	paused(t, r.store, 30*time.Hour)
	run := r.run(verdictDemo, r.push(verdictDemo), "cancelled", waited(0, 1))
	r.forge.Edit(func() { run.Created = time.Now().Add(-25 * time.Hour) })
	r.tick()
	open, _ := r.alerts(alerts.AlertChainRed, verdictDemo)
	if len(r.reruns()) != 0 || len(r.mainFixes(verdictDemo)) != 0 || len(open) != 0 {
		t.Fatalf("under the pause: reruns %q, repair cards %d, red alerts %d; want none", r.reruns(), len(r.mainFixes(verdictDemo)), len(open))
	}
	resumed(t, r.store, 0)
	r.tick()
	if got := r.reruns(); !slices.Equal(got, []string{jobRerunPath(run.Jobs[0])}) || len(r.mainFixes(verdictDemo)) != 0 {
		t.Fatalf("after the pause: reruns %q, repair cards %d; want one re-run alone", got, len(r.mainFixes(verdictDemo)))
	}
}

// A move of the cluster while a project's main run deployed gives no re-run of
// the red job itself: the repair of a red main runs staging again, once, and the
// jobs after it follow. Forgejo may write the end of a red job after the run's.
func TestAMoveDuringADeployLeavesTheReRunToTheRepairOfMain(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	moved(t, r.store, kernel.SourceRoll, 20*time.Minute, 0)
	sha := r.push(verdictDemo)
	at := func(ago int) time.Time { return time.Now().Add(-time.Duration(ago) * time.Minute) }
	run := r.run(verdictDemo, sha, "failure",
		forgetest.Job{Name: "image", Status: "success", Attempt: 1, Started: at(14), Stopped: at(13)},
		forgetest.Job{Name: "staging", Status: "success", Attempt: 1, Needs: []string{"image"}, Started: at(12), Stopped: at(11)},
		forgetest.Job{Name: "smoke", Status: "failure", Attempt: 1, Needs: []string{"image", "staging"}, Started: at(10), Stopped: at(9)},
		forgetest.Job{Name: "revert", Status: "failure", Attempt: 1, Needs: []string{"image", "staging", "smoke"}, Started: at(8), Stopped: at(7)})
	red := func() {
		r.setJobs(run, "failure", map[string]string{"image": "success", "staging": "success", "smoke": "failure", "revert": "failure"})
	}
	r.tick()
	if got, want := r.reruns(), []string{jobRerunPath(run.Jobs[1])}; !slices.Equal(got, want) {
		t.Fatalf("reruns %q, want staging's alone %q", got, want)
	}
	red()
	r.tick()
	if got := r.reruns(); len(got) != 1 || len(r.mainFixes(verdictDemo)) != 1 {
		t.Fatalf("reruns %q and %d repair cards after the second red, want no other run and the card", got, len(r.mainFixes(verdictDemo)))
	}
}

// A red job whose end Forgejo has not written yet is judged by nobody. Once it is
// written, the move that overlapped the job runs it again. An end that is never
// written holds the head no longer than PlatformReadWait after the run's.
func TestARedJobWithoutItsEndIsNotJudged(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	moved(t, r.store, kernel.SourceRoll, 20*time.Minute, 0)
	sha := r.push(verdictDemo)
	job := ranRed(0)
	job.NoEnd = true
	run := r.run(verdictDemo, sha, "failure", job)
	r.forge.Edit(func() { run.Stopped = time.Now() })
	r.tick()
	if got := r.reruns(); len(got) != 0 || len(r.mainFixes(verdictDemo)) != 0 {
		t.Fatalf("reruns %q and %d repair cards before the job's end is written, want none", got, len(r.mainFixes(verdictDemo)))
	}
	r.forge.Edit(func() { run.Jobs[0].NoEnd = false })
	r.tick()
	if got := r.reruns(); len(got) != 1 {
		t.Fatalf("reruns %q once the end is written, want one", got)
	}
}
