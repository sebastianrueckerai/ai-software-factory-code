package factoryd

import (
	"fmt"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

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

// The answer tool's decisions on one extra promise.
const (
	DecisionKeep = "keep"
	DecisionDrop = "drop"
)
