package chain_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The first recording of a repository maps its newest run alone: the card
// merged under it rides it, and the head row names it. A card merged
// under an older run of the window still gets its row, at its own run.
func TestTheFirstRecordingMapsTheNewestRunAndTheLatePathTheOlder(t *testing.T) {
	r := newPollRig(t)
	older := r.merge(pollCode, "a.go")
	r.card("t-a", pollCode, 11, older)
	old := r.push(pollCode, older, "success")
	newer := r.merge(pollCode, "b.go")
	r.card("t-b", pollCode, 12, newer)
	run := r.push(pollCode, newer, "success")

	r.tick()

	r.wantRows(pollCode,
		row{0, newer, run.ID, run.Index, "success"},
		row{11, older, old.ID, old.Index, "success"},
		row{12, newer, run.ID, run.Index, "success"})
}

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

// A run no pull request rides is recorded as the head row alone.
func TestARunNoCardRidesWritesTheHeadRowAlone(t *testing.T) {
	r := newPollRig(t)
	c1 := r.merge(pollCode, "a.go")
	run := r.push(pollCode, c1, "success")

	r.tick()

	r.wantRows(pollCode, row{0, c1, run.ID, run.Index, "success"})
}

// A run carries the cards whose own merge commit lies in its range: a
// card merged on another branch gets no row, however close its commit.
func TestARunCarriesTheCardsByTheirMergeCommit(t *testing.T) {
	r := newPollRig(t)
	side := r.forge.Commit(pollCode, "side", "side change", map[string]string{"side.go": "x"})
	r.card("t-side", pollCode, 13, side)
	c1 := r.merge(pollCode, "a.go")
	r.card("t-a", pollCode, 11, c1)
	run := r.push(pollCode, c1, "success")

	r.tick()

	r.wantRows(pollCode,
		row{0, c1, run.ID, run.Index, "success"},
		row{11, c1, run.ID, run.Index, "success"})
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

// A repository whose runs list holds no main run records nothing.
func TestARepositoryWithoutARunRecordsNothing(t *testing.T) {
	r := newPollRig(t)

	r.tick()

	r.wantRows(pollCode)
}

// The poller serves every project, not one repository: a run on each of
// two repositories records both chains.
func TestThePollerRecordsTheChainOfEveryProject(t *testing.T) {
	r := newPollRig(t, pollCode, pollDemo)
	c1 := r.merge(pollCode, "a.go")
	r.card("t-a", pollCode, 11, c1)
	run1 := r.push(pollCode, c1, "success")
	d1 := r.merge(pollDemo, "a.go")
	r.card("t-d", pollDemo, 3, d1)
	run2 := r.push(pollDemo, d1, "success")

	r.tick()

	r.wantRows(pollCode, row{0, c1, run1.ID, run1.Index, "success"}, row{11, c1, run1.ID, run1.Index, "success"})
	r.wantRows(pollDemo, row{0, d1, run2.ID, run2.Index, "success"}, row{3, d1, run2.ID, run2.Index, "success"})
}

// A carry row carries its commit's verdict, not its run's own status: a
// run that succeeds while a required context is pending writes a pending
// row. The context reporting success turns the row green on the next
// tick, and the card it carried ends then.
func TestACarryRowCarriesItsCommitsVerdict(t *testing.T) {
	r := newPollRig(t)
	r.setChain(pollCode, policy.ChainConfig{Requires: []string{"factory/roll"}})
	c1 := r.merge(pollCode, "a.go")
	r.card("t-a", pollCode, 11, c1)
	run := r.push(pollCode, c1, "success")

	r.tick()
	r.wantRows(pollCode, row{0, c1, run.ID, run.Index, "pending"}, row{11, c1, run.ID, run.Index, "pending"})
	if got := r.ended(); len(got) != 0 {
		t.Fatalf("ended %v before the roll reported, want none", got)
	}

	r.status(pollCode, c1, "factory/roll", "success")
	r.tick()
	r.wantRows(pollCode, row{0, c1, run.ID, run.Index, "success"}, row{11, c1, run.ID, run.Index, "success"})
	if got := r.ended(); len(got) != 1 || got[0] != "t-a" {
		t.Fatalf("ended %v, want [t-a]", got)
	}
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

// The refresh re-reads the verdict of a finished run only while its carry
// row is not green: a red row turns green by a manual re-run, and a green
// row is final, its commit's statuses not read again.
func TestTheRefreshReadsOnlyRowsNotYetGreen(t *testing.T) {
	r := newPollRig(t)
	r.setChain(pollCode, policy.ChainConfig{Requires: []string{"factory/roll"}})
	c1 := r.merge(pollCode, "a.go")
	r.card("t-a", pollCode, 11, c1)
	run1 := r.push(pollCode, c1, "failure")
	r.status(pollCode, c1, "factory/roll", "success")
	r.tick()
	c2 := r.merge(pollCode, "b.go")
	r.card("t-b", pollCode, 12, c2)
	run2 := r.push(pollCode, c2, "success")
	r.status(pollCode, c2, "factory/roll", "success")
	r.tick()
	r.wantRows(pollCode,
		row{0, c2, run2.ID, run2.Index, "success"},
		row{11, c1, run1.ID, run1.Index, "failure"},
		row{12, c2, run2.ID, run2.Index, "success"})

	statusOf := func(sha string) int { return r.calls("GET /api/v1/repos/sf/code/commits/" + sha + "/status") }
	before1, before2 := statusOf(c1), statusOf(c2)
	r.tick()
	if got := statusOf(c1) - before1; got != 1 {
		t.Fatalf("a tick read the red row's statuses %d times, want 1", got)
	}
	if got := statusOf(c2) - before2; got != 1 {
		t.Fatalf("a tick read the head's statuses %d times, want 1 (the head verdict alone)", got)
	}

	r.setStatus(run1, "success")
	r.tick()
	r.wantRows(pollCode,
		row{0, c2, run2.ID, run2.Index, "success"},
		row{11, c1, run1.ID, run1.Index, "success"},
		row{12, c2, run2.ID, run2.Index, "success"})
	before1 = statusOf(c1)
	r.tick()
	if got := statusOf(c1) - before1; got != 0 {
		t.Fatalf("a tick read the green row's statuses %d times, want 0", got)
	}
}
