package plans

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// Door is the tool that passes what the agent found to a human: a case's
// wake hands the case up, any other turn records it beside the card's ask.
func Door(caseWake bool) string {
	if caseWake {
		return "hand_up"
	}
	return "attach_analysis"
}

// AgentStep is the agent's next step after a refusal that is the human's.
func AgentStep(caseWake bool) string {
	if caseWake {
		return " Hand the case up with your analysis and the option you recommend (`" + Door(true) + "`)."
	}
	return " Record your analysis and the option you recommend beside the card's ask (`" + Door(false) + "`)."
}

// PlanAnswerRefusal is the one rule for who answers a plan's questions and
// confirms its revision. rung is who decides: 3 the human, who always
// passes; 2 the agent, which passes a plan answer (a question or Request
// changes) only at full auto and a confirmation only at full auto on a
// revision that takes nothing off main; any other rung never decides one.
// A question that asks to keep a change past what was asked that changes
// the spec's outcome (outcome, PlanQuestion.ChangesOutcome) is the human's
// alone, at every level.
// It answers the refusal in words that name the state, the human's press
// and the agent's next step, "" when the decider may. autonomy "" is a
// level that could not be read. confirming is the decision confirm.
// caseWake says the turn is a case's wake, which decides the agent's step.
func PlanAnswerRefusal(rung int, autonomy string, confirming, takesOffMain, outcome, caseWake bool) string {
	switch {
	case rung == 3:
		return ""
	case outcome:
		return "Whether the plan keeps a change of the spec's outcome past what was asked is the human's decision, made on the plan's card." + AgentStep(caseWake)
	case rung != 2:
		return textutil.Capitalize(casekinds.Who(rung)) + " decides no plan answer: it is the factory agent's at full auto, or the human's, made on the plan's card."
	case autonomy == "":
		return "The project's autonomy level could not be read, so a plan's answer stays the human's, made on the plan's card with its choices, Confirm the plan or Ask for changes." + AgentStep(caseWake)
	case autonomy != policy.AutonomyFullAuto && confirming:
		return "A plan confirmation below full auto is the human's, made with Confirm the plan on the plan's card." + AgentStep(caseWake)
	case autonomy != policy.AutonomyFullAuto:
		return "A plan's answer below full auto is the human's, made on the plan's card with its choices or its Ask for changes." + AgentStep(caseWake)
	case confirming && takesOffMain:
		return "This revision takes merged work off main, or its reverts could not be read, so its confirmation is the human's, made with Confirm the plan on the plan's card." + AgentStep(caseWake)
	}
	return ""
}

// HoldoutRefusal is PlanAnswerRefusal's rule for keeping or dropping one
// extra promise of a plan's round: the human always, the factory agent at
// full auto, any other rung never. "" when the decider may.
func HoldoutRefusal(rung int, autonomy string, caseWake bool) string {
	if PlanAnswerRefusal(rung, autonomy, false, false, false, caseWake) == "" {
		return ""
	}
	const press = "kept or dropped with Keep it or Drop it on its page of the plan's card."
	switch {
	case rung != 2:
		return textutil.Capitalize(casekinds.Who(rung)) + " decides no extra promise: it is the factory agent's at full auto, or the human's, " + press
	case autonomy == "":
		return "The project's autonomy level could not be read, so an extra promise stays the human's, " + press + AgentStep(caseWake)
	}
	return "The project runs at " + autonomy + ", and below full auto an extra promise is the human's, " + press + AgentStep(caseWake)
}
