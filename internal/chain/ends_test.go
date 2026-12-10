package chain_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A green run no card rides, behind a newer waiting run, covers the cards
// before it: the green row records it once its commit's verdict is green,
// and the card a pending run carried ends.
func TestAGreenRunBehindAWaitingOneCoversTheCardsBeforeIt(t *testing.T) {
	r := newPollRig(t)
	c1 := r.merge(pollCode, "a.go")
	r.push(pollCode, c1, "success")
	r.tick()

	c2 := r.merge(pollCode, "b.go")
	r.card("t-b", pollCode, 12, c2)
	run2 := r.push(pollCode, c2, "running")
	c3 := r.merge(pollCode, "c.go")
	run3 := r.push(pollCode, c3, "success")
	c4 := r.merge(pollCode, "d.go")
	run4 := r.push(pollCode, c4, "waiting")
	r.tick()

	r.wantRows(pollCode,
		row{-1, c3, run3.ID, run3.Index, "success"},
		row{0, c4, run4.ID, run4.Index, "pending"},
		row{12, c2, run2.ID, run2.Index, "pending"})
	if got := r.ended(); !slices.Equal(got, []string{"t-b"}) {
		t.Fatalf("ended %v, want [t-b]", got)
	}
}

// The green row follows the newest run whose commit's verdict is green: a
// green run whose commit has not reported a required context is passed
// over for the green one before it.
func TestTheGreenRowPassesOverAGreenRunOfAPendingCommit(t *testing.T) {
	r := newPollRig(t)
	r.setChain(pollCode, policy.ChainConfig{Requires: []string{"factory/roll"}})
	c1 := r.merge(pollCode, "a.go")
	run1 := r.push(pollCode, c1, "success")
	r.status(pollCode, c1, "factory/roll", "success")
	r.tick()

	c2 := r.merge(pollCode, "b.go")
	run2 := r.push(pollCode, c2, "success")
	c3 := r.merge(pollCode, "c.go")
	run3 := r.push(pollCode, c3, "running")
	r.tick()

	r.wantRows(pollCode,
		row{-1, c1, run1.ID, run1.Index, "success"},
		row{0, c3, run3.ID, run3.Index, "pending"})
	_ = run2
}

// Every tick ends each merged card a green chain covers, through End: an
// uncovered card is left, and a failing End stops no other card.
func TestEveryTickEndsTheCoveredMergedCards(t *testing.T) {
	r := newPollRig(t)
	c1 := r.merge(pollCode, "a.go")
	r.card("t-a", pollCode, 11, c1)
	r.push(pollCode, c1, "success")
	c2 := r.merge(pollCode, "b.go")
	r.card("t-b", pollCode, 12, c2)
	r.push(pollCode, c2, "success")
	c3 := r.merge(pollCode, "c.go")
	r.card("t-c", pollCode, 13, c3)
	r.push(pollCode, c3, "failure")
	r.failEnd("t-a", errors.New("temporal unavailable"))

	r.tick()

	if got := r.ended(); !slices.Equal(got, []string{"t-b"}) {
		t.Fatalf("ended %v, want [t-b]: t-a's End fails, t-c's run is red", got)
	}
}

// A covered card whose End keeps failing logs its failure once, not every
// tick; an End that succeeds forgets it, so the next failure logs again.
func TestAFailingEndLogsOnceUntilItSucceeds(t *testing.T) {
	out := captureLog(t)
	r := newPollRig(t)
	c1 := r.merge(pollCode, "a.go")
	r.card("t-a", pollCode, 11, c1)
	r.push(pollCode, c1, "success")
	r.failEnd("t-a", errors.New("temporal unavailable"))
	line := "end t-a: temporal unavailable"

	r.tick()
	r.tick()
	if n := out.count(line); n != 1 {
		t.Fatalf("logged %q %d times over two failing ticks, want 1", line, n)
	}

	r.failEnd("t-a", nil)
	r.tick()
	r.failEnd("t-a", errors.New("temporal unavailable"))
	r.tick()
	if n := out.count(line); n != 2 {
		t.Fatalf("logged %q %d times after a success between, want 2", line, n)
	}
}

// A card that reaches merged under an already green head ends on the
// next tick, with no new run.
func TestACardMergedUnderAGreenHeadEndsOnTheNextTick(t *testing.T) {
	r := newPollRig(t)
	c1 := r.merge(pollCode, "a.go")
	run := r.push(pollCode, c1, "success")
	r.tick()

	r.card("t-a", pollCode, 11, c1)
	r.tick()

	r.wantRows(pollCode, row{0, c1, run.ID, run.Index, "success"}, row{11, c1, run.ID, run.Index, "success"})
	if got := r.ended(); !slices.Equal(got, []string{"t-a"}) {
		t.Fatalf("ended %v, want [t-a]", got)
	}
}

// A merged card the chain never carries alerts once its age passes the
// project's stall bound, in a served repository and in one whose mode is
// none. The alert stands once, and resolves when the card gains a carry
// row or leaves merged. A card younger than the bound raises nothing.
func TestAnUncarriedMergedCardAlertsAfterTheBound(t *testing.T) {
	r := newPollRig(t, pollCode, pollDemo)
	r.setChain(pollCode, policy.ChainConfig{Stall: 20 * time.Minute})
	r.setChain(pollDemo, policy.ChainConfig{Mode: "none"})
	r.card("t-old", pollCode, 11, "")
	r.cardAt("t-young", pollCode, 12, "", r.poller.Now().Add(-10*time.Minute))
	r.card("t-demo", pollDemo, 3, "")

	r.tick()
	r.tick()
	want := []string{"sf/code sf/code t-old", "sf/demo sf/demo t-demo"}
	if got := r.openAlerts(factoryd.AlertChainUncarried); !slices.Equal(got, want) {
		t.Fatalf("open chain_uncarried %v, want %v", got, want)
	}

	c1 := r.merge(pollCode, "a.go")
	if err := r.store.SetTaskMergeCommit(t.Context(), "t-old", c1); err != nil {
		t.Fatal(err)
	}
	r.push(pollCode, c1, "success")
	if _, err := r.store.DB().ExecContext(t.Context(), `UPDATE tasks SET status = 'done' WHERE id = 't-demo'`); err != nil {
		t.Fatal(err)
	}
	r.tick()
	if got := r.openAlerts(factoryd.AlertChainUncarried); len(got) != 0 {
		t.Fatalf("open chain_uncarried %v once carried or done, want none", got)
	}
}

// A project file whose chain block cannot run leaves its repository
// unrecorded, but a card merged before the file broke still alerts after
// the default stall bound.
func TestAnUncarriedCardAlertsInARepositoryWhoseChainBlockIsBroken(t *testing.T) {
	r := newPollRig(t)
	r.setChain(pollCode, policy.ChainConfig{Mode: "sideways"})
	r.cardAt("t-a", pollCode, 11, "", r.poller.Now().Add(-policy.DefaultChainStall-time.Minute))
	r.cardAt("t-b", pollCode, 12, "", r.poller.Now().Add(-policy.DefaultChainStall+time.Minute))

	r.tick()

	if got := r.openAlerts(factoryd.AlertChainUncarried); !slices.Equal(got, []string{"sf/code sf/code t-a"}) {
		t.Fatalf("open chain_uncarried %v, want the card past the default bound alone", got)
	}
}
