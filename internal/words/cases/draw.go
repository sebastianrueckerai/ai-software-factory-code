package cases

import (
	"fmt"
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// DrawBoundError refuses a draw past a bound of its rung: the card's draw
// bound (Card) or the project's pool. Fit is the largest of the rooms
// below the one asked that every bound of the rung leaves room for, of
// count 0 for none.
type DrawBoundError struct {
	Card bool
	Fit  Room
}

// Error names the bound, the largest count that fits and what it is worth.
func (e *DrawBoundError) Error() string {
	leaves, more := "the escalation pool leaves room for %s this month", "the human"
	if e.Card {
		leaves, more = "the card's draw bound leaves room for %s", "the factory agent or the human"
	}
	if e.Fit.N == 0 {
		return fmt.Sprintf(leaves, "no more session's worth") + ": hand it up (`hand_up`) for " + more + " to give more"
	}
	return fmt.Sprintf(leaves, moreWorthWords(e.Fit.N)) + ", about " + e.Fit.worthText() + ": ask for that, or hand it up (`hand_up`) for " + more + " to give more"
}

// NewDrawBound is the refusal of draw want on rung: against cardLeft on
// rungs 0 and 1 first, then against poolLeft on rungs 0 to 2, with the
// largest of below that fits. nil when want fits.
func NewDrawBound(rung int, want policy.Draw, below []Room, cardLeft, poolLeft policy.Draw) *DrawBoundError {
	within := func(d policy.Draw) bool {
		return rung > 2 || fitsIn(d, poolLeft) && (rung == 2 || fitsIn(d, cardLeft))
	}
	if within(want) {
		return nil
	}
	e := &DrawBoundError{Card: rung <= 1 && !fitsIn(want, cardLeft)}
	e.Fit, _ = roomFit(below, func(o Room) bool { return within(o.Draw()) })
	return e
}

// RetriedAs names the card that replaced failed dependency id of f's card
// when a retry filed one: the dependency the retry moved the card onto, or
// the replacement the failed dependency names.
func RetriedAs(f CaseFacts, id string) (string, bool) {
	if id == "" {
		return "", false
	}
	for _, d := range f.Dependencies {
		switch {
		case d.TaskID == plans.RetryID(id) || d.RetryOf == id:
			if d.Issue != 0 {
				return fmt.Sprintf("#%d", d.Issue), true
			}
			return d.TaskID, true
		case d.TaskID == id && d.Replaced != "":
			return d.Replaced, true
		}
	}
	return "", false
}

// RetryRefusal is why a retry does not take dependency d, "" when it does.
func RetryRefusal(d DepFact) string {
	switch {
	case d.Status != "failed":
		return fmt.Sprintf("dependency #%d is %s, not failed", d.Issue, d.Status)
	case d.Replaced != "":
		return fmt.Sprintf("dependency #%d was retried as %s already", d.Issue, d.Replaced)
	case !retryableEnd(d.Why):
		return fmt.Sprintf("dependency #%d ended for good: %s", d.Issue, FirstLineCut(d.Why))
	}
	return ""
}

// boughtNothing reports the design's refusal of a draw: a draw happened, no push
// and no filed revision since, the head, the checks and the findings
// unchanged since it, and a session ended since it (weighedDraw). A draw
// whose row recorded no findings, or
// one on facts whose timeline could not be read, is weighed on the head and
// the checks. At an agent time stop the draw weighed is the newest that
// raised agent time: one that raised nothing the stop names is no draw.
func boughtNothing(f CaseFacts) bool {
	d, ok := weighedDraw(f)
	return ok && !d.Pushed && !d.Revised && d.Head == f.Head && d.Checks == f.Checks &&
		(d.Findings == nil || slices.Contains(f.Partial, PartialTimeline) || slices.Equal(d.Findings, f.Findings))
}

// weighedDraw is the draw the guard weighs on f: none until a session
// ended since it, as the card's attempts pass the sessions its row
// recorded, so a draw the running session still spends, or one before the
// first session, has bought nothing yet. A row that recorded no sessions
// is weighed once the card ran one.
func weighedDraw(f CaseFacts) (DrawFacts, bool) {
	var d DrawFacts
	switch {
	case f.Kind == casekinds.CaseAgentTimeCap && f.TimeDraw != nil:
		d = *f.TimeDraw
	case f.Kind != casekinds.CaseAgentTimeCap && f.LastDrawAt != nil:
		d = DrawFacts{At: *f.LastDrawAt, Head: f.DrawHead, Checks: f.DrawChecks, Findings: f.DrawFindings, FromSessions: f.DrawFromSessions,
			Pushed: f.PushedSinceDraw, Revised: f.RevisedSinceDraw}
	default:
		return DrawFacts{}, false
	}
	return d, f.Attempts > d.FromSessions
}

// boughtNothingText is boughtNothing's refusal, with the actions that
// draw nothing.
func boughtNothingText(f CaseFacts) string {
	d, _ := weighedDraw(f)
	return boughtNothingWords(f, "draw", kernel.Moment{At: d.At, Layout: kernel.LayoutClock}.Words()) + ": hand over, start a successor, replan or close"
}

// BoughtNothingLine is what an extend's answer on f tells the human, whom
// the guard does not refuse: the last grant, at its time, bought nothing.
// "" when boughtNothing does not hold.
func BoughtNothingLine(f Facts) string {
	if !boughtNothing(f.CaseFacts) {
		return ""
	}
	d, _ := weighedDraw(f.CaseFacts)
	return textutil.Capitalize(boughtNothingWords(f.CaseFacts, "grant", f.Say(d.At, kernel.LayoutClock))) + "."
}

// boughtNothingWords says the weighed draw on f, called what and said at
// at, bought nothing, and what did not change since.
func boughtNothingWords(f CaseFacts, what, at string) string {
	since := "push"
	if f.Kind == casekinds.CaseAgentTimeCap {
		what = "agent-time " + what
	}
	if f.Planner {
		since = "plan revision, stored part or draft item"
	}
	return "the last " + what + " at " + at + " bought nothing, with no " + since + " since and the head, " +
		"the checks and the findings unchanged"
}

// DrawWithin is why room does not fit rung's bounds on f, "" when it fits:
// the card's draw bound for rungs 0 and 1, the pool for rungs 0 to 2, each
// refusal with the largest count that fits and what it is worth, as the
// store's own weighing refuses it.
func DrawWithin(f CaseFacts, rung int, room Room) string {
	if e := NewDrawBound(rung, room.Draw(), Below(f, room), f.CardDrawLeft, f.PoolLeft); e != nil {
		return e.Error()
	}
	return ""
}
