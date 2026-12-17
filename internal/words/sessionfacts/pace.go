package sessionfacts

import (
	"fmt"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// Pace is how far the card has come against what it has: its changed lines
// against the bound, its spend against the budget, and its time. Lines < 0
// means not measured.
type Pace struct {
	Lines, BoundLines                            int
	SpentEUR, BudgetEUR                          float64
	ReserveEUR                                   float64 // the gate reserve a session's room holds out
	SpentMinutes, LeftMinutes, Attempt, Sessions int
}

// Line is the pace as the statement's one sentence.
func (p Pace) Line() string {
	lines := "changed lines are not measured at this moment"
	if p.Lines >= 0 {
		lines = fmt.Sprintf("%d changed lines so far against its bound of %d", p.Lines, p.BoundLines)
	}
	return fmt.Sprintf("Pace of the card: %s; %s EUR spent, %s left; %d minutes of agent time spent, %d left; session %d of %d.",
		lines, textutil.EUR(p.SpentEUR), textutil.EUR(max(0, policy.SessionHeadroom(p.BudgetEUR-p.SpentEUR, p.ReserveEUR))), p.SpentMinutes, max(0, p.LeftMinutes), p.Attempt, p.Sessions)
}
