package factoryd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// OffMainReplanRefusal is the rule for a replan that takes the plan's merged
// work off main: only the human takes it, at every level, as a confirmation
// of a revision that takes work off main is only the human's. "" for rung 3.
func OffMainReplanRefusal(rung int) string {
	return offMainRefusal(rung, "A replan that takes merged work off main is the human's, made with the off-main box of the card's Send back to the planner.")
}

// OffMainChoiceRefusal is OffMainReplanRefusal for the held-production ask's
// choice that takes plan #issue off main, which the human makes with that
// choice on the card.
func OffMainChoiceRefusal(rung int, issue int64) string {
	return offMainRefusal(rung, fmt.Sprintf("Taking plan #%d off main is the human's, made with this card's choice \"Take plan #%d off main and replan\".", issue, issue))
}

func offMainRefusal(rung int, why string) string {
	switch rung {
	case 3:
		return ""
	case 2:
		return why + plans.PlanAgentStep
	}
	return why
}

// RevisionTakesOffMain says revision n of plan taskID names merged cards to
// take off main. A revision that cannot be read counts as one that does.
func RevisionTakesOffMain(ctx context.Context, s planRevisions, taskID string, n int) (bool, error) {
	rev, ok, err := s.PlanRevision(ctx, taskID, n)
	if err != nil || !ok {
		return true, err
	}
	var p plans.Plan
	if err := json.Unmarshal(rev.Plan, &p); err != nil {
		return true, fmt.Errorf("revision %d of %s: %w", n, taskID, err)
	}
	return len(p.TakeOffMain) > 0, nil
}

// planOffer is the line of rung 2's statement on a plan case: what the
// agent may do with the answer tool, as PlanAnswerRefusal allows it, and
// on a confirmation whose extra promises open wait, each of them with its
// claim, its inputs and what it expects where HoldoutRefusal lets the agent
// keep or drop it.
func planOffer(c cases.Case, autonomy string, takesOffMain bool, open []gateresults.PlanProof) string {
	revision, _ := sessionfacts.ToInt(c.Facts["revision"])
	index, _ := sessionfacts.ToInt(c.Facts["index"])
	at := fmt.Sprintf("revision %d, question %d", revision, index)
	if c.Kind == casekinds.CasePlanQuestion {
		if why := plans.PlanAnswerRefusal(2, autonomy, false, false); why != "" {
			return why
		}
		return fmt.Sprintf("You may answer this question with the answer tool (%s).", at)
	}
	confirmWhy := plans.PlanAnswerRefusal(2, autonomy, true, takesOffMain)
	reviseWhy := plans.PlanAnswerRefusal(2, autonomy, false, false)
	var settle string
	if len(open) > 0 && plans.HoldoutRefusal(2, autonomy) == "" {
		settle = holdoutOffer(revision, open)
	}
	switch {
	case confirmWhy == "" && settle != "":
		return settle + fmt.Sprintf("Once each is kept or dropped, you may confirm this plan with the answer tool (%s, decision confirm), or request changes (decision revise, with your words).", at)
	case confirmWhy == "":
		return fmt.Sprintf("You may confirm this plan with the answer tool (%s, decision confirm), or request changes (decision revise, with your words).", at)
	case reviseWhy == "":
		return settle + confirmWhy + fmt.Sprintf(" You may request changes with the answer tool (%s, decision revise, with your words).", at)
	}
	return confirmWhy
}

// holdoutOffer is the part of rung 2's statement that lists the extra
// promises open of revision, each by its number with its claim, its inputs
// and what it expects, and how the agent keeps or drops one.
func holdoutOffer(revision int, open []gateresults.PlanProof) string {
	var b strings.Builder
	fmt.Fprintf(&b, "This revision's extra promises wait to be kept or dropped, and its confirmation waits for them: each is a claim the plan's criteria missed, which a test the building agents never see checks once it is kept. "+
		"Keep or drop each with the answer tool (revision %d, holdout its number, decision %s or %s, your reason as text).\n", revision, DecisionKeep, DecisionDrop)
	for _, p := range open {
		fmt.Fprintf(&b, "- holdout %d: %s\n  inputs: %s\n  expected: %s\n", p.Idx, p.Claim, p.Inputs, p.Expected)
	}
	return b.String()
}
