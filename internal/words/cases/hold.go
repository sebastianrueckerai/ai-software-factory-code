package cases

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// HoldView is where a card's hold stands, read with its release card:
// Line words it with the human's reason, and says so when the release card
// releases nothing: one that ended failed or closed, or one that became a
// plan (a direct card cut into one), whose done comes before its work
// lands. Released marks one that ended done or merged, whose hold the
// card's next admission or dependency check ends.
type HoldView struct {
	Line     string
	Released bool
	Release  kernel.Task `json:"-"`
}

// The readers of the hold facts and of the card's timeline, as
// CaseFacts.Partial names them.
const (
	PartialHold     = "hold"
	PartialPlanHold = "plan hold"
	PartialTimeline = "timeline"
	PartialFreeze   = "freeze"
)

// holdStops are the answers that would start or close the card itself.
var holdStops = []string{ActResume, ActContinue, ActHandover, ActSuccessor, ActClose}

// holdRefusal is why rung, below the human, may not answer f with action
// and its args: only a human releases a held card, starts it or closes it, so
// no rung takes a resume, continue, handover, successor or close of it, a
// replan of it, which sends its work back to the planner to be filed
// again, nor a restart of its plan while a card of it is held, which
// closes the plan and files its work anew. A replan of a failed
// dependency's work leaves the card held. A hold that could not be read
// refuses as one. "" when rung may.
func holdRefusal(f CaseFacts, rung int, action string, args map[string]any) string {
	if rung >= 3 {
		return ""
	}
	var held, partial, on string
	switch {
	case action == ActRestartPlan:
		held, partial, on = f.PlanHold, PartialPlanHold, "its plan"
	case slices.Contains(holdStops, action), action == ActReplan && argString(args, "task_id") == "":
		held, partial, on = f.Hold, PartialHold, "it"
	default:
		return ""
	}
	if slices.Contains(f.Partial, partial) {
		what := "the card's hold"
		if partial == PartialPlanHold {
			what = "the holds of its plan's cards"
		}
		return fmt.Sprintf("%s could not be read, so %s cannot use `%s` on %s: try again in a minute, or hand it up to the human", what, casekinds.Who(rung), action, on)
	}
	if held == "" {
		return ""
	}
	return fmt.Sprintf("%s. Only a human releases a held card, starts it or closes it, so %s cannot use `%s` on %s: %s", held, casekinds.Who(rung), action, on, holdFit(f, rung))
}

// holdFit is what fits rung on f instead of an answer a hold refuses: the
// note and the settle where the table offers them, and the hand-up; on no
// case, an ask of the human.
func holdFit(f CaseFacts, rung int) string {
	if f.Kind == "" {
		return "ask the human instead"
	}
	var fits []string
	for _, fit := range []struct{ action, words string }{{ActNote, "note the ask"}, {ActSettle, "settle it"}} {
		if a, _ := ActionByName(fit.action); a.OfferRefusal(f, rung) == "" {
			fits = append(fits, fit.words)
		}
	}
	fits = append(fits, "hand it up to the human")
	if len(fits) == 1 {
		return fits[0]
	}
	return strings.Join(fits[:len(fits)-1], ", ") + " or " + fits[len(fits)-1]
}
