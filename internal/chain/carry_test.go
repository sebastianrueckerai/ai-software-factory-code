package chain_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

// A later run carries the cards merged since the run before it, read
// from the compare of the two commits. A commit no card holds gets no
// row, and a pull request already mapped keeps its own run.
func TestALaterRunCarriesTheCardsMergedSinceTheRunBeforeIt(t *testing.T) {
	r := newPollRig(t)
	c1 := r.merge(pollCode, "a.go")
	r.card("t-a", pollCode, 11, c1)
	run1 := r.push(pollCode, c1, "success")
	r.tick()

	c2 := r.merge(pollCode, "b.go")
	r.card("t-b", pollCode, 12, c2)
	c3 := r.merge(pollCode, "c.go")
	run3 := r.push(pollCode, c3, "failure")
	r.tick()

	r.wantRows(pollCode,
		row{0, c3, run3.ID, run3.Index, "failure"},
		row{11, c1, run1.ID, run1.Index, "success"},
		row{12, c3, run3.ID, run3.Index, "failure"})
}

// Only push runs on main are the chain: a run of another branch and a
// run without a commit are not read.
func TestOnlyPushRunsOnMainAreTheChain(t *testing.T) {
	r := newPollRig(t)
	c1 := r.merge(pollCode, "a.go")
	run := r.push(pollCode, c1, "success")
	r.forge.AddRun(pollCode, forgetest.Run{CommitSHA: c1, Event: "push", PrettyRef: "feature", Status: "failure"})
	r.forge.AddRun(pollCode, forgetest.Run{CommitSHA: "", Event: "push", PrettyRef: "main", Status: "failure"})

	r.tick()

	r.wantRows(pollCode, row{0, c1, run.ID, run.Index, "success"})
}

// The head row is the AND of every push run on its commit: a green run
// beside a red one fails the head and the carry row, and a re-run that
// turns the red one green concludes both.
func TestTheHeadIsTheANDOfTheRunsOnItsCommit(t *testing.T) {
	r := newPollRig(t)
	c1 := r.merge(pollCode, "a.go")
	r.card("t-a", pollCode, 11, c1)
	green := r.push(pollCode, c1, "success")
	red := r.push(pollCode, c1, "failure")

	r.tick()
	r.wantRows(pollCode, row{0, c1, red.ID, red.Index, "failure"}, row{11, c1, red.ID, red.Index, "failure"})

	r.setStatus(red, "success")
	r.tick()
	r.wantRows(pollCode, row{0, c1, red.ID, red.Index, "success"}, row{11, c1, red.ID, red.Index, "success"})
	_ = green
}
