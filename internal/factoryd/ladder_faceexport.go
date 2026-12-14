package factoryd

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"

// For the tests of internal/facefixtures: they import that package, which
// imports this one, so they cannot be of package factoryd.

// EndedRefusal is why Act refuses action on case c of card t because the
// card ended, "" where it takes it.
func EndedRefusal(t kernel.Task, c Case, action string) string {
	return endedRefusal(t.Status, endedAlsoOf(c, t), action)
}

// OfferRefusal is why action name is not on offer to the human on f.
func OfferRefusal(f Facts, name string) string {
	a, ok := ActionByName(name)
	if !ok {
		return "no action " + name
	}
	return a.offerRefusal(f.CaseFacts, 3)
}

// SpecAnswers are the answers the face spec of case c names on facts f,
// before any leaves the face.
func SpecAnswers(c Case, f Facts) []Answer {
	c, f = facing(c, f)
	var out []Answer
	for _, key := range faceSpecOf(c, f).Answers(f) {
		if a, ok := AnswerFor(key, f); ok {
			out = append(out, a)
		}
	}
	return out
}

// TripNext is the last line of a trip's face on the issue for case c at
// reason.
func TripNext(c Case) string { return tripNext(c) }

var PokeKinds = pokeKinds

// ActRefusal is why Act refuses in on facts f of card, the words every
// door shows, "" when it takes it.
func ActRefusal(f CaseFacts, in ActInput, card string) string { return actRefusal(f, in, card) }

// AnswerComment is the comment the factory posts on t's issue for by's
// answer res without a note.
func AnswerComment(t kernel.Task, by string, res Resolution) string {
	return (assemble(&runnerBase{})).answerComment(t, by, res, "", "")
}
