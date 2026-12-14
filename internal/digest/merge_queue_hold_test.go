package digest_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// proofQueueCard is a card in gate merge-queue since minute 30, 6:31 into its life, with the merge queue
// holding queue's tasks in order; cardID is the card and t1949 is another card of the queue.
func proofQueueCard(t *testing.T, queue ...string) *digestWorld {
	g := newDigest(t, 6*60+31, func(c *kernel.Task) { c.Status, c.Gate = "in-review", factoryd.GateMergeQueue })
	g.task(kernel.Task{ID: "t1949", Kind: "agent", Repository: "sf/app", IssueNumber: 1949, Status: "in-review", Gate: factoryd.GateMergeQueue, CreatedAt: g.start})
	exec(t, g.pg, `UPDATE tasks SET gate_since = NULL WHERE id = $1`, cardID)
	g.event(30, factoryd.EventTaskStatus, factoryd.FactoryDecider, map[string]any{"status": "in-review", "gate": factoryd.GateMergeQueue})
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
	if got, want := d.Head.MergeQueue, (&factoryd.QueuePlace{Ahead: 1, HeadTask: "t1949", HeadIssue: 1949}); got == nil || *got != *want {
		t.Fatalf("MergeQueue = %+v, want %+v", got, want)
	}
	if line, _, _ := strings.Cut(d.Render(), "\n"); !strings.HasSuffix(line, "in-review, merge-queue · waits to merge behind #1949") {
		t.Fatalf("head line = %q, want it to end with the card ahead named", line)
	}
}

func TestTheMergeQueueHeadStillOwnsItsGateWait(t *testing.T) {
	g := proofQueueCard(t, cardID, "t1949")
	d := g.digest()
	if want := []factoryd.DigestFlag{proofFlag("wait_over_bound", "gate since +0:30")}; !slices.Equal(d.Flags, want) {
		t.Fatalf("Flags = %v, want %v", d.Flags, want)
	}
	if line, _, _ := strings.Cut(d.Render(), "\n"); strings.Contains(line, "waits to merge behind") {
		t.Fatalf("head line = %q, the front waits behind no card", line)
	}
}

func TestAHeldPlanCardRaisesNoFlag(t *testing.T) {
	g := proofQueueCard(t)
	d := g.digest()
	if len(d.Flags) != 0 || d.Head.MergeQueue != nil {
		t.Fatalf("Flags = %v, MergeQueue = %+v, want none and nil for a card with no queue row", d.Flags, d.Head.MergeQueue)
	}
}

// A check-in whose every call was refused raises checkin_refused once no check-in ran after it, keyed by
// the check-in's place in the card's life.
func TestADigestFlagsARefusedCheckin(t *testing.T) {
	g := newDigest(t, 20, nil)
	g.line(12, "checkin", map[string]any{"moment": "gate", "decision": "handover", "reason": factoryd.CheckinRefusedReason + "provider refused"})
	if !slices.ContainsFunc(g.digest().Flags, func(f factoryd.DigestFlag) bool { return f.Name == "checkin_refused" }) {
		t.Fatalf("flags = %+v, want checkin_refused", g.digest().Flags)
	}
	g.line(13, "checkin", map[string]any{"moment": "gate", "decision": "handover", "reason": "the findings stand", "handover": "do x"})
	if slices.ContainsFunc(g.digest().Flags, func(f factoryd.DigestFlag) bool { return f.Name == "checkin_refused" }) {
		t.Fatalf("flags = %+v, want none once a check-in ran after the refused one", g.digest().Flags)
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
		flags  []factoryd.DigestFlag
	}{
		{"running", nil, func(g *digestWorld) {
			g.line(20, "session_start", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1})
		}, 51, []factoryd.DigestFlag{proofFlag("wait_over_bound", "run_quiet since +0:20")}},
		{"in review", func(c *kernel.Task) { c.Status, c.Gate = "in-review", factoryd.GateReview }, func(g *digestWorld) {
			exec(g.t, g.pg, `UPDATE tasks SET gate_since = NULL WHERE id = $1`, cardID)
			g.event(30, factoryd.EventTaskStatus, factoryd.FactoryDecider, map[string]any{"status": "in-review", "gate": factoryd.GateReview})
		}, 6*60 + 31, []factoryd.DigestFlag{proofFlag("wait_over_bound", "gate since +0:30")}},
		{"parked", func(c *kernel.Task) { c.Status = "queued" }, func(g *digestWorld) {
			g.proofHeld("on hold: after the split", g.at(60))
			g.line(20, "session_start", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1})
		}, 4 * 60, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newDigest(t, c.at, c.change)
			exec(t, g.pg, `UPDATE tasks SET hold_at = $2, hold_by = 'sebastian', hold_reason = 'after the split' WHERE id = $1`, cardID, g.at(0))
			c.seed(g)
			if got := g.digest().Flags; !slices.Equal(got, c.flags) {
				t.Fatalf("Flags = %v, want %v", got, c.flags)
			}
		})
	}
}
