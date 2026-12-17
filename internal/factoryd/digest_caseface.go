package factoryd

import (
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// CaseFace is case c's face on card t: the face its newest ask stored, or
// for a case no ask stored one, the register's on the case's own facts,
// with the card editor's edit of that ask over it (cardfaces.WithEdit).
func CaseFace(c cases.Case, t kernel.Task, ask cases.CaseAsk) cardfaces.Face {
	af, ok := cardfaces.StoredFace(ask.Detail)
	if !ok {
		af = FaceOf(c, cases.Facts{CaseFacts: cases.FactsOf(c), Card: t, Recommend: cardfaces.RecommendationOf(ask.Detail)})
	}
	face := cardfaces.Face{Ask: af.Ask, Why: af.Why, Story: af.Story, Offers: cardfaces.OffersOfAnswers(af.Answers), Preselected: af.Suggested, PreselectedArgs: af.SuggestedArgs,
		Source: af.SuggestedBy, Recommendation: af.Grounds, Findings: af.Findings, Moments: af.Moments}
	face.Info, _ = ask.Detail["info"].(string)
	face.Act, _ = ask.Detail["act"].(string)
	if ask.Analysis != "" {
		face.Info = strings.TrimSpace(face.Info + "\n\n" + cardfaces.Quoted(ask.Analysis))
	}
	spent := ""
	if _, ok := c.Facts["spent_eur"]; ok {
		spent = cardfaces.SpentLine(cases.Facts{CaseFacts: cases.FactsOf(c), Card: t})
	}
	return cardfaces.WithEdit(face, c.Edit, ask, spent)
}
