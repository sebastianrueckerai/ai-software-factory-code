package factoryd

import (
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// The rung answer contract: the JSON schema of the answer tool a rung's
// model call is forced through, the typed answer its arguments parse
// into, and the validator that refuses an answer outside the schema's
// enums. All pure functions on CaseFacts; the conversation that asks and
// the re-ask on a refusal are runRung's business.

// answerReasonKinds is the closed enum of an answer's reason_kind: every
// case kind, then the check-in's reason constants, the shapes of a stop
// only a human can act on; the policy class is a case kind and listed once.
// A new kind joins CaseKinds and lands here with it; no free text does.
var answerReasonKinds = func() []string {
	var out []string
	for _, k := range cases.CaseKinds() {
		out = append(out, string(k))
	}
	return append(out, sessionfacts.CheckGoalConflict, sessionfacts.CheckSpend, sessionfacts.CheckAccess)
}()

// answerDecisions are the decision enum's values: the actions Offered
// lists for rung on f, in table order.
func answerDecisions(f cases.CaseFacts, rung int) []string {
	names := make([]string, 0, len(cases.Actions))
	for _, a := range Offered(f, rung) {
		names = append(names, a.Name)
	}
	return names
}

// decisionEnum is the decision enum: the offered actions, then hand_up
// for a rung that has a rung above to hand up to. The human is the last
// rung and hands up to none.
func decisionEnum(f cases.CaseFacts, rung int) []string {
	names := answerDecisions(f, rung)
	if rung < 3 {
		names = append(names, cases.RungHandUp)
	}
	return names
}

// actionsFrom are the names Offered lists for any rung from the given one
// to the human's, in table order.
func actionsFrom(f cases.CaseFacts, from int) []string {
	var offered [][]cases.Action
	for r := from; r <= 3; r++ {
		offered = append(offered, Offered(f, r))
	}
	var names []string
	for _, a := range cases.Actions {
		if slices.ContainsFunc(offered, func(o []cases.Action) bool {
			return slices.ContainsFunc(o, func(x cases.Action) bool { return x.Name == a.Name })
		}) {
			names = append(names, a.Name)
		}
	}
	return names
}

// recommendable is the recommendation's action enum for decision: the
// actions of the rungs above on a hand_up, the offered ones otherwise.
func recommendable(f cases.CaseFacts, rung int, decision string) []string {
	if decision == cases.RungHandUp {
		return actionsFrom(f, rung+1)
	}
	return answerDecisions(f, rung)
}

// RungAnswer is a rung's answer as the model's tool call parses it: the
// decision from the rung's offered actions or hand_up, its reason kind,
// its refutations of open review findings, a note, a recommendation with
// grounds, and the room the draw asks for. Refuted are the refutations as
// code read their evidence.
type RungAnswer struct {
	Decision       string               `json:"decision"`
	ReasonKind     string               `json:"reason_kind"`
	Refutations    []answers.Refutation `json:"refutations,omitempty"`
	Model          string               `json:"model,omitempty"`
	Note           string               `json:"note"`
	Recommendation RungRecommendation   `json:"recommendation"`
	Draw           *RungDraw            `json:"draw,omitempty"`
	refuted        []FindingAnswerStep
}

// RungRecommendation is the action the answer recommends with its
// grounds, for the rung above when the answer hands up.
type RungRecommendation struct {
	Action  string `json:"action"`
	Grounds string `json:"grounds"`
}

// RungDraw is the room an answer asks for: a count of sessions' worth and
// whether its money is in it.
type RungDraw struct {
	Sessions int  `json:"sessions"`
	Money    bool `json:"money"`
}

// rungAnswerJSON is the answer with every required field a pointer, so a
// field the answer left out reads as absent, not as a zero value.
type rungAnswerJSON struct {
	Decision       *string                 `json:"decision"`
	ReasonKind     *string                 `json:"reason_kind"`
	Refutations    []answers.Refutation    `json:"refutations"`
	Model          *string                 `json:"model"`
	Note           *string                 `json:"note"`
	Recommendation *rungRecommendationJSON `json:"recommendation"`
	Draw           *rungDrawJSON           `json:"draw"`
}

// rungDrawJSON is the draw as the answer sends it: a count, which a
// fraction leaves no whole number, and a money a draw may leave out.
type rungDrawJSON struct {
	Sessions *float64 `json:"sessions"`
	Money    *bool    `json:"money"`
}

type rungRecommendationJSON struct {
	Action  *string `json:"action"`
	Grounds *string `json:"grounds"`
}

// handUpText closes a decision refusal with the way out of a rung that
// cannot resolve.
func handUpText(rung int) string {
	if rung >= 3 {
		return ""
	}
	return ", or " + cases.RungHandUp + " when it cannot resolve"
}

// offeredText names the offered actions for a refusal, none when the rung
// may take no action on the facts.
func offeredText(names []string) string {
	if len(names) == 0 {
		return "no action"
	}
	return textutil.AndList(names)
}
