package ladder_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The door opens one case per key: the same ask again takes the standing
// case, a head stop is keyed on its head, and the ask's facts ride with the
// case. The factory's month cap passes the door on its kind alone and waits
// on the human.
func TestTheDoorOpensOneCasePerKey(t *testing.T) {
	w := newWorld(t)
	w.task("t-door", "waiting-agent")
	capTrip := factoryd.TripInput{TaskID: "t-door", Reason: "the month cap refuses the agent's own model calls",
		Kind: factoryd.CaseFactoryMonthCap, Choices: []string{"answer"}}
	first := w.trip(capTrip)
	if first.CaseID == 0 || first.Resolution != nil || first.Rung != 3 {
		t.Fatalf("the trip = %+v, want the case open and at the human", first)
	}
	again := w.trip(capTrip)
	if again.CaseID != first.CaseID {
		t.Fatalf("the same ask again = case %d, want the standing %d", again.CaseID, first.CaseID)
	}
	if got := w.caseByID(first.CaseID); got.Kind != factoryd.CaseFactoryMonthCap || got.StateKey == "" ||
		got.OwnerRung != 3 {
		t.Fatalf("the case is %s keyed %q with problem %q at rung %d", got.Kind, got.StateKey, got.Problem, got.OwnerRung)
	}
	if n := len(w.openCases("t-door")); n != 1 {
		t.Fatalf("%d cases on the card, want the one", n)
	}

	// a head stop is keyed on its head
	headTrip := factoryd.TripInput{TaskID: "t-door", Reason: "the session cap stopped the card",
		Kind: factoryd.CaseSessionCap, Head: "h1"}
	h1 := w.trip(headTrip)
	if h1.CaseID == 0 || h1.CaseID == first.CaseID {
		t.Fatalf("the head trip = %+v, want its own case", h1)
	}
	if again := w.trip(headTrip); again.CaseID != h1.CaseID {
		t.Fatalf("the same head again = case %d, want the standing %d", again.CaseID, h1.CaseID)
	}
	h2 := w.trip(factoryd.TripInput{TaskID: "t-door", Reason: "the session cap stopped the card",
		Kind: factoryd.CaseSessionCap, Head: "h2"})
	if h2.CaseID == h1.CaseID {
		t.Fatal("another head took the first head's case")
	}
	if n := len(w.openCases("t-door")); n != 3 {
		t.Fatalf("%d cases on the card, want the three keys", n)
	}
}
