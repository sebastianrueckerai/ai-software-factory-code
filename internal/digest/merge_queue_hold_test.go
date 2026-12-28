package digest_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// proofQueueCard is a card in gate merge-queue since minute 30, 6:31 into its life, with the merge queue
// holding queue's tasks in order; cardID is the card and t1949 is another card of the queue.
func proofQueueCard(t *testing.T, queue ...string) *digestWorld {
	g := newDigest(t, 6*60+31, func(c *kernel.Task) { c.Status, c.Gate = "in-review", gateresults.GateMergeQueue })
	g.task(kernel.Task{ID: "t1949", Kind: "agent", Repository: "sf/app", IssueNumber: 1949, Status: "in-review", Gate: gateresults.GateMergeQueue, CreatedAt: g.start})
	exec(t, g.pg, `UPDATE tasks SET gate_since = NULL WHERE id = $1`, cardID)
	g.event(30, kernel.EventTaskStatus, kernel.FactoryDecider, map[string]any{"status": "in-review", "gate": gateresults.GateMergeQueue})
	for i, id := range queue {
		exec(t, g.pg, `INSERT INTO merge_queue (project, task_id, entered_at) VALUES ('app', $1, $2)`, id, g.at(i))
	}
	return g
}

func TestWaitBehindAnotherCardInTheMergeQueueRaisesNoFlag(t *testing.T) {
	g := proofQueueCard(t, "t1949", cardID)
	d := g.digest()
	if len(d.Flags) != 0 {
		t.Fatalf("Flags = %v, want none for a card that waits behind #1949", d.Flags)
	}
	if got, want := d.Head.MergeQueue, (&activityio.QueuePlace{Ahead: 1, HeadTask: "t1949", HeadIssue: 1949}); got == nil || *got != *want {
		t.Fatalf("MergeQueue = %+v, want %+v", got, want)
	}
	if line, _, _ := strings.Cut(d.Render(), "\n"); !strings.HasSuffix(line, "in-review, merge-queue · waits to merge behind #1949") {
		t.Fatalf("head line = %q, want it to end with the card ahead named", line)
	}
}

// The hold owns a card's wait only while the card is parked. A held card that still runs or is in review
// can hang, so its run quiet and gate bounds flag as an unheld card's do.
func TestTheMonitorWatchesAHeldCardUntilItParks(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*kernel.Task)
		seed   func(g *digestWorld)
		at     int
		flags  []carddigest.DigestFlag
	}{
		{"running", nil, func(g *digestWorld) {
			g.line(20, "session_start", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1})
		}, 51, []carddigest.DigestFlag{{Name: "wait_over_bound", Detail: "run_quiet since @20"}}},
		{"in review", func(c *kernel.Task) { c.Status, c.Gate = "in-review", gateresults.GateReview }, func(g *digestWorld) {
			exec(g.t, g.pg, `UPDATE tasks SET gate_since = NULL WHERE id = $1`, cardID)
			g.event(30, kernel.EventTaskStatus, kernel.FactoryDecider, map[string]any{"status": "in-review", "gate": gateresults.GateReview})
		}, 6*60 + 31, []carddigest.DigestFlag{{Name: "wait_over_bound", Detail: "gate since @30"}}},
		{"parked", func(c *kernel.Task) { c.Status = "queued" }, func(g *digestWorld) {
			g.proofHeld("on hold: after the split", false, g.at(60))
			g.line(20, "session_start", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1})
		}, 4 * 60, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newDigest(t, c.at, c.change)
			exec(t, g.pg, `UPDATE tasks SET hold_at = $2, hold_by = 'sebastian', hold_reason = 'after the split' WHERE id = $1`, cardID, g.at(0))
			c.seed(g)
			if got, want := g.digest().Flags, g.clocked(c.flags); !slices.Equal(got, want) {
				t.Fatalf("Flags = %v, want %v", got, want)
			}
		})
	}
}
