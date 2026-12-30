package plans

import (
	"fmt"
	"strconv"
	"strings"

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

// offerWords say each label of the intent check as a reader reads it of an
// answer.
var offerWords = map[string]string{
	policy.IntentInside:      "stays inside what was asked",
	policy.IntentNarrows:     "leaves out something that was asked",
	policy.IntentWidens:      "goes beyond what was asked",
	policy.IntentContradicts: "goes against what was asked",
}

// OfferWords say label of an answer to a plan's question, "" the label of
// a check that gave none.
func OfferWords(label string) string {
	if words, ok := offerWords[label]; ok {
		return words
	}
	return "could not be checked against what was asked"
}

// OfferRefusal is the rule for the agent's answer to the planner's question
// q, by the intent check's label of that answer: only one that stays inside
// what was asked is the agent's to give. choice is the number of the offered
// answer, 0 for the agent's own words. It names the choices of q that stay
// inside, or that q waits for a human when none does, "" for an answer the
// agent may give.
func OfferRefusal(q PlanQuestion, choice int, label string, caseWake bool) string {
	if label == policy.IntentInside {
		return ""
	}
	why := "Your answer "
	if choice > 0 && choice <= len(q.Choices) {
		why = "The answer \u201c" + q.Choices[choice-1] + "\u201d "
	}
	why += OfferWords(label) + ", so only a human may give it, on the plan's card."
	if len(q.OfferLabels) == 0 {
		return why + AgentStep(caseWake)
	}
	var inside []string
	for i, c := range q.Choices {
		if l, _ := q.OfferLabel(i + 1); l == policy.IntentInside {
			inside = append(inside, fmt.Sprintf("`choice` %d, \u201c%s\u201d", i+1, c))
		}
	}
	if len(inside) == 0 {
		return why + " No offered answer stays inside what was asked, so the question waits for a human. Leave it there."
	}
	return why + " You may give an offered answer that stays inside what was asked: " + strings.Join(inside, "; ") +
		". If none of them fits, the question is the human's." + AgentStep(caseWake)
}

// OpenQuestionRefusal is the rule for every act of the agent on a plan while
// open, the numbers of the planner's questions of its revision, wait: only
// an answer to one is the agent's, at an autonomy level that gives it plan
// answers. "" when none is open.
func OpenQuestionRefusal(revision int, open []int, autonomy string) string {
	if len(open) == 0 {
		return ""
	}
	which, have, it := questionsNamed(open), "is open. Until it has its answer, ", "it"
	if len(open) > 1 {
		have, it = "are open. Until they have their answers, ", "them"
	}
	state := fmt.Sprintf("%s of the plan's revision %d %s", textutil.Capitalize(which), revision, have)
	const leave = " leave the plan to a human, or hand up the case you hold with `hand_up`."
	if PlanAnswerRefusal(2, autonomy, false, false, false, true) != "" {
		return state + "you may do nothing else on this plan, and at this project's autonomy level only a human answers " + it + ". So" + leave
	}
	return state + fmt.Sprintf("you may only answer %s: call `answer` with `revision` %d and an answer that stays inside what was asked. If you have none,", it, revision) + leave
}

// questionsNamed are question numbers as a sentence names them.
func questionsNamed(numbers []int) string {
	words := make([]string, len(numbers))
	for i, n := range numbers {
		words[i] = strconv.Itoa(n)
	}
	if len(words) == 1 {
		return "question " + words[0]
	}
	return "questions " + textutil.AndList(words)
}

// AfterQuestions is the line of the agent's statement on a decision of a
// revision whose planner's questions open wait (OpenQuestionRefusal).
func AfterQuestions(open []int) string {
	have, that := "has its answer", "that question waits"
	if len(open) > 1 {
		have, that = "have their answers", "one of them waits"
	}
	return fmt.Sprintf("You may decide this only once %s of the revision %s. One `answer` call may hold all of it. If %s for a human, this decision does too.",
		questionsNamed(open), have, that) + AgentStep(true)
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
