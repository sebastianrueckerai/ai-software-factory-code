package factoryd

import (
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// The results of an action rung 2 did not run: proposed on its own
// authority at a level below autonomous, recommended in an analysis. Both
// reach the face as the preselected action.
const (
	resultProposed    = "proposed"
	resultRecommended = "recommended"
)

// climbed says a step among steps lets its case through the door: one of
// rung 1 or rung 2, or rung 0's that marks the case not judged.
func climbed(steps []cases.CaseStep) bool {
	return slices.ContainsFunc(steps, func(s cases.CaseStep) bool {
		return s.Rung == 1 || s.Rung == 2 ||
			s.Rung == 0 && slices.ContainsFunc(notJudgedMarks, func(mark string) bool { return strings.HasPrefix(s.Found, mark) })
	})
}

// tookSince is the decision of the newest step of st's rung that resolved
// after st on its case, among steps: a choice that kept the card waiting,
// such as keep_waiting. "" for none.
func tookSince(steps []cases.CaseStep, st cases.CaseStep) string {
	for k := len(steps) - 1; k >= 0; k-- {
		if s := steps[k]; s.CaseID == st.CaseID && s.Rung == st.Rung && s.ID > st.ID && s.Outcome == cases.StepResolved {
			return s.Decision
		}
	}
	return ""
}
