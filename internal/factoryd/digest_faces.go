package factoryd

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// Story is what a face tells in short lines: what was planned or
// promised, what happened, what is left, a writer's view whose words pick
// none of the answers, named with its writer, and the reason a model
// wrote for the stop, quoted whole with its writer.
type Story struct{ Planned, Happened, Left, View, Reason string }

// without is story s with no line that repeats one of shown, up to the
// mark that ends it.
func (s Story) without(shown ...string) Story {
	bare := func(t string) string { return strings.TrimRight(strings.TrimSpace(t), ".?!") }
	for _, l := range []*string{&s.Planned, &s.Happened, &s.Left, &s.View, &s.Reason} {
		if slices.ContainsFunc(shown, func(t string) bool { return bare(t) == bare(*l) }) {
			*l = ""
		}
	}
	return s
}

// StoryMax bounds each line of a story, in runes. A writer's words
// quoted whole may run longer, and a face shows longer words in a fold.
const StoryMax = 240

// FaceSpec is the face of one kind: its ask, why line and story from the
// facts, the answers to its question by key, the other actions of its own
// by key, and the answer it suggests with who suggests it and why. A
// suggestion without grounds, or a nil Suggest, suggests nothing; grounds
// without an answer are the writer's view, a story line that names the
// writer, and show only with one.
type FaceSpec struct {
	Ask     func(cases.Facts) string
	Why     func(cases.Facts) string
	Story   func(cases.Facts) Story
	Answers func(cases.Facts) []string
	More    func(cases.Facts) []string
	Suggest func(cases.Facts) (action, by, grounds string)
}

// AskFace is a face as a human reads it: one question, why it came up, the
// story, at most four answers with the suggested one first, the ask's own
// answers past the four in Over, which the opened card shows with them, and
// every other answer that holds in More. Findings are the texts of the
// findings its ask and story count, Moments the instants its texts name.
type AskFace struct {
	Ask, Why                        string
	Story                           Story
	Answers, Over                   []cases.Answer
	Suggested, SuggestedBy, Grounds string
	// SuggestedArgs are the args a rung's proposal names for the suggested
	// answer, which its fields open at.
	SuggestedArgs map[string]any
	More          []cases.Answer
	Findings      []string
	Moments       kernel.Moments
}

// shownGrounds are grounds as a face shows them: none when they fail
// GroundsFaults, as grounds filed before the doors held them to it may;
// the pick and its writer stay.
func shownGrounds(grounds string) string {
	if len(cases.GroundsFaults(grounds)) > 0 {
		return ""
	}
	return grounds
}

// RecommendationOf is the recommendation an ask row stores: the action it
// preselects, who recommends it and the grounds; none when it preselects
// nothing. The words never name the action.
func RecommendationOf(detail map[string]any) cases.Recommendation {
	var r cases.Recommendation
	if p, ok := detail["preselected"].(map[string]any); ok {
		r.Action, _ = p["action"].(string)
		r.Args, _ = p["args"].(map[string]any)
		r.Action = verdictKey(r.Action, r.Args)
	}
	r.Grounds, _ = detail["recommendation"].(string)
	if r.Action == "" {
		return cases.Recommendation{}
	}
	by, _ := detail["recommended_by"].(string)
	r.By = cmp.Or(by, "the factory")
	return r
}

// verdictKey is the key of the answer that action with args presses: a
// verdict on a promise other than met is that answer's variant.
func verdictKey(action string, args map[string]any) string {
	if v, _ := args["verdict"].(string); action == cases.ActAnswerCriteria && (v == "not_met" || v == "waive") {
		return action + "/" + v
	}
	return action
}

// mostAnswers bounds the answers of one face.
const mostAnswers = 4

// faceSpecOf is the face spec of case c on facts f: a flag's own, an approval
// kind's own, else its kind's, and the face of an open problem for a kind
// with none.
func faceSpecOf(c cases.Case, f cases.Facts) FaceSpec {
	switch {
	case c.Kind == casekinds.CaseMonitorFlag:
		if s, ok := FlagFaces[f.Flag]; ok {
			return s
		}
	case f.ApprovalKind != "":
		if s, ok := ApprovalFaces[f.ApprovalKind]; ok {
			return s
		}
	case cases.ChoiceKind(c.Kind):
		return humanFace
	}
	if s, ok := CaseFaces[c.Kind]; ok {
		return s
	}
	return CaseFaces[casekinds.CaseOther]
}

// facing is case c on facts f as its face reads them: f holds c, an
// ended card's facts say how it ended, and a question of the agent's at a
// cap is its cap's case (atCap).
func facing(c cases.Case, f cases.Facts) (cases.Case, cases.Facts) {
	f.Case = c
	if f.Kind == "" {
		f.Kind = c.Kind
	}
	if f.Final == "" && kernel.Final(f.Card.Status) {
		f.Final = f.Card.Status
	}
	if capped := f.AtCap(); capped.Kind != f.Kind {
		f.CaseFacts, c.Kind = capped, capped.Kind
	}
	return c, f
}

// FaceOf is the face of case c on facts f. An answer whose press with its
// defaults fails on f leaves the face. A rung's or the writer's
// recommendation leads, else the kind's own suggestion with its grounds;
// an answer of another kind's question is put first and the last answer
// over four drops to More. A face of the card's own ask left with one
// answer adds "Not now" and "End the card", each unless an answer of its
// action is there; a request's and a plan's ask offer only their own.
func FaceOf(c cases.Case, f cases.Facts) AskFace {
	question := cmp.Or(f.Kind, c.Kind)
	said := cases.MomentsOf(c.Facts)
	f.Said = &said
	c, f = facing(c, f)
	spec := faceSpecOf(c, f)
	face := AskFace{Ask: spec.Ask(f), Why: spec.Why(f), Findings: openFindingTexts(f.CaseFacts)}
	if spec.Story != nil {
		face.Story = spec.Story(f).without(face.Ask, face.Why)
	}
	if f.Kind != question {
		face.Story.Happened = agentWhole(f, asks(question))
	}
	var answers []cases.Answer
	for _, key := range spec.Answers(f) {
		if a, ok := AnswerFor(key, f); ok && answerHolds(a, f) && !slices.ContainsFunc(answers, func(o cases.Answer) bool { return o.Key() == a.Key() || o.Label == a.Label }) {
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
				if !answerHolds(a, f) {
					return false
				}
				answers, i = append(answers, a), len(answers)
			}
		}
		a := answers[i]
		answers = slices.Insert(slices.Delete(answers, i, i+1), 0, a)
		face.Suggested, face.SuggestedBy, face.Grounds = a.Key(), by, shownGrounds(grounds)
		return true
	}
	led := lead(f.Recommend.Action, f.Recommend.By, f.Recommend.Grounds)
	if led {
		face.SuggestedArgs = f.Recommend.Args
	}
	if spec.Suggest != nil {
		// words that lead no answer, beside a recommendation or alone, are
		// their writer's view
		if key, by, grounds := spec.Suggest(f); grounds != "" && by != "" && grounds != face.Grounds && (led || key == "" || !lead(key, by, grounds)) && shownGrounds(grounds) != "" {
			face.Story.View = textutil.Capitalize(by) + "'s view: " + strings.Join(strings.Fields(grounds), " ")
		}
	}
	if len(answers) > mostAnswers {
		answers, face.Over = answers[:mostAnswers], answers[mostAnswers:]
	}
	if len(answers) < 2 && f.ApprovalKind == "" && cases.AnsweredOnCard(c.Kind) {
		for _, key := range []string{cases.ActNote, cases.ActClose} {
			if a, ok := AnswerFor(key, f); ok && answerHolds(a, f) && !slices.ContainsFunc(answers, func(o cases.Answer) bool { return o.Action == a.Action }) {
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
	case casekinds.CasePlanHeld:
		// its answers are its whole say on the plan's close and its hold
		more = slices.DeleteFunc(more, func(a cases.Answer) bool { return a.Action == cases.ActClose || a.Action == cases.ActSettle })
	}
	if spec.More != nil {
		for _, key := range spec.More(f) {
			if a, ok := AnswerFor(key, f); ok && answerHolds(a, f) {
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
	if step := HelperStep(f.Card.Source); step != "" {
		return face.ofStep(step)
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
	if p, page := promiseOn(f); a.Action == cases.ActAnswerCriteria && page {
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
	} else if names := promisesOpen(f); a.Action == cases.ActAnswerCriteria && len(names) > 0 {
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
		// the planner's line of what the choice changes; a question stored
		// before it was asked sends the choice to the planner
		choices, changes := FactStrings(f.Case, "choices"), FactStrings(f.Case, "changes")
		if i := slices.Index(choices, a.Label); i >= 0 && i < len(changes) && changes[i] != "" {
			a.Effect = textutil.WordCut(changes[i], changeShown)
		}
	}
	if fill, ok := effectFills[a.Key()]; ok {
		if e := fill(f); e != "" {
			a.Effect = e
		}
	}
	if step := HelperStep(f.Card.Source); step != "" && a.Variant != f.Card.Source {
		// a helper's ask stands on its parent: its end is the step's own
		if a.Key() == cases.ActClose {
			return cases.AnswerOf(cases.ActClose + "/" + f.Card.Source)
		}
		a.Effect = stepWords(a.Effect, step)
		if !strings.Contains(a.Effect, step) {
			// a session it starts is the step's, not the card's
			a.Effect = aSession.ReplaceAllString(a.Effect, "a session of "+step)
			a.Effect = nextSession.ReplaceAllString(a.Effect, step+"'s next session")
		}
	}
	return a, true
}

// answerHolds reports whether answer a can happen on facts f: the human's
// press of a table action with its defaults, each required field written,
// is one the table takes. Any other answer is the card's own, and its own
// door decides it. A human card takes its own choices and its end alone.
func answerHolds(a cases.Answer, f cases.Facts) bool {
	act, ok := cases.ActionByName(a.Action)
	switch {
	case !ok || a.Value != "":
		return true
	case cases.ChoiceKind(f.Case.Kind) && a.Action != cases.ActClose && a.Key() != cases.ActNote+"/"+cases.VariantOwnWords:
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

// moreActions are the actions of the table a human may pick on f, in the
// vocabulary's words.
func moreActions(f cases.Facts) []cases.Answer {
	var out []cases.Answer
	for _, name := range HumanActions() {
		if a, ok := AnswerFor(name, f); ok && answerHolds(a, f) {
			out = append(out, a)
		}
	}
	return out
}

// depWait says which cards card f waits for, none of them done yet: each
// filed one by its issue, and the count of the ones not filed yet; ""
// while it waits for none.
func depWait(f cases.Facts) string {
	var refs []string
	for _, d := range f.Dependencies {
		if d.Issue > 0 {
			refs = append(refs, fmt.Sprintf("#%d", d.Issue))
		}
	}
	switch n := len(f.Dependencies) - len(refs); {
	case n == 1:
		refs = append(refs, "another card")
	case n > 1:
		refs = append(refs, fmt.Sprintf("%d other cards", n))
	}
	switch n := len(refs); {
	case n == 0:
		return ""
	case n > 1:
		refs = []string{strings.Join(refs[:n-1], ", ") + " and " + refs[n-1]}
	}
	return "It waits for " + refs[0] + " to be done first."
}

// openFindingTexts are the texts of the findings open on f's head
// (openIDs), in the order the gates raised them.
func openFindingTexts(f cases.CaseFacts) []string {
	open := openIDs(f)
	var out []string
	seen := map[string]bool{}
	for _, id := range slices.Concat(f.FindingOrder, open) {
		if text := f.FindingTexts[id]; !seen[id] && slices.Contains(open, id) && text != "" {
			seen[id] = true
			out = append(out, text)
		}
	}
	return out
}

// MoreOf are the actions of card t, which holds no case, by its state: a
// live card's replan, more room, a word to its running session and its
// end; a failed card's retry and its close; a plan at rest its
// close, whose note waives the promises it leaves open; a held card's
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
	case plans.ClosablePlan(t):
		keys = []string{cases.ActClose}
	case t.Status == "failed":
		keys = []string{cases.ActRetry, cases.ActClose}
	case !kernel.Final(t.Status):
		keys = []string{cases.ActReplan, cases.ActExtend, cases.AnswerSteer, cases.ActClose}
	}
	// a card that has run: every status but queued before its first
	// session and waiting-deps, which a card leaves before it
	started := ""
	if t.Status == "queued" && t.ResumedAt != nil || slices.Contains([]string{"running", "in-review", "closing", "merged", "waiting-human", "waiting-poster", "waiting-image"}, t.Status) {
		started = "/" + cases.VariantStarted
	}
	if t.Held() {
		keys = append([]string{cases.AnswerRelease + started}, keys...)
	}
	if IsHoldable(t) {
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
				a.Fields = append(a.Fields, cases.Field{Name: OffMainField, Label: "Take the plan's merged cards off main first", Kind: cases.FieldCheck, Default: cases.None})
			}
		}
		out = append(out, a)
	}
	return out
}

// OffMainField is the box of a card's own replan that takes its plan's
// merged cards off main first.
const OffMainField = "off_main"

// stepNames are the steps of a card its helper tasks are, as a line
// names them.
var stepNames = map[string]string{kernel.SourceScreening: "the screening", kernel.SourceProver: "the proof writing"}

// HelperStep is the step of its parent a helper task of source is, as a
// line names it ("the screening"); "" for a source of no helper.
func HelperStep(source string) string { return stepNames[source] }

// theCard finds "the card" and "this card", not "the cards"; aSession
// and nextSession the session an effect line starts.
var (
	theCard     = regexp.MustCompile(`\b(?:[Tt]his|[Tt]he) card\b`)
	aSession    = regexp.MustCompile(`\ba session\b`)
	nextSession = regexp.MustCompile(`\bthe next session\b`)
)

// stepWords is s with "the card" said as step: a helper's ask stands on
// its parent's card, where "the card" reads as the parent. Quoted words
// stay as written.
func stepWords(s, step string) string {
	parts := strings.Split(s, "\u201c")
	for i, p := range parts {
		quoted, rest := "", p
		if i > 0 {
			q, after, ok := strings.Cut(p, "\u201d")
			if !ok {
				continue
			}
			quoted, rest = q+"\u201d", after
		}
		parts[i] = quoted + theCard.ReplaceAllStringFunc(rest, func(m string) string {
			if m[0] == 'T' {
				return textutil.Capitalize(step)
			}
			return step
		})
	}
	return strings.Join(parts, "\u201c")
}

// ofStep is face as the page of a helper's ask on its parent: its ask,
// why line and story name the step where they name the card. Its planned
// line is the helper's title, whose "the card" is the parent.
func (face AskFace) ofStep(step string) AskFace {
	face.Ask, face.Why = stepWords(face.Ask, step), stepWords(face.Why, step)
	face.Story.Happened, face.Story.Left = stepWords(face.Story.Happened, step), stepWords(face.Story.Left, step)
	return face
}

// IsHoldable reports whether t may take a hold, as SetCardHold judges it
// but for its dependencies: a bound agent card queued, in waiting-deps or
// running. A queued card that was admitted and never ran is not, and a
// plan's own planning run takes none.
func IsHoldable(t kernel.Task) bool {
	if t.Kind != "agent" || plans.IsUnbound(t) {
		return false
	}
	switch t.Status {
	case "waiting-deps":
		return true
	case "queued":
		return t.AdmittedAt == nil && t.ResumedAt == nil || t.ResumedAt != nil && t.Track != policy.TrackPlan
	case "running":
		return t.Track != policy.TrackPlan
	}
	return false
}

// HumanActions are the actions of Actions a human may pick, in the
// table's order.
func HumanActions() []string {
	var out []string
	for _, a := range cases.Actions {
		if a.Rungs[3] {
			out = append(out, a.Name)
		}
	}
	return out
}
