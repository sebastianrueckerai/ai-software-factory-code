package factoryd

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
)

// For the tests of internal/facefixtures: they import that package, which
// imports this one, so they cannot be of package factoryd.

// OfferRefusal is why action name is not on offer to the human on f.
func OfferRefusal(f cases.Facts, name string) string {
	a, ok := cases.ActionByName(name)
	if !ok {
		return "no action " + name
	}
	return a.OfferRefusal(f.CaseFacts, 3)
}

// SpecAnswers are the answers the face spec of case c names on facts f,
// before any leaves the face.
func SpecAnswers(c cases.Case, f cases.Facts) []cases.Answer {
	c, f = cardfaces.Facing(c, f)
	var out []cases.Answer
	for _, key := range cardfaces.FaceSpecOf(c, f).Answers(f) {
		if a, ok := AnswerFor(key, f); ok {
			out = append(out, a)
		}
	}
	return out
}

// ActRefusal is why Act refuses in on facts f of card, the words every
// door shows, "" when it takes it.
func ActRefusal(f cases.CaseFacts, in ActInput, card string) string { return actRefusal(f, in, card) }
