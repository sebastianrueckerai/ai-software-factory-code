package factoryd

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// OffMainChoiceRefusal is OffMainReplanRefusal for the held-production ask's
// choice that takes plan #issue off main, which the human makes with that
// choice on the card.
func OffMainChoiceRefusal(rung int, issue int64, caseWake bool) string {
	return offMainRefusal(rung, caseWake, fmt.Sprintf("Taking plan #%d off main is the human's, made with this card's choice \"Take plan #%d off main and replan\".", issue, issue))
}

func offMainRefusal(rung int, caseWake bool, why string) string {
	switch rung {
	case 3:
		return ""
	case 2:
		return why + plans.AgentStep(caseWake)
	}
	return why
}

// OpenHoldouts are proofs' extra promises of revision that wait to be
// kept or dropped.
func OpenHoldouts(proofs []gateresults.PlanProof, revision int) []gateresults.PlanProof {
	return slices.DeleteFunc(slices.Clone(proofs), func(p gateresults.PlanProof) bool {
		return p.Origin != gateresults.ProofOriginHoldout || p.Round != revision || p.State != gateresults.ProofProposed
	})
}

// HoldoutOffer is what an agent asked to keep or drop the extra promises
// open of revision reads: each by its number with its claim, its inputs
// and what it expects, how it keeps or drops one, and what a kept one
// does (cases.KeptPromise).
func HoldoutOffer(revision int, open []gateresults.PlanProof) string {
	lines := []string{fmt.Sprintf("This revision's extra promises wait to be kept or dropped before its confirmation. "+
		"Keep or drop each with the answer tool (revision %d, holdout its number, decision %s or %s, your reason as text). A kept one: %s", revision, DecisionKeep, DecisionDrop, cases.KeptPromise)}
	for _, p := range open {
		lines = append(lines, cardfaces.HoldoutFactOf(p).Line())
	}
	return strings.Join(lines, "\n")
}

// HoldoutsWait is the line of revision's extra promises open, which wait
// for the human's decision, each with its facts: the plan takes no
// confirmation before each is decided.
func HoldoutsWait(revision int, open []gateresults.PlanProof) string {
	wait, pages := "wait", "their pages"
	if len(open) == 1 {
		wait, pages = "waits", "its page"
	}
	lines := []string{fmt.Sprintf("%s of revision %d %s for the human's Keep it or Drop it on %s, and the plan takes no confirmation before each is decided:",
		textutil.Plural(len(open), "extra promise", "extra promises"), revision, wait, pages)}
	for _, p := range open {
		lines = append(lines, cardfaces.HoldoutFactOf(p).Line())
	}
	return strings.Join(lines, "\n")
}

// The answer tool's decisions on one extra promise.
const (
	DecisionKeep = "keep"
	DecisionDrop = "drop"
)
