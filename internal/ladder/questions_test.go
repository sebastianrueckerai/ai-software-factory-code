package ladder_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The room's ask rounds an uncovered need up to the cent, and asks nothing
// when the room covers the need.
func TestTheRoomsRaiseRoundsUpToTheCent(t *testing.T) {
	f := factoryd.CaseFacts{SessionCap: 4, Attempts: 1, AgentTimeS: 3600, AgentTimeCapS: 3600,
		FloorEUR: 0.123456, LeftEUR: 0, BudgetEUR: 2, CeilingEUR: 5}
	if r := factoryd.RoomFor(f, 1, true); r.EUR != 0.13 {
		t.Fatalf("the raise is %v, want 0.13", r.EUR)
	}
	f.LeftEUR = 1
	if r := factoryd.RoomFor(f, 1, true); r.EUR != 0 {
		t.Fatalf("the raise is %v, want none while the room covers the need", r.EUR)
	}
}
