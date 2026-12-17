package taskflow_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A card back from a wait takes a slot at the work bound: while the bound
// is taken, the card parks at the loop's top and runs nothing until a slot
// frees.
func TestAResumedCardWaitsForASlotAtTheWorkBound(t *testing.T) {
	h := newRig(t, func(h *rig) {
		h.admitResults = []activityio.ResumeSlot{{Granted: false}, {Granted: true}}
	})
	h.signalAfter(30*time.Minute, stepnames.SignalSlotFree, activityio.TaskSignal{})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	// the bound refused the first ask and the freed slot granted the second
	if len(h.admitSince) != 2 {
		t.Fatalf("admissions = %d, want the refused ask and the granted one", len(h.admitSince))
	}
	if h.rooms == 0 {
		t.Fatal("no session started at all")
	}
}
