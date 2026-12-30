// Package cardfaces holds the words and faces a card shows a human: a
// case's face with its ask, its why, its story and its answers, the texts
// of the card's pages and the board's digest. The engine fills the faces
// of each case kind (CaseFaces). It sits below the run engine (internal/factoryd) and imports no part and
// not the engine, so any package may import it.
package cardfaces

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// Face is one case as the board shows it: the ask, why, the story, the
// agent's view, the suggestion with the one who made it and its grounds,
// the answers, the suggested one named in Preselected with the args its
// proposal names, and the findings the ask and the story count. Money is
// what the card spent in how many sessions, on an edited face. Act is the exact command or press a
// human does outside the factory, "" for none. Moments are the instants
// its texts name, each in its UTC words. Edited marks a face the card
// editor wrote: Ask is its headline, Summary and Detail its levels below,
// each offer's Effect its sentence, no why line stands, and the story
// holds only the texts quoted under their writer.
type Face struct {
	Ask, Money, Why, Info, Recommendation, Source, Act string
	Summary, Detail                                    string
	Edited                                             bool
	Story                                              Story
	Offers                                             []cases.AskOffer
	Preselected                                        string
	PreselectedArgs                                    map[string]any
	Findings                                           []string
	Moments                                            kernel.Moments
}

// WithEdit is face with edit e over it, when e is the edit of ask: the
// headline in the ask's place, the summary, the detail and each choice's
// effect sentence, with code's sentence on a checked answer after it. The
// story keeps only the texts quoted under their
// writer, the info only the chat agent's analysis, since the edit states
// what code composed, and Money says what the card spent in how many
// sessions, when the case's facts hold its spend (spent).
// A face with no such edit stands as code composed it.
func WithEdit(face Face, e *cases.CardEdit, ask cases.CaseAsk, spent string) Face {
	if e == nil || !e.AskAt.Equal(ask.At) {
		return face
	}
	face.Edited, face.Ask, face.Why, face.Summary, face.Detail, face.Money, face.Info = true, e.Headline, "", e.Summary, e.Detail, spent, ""
	if ask.Analysis != "" {
		face.Info = Quoted(ask.Analysis)
	}
	for _, l := range []*string{&face.Story.Planned, &face.Story.Happened, &face.Story.Left, &face.Story.View, &face.Story.Reason} {
		if _, _, quoted := QuotedLine(*l); !quoted {
			*l = ""
		}
	}
	face.Offers = slices.Clone(face.Offers)
	for i, o := range face.Offers {
		if effect, ok := e.Effects[o.Value]; ok {
			face.Offers[i].Effect = strings.TrimSpace(effect + " " + o.Within)
		}
	}
	return face
}

// StoredFace is the face an ask row's detail stores, false for a row the
// register wrote none on.
func StoredFace(detail map[string]any) (AskFace, bool) {
	if _, ok := detail["story"]; !ok {
		return AskFace{}, false
	}
	var row struct {
		Ask, Why string
		Story    Story
		Offers   []cases.AskOffer
		Findings []string
	}
	b, err := json.Marshal(detail)
	if err != nil || json.Unmarshal(b, &row) != nil {
		return AskFace{}, false
	}
	face := AskFace{Ask: row.Ask, Why: row.Why, Story: row.Story, Findings: row.Findings, Moments: cases.MomentsOf(detail)}
	for _, o := range row.Offers {
		a, _ := cases.AnswerOf(o.Value)
		a.Label, a.Effect, a.Within = o.Label, o.Effect, o.Within
		if a.Action == "" {
			a.Action = o.Value
		}
		face.Answers = append(face.Answers, a)
	}
	r := RecommendationOf(detail)
	face.Suggested, face.SuggestedBy, face.Grounds, face.SuggestedArgs = r.Action, r.By, ShownGrounds(r.Grounds), r.Args
	return face, true
}

// Story is what a face tells in short lines: what was planned or
// promised, what happened, what is left, a writer's view whose words pick
// none of the answers, named with its writer, and the reason a model
// wrote for the stop, quoted whole with its writer.
type Story struct{ Planned, Happened, Left, View, Reason string }

// Without is story s with no line that repeats one of shown, up to the
// mark that ends it.
func (s Story) Without(shown ...string) Story {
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

// OfStep is face as the page of a helper's ask on its parent: its ask,
// why line and story name the step where they name the card. Its planned
// line is the helper's title, whose "the card" is the parent.
func (face AskFace) OfStep(step string) AskFace {
	face.Ask, face.Why = SaidAsStep(face.Ask, step), SaidAsStep(face.Why, step)
	face.Story.Happened, face.Story.Left = SaidAsStep(face.Story.Happened, step), SaidAsStep(face.Story.Left, step)
	return face
}

// ShownGrounds are grounds as a face shows them: none when they fail
// GroundsFaults, as grounds filed before the doors held them to it may;
// the pick and its writer stay.
func ShownGrounds(grounds string) string {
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
		r.Action = VerdictKey(r.Action, r.Args)
	}
	r.Grounds, _ = detail["recommendation"].(string)
	if r.Action == "" {
		return cases.Recommendation{}
	}
	by, _ := detail["recommended_by"].(string)
	r.By = cmp.Or(by, "the factory")
	return r
}

// Facing is case c on facts f as its face reads them: f holds c, an
// ended card's facts say how it ended, and a question of the agent's at a
// cap is its cap's case (atCap).
func Facing(c cases.Case, f cases.Facts) (cases.Case, cases.Facts) {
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

// OpenFindingTexts are the texts of the findings open on f's head
// (openIDs), in the order the gates raised them.
func OpenFindingTexts(f cases.CaseFacts) []string {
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

// OffMainField is the box of a card's own replan that takes its plan's
// merged cards off main first.
const OffMainField = "off_main"

// stepNames are the steps of a card its helper tasks are, as a line
// names them.
var stepNames = map[string]string{kernel.SourceScreening: "the screening", kernel.SourceProver: "the proof writing"}

// HelperStep is the step of its parent a helper task of source is, as a
// line names it ("the screening"); "" for a source of no helper.
func HelperStep(source string) string { return stepNames[source] }

// theCard finds "the card" and "this card", not "the cards"; ASession
// and NextSession the session an effect line starts.
var (
	theCard     = regexp.MustCompile(`\b(?:[Tt]his|[Tt]he) card\b`)
	ASession    = regexp.MustCompile(`\ba session\b`)
	NextSession = regexp.MustCompile(`\bthe next session\b`)
)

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

// FaceKeys are the keys an ask row stores of face: the ask, the why line,
// the story, the answers under offers, the findings it counts and the
// suggested one preselected with who suggests it and why.
func FaceKeys(face AskFace) map[string]any {
	keys := map[string]any{"ask": face.Ask, "why": face.Why, "story": face.Story, "offers": OffersOfAnswers(face.Answers), "findings": face.Findings}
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

// RoomProposed says a rung proposes the room f opens at, with its own
// tick, which the readout keeps as a human's.
func RoomProposed(f cases.Facts) bool {
	_, ok := cases.ProposedRoom(f)
	return ok
}

func Keys(k ...string) func(cases.Facts) []string { return func(cases.Facts) []string { return k } }

// title is the card's title as its story names it.
func title(f cases.Facts) string {
	if t := brief.CardTitle(f.Card); t != "" {
		return cases.EndSentence(t)
	}
	return ""
}

// The face shows at most ChangeShown characters of a plan choice's change
// line. The plan keeps it whole.
const (
	ChangeShown = 100
)

// noRefs resolves no reference: an ask names none.
type noRefs struct{}

func (noRefs) Issue(int) (string, string, bool) { return "", "", false }

func (noRefs) Files(string) []string { return nil }

func (noRefs) Heading(string, string) bool { return false }

func (noRefs) SeveralAsks(string) bool { return false }

func (noRefs) Err() error { return nil }

// PlanQuestionFace is a plan question's face: the planner's question, its
// choices and an answer in the human's words. The intent question shows
// what was asked and what changed, and suggests no choice.
var PlanQuestionFace = FaceSpec{
	Ask: func(f cases.Facts) string {
		q := textutil.Capitalize(strings.TrimSpace(f.Case.Problem))
		if q != "" && readsAsAsk(q) {
			return q
		}
		return "The planner has a question about this plan. How should it go?"
	},
	Why: func(f cases.Facts) string {
		if OutcomeCase(f.Case) {
			return "Only a human keeps a change of the spec's outcome past what was asked."
		}
		if IntentCase(f.Case) {
			return "The change goes past what was asked: keep it or undo it."
		}
		if NoneInside(f.Case) {
			return "No offered answer stays inside what was asked, so a human chooses."
		}
		return "The planner needs your answer before it can finish the plan."
	},
	Story: func(f cases.Facts) Story {
		if IntentCase(f.Case) {
			return Story{Planned: Line(textutil.WordCut("What was asked: "+strings.Join(FactStrings(f.Case, "intent"), " "), StoryMax)),
				Happened: Line(textutil.WordCut("What changed: "+strings.Join(FactStrings(f.Case, "change"), "; ")+".", StoryMax))}
		}
		if p, ok := PlanOn(f); ok {
			return Story{Planned: Line(textutil.FirstSentence(p.Outcome))}
		}
		return Story{}
	},
	Answers: func(f cases.Facts) []string {
		var out []string
		for _, c := range FactStrings(f.Case, "choices") {
			if len(out) < 3 && Offerable(c) {
				out = append(out, cases.PlanPrefix+c)
			}
		}
		return append(out, cases.AnswerPlanChoice+"/"+cases.VariantOwnWords, cases.AnswerRevisePlan)
	},
	Suggest: func(f cases.Facts) (string, string, string) {
		if r := cases.FactString(f.Case, "recommended"); Offerable(r) && !IntentCase(f.Case) {
			return cases.PlanPrefix + r, "the planner", cases.FactString(f.Case, "grounds")
		}
		return "", "", ""
	},
}

// IntentCase tells whether case c asks to keep a plan's change past what
// was asked: the intent question, or a confirmation that carries the
// change (plans.PlanQuestion.AsksIntent).
func IntentCase(c cases.Case) bool {
	kind := cases.FactString(c, "kind")
	return kind == plans.QuestionIntent || kind == plans.QuestionConfirmation && len(FactStrings(c, "change")) > 0
}

// OutcomeCase tells whether case c asks to keep a change past what was
// asked that changes the spec's outcome (plans.PlanQuestion.ChangesOutcome).
func OutcomeCase(c cases.Case) bool {
	return IntentCase(c) && slices.Contains(FactStrings(c, "change"), plans.OutcomeChanged)
}

// SplitOffers are the choices of plan question case c that the project agent
// may answer it with, and those that are a human's alone, since the intent
// check did not find them inside what was asked. Choices that were not
// checked are the agent's.
func SplitOffers(c cases.Case) (agents, humans []string) {
	labels := FactStrings(c, "offer_labels")
	for i, choice := range FactStrings(c, "choices") {
		if i < len(labels) && labels[i] != policy.IntentInside {
			humans = append(humans, choice)
		} else {
			agents = append(agents, choice)
		}
	}
	return agents, humans
}

// NoneInside tells whether case c is a plan's question whose every choice
// is a human's alone (SplitOffers): the case goes to a human past the rungs.
func NoneInside(c cases.Case) bool {
	agents, humans := SplitOffers(c)
	return c.Kind == casekinds.CasePlanQuestion && len(agents) == 0 && len(humans) > 0
}

// OfferWithin is the sentence that says how choice i of plan question case
// c stands to what was asked, "" for a choice that was not checked.
func OfferWithin(c cases.Case, i int) string {
	labels := FactStrings(c, "offer_labels")
	if i < 0 || i >= len(labels) {
		return ""
	}
	return "This " + plans.OfferWords(labels[i]) + "."
}

// PlanConfirmWhy is why a plan's confirmation asks: on its row, which the
// inbox's message says, and on its face while no extra promise waits.
const PlanConfirmWhy = "The plan's cards and promises are fixed only once the plan is confirmed."

var MergeFace = FaceSpec{
	Ask: func(f cases.Facts) string {
		name := cmp.Or(titled(f), "this card's pull request")
		if _, ok := PromiseOnFacts(f); ok && titled(f) != "" {
			return FirstAsk("Is this promise met by "+titled(f)+"?", "Is this promise of the plan met?")
		} else if ok {
			return "Is this promise of the plan met?"
		}
		switch {
		case f.Checks == "red" && f.Factory:
			return FirstAsk("The checks of "+name+" are red. Run them again, or close it?", "The checks of this card's pull request are red. Run them again, or close it?")
		case f.Checks == "red":
			return FirstAsk("The checks of "+name+" are red. Send it back to its agent?", "The checks of this card's pull request are red. Send it back to its agent?")
		}
		return FirstAsk("Merge "+name+"?", "Merge this card's pull request?")
	},
	Why: func(f cases.Facts) string {
		if _, ok := PromiseOnFacts(f); ok {
			if n := len(PromisesOpen(f)); n > 1 {
				return fmt.Sprintf("The pull request merges only once each of the %d promises a human judges has a verdict.", n)
			}
			return "The pull request merges only once the promise a human judges has a verdict."
		}
		switch {
		case f.Checks == "red" && f.Factory:
			return "It cannot merge until its checks pass, and no agent works on a pull request the factory opened."
		case f.Checks == "red":
			return "It cannot merge until its checks pass."
		}
		if w := WhyOf(cases.FactString(f.Case, "review_not_run")); w != "" {
			return w
		}
		switch {
		case f.Kept != "":
			return f.Kept + " The factory's rules let only a human merge it."
		case f.KeepsHuman():
			if words, ok := classWords[f.RiskClass]; ok {
				return words + ", and the factory's rules let only a human merge it."
			}
			return "The factory's rules let only a human merge this change."
		case f.Autonomy != "" && f.Autonomy != policy.AutonomyFullAuto:
			return "The project's autonomy is " + f.Autonomy + ", and below full auto only a human merges a change."
		}
		return cmp.Or(f.HandedUp, "It waits for an approval before it merges.")
	},
	Story: func(f cases.Facts) Story {
		if p, ok := PromiseOnFacts(f); ok {
			s := Story{Planned: PromisedLine(p)}
			if p.Evidence != "" {
				s.Happened = Line("What to look at: " + cases.EndSentence(p.Evidence))
			}
			return s
		}
		// what the card built: its summary's first sentence, else its title
		s := Story{Planned: cmp.Or(Line(textutil.FirstSentence(strings.TrimSpace(f.Card.Summary))), PlannedLine(f)), Left: checksLine(f)}
		if !mergeSuggested(f) {
			s.Happened = reviewLine(f)
		}
		if note := cases.FactString(f.Case, "review_not_run"); WhyOf(note) == "" {
			s.Reason = ReasonLine("The factory", note, false)
		}
		return s
	},
	Answers: func(f cases.Facts) []string {
		if _, ok := PromiseOnFacts(f); ok {
			return []string{cases.ActAnswerCriteria, cases.ActAnswerCriteria + "/not_met", cases.ActAnswerCriteria + "/waive"}
		}
		deny := []string{cases.ActDenyMerge, cases.ActDenyMerge + "/reject"}
		if !f.Factory {
			if f.Checks == "red" {
				return deny
			}
			return append([]string{cases.ActApproveMerge}, deny...)
		}
		// no agent works on a pull request factoryd opened: a deny closes
		// it, and its red checks run again
		if f.Checks == "red" {
			return []string{cases.ActRerunChecks, cases.ActDenyMerge + "/reject"}
		}
		return []string{cases.ActApproveMerge, cases.ActDenyMerge + "/reject"}
	},
	Suggest: func(f cases.Facts) (string, string, string) {
		if !mergeSuggested(f) {
			return "", "", ""
		}
		return cases.ActApproveMerge, "the model review", "It approved the change" + findingsClause(f) + "."
	},
}

var ResourceFace = FaceSpec{
	Ask: func(f cases.Facts) string {
		r := ResourceOf(f)
		if r.ServerType == "" {
			return "Rent the server this card asks for?"
		}
		return fmt.Sprintf("Rent a %s server for %s at about %s EUR?", r.ServerType, SpanWords(time.Duration(r.LeaseMinutes)*time.Minute), textutil.EUR(r.ReservationEUR))
	},
	Why: cases.Fixed("The card needs a server it may not rent without a human."),
	Story: func(f cases.Facts) Story {
		return Story{Reason: ReasonLine("The agent", ResourceOf(f).Purpose, false)}
	},
	Answers: Keys(cases.AnswerApprove, cases.AnswerDeny),
}

// WorkDoneAsk is a human card's ask where neither its stored ask nor its
// title reads as one.
const WorkDoneAsk = "Is the work of this card done?"

// HumanFace is the face of a card a human does or decides: its question as
// filed, and the choices it stores, each in the vocabulary's words.
var HumanFace = FaceSpec{
	Ask: func(f cases.Facts) string {
		q := strings.TrimSpace(cmp.Or(cases.FactString(f.Case, "ask"), f.Case.Problem))
		if q != "" && readsAsAsk(q) {
			return q
		}
		if t := brief.CardTitle(f.Card); t != "" {
			if q := "Is \u201c" + t + "\u201d done?"; readsAsAsk(q) {
				return q
			}
		}
		return WorkDoneAsk
	},
	Why: func(f cases.Facts) string {
		return cmp.Or(depWait(f), WhyOf(cases.FactString(f.Case, "why")), WhyOf(f.Card.Why), "Only a human can do this work.")
	},
	Story: func(f cases.Facts) Story {
		return Story{Planned: Line(title(f)), Happened: Line(cases.FactString(f.Case, "happened"))}
	},
	Answers: humanAnswers,
	Suggest: func(f cases.Facts) (string, string, string) {
		if cases.FactString(f.Case, "resolved_at") != "" {
			// an alert that resolved leaves nothing on the card to wait for
			return cases.ChoicePrefix + cases.AnswerNoted, "the factory", "The alert no longer fires."
		}
		return "", cases.FactString(f.Case, "recommended_by"), cases.FactString(f.Case, "recommendation")
	},
}

// PlanRef finds the plan a held production's replan names in its label.
var PlanRef = regexp.MustCompile(`#\d+`)

// FlagFace is one monitor flag's face: the fact it found on the card, why
// that matters, and the answer that fits it with the question it answers.
// A notice states its fact and asks nothing: it is noted, or kept for later.
// settle is the variant of the answer that leaves things as they are,
// story the flag's story, flagStory where it names none, and suggest the
// face's Suggest.
type FlagFace struct {
	Fact    func(cases.Facts) string `json:"-"`
	Why     string                   `json:"-"`
	Fitting string                   `json:"-"`
	// Also are the answers the flag offers beside its fitting one, each
	// offered where the facts hold it, and open the question the ask
	// takes in place of question where one stands on the face beside the
	// fitting one, since no yes or no answers two actions.
	Also     []string                                       `json:"-"`
	Open     string                                         `json:"-"`
	Question string                                         `json:"-"`
	Notice   bool                                           `json:"-"`
	Settle   string                                         `json:"-"`
	Story    func(cases.Facts) Story                        `json:"-"`
	Suggest  func(cases.Facts) (action, by, grounds string) `json:"-"`
}

// RedTwice are the parts of the detail of the flag opened_proof_red_twice:
// the ids of the tests that failed, and the tests that were not found, each
// "<id>: no test <name> was found in <suite>" and what its run ended with.
func RedTwice(f cases.Facts) (failed, missing []string) {
	for part := range strings.SplitSeq(cases.FactString(f.Case, "detail"), "; ") {
		if strings.Contains(part, ": ") {
			missing = append(missing, part)
		} else {
			failed = append(failed, part)
		}
	}
	return failed, missing
}

// RedTwiceFact is the fact of the flag opened_proof_red_twice.
func RedTwiceFact(f cases.Facts) string {
	switch failed, missing := RedTwice(f); {
	case len(missing) == 0:
		return "A test of the plan failed on two versions of this card's work."
	case len(failed) > 0:
		return "Tests of the plan failed or were not found on two versions of this card's work."
	case len(missing) == 1:
		return "The test of one of the plan's promises was not found on two versions of this card's work."
	default:
		return fmt.Sprintf("The tests of %d of the plan's promises were not found on two versions of this card's work.", len(missing))
	}
}

// JudgedFact is the fact of the flag proof_cannot_pass: how many tests of
// the plan its cards cannot make pass.
func JudgedFact(f cases.Facts) string {
	if n := len(FactStrings(f.Case, "promises")); n > 1 {
		return fmt.Sprintf("The plan's cards cannot make %d of its tests pass.", n)
	}
	return "The plan's cards cannot make one of its tests pass."
}

// JudgedStory is the story of the proofs its plan's cards cannot make
// pass, one line of each part for each proof (monitor.JudgedFacts): their
// promises, their runs at main with the review model's judgment, and the
// facts the review model found.
func JudgedStory(f cases.Facts) Story {
	return Story{Planned: judgedLines(f, "promises"), Happened: judgedLines(f, "happened"), Left: judgedLines(f, "found")}
}

// judgedLines is part key of the judgment's facts as one story line.
func judgedLines(f cases.Facts, key string) string {
	return Line(textutil.WordCut(strings.Join(FactStrings(f.Case, key), " "), StoryMax))
}

// JudgedView is the review model's recommendations on the proofs its
// plan's cards cannot make pass, a view that leads no answer.
func JudgedView(f cases.Facts) (string, string, string) {
	return "", "the review model", strings.Join(FactStrings(f.Case, "recommendations"), " ")
}

// BudgetMoved is the budget flag's fact: what the card's budget reads and
// what its records add up to.
func BudgetMoved(f cases.Facts) string {
	reads, records, ok := strings.Cut(cases.FactString(f.Case, "detail"), " not ")
	if !ok {
		return "This card's budget changed, and no record says why."
	}
	return fmt.Sprintf("This card's budget reads %s, but its records add up to %s.", reads, records)
}

// WaitedFact is a wait flag's fact: what the card waits for, and that the
// wait lasted more than its limit, which stays true while it lasts.
func WaitedFact(f cases.Facts) string {
	wait, over := cases.FactString(f.Case, "wait"), cmp.Or(boundWords(f), "too long")
	if wait == "run_quiet" {
		return "This card's run has not moved or answered for " + over + "."
	}
	what, ok := waitWords[wait]
	if !ok {
		what = "its turn"
	}
	return "This card has waited " + over + " for " + what + "."
}

// PassedOverFact says how the queue passes over the card: it has no
// issue.
func PassedOverFact(cases.Facts) string {
	return "This card has no issue, so the queue never starts it."
}
