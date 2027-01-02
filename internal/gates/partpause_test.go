package gates_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The pause of a part's move holds every merge at the merge itself: a card
// that already has its turn, and a roll, which waits in no queue. Once the
// move's card ends, the same merge goes through.
func TestAPartsPauseHoldsEveryMerge(t *testing.T) {
	for name, source := range map[string]string{"a card that holds its turn": kernel.SourceWebhook, "a roll": kernel.SourceRoll} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil)
			g2Green(r)
			r.card(func(c *kernel.Task) { c.Source = source })
			r.runner.Placer = &factoryd.Placer{Pauses: r.pg}
			if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-part", Kind: "agent", Status: "in-review", Objective: "move forgejo", Repository: "sf/infra", Source: kernel.SourcePart, Track: "direct", IssueNumber: 40}); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pg.StartPause(t.Context(), "t-part", "forgejo", time.Now()); err != nil {
				t.Fatal(err)
			}
			const why = "waits for the update of forgejo, card #40: no session, check or merge starts until it ends"
			for range 2 {
				if res, err := g2Merge(t, r, "sebastian"); err != nil || res.Paused != why || res.Merged || g2Merged(r) {
					t.Fatalf("a merge under the pause = %+v, %v; want it held for %q", res, err, why)
				}
			}
			if held, err := r.pg.TaskEventsOfKind(t.Context(), r.task, kernel.EventPullRequestMerged, 5); err != nil || len(held) != 0 {
				t.Fatalf("merged events %v, %v; want none", held, err)
			}
			exec(t, r.pg, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 't-part'`)
			if res, err := g2Merge(t, r, "sebastian"); err != nil || !res.Merged {
				t.Fatalf("the merge after the move = %+v, %v; want it merged", res, err)
			}
		})
	}
}

// Checks that the pause holds back cost the card no time: it shows the pause,
// and the wait ends as held, to start again, once the pause ended or after a
// quarter of its time, the ten minutes of the activity less one. Checks that end under the pause count.
func TestThePauseOfAPartsMoveHoldsTheChecksWait(t *testing.T) {
	const why = "waits for the update of the nodes (kubernetes), card #40: no session, check or merge starts until it ends"
	for name, tc := range map[string]struct {
		at    time.Duration // when change comes
		do    func(t *testing.T, r *rig)
		state gateresults.ChecksState
		after time.Duration
	}{
		"the pause goes on": {at: time.Hour, state: activityio.ChecksHeld, after: 135 * time.Second},
		"the pause ends": {at: time.Minute, state: activityio.ChecksHeld, after: time.Minute, do: func(t *testing.T, r *rig) {
			if err := r.pg.EndPause(t.Context(), "t-part"); err != nil {
				t.Error(err)
			}
		}},
		"the checks end": {at: time.Minute, state: activityio.ChecksSuccess, after: time.Minute, do: func(_ *testing.T, r *rig) {
			r.fj.AddStatus(repoFull, r.head, "ci / check", "success")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil)
			r.cfg.ChecksPoll = time.Second
			r.build()
			r.fj.AddStatus(repoFull, r.head, "ci / check", "pending")
			r.runner.Placer = &factoryd.Placer{Pauses: r.pg}
			if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-part", Kind: "agent", Status: "in-review", Objective: "move the nodes", Repository: "sf/infra", Source: kernel.SourcePart, Track: "direct", IssueNumber: 40}); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pg.StartPause(t.Context(), "t-part", "the nodes (kubernetes)", time.Now()); err != nil {
				t.Fatal(err)
			}
			shown := func() string {
				c, _, err := r.pg.Task(t.Context(), r.task)
				if err != nil {
					t.Fatal(err)
				}
				return c.QueueReason
			}
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				if tc.do != nil {
					time.AfterFunc(tc.at, func() { tc.do(t, r) })
				}
				time.AfterFunc(30*time.Second, func() {
					if got := shown(); got != why {
						t.Errorf("the waiting card says %q, want %q", got, why)
					}
				})
				res, err := run[activityio.ChecksResult](t, r, stepnames.ActivityWaitChecks, r.task, r.head, true)
				if took := time.Since(start); err != nil || res.State != tc.state || took < tc.after || took > tc.after+2*time.Second {
					t.Errorf("the wait = %+v, %v after %s; want %s after %s", res, err, took, tc.state, tc.after)
				}
			})
			if got := shown(); got != "" {
				t.Errorf("after the wait the card says %q", got)
			}
		})
	}
}
