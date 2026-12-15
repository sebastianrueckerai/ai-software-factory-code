package factoryd

// For the tests of internal/facefixtures: they import that package, which
// imports this one, so they cannot be of package factoryd.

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

// ActRefusal is why Act refuses in on facts f of card, the words every
// door shows, "" when it takes it.
func ActRefusal(f CaseFacts, in ActInput, card string) string { return actRefusal(f, in, card) }
