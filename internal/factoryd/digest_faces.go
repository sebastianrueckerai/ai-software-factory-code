package factoryd

import (
	"cmp"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// FaceOf is the face of case c on facts f. An answer whose press with its
// defaults fails on f leaves the face. A rung's or the writer's
// recommendation leads, else the kind's own suggestion with its grounds;
// an answer of another kind's question is put first and the last answer
// over four drops to More. A face of the card's own ask left with one
// answer adds "Not now" and "End the card", each unless an answer of its
// action is there; a request's and a plan's ask offer only their own.
func FaceOf(c cases.Case, f cases.Facts) cardfaces.AskFace {
	question := cmp.Or(f.Kind, c.Kind)
	said := cases.MomentsOf(c.Facts)
	f.Said = &said
	c, f = cardfaces.Facing(c, f)
	spec := FaceSpecOf(c, f)
	face := cardfaces.AskFace{Ask: spec.Ask(f), Why: spec.Why(f), Findings: cardfaces.OpenFindingTexts(f.CaseFacts)}
	if spec.Story != nil {
		face.Story = spec.Story(f).Without(face.Ask, face.Why)
	}
	if f.Kind != question {
		face.Story.Happened = cardfaces.AgentWhole(f, cardfaces.Asks(question))
	}
	var answers []cases.Answer
	for _, key := range spec.Answers(f) {
		if a, ok := AnswerFor(key, f); ok && cases.AnswerHolds(a, f) && !slices.ContainsFunc(answers, func(o cases.Answer) bool { return o.Key() == a.Key() || o.Label == a.Label }) {
			answers = append(answers, a)
		}
	}
	lead := func(key, by, grounds string) bool {
		if key == "" {
			return false
		}
		i := slices.IndexFunc(answers, func(o cases.Answer) bool { return o.Key() == key || o.Value == key })
		if i < 0 {
			a, ok := AnswerFor(key, f)
			if !ok {
				return false
			}
			if i = slices.IndexFunc(answers, func(o cases.Answer) bool { return o.Label == a.Label }); i < 0 {
				if !cases.AnswerHolds(a, f) {
					return false
				}
				answers, i = append(answers, a), len(answers)
			}
		}
		a := answers[i]
		answers = slices.Insert(slices.Delete(answers, i, i+1), 0, a)
		face.Suggested, face.SuggestedBy, face.Grounds = a.Key(), by, cardfaces.ShownGrounds(grounds)
		return true
	}
	led := lead(f.Recommend.Action, f.Recommend.By, f.Recommend.Grounds)
	if led {
		face.SuggestedArgs = f.Recommend.Args
	}
	if spec.Suggest != nil {
		// words that lead no answer, beside a recommendation or alone, are
		// their writer's view
		if key, by, grounds := spec.Suggest(f); grounds != "" && by != "" && grounds != face.Grounds && (led || key == "" || !lead(key, by, grounds)) && cardfaces.ShownGrounds(grounds) != "" {
			face.Story.View = textutil.Capitalize(by) + "'s view: " + strings.Join(strings.Fields(grounds), " ")
		}
	}
	if len(answers) > cardfaces.MostAnswers {
		answers, face.Over = answers[:cardfaces.MostAnswers], answers[cardfaces.MostAnswers:]
	}
	if len(answers) < 2 && f.ApprovalKind == "" && cases.AnsweredOnCard(c.Kind) {
		for _, key := range []string{cases.ActNote, cases.ActClose} {
			if a, ok := AnswerFor(key, f); ok && cases.AnswerHolds(a, f) && !slices.ContainsFunc(answers, func(o cases.Answer) bool { return o.Action == a.Action }) {
				answers = append(answers, a)
			}
		}
	}
	face.Answers = answers
	more := moreActions(f)
	switch c.Kind {
	case casekinds.CaseMergeApproval:
		// the merge's answers are its whole say on the merge, on its own page
		more = slices.DeleteFunc(more, func(a cases.Answer) bool {
			return a.Action == cases.ActApproveMerge || a.Action == cases.ActDenyMerge || a.Action == cases.ActRerunChecks
		})
	case casekinds.CaseMonitorFlag:
		// a flag that asks nothing ends by its fact
		if !slices.ContainsFunc(answers, func(a cases.Answer) bool { return a.Action == cases.ActSettle }) {
			more = slices.DeleteFunc(more, func(a cases.Answer) bool { return a.Action == cases.ActSettle })
		}
	case casekinds.CasePlanHeld:
		// its answers are its whole say on the plan's close and its hold
		more = slices.DeleteFunc(more, func(a cases.Answer) bool { return a.Action == cases.ActClose || a.Action == cases.ActSettle })
	}
	if spec.More != nil {
		for _, key := range spec.More(f) {
			if a, ok := AnswerFor(key, f); ok && cases.AnswerHolds(a, f) {
				more = append(more, a)
			}
		}
	}
	for _, a := range more {
		if !slices.ContainsFunc(slices.Concat(answers, face.Over, face.More), func(o cases.Answer) bool {
			// a settle ends the case and does nothing else: one is enough
			return o.Key() == a.Key() || o.Label == a.Label || o.Action == a.Action && (o.Effect == a.Effect || a.Action == cases.ActSettle)
		}) {
			face.More = append(face.More, a)
		}
	}
	face.Moments = said
	if step := cardfaces.HelperStep(f.Card.Source); step != "" {
		return face.OfStep(step)
	}
	return face
}

// AnswerFor is the answer key names on facts f, its effect line filled from
// the facts where the vocabulary leaves it to them.
func AnswerFor(key string, f cases.Facts) (cases.Answer, bool) {
	if value, ok := strings.CutPrefix(key, cases.ChoicePrefix); ok {
		return choiceAnswer(value, f)
	}
	a, ok := cases.AnswerOf(key)
	if !ok || a.Key() == cases.ActClose+"/"+cases.VariantDone && len(f.Dependencies) > 0 {
		return cases.Answer{}, false
	}
	if a.Key() == cases.ActClose && liveChoices(f.Card) {
		if !alertCard(f.Card) {
			return cases.Answer{}, false // a fact ends a notice
		}
		a.Fields = []cases.Field{cases.RequiredNote("Your reason", "Why nobody has to look at this any more")}
	}
	if a.Key() == cases.ActRetry+"/"+cases.VariantThaw && !FreezeCardHolds(f.Card) {
		// a freeze card whose class resumed has no hold a retry ends
		return cases.Answer{}, false
	}
	if a.Key() == cases.ActRetry && cases.EndsFreeze(f.CaseFacts, cases.Resolution{}) {
		// the retry of a frozen card ends its freeze
		thaw, _ := cases.AnswerOf(cases.ActRetry + "/" + cases.VariantThaw)
		a.Label, a.Effect = thaw.Label, thaw.Effect
	}
	if a.Action == cases.ActConfirmCriteria && f.ClosedCard {
		a.Fields = []cases.Field{cases.RequiredNote("What shows it", "The line that shows main meets the promises")}
	}
	if p, page := cardfaces.PromiseOnFacts(f); a.Action == cases.ActAnswerCriteria && page {
		if a.Variant != "waive" && p.Kind != plans.CriterionHuman {
			// a human judges only a human's promise
			return cases.Answer{}, false
		}
		// the page is the promise's: its press names it unseen
		a.Fields = slices.Clone(a.Fields)
		for i, field := range a.Fields {
			if field.Name == "criterion" {
				field.Kind, field.Default, field.Options = cases.FieldFixed, cases.Fixed(p.ID), nil
				a.Fields[i] = field
			}
		}
	} else if names := cardfaces.PromisesOpen(f); a.Action == cases.ActAnswerCriteria && len(names) > 0 {
		// the request names its open promises: the human picks one
		a.Fields = slices.Clone(a.Fields)
		for i, field := range a.Fields {
			if field.Name == "criterion" {
				field.Kind, field.Default, field.Options = cases.FieldChoice, cases.Fixed(names[0]), nil
				for _, n := range names {
					field.Options = append(field.Options, cases.Option{Value: n, Label: n})
				}
				a.Fields[i] = field
			}
		}
	}
	if a.Action == cases.ActConfirmAudit {
		// a box per finding of the head's newest audit at a file, which
		// posts the finding's id
		a.Fields = slices.Clone(a.Fields)
		for _, id := range f.AuditConfirmable {
			if text := f.FindingTexts[id]; text != "" {
				a.Fields[0].Options = append(a.Fields[0].Options, cases.Option{Value: id, Label: text})
			}
		}
	}
	if a.Action == cases.AnswerPlanChoice && a.Variant == cases.VariantPlan {
		// the planner's line of what the choice changes, where the question
		// has one, how it stands to what was asked, and the round it costs or saves
		choices, changes := cardfaces.FactStrings(f.Case, "choices"), cardfaces.FactStrings(f.Case, "changes")
		var change string
		i := slices.Index(choices, a.Label)
		if i >= 0 && i < len(changes) {
			change = textutil.WordCut(changes[i], cardfaces.ChangeShown)
		}
		a.Within = cardfaces.OfferWithin(f.Case, i)
		a.Effect = cardfaces.ChoiceEffect(change, a.Within, a.Label == cases.FactString(f.Case, "recommended"))
	}
	if fill, ok := effectFills[a.Key()]; ok {
		if e := fill(f); e != "" {
			a.Effect = e
		}
	}
	if step := cardfaces.HelperStep(f.Card.Source); step != "" && a.Variant != f.Card.Source {
		// a helper's ask stands on its parent: its end is the step's own
		if a.Key() == cases.ActClose {
			return cases.AnswerOf(cases.ActClose + "/" + f.Card.Source)
		}
		a.Effect = cardfaces.SaidAsStep(a.Effect, step)
		if !strings.Contains(a.Effect, step) {
			// a session it starts is the step's, not the card's
			a.Effect = cardfaces.ASession.ReplaceAllString(a.Effect, "a session of "+step)
			a.Effect = cardfaces.NextSession.ReplaceAllString(a.Effect, step+"'s next session")
		}
	}
	return a, true
}

// moreActions are the actions of the table a human may pick on f, in the
// vocabulary's words.
func moreActions(f cases.Facts) []cases.Answer {
	var out []cases.Answer
	for _, name := range cardfaces.HumanActions() {
		if a, ok := AnswerFor(name, f); ok && cases.AnswerHolds(a, f) {
			out = append(out, a)
		}
	}
	return out
}

// MoreOf are the actions of card t, which holds no case, by its state: a
// live card's replan, more room, a word to its running session and its
// end; a failed card's retry and its close; a plan at rest its
// replan, but a closed one's, and its close, whose note waives the
// promises it leaves open; a held card's
// release first, and the hold of a card that takes one, held or not, with the words of a started card for one that runs or ran; on every
// card a thread, and on every card but a done or closed one its brief and
// its colour.
// The card's own replan says why it goes back, and a plan's card may take
// the plan's merged cards off main first. Who may press which is the
// console's to judge.
func MoreOf(t kernel.Task, f cases.Facts) []cases.Answer {
	f.Card = t
	var keys []string
	switch {
	case plans.ClosablePlan(t) && t.Status != "closed":
		keys = []string{cases.ActReplan + "/" + cases.VariantHeld, cases.ActClose}
	case plans.ClosablePlan(t):
		keys = []string{cases.ActClose}
	case t.Status == "failed":
		keys = []string{cases.ActRetry, cases.ActClose}
	case !kernel.Final(t.Status):
		keys = []string{cases.ActReplan, cases.ActExtend, cases.AnswerSteer, cases.ActClose}
	}
	// a card that has run: every status but queued before its first
	// session and waiting-deps, which a card leaves before it; a card back
	// from a case it waited on before its first session ran none
	started := ""
	if t.Status == "queued" && t.ResumedAt != nil && t.Usage.Attempts > 0 || slices.Contains([]string{"running", "in-review", "closing", "merged", "waiting-human", "waiting-poster", "waiting-image"}, t.Status) {
		started = "/" + cases.VariantStarted
	}
	if t.Held() {
		keys = append([]string{cases.AnswerRelease + started}, keys...)
	}
	if cardfaces.IsHoldable(t) {
		keys = append(keys, cases.AnswerHold+started)
	}
	if t.Status != "done" && t.Status != "closed" {
		keys = append(keys, cases.AnswerEditBrief, cases.AnswerAccent)
	}
	var out []cases.Answer
	for _, key := range append(keys, cases.AnswerThread) {
		a, ok := AnswerFor(key, f)
		switch {
		case !ok, a.Action == cases.AnswerSteer && t.Status != "running":
			continue
		case a.Action == cases.AnswerHold && t.Held():
			again, _ := cases.AnswerOf(cases.AnswerHold + "/" + cases.VariantAgain)
			a.Label, a.Effect = again.Label, again.Effect
		case a.Action == cases.ActReplan:
			a.Fields = []cases.Field{cases.RequiredNote("Why it goes back", "What the planner should do differently")}
			if gateresults.InPlan(t) {
				a.Fields = append(a.Fields, cases.Field{Name: cardfaces.OffMainField, Label: "Take the plan's merged cards off main first", Kind: cases.FieldCheck, Default: cases.None})
			}
		}
		out = append(out, a)
	}
	return out
}
