package chain_test

import (
	"net/http"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const roll = "factory/roll"

// twoRuns is a window of two green runs: A on c1 carrying pull request 11,
// B on c2 carrying 12, the chain's test context named roll.
func pollTwoRuns(t *testing.T) (r *pollRig, c1, c2 string, a, b row) {
	r = newPollRig(t)
	r.setChain(pollCode, policy.ChainConfig{TestContext: roll})
	c1 = r.merge(pollCode, "a.go")
	r.card("t-a", pollCode, 11, c1)
	runA := r.push(pollCode, c1, "success")
	c2 = r.merge(pollCode, "b.go")
	r.card("t-b", pollCode, 12, c2)
	runB := r.push(pollCode, c2, "success")
	return r, c1, c2, row{11, c1, runA.ID, runA.Index, "success"}, row{12, c2, runB.ID, runB.Index, "success"}
}

func withPR(x row, pr int64) row { x.PR = pr; return x }

// A run whose test context the workflow skipped for a newer head is
// superseded: its card takes the verdict of the first later run that
// tested a commit holding it.
func TestASupersededRunsCardsTakeTheNextRunsVerdict(t *testing.T) {
	r, c1, c2, _, b := pollTwoRuns(t)
	r.status(pollCode, c1, roll, "skipped")
	r.status(pollCode, c2, roll, "success")

	r.tick()

	r.wantRows(pollCode, withPR(b, 0), withPR(b, 11), b)
}

// An older run that tested its commit is not superseded: its card keeps
// its own run.
func TestATestedOlderRunIsNotSuperseded(t *testing.T) {
	r, c1, _, a, b := pollTwoRuns(t)
	r.status(pollCode, c1, roll, "success")

	r.tick()

	r.wantRows(pollCode, withPR(b, 0), a, b)
}

// With no test context named nothing is superseded: A's card records A's
// run.
func TestWithoutATestContextNothingIsSuperseded(t *testing.T) {
	r, c1, _, a, b := pollTwoRuns(t)
	r.setChain(pollCode, policy.ChainConfig{})
	r.status(pollCode, c1, roll, "skipped")

	r.tick()

	r.wantRows(pollCode, withPR(b, 0), a, b)
}

// A run whose test context is skipped while its commit is still main's
// head is not superseded: no newer run exists, its cards record it. The
// stale run before it, reporting no context, passes its card on to it.
func TestASkippedTestOnTheHeadKeepsItsRun(t *testing.T) {
	r, _, c2, _, b := pollTwoRuns(t)
	r.status(pollCode, c2, roll, "skipped")

	r.tick()

	r.wantRows(pollCode, withPR(b, 0), withPR(b, 11), b)
}

// A stale run whose commit reports no test context at all, or answers 404
// to the status read, is superseded as one with the context skipped.
func TestAnAbsentTestContextIsSuperseded(t *testing.T) {
	for _, notFound := range []bool{false, true} {
		r, _, _, _, b := pollTwoRuns(t)
		if notFound {
			r.forge.Fail("GET /api/v1/repos/sf/code/commits/{ref}/status", http.StatusNotFound, `{"message":"not found"}`)
		}

		r.tick()

		r.wantRows(pollCode, withPR(b, 0), withPR(b, 11), b)
	}
}

// A status read that fails leaves the pass running and the run not
// superseded: the head row is written, the card records its own run, and
// the failed read logs once over two ticks.
func TestAFailedTestContextReadStopsNothing(t *testing.T) {
	out := captureLog(t)
	r, _, _, a, b := pollTwoRuns(t)
	r.forge.Fail("GET /api/v1/repos/sf/code/commits/{ref}/status", http.StatusInternalServerError, `{"message":"broken"}`)

	r.tick()
	r.tick()

	r.wantRows(pollCode, withPR(b, 0), a, b)
	if n := out.count("test context read"); n != 1 {
		t.Fatalf("logged the failed read %d times, want 1", n)
	}
}

// A finished run's answer is kept: with B's required context pending the
// head stays pending and the green walk reaches A on every tick, yet a
// later tick reads A's statuses no more. The kept answer belongs to the
// context it was read for: a policy naming another test context judges
// A on that one.
func TestASupersededAnswerIsKeptPerTestContext(t *testing.T) {
	r, c1, c2, _, b := pollTwoRuns(t)
	r.setChain(pollCode, policy.ChainConfig{TestContext: roll, Requires: []string{roll}})
	r.status(pollCode, c1, roll, "skipped")
	r.status(pollCode, c2, roll, "pending")
	reads := "GET /api/v1/repos/sf/code/commits/" + c1 + "/status"

	r.tick()
	r.tick()
	if n := r.calls(reads); n != 1 {
		t.Fatalf("read c1's statuses %d times over two ticks, want 1", n)
	}

	r.setChain(pollCode, policy.ChainConfig{TestContext: "factory/other", Requires: []string{roll}})
	r.tick()
	if n := r.calls(reads); n != 2 {
		t.Fatalf("read c1's statuses %d times after the context changed, want 2", n)
	}
	b.Status = "pending"
	r.wantRows(pollCode, withPR(b, 0), withPR(b, 11), b)
}
