package chain_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A store fault in the recording fails the repository's poll, logged
// once over two ticks. The poller records in full on the tick after the
// fault clears: the head and the green row of a green run no card rides.
func TestAStoreFaultFailsThePollUntilItClears(t *testing.T) {
	for _, fault := range []string{"ChainHead", "MergedCardCommits", "RecordChainRun", "RecordChainHead", "ChainGreen", "RecordChainGreen"} {
		t.Run(fault, func(t *testing.T) {
			out := captureLog(t)
			r := newPollRig(t)
			c1 := r.merge(pollCode, "a.go")
			r.card("t-a", pollCode, 11, c1)
			run1 := r.push(pollCode, c1, "failure")
			r.tick()
			c2 := r.merge(pollCode, "b.go")
			run2 := r.push(pollCode, c2, "success")
			c3 := r.merge(pollCode, "c.go")
			r.card("t-c", pollCode, 13, c3)
			run3 := r.push(pollCode, c3, "running")
			f := r.faults(fault)

			r.tick()
			r.tick()
			if n := out.count("chain poller: " + pollCode + ": " + errInjected.Error()); n != 1 {
				t.Fatalf("logged the fault %d times over two ticks, want 1:\n%s", n, out.String())
			}

			f.set(false, fault)
			r.tick()
			r.wantRows(pollCode,
				row{-1, c2, run2.ID, run2.Index, "success"},
				row{0, c3, run3.ID, run3.Index, "pending"},
				row{11, c1, run1.ID, run1.Index, "failure"},
				row{13, c3, run3.ID, run3.Index, "pending"})
		})
	}
}

// A store fault in the refresh of a recorded run fails the poll: the
// unsettled read, or the status write.
func TestAStoreFaultInTheRefreshFailsThePoll(t *testing.T) {
	for _, fault := range []string{"UnsettledChainCommits", "RefreshChainStatus"} {
		t.Run(fault, func(t *testing.T) {
			out := captureLog(t)
			r := newPollRig(t)
			c1 := r.merge(pollCode, "a.go")
			r.card("t-a", pollCode, 11, c1)
			run := r.push(pollCode, c1, "running")
			r.tick()
			r.setStatus(run, "success")
			r.faults(fault)

			r.tick()

			if n := out.count(errInjected.Error()); n != 1 {
				t.Fatalf("logged the fault %d times, want 1:\n%s", n, out.String())
			}
			r.wantRows(pollCode, row{0, c1, run.ID, run.Index, "pending"}, row{11, c1, run.ID, run.Index, "pending"})
		})
	}
}

// A required context that cannot be read fails the poll of a commit whose
// verdict a carry row needs.
func TestAnUnreadableRequiredContextFailsThePoll(t *testing.T) {
	out := captureLog(t)
	r := newPollRig(t)
	r.setChain(pollCode, policy.ChainConfig{Requires: []string{roll}})
	c1 := r.merge(pollCode, "a.go")
	r.card("t-a", pollCode, 11, c1)
	r.push(pollCode, c1, "success")
	r.forge.Fail("GET /api/v1/repos/sf/code/commits/{ref}/status", 500, `{"message":"broken"}`)

	r.tick()

	r.wantRows(pollCode)
	if n := out.count("chain poller: " + pollCode + ": "); n != 1 {
		t.Fatalf("logged the failure %d times, want 1:\n%s", n, out.String())
	}
}

// The late path's store and forge faults are logged once and gate
// nothing: its uncarried read, its row write, the tested-commit walk.
func TestALatePathFaultIsLoggedOnce(t *testing.T) {
	for _, fault := range []string{"RecordChainRun", "walk"} {
		t.Run(fault, func(t *testing.T) {
			out := captureLog(t)
			r := newPollRig(t)
			c1 := r.merge(pollCode, "a.go")
			run1 := r.push(pollCode, c1, "success")
			c2 := r.merge(pollCode, "b.go")
			run2 := r.push(pollCode, c2, "success")
			r.tick()
			if fault == "walk" {
				k := r.forge.Commit(pollCode, "main", "deploy", map[string]string{"k8s/a.yaml": "x"})
				r.card("t-k", pollCode, 13, k)
				r.forge.Fail("GET /api/v1/repos/sf/code/git/commits/"+k, 500, `{"message":"broken"}`)
			} else {
				r.card("t-a", pollCode, 11, c1)
				r.faults(fault)
			}

			r.tick()
			r.tick()

			if n := out.count("late carry rows"); n != 1 {
				t.Fatalf("logged the late fault %d times over two ticks, want 1:\n%s", n, out.String())
			}
			r.wantRows(pollCode, row{0, c2, run2.ID, run2.Index, "success"})
			_ = run1
		})
	}
}

// The reconciler's and the uncarried watch's store faults are logged and
// stop nothing: the covered read, the uncarried read, the alert's raise
// and its resolve.
func TestTheWatchesStoreFaultsAreLogged(t *testing.T) {
	for fault, line := range map[string]string{
		"ChainCovered":          "covered cards",
		"UncarriedMerged":       "uncarried cards",
		"InsertAlert":           "raise chain_uncarried",
		"ResolveChainUncarried": "resolve chain_uncarried",
	} {
		t.Run(fault, func(t *testing.T) {
			out := captureLog(t)
			r := newPollRig(t)
			r.card("t-old", pollCode, 11, "")
			r.advance(2 * policy.DefaultChainStall)
			run := r.push(pollCode, r.forge.Branch(pollCode, "main"), "success")
			r.faults(fault)

			r.tick()

			if out.count(line) != 1 {
				t.Fatalf("log lacks %q:\n%s", line, out.String())
			}
			r.wantRows(pollCode, row{0, run.CommitSHA, run.ID, run.Index, "success"})
		})
	}
}
