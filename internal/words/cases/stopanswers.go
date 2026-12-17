package cases

import (
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// LimitAnswers are the answers of a stop on the session cap or the agent
// time cap.
var LimitAnswers = []string{ActExtend, ActSuccessor, ActClose, ActNote}

// FloorAnswers are a budget floor's answers: the overrule of the review
// when its findings stand, since no session is needed to drop them.
func FloorAnswers(f Facts) []string {
	if len(f.ReviewFindings) == 0 {
		return []string{ActExtend, ActSuccessor, ActClose, ActNote}
	}
	return []string{ActExtend, ActReverify + "/" + VariantOverrule, ActSuccessor, ActClose, ActNote}
}

// AnswerHolds reports whether answer a can happen on facts f: the human's
// press of a table action with its defaults, each required field written,
// is one the table takes. Any other answer is the card's own, and its own
// door decides it. A human card takes its own choices and its end alone.
func AnswerHolds(a Answer, f Facts) bool {
	act, ok := ActionByName(a.Action)
	switch {
	case !ok || a.Value != "":
		return true
	case ChoiceKind(f.Case.Kind) && a.Action != ActClose && a.Key() != ActNote+"/"+VariantOwnWords:
		return false
	}
	written := map[string]string{}
	for _, field := range a.Fields {
		if field.Required {
			written[field.Name] = "written"
			if len(field.Options) > 0 {
				written[field.Name] = field.Options[0].Value
			}
		}
	}
	res, err := a.Press(f, written, "")
	return err == nil && act.Refusal(f.CaseFacts, 3, res) == ""
}

// stopAnswers ends a refusal that names a stop of kind on f, the session
// cap, the agent time cap or the budget floor, with the answers that stop's
// face holds, by action: no reader of the refusal is left without its ways
// out. A rung's statement and its answer's parse list the answers their
// rung may take (ForRung). "" when the list holds none, and on the facts a
// list is weighed on, whose refusals need no list of their own.
func stopAnswers(kind casekinds.CaseKind, f CaseFacts) string {
	if f.weighing {
		return ""
	}
	rung := f.AnswersFor
	f.Kind, f.AnswersFor, f.weighing = kind, 0, true
	facts := Facts{CaseFacts: f}
	keys := LimitAnswers
	if kind == casekinds.CaseBudgetFloor {
		keys = FloorAnswers(facts)
	}
	var names []string
	for _, key := range keys {
		a, ok := AnswerOf(key)
		if act, known := ActionByName(a.Action); !ok || !AnswerHolds(a, facts) || rung != 0 && known && !act.Rungs[rung] {
			continue
		}
		if !slices.Contains(names, "`"+a.Action+"`") {
			names = append(names, "`"+a.Action+"`")
		}
	}
	if len(names) == 0 {
		return ""
	}
	if rung != 0 {
		return " (the card's answers at this stop that " + casekinds.Who(rung) + " may take: " + textutil.AndList(names) + ")"
	}
	return " (the card's answers at this stop: " + textutil.AndList(names) + ")"
}
