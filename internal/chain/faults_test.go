package chain_test

import (
	"testing"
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
