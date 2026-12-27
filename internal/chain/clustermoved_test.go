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
			file(t, s, kernel.Task{ID: "t-pause", Kind: "agent", Track: "direct", Status: "in-review", Source: kernel.SourcePart, Repository: codeRepo, IssueNumber: 901})
			if _, err := s.StartPause(t.Context(), "t-pause", "postgres", time.Now().Add(-6*m)); err != nil {
				t.Fatal(err)
			}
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
	r.failsAt(1, testRed)
	redWith(t, r, r.waitChecks(), 1, `job "check" of CI run 7 failed again at attempt 2, its re-run: a test failure, not a kill`)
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
	if got := r.reruns(); !slices.Equal(got, []string{jobRerunPath(run.Jobs[0])}) || len(r.repairCards(verdictDemo)) != 0 || len(open) != 0 {
		t.Fatalf("reruns %q, repair cards %d, red alerts %d; want one re-run alone", got, len(r.repairCards(verdictDemo)), len(open))
	}
	r.setJobs(run, "failure", map[string]string{"check": "failure"})
	r.tick()
	if cards := r.repairCards(verdictDemo); len(cards) != 1 || cards[0].SHA != sha || len(r.reruns()) != 1 {
		t.Fatalf("repair cards %+v, reruns %q; want one card and no second re-run", cards, r.reruns())
	}
}

// Forgejo goes away for nine reads of the head's status, more than the five
// attempts of the activity, and once more, as the check turned red, for three
// reads of its run. The one attempt waits through both, re-runs the killed job
// and answers its green.
func TestTheChecksWaitReadsAgainWhileForgejoIsAway(t *testing.T) {
	r := killedRun(t, true, killed)
	r.passes()
	down := `{"message":"down"}`
	r.fj.FailTimes("GET /api/v1/repos/"+r.repo+"/commits/"+r.head+"/status", 9, http.StatusBadGateway, down)
	r.fj.FailTimes("GET /api/v1/repos/"+r.repo+"/actions/runs", 3, http.StatusServiceUnavailable, down)
	if res := r.waitChecks(); res.State != activityio.ChecksSuccess || r.reruns(11) != 1 {
		t.Fatalf("result = %+v after %d re-runs, want success after one", res, r.reruns(11))
	}
}

// A red run beside one that still runs on the same head is no platform's
// business: the repair files at once.
func TestARedHeadWithARunStillRunningFilesItsCard(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "failure", ranRed(0))
	r.run(verdictDemo, sha, "running", forgetest.Job{Name: "slow", Status: "running", Attempt: 1})
	r.tick()
	if cards := r.repairCards(verdictDemo); len(cards) != 1 || len(r.reruns()) != 0 {
		t.Fatalf("repair cards %+v, reruns %q; want one card and no re-run", cards, r.reruns())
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
		if len(r.reruns()) != want || len(r.repairCards(verdictDemo)) != 0 {
			t.Fatalf("late %v, postgres down: reruns %q, repair cards %d; want %d and none", late, r.reruns(), len(r.repairCards(verdictDemo)), want)
		}
		down = nil
		r.tick()
		if len(r.reruns()) != 1 || len(r.repairCards(verdictDemo)) != 0 {
			t.Fatalf("late %v, postgres back: reruns %q, repair cards %d; want one and none", late, r.reruns(), len(r.repairCards(verdictDemo)))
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
		if cards := r.repairCards(verdictDemo); len(cards) != 1 {
			t.Fatalf("flux/demo %s: %d repair cards, want one", state, len(cards))
		}
	}
}

// The record of a move may come after the poll judged the red run of its merge:
// the verdict on the commit asks again and runs the red job.
func TestAMoveRecordedAfterThePollStillRunsTheCheckAgain(t *testing.T) {
	r := newVerdictRig(t, demoProject())
	sha := r.push(verdictDemo)
	r.run(verdictDemo, sha, "failure", ranRed(0))
	r.tick()
	if len(r.reruns()) != 0 {
		t.Fatalf("reruns %q before any move", r.reruns())
	}
	moved(t, r.store, kernel.SourcePart, 20*time.Minute, 0)
	if got, _, err := r.poller.CommitVerdict(t.Context(), verdictDemo, sha); err != nil || got != "pending" || len(r.reruns()) != 1 {
		t.Fatalf("verdict %s, %v, reruns %q; want pending on one re-run", got, err, r.reruns())
	}
}
