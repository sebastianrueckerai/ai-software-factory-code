package chain_test

import (
	"testing"
)

// A card whose merge commit is recorded after the poller mapped its run
// still gets its row, at that run, with the head left as it was. A row a
// card already has never moves, and a card no range holds costs no
// compare a tick made before.
func TestACardRecordedLateGetsItsCarryRow(t *testing.T) {
	r := newPollRig(t)
	c1 := r.merge(pollCode, "a.go")
	run1 := r.push(pollCode, c1, "success")
	c2 := r.merge(pollCode, "b.go")
	r.card("t-b", pollCode, 12, c2)
	run2 := r.push(pollCode, c2, "failure")
	r.tick()

	r.card("t-a", pollCode, 11, c1)
	r.tick()

	r.wantRows(pollCode,
		row{-1, c1, run1.ID, run1.Index, "success"},
		row{0, c2, run2.ID, run2.Index, "failure"},
		row{11, c1, run1.ID, run1.Index, "success"},
		row{12, c2, run2.ID, run2.Index, "failure"})

	c3 := r.merge(pollCode, "c.go")
	r.card("t-c", pollCode, 13, c3)
	r.tick()
	compares := r.compares(pollCode)
	r.tick()
	if got := r.compares(pollCode) - compares; got != 0 {
		t.Fatalf("a card no range holds cost %d compares on its second tick, want 0: the ranges are kept", got)
	}
	r.wantRows(pollCode,
		row{-1, c1, run1.ID, run1.Index, "success"},
		row{0, c2, run2.ID, run2.Index, "failure"},
		row{11, c1, run1.ID, run1.Index, "success"},
		row{12, c2, run2.ID, run2.Index, "failure"})
}

// A card merged under k8s/ alone starts no main run: the run of the
// commit main was tested as below it carries the card. While that commit
// has no run the card waits, and the walk below it is read once.
func TestACardMergedUnderK8sAloneRidesTheRunBelowIt(t *testing.T) {
	r := newPollRig(t)
	base := r.forge.Branch(pollCode, "main")
	run0 := r.push(pollCode, base, "success")
	c1 := r.merge(pollCode, "a.go")
	c2 := r.forge.Commit(pollCode, "main", "deploy", map[string]string{"k8s/app.yaml": "replicas: 2"})
	r.card("t-k", pollCode, 12, c2)
	walk := "GET /api/v1/repos/sf/code/git/commits/" + c2

	r.tick()
	r.tick()
	r.wantRows(pollCode, row{0, base, run0.ID, run0.Index, "success"})
	if n := r.calls(walk); n != 1 {
		t.Fatalf("read %s %d times over two ticks, want 1", walk, n)
	}

	run1 := r.push(pollCode, c1, "success")
	r.tick()
	r.wantRows(pollCode,
		row{0, c1, run1.ID, run1.Index, "success"},
		row{12, c1, run1.ID, run1.Index, "success"})
}
