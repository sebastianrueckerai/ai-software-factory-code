package factoryd

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// AnswersByOffers reports whether the face of case c stores table offers:
// not a human card's, whose question's choices answer it, and not a merge's
// or a plan's criteria, whose approval card is their face, nor a monitor's
// flag.
func AnswersByOffers(c cases.Case) bool {
	k := c.Kind
	return !cases.ChoiceKind(k) && k != casekinds.CaseMergeApproval && k != casekinds.CasePlanCriteria && k != casekinds.CaseMonitorFlag &&
		k != casekinds.CasePlanQuestion && k != casekinds.CasePlanConfirmation
}

// FaceKeys are the keys an ask row stores of face: the ask, the why line,
// the story, the answers under offers, the findings it counts and the
// suggested one preselected with who suggests it and why.
func FaceKeys(face AskFace) map[string]any {
	keys := map[string]any{"ask": face.Ask, "why": face.Why, "story": face.Story, "offers": offersOfAnswers(face.Answers), "findings": face.Findings}
	if len(face.Moments) > 0 {
		keys["moments"] = face.Moments
	}
	if face.Suggested != "" {
		pre := map[string]any{"action": face.Suggested}
		if face.SuggestedArgs != nil {
			pre["args"] = face.SuggestedArgs
		}
		keys["preselected"] = pre
		keys["recommended_by"] = face.SuggestedBy
		if face.Grounds != "" {
			keys["recommendation"] = face.Grounds
		}
	}
	return keys
}

// offersOfAnswers are answers as an ask row stores them: the key, the
// label and the effect line of each.
func offersOfAnswers(answers []cases.Answer) []cases.AskOffer {
	out := []cases.AskOffer{}
	for _, a := range answers {
		out = append(out, cases.AskOffer{Value: a.Key(), Label: a.Label, Effect: a.Effect})
	}
	return out
}
