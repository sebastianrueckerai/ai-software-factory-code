package gates_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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
			const why = "waits for the move of part forgejo, card #40: no session starts until it ends"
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
