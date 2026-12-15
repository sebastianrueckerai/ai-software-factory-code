package chain_test

import (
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
