package facefixtures_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/facefixtures"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// anyRefs resolves every reference: the fixtures name cards that exist.
type anyRefs struct{}

func (anyRefs) Issue(int) (string, string, bool) { return "a card", "open", true }
func (anyRefs) Files(string) []string            { return []string{"x"} }
func (anyRefs) Heading(string, string) bool      { return true }
func (anyRefs) SeveralAsks(string) bool          { return false }
func (anyRefs) Err() error                       { return nil }

// faced is a fixture's face with the facts it was built on.
type faced struct {
	fx    facefixtures.Fixture
	c     cases.Case
	facts cases.Facts
	face  cardfaces.AskFace
}

// facedFixtures are the faces of every fixture that asks: its case, or the
// case its pending request opens.
func facedFixtures(t *testing.T) []faced {
	t.Helper()
	var out []faced
	for _, fx := range facefixtures.All() {
		c := fx.Case
		if c == nil && fx.Approval != nil {
			rc, err := factoryd.RequestCase(*fx.Approval)
			if err != nil {
				t.Fatalf("%s/%s: %v", fx.Group, fx.Kind, err)
			}
			c = &rc
		}
		if c == nil {
			continue
		}
		f := cases.Facts{CaseFacts: cases.FactsOf(*c), Card: fx.Task}
		if fx.Case != nil {
			f.CaseFacts = fx.Facts
		}
		if fx.Ask != nil {
			f.Recommend = cardfaces.RecommendationOf(fx.Ask.Detail)
		}
		out = append(out, faced{fx, *c, f, factoryd.FaceOf(*c, f)})
	}
	return out
}

var (
	taskID    = regexp.MustCompile(`\bt-[0-9a-f]{6,}`)
	hash      = regexp.MustCompile(`\b[0-9a-f]{12,}\b`)
	branch    = regexp.MustCompile(`\bcard/\d+`)
	snakeCase = regexp.MustCompile(`\b[a-z]+_[a-z_]+\b`)
	gateNames = regexp.MustCompile(`\b(` + strings.Join([]string{stepnames.ActivityRunSession, stepnames.ActivityWaitChecks, stepnames.ActivityGateReproduction,
		stepnames.ActivityGateCriteria, stepnames.ActivityModelReview, stepnames.ActivityGateAudit}, "|") + `)\b`)
)

// agentWords leads the story line that quotes the agent's question whole:
// the words are the agent's, so no bound or guide of the face's own copy
// holds them.
const agentWords = "The agent asks: "

// viewLine is a writer's view: the writer named, then the words as they
// wrote them, which no bound or guide of the face's own copy holds.
var viewLine = regexp.MustCompile(`^The [a-z ]+'s view: \S`)

// asksNothing are the cards that only tell a state which code measures, by
// source, and the monitor flags of the fixtures with no action to take on them.
// Their one answer is "Not now", since the state ends them.
var asksNothing = []string{kernel.SourceMonthCap, kernel.SourceProviderOutage,
	"answer_changed_nothing", "budget_moved_no_event", "checkin_cut", "checkin_refused", "dependency_failed", "faced_unjudged", "grant_bought_nothing",
	"proofs_missing", "prover_refused_thrice", "queued_over_bound", "review_refused_not_run", "session_no_push"}

// answersWrong is how many answers a face of source on case c should offer,
// "" when offers are as many: 2 to 4, and "Not now" alone where it asks nothing.
func answersWrong(source string, c cases.Case, offers []string) string {
	flag, _ := c.Facts["flag"].(string)
	if slices.Contains(asksNothing, source) || slices.Contains(asksNothing, flag) {
		if !slices.Equal(offers, []string{"Not now"}) {
			return "Not now alone"
		}
		return ""
	}
	if len(offers) < 2 || len(offers) > 4 {
		return "2 to 4"
	}
	return ""
}

func TestFaceContract(t *testing.T) {
	for _, x := range facedFixtures(t) {
		name, face := x.fx.Group+"/"+x.fx.Kind, x.face
		if refusals := brief.Check(brief.Text{Title: face.Ask, Why: face.Why}, brief.Ask, anyRefs{}); len(refusals) > 0 {
			t.Errorf("%s: ask %q, why %q: %v", name, face.Ask, face.Why, refusals)
		}
		if n := utf8.RuneCountInString(face.Why); n == 0 || n > 160 {
			t.Errorf("%s: the why line %q has %d runes", name, face.Why, n)
		}
		if want := answersWrong(x.facts.Card.Source, x.c, labels(face.Answers)); want != "" {
			t.Errorf("%s: the answers %v, want %s", name, labels(face.Answers), want)
		}
		if face.Suggested != "" && face.Answers[0].Key() != face.Suggested {
			t.Errorf("%s: the suggested %s is not the first of the answers %v", name, face.Suggested, labels(face.Answers))
		}
		if face.Suggested != "" && face.SuggestedBy == "" {
			t.Errorf("%s: the suggestion %s names no one who suggests it", name, face.Suggested)
		}
		seen := map[string]bool{}
		for _, a := range face.Answers {
			if seen[a.Label] {
				t.Errorf("%s: the label %q shows twice", name, a.Label)
			}
			seen[a.Label] = true
			if a.Effect == "" {
				t.Errorf("%s: %q has no effect line", name, a.Label)
			}
		}
		keys, shown := map[string]bool{}, map[string]bool{}
		for _, a := range slices.Concat(face.Answers, face.Over, face.More) {
			if keys[a.Key()] || shown[a.Label] {
				t.Errorf("%s: %s %q shows twice among the answers %v and More %v", name, a.Key(), a.Label, labels(face.Answers), labels(face.More))
			}
			keys[a.Key()], shown[a.Label] = true, true
		}
		for _, a := range slices.Concat(face.Answers, face.Over, face.More) {
			if why := actRefusal(x, a); why != "" {
				t.Errorf("%s: the face offers %q, which Act refuses: %s", name, a.Label, why)
			}
		}
		if v := face.Story.View; v != "" && !viewLine.MatchString(v) {
			t.Errorf("%s: the view %q names no writer", name, v)
		}
		story := slices.DeleteFunc([]string{face.Story.Planned, face.Story.Happened, face.Story.Left}, func(s string) bool { return strings.HasPrefix(s, agentWords) })
		for _, s := range story {
			if n := utf8.RuneCountInString(s); n > 240 {
				t.Errorf("%s: the story line %q has %d runes", name, s, n)
			}
		}
		texts := append([]string{face.Ask, face.Why}, story...)
		for _, a := range slices.Concat(face.Answers, face.Over, face.More) {
			texts = append(texts, a.Label, a.Effect)
		}
		for _, s := range texts {
			for _, re := range []*regexp.Regexp{taskID, hash, branch, snakeCase, gateNames} {
				if m := re.FindString(s); m != "" {
					t.Errorf("%s: %q names %q", name, s, m)
				}
			}
		}
	}
}

// actRefusal is why Act refuses the human's press of answer a on the
// fixture's case, "" when it takes it: a human card takes its own choices
// and its end alone; a table action, its press with its defaults.
func actRefusal(x faced, a cases.Answer) string {
	_, table := cases.ActionByName(a.Action)
	switch {
	case a.Value != "", !table:
		return ""
	case cases.ChoiceKind(x.c.Kind) && a.Action != cases.ActClose:
		return "a human card takes one of its choices"
	}
	res, err := a.Press(x.facts, written(a), "")
	if err != nil {
		return err.Error()
	}
	return factoryd.HumanRefusal(x.facts.CaseFacts, res)
}

func labels(as []cases.Answer) []string {
	var out []string
	for _, a := range as {
		out = append(out, a.Label)
	}
	return out
}

// sample is what a human writes in a required field.
var sample = map[string]string{"note": "Because the tests show it.", "depends_on": "#2190", "title": "Fix the importer", "criterion": "size_bound_escape"}

// written is sample in the required fields of answer a alone: every other
// field keeps its default.
func written(a cases.Answer) map[string]string {
	out := map[string]string{}
	for _, f := range a.Fields {
		if f.Required {
			out[f.Name] = sample[f.Name]
			if len(f.Options) > 0 {
				out[f.Name] = f.Options[0].Value
			}
		}
	}
	return out
}

func TestAppendixAnswersApply(t *testing.T) {
	for _, x := range facedFixtures(t) {
		name := x.fx.Group + "/" + x.fx.Kind
		var stored []string
		if x.fx.Ask != nil {
			for _, o := range cases.AskOffers(x.fx.Ask.Detail) {
				stored = append(stored, o.Value)
			}
		}
		for _, a := range factoryd.SpecAnswers(x.c, x.facts) {
			switch _, table := cases.ActionByName(a.Action); {
			case a.Value != "":
				// a human card's own choice: its question must offer it
				if !slices.Contains(stored, a.Value) {
					t.Errorf("%s: %q posts %s, which the card's question does not offer: %v", name, a.Label, a.Value, stored)
				}
			case !table:
				// the card's own door takes it: a plan's or a request's decision
			default:
				if why := factoryd.OfferRefusal(x.facts, a.Action); why != "" {
					t.Errorf("%s: %q is on the face, and its predicate refuses it: %s", name, a.Label, why)
				}
				res, err := a.Press(x.facts, written(a), "")
				if err != nil {
					t.Errorf("%s: a press on %q: %v", name, a.Label, err)
					continue
				}
				if why := factoryd.HumanRefusal(x.facts.CaseFacts, res); why != "" {
					t.Errorf("%s: a press on %q with its defaults is refused: %s", name, a.Label, why)
				}
			}
		}
	}
}

// fixture is the faced fixture of group and kind.
func fixture(t *testing.T, group, kind string) faced {
	t.Helper()
	for _, x := range facedFixtures(t) {
		if x.fx.Group == group && x.fx.Kind == kind {
			return x
		}
	}
	t.Fatalf("no fixture %s/%s", group, kind)
	return faced{}
}

// Clearing the audit's findings clears the ticked findings and nothing else. No box ticked
// is refused before anything clears, and two ticked boxes name those two findings alone.
func TestClearingTheAuditClearsOnlyTheTickedFindings(t *testing.T) {
	x := fixture(t, "case", string(casekinds.CaseBudgetFloor))
	i := slices.IndexFunc(x.face.More, func(a cases.Answer) bool { return a.Action == cases.ActConfirmAudit })
	if i < 0 {
		t.Fatalf("More %v lacks the audit's clearing", labels(x.face.More))
	}
	clear := x.face.More[i]
	if got := len(clear.Fields[0].Options); got != 8 {
		t.Fatalf("%d boxes, want one per audit finding, 8", got)
	}
	if _, err := clear.Press(x.facts, map[string]string{"findings": ""}, "The rig's fakes."); err == nil || err.Error() != "Tick at least one finding to clear" {
		t.Errorf("no box ticked = %v, want the refusal to tick at least one", err)
	}
	two := carddigest.FindingID("secrets at acceptance/price_floor_acceptance_test.go:71") + "\n" + carddigest.FindingID("loopback endpoint at acceptance/price_floor_acceptance_test.go:64")
	for _, o := range clear.Fields[0].Options {
		if o.Value != carddigest.FindingID(o.Label) {
			t.Errorf("box %q posts %q, want its finding's id", o.Label, o.Value)
		}
	}
	res, err := clear.Press(x.facts, map[string]string{"findings": two}, "The rig's fakes.")
	if err != nil || res.Args["findings"] != two || factoryd.HumanRefusal(x.facts.CaseFacts, res) != "" {
		t.Fatalf("two ticked = %+v, %v, refusal %q; want the two findings alone", res, err, factoryd.HumanRefusal(x.facts.CaseFacts, res))
	}
	res.Args["findings"] = ""
	if got := factoryd.HumanRefusal(x.facts.CaseFacts, res); got != "no finding is ticked: tick at least one finding to clear" {
		t.Errorf("the table takes no finding with %q, want the refusal to tick one", got)
	}
}

// roomCard is a card 3 sessions in, at 14 minutes and 1.20 EUR a
// session's worth, with the project's month at 41.20 EUR.
func roomCard(kind casekinds.CaseKind) cases.CaseFacts {
	return cases.CaseFacts{Kind: kind, Attempts: 3, SessionCap: 5, AgentTimeS: 42 * 60, AgentTimeCapS: 72 * 60, SessionLeastS: 300,
		BudgetEUR: 4.3, SpentEUR: 3.6, LeftEUR: 0.7, ReserveEUR: 0.3, FloorEUR: 0.5, CeilingEUR: 8, MonthLeftEUR: 41.2,
		Head: "7eaf7c73121dd332c52b95bb5b024a08b3757146", PR: 9, PROpen: true, Pushed: true, Checks: "green",
		PoolLeft: policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60}, CardDrawLeft: policy.Draw{Sessions: 2, AgentTime: time.Hour, EUR: 4}}
}

// The money stop answers with a room whose money is ticked. Under a spend limit the ask
// names the limit and the same answer raises it. No answer adds money or raises the limit alone.
func TestTheBudgetStopAnswersWithRoom(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ceiling float64
		ask     string
	}{
		{"under the limit", 8, "The card's money left does not pay its next session. How should it go on?"},
		{"at the limit", 4.3, "The card's money left does not pay its next session, and the card is at its spend limit. How should it go on?"},
	} {
		f := roomCard(casekinds.CaseBudgetFloor)
		f.CeilingEUR = tc.ceiling
		facts := cases.Facts{CaseFacts: f, Card: kernel.Task{ID: "t1", Kind: "agent", IssueNumber: 5}}
		face := factoryd.FaceOf(cases.Case{Kind: casekinds.CaseBudgetFloor}, facts)
		if face.Ask != tc.ask {
			t.Errorf("%s: ask %q, want %q", tc.name, face.Ask, tc.ask)
		}
		if want := "The card has 0.70 EUR left, the review and the audit need 0.30 EUR for themselves, and the card needs 0.80 EUR more to pay its next session."; face.Why != want {
			t.Errorf("%s: why %q, want %q", tc.name, face.Why, want)
		}
		if got, want := labels(face.Answers), []string{"Give more room", "Start a fresh card on this work", "End the card", "Not now"}; !slices.Equal(got, want) {
			t.Errorf("%s: answers %v, want %v", tc.name, got, want)
		}
		for _, a := range slices.Concat(face.Answers, face.Over, face.More) {
			if a.Label == "Add money" || a.Label == "Raise the spend limit" {
				t.Errorf("%s: the face offers %q", tc.name, a.Label)
			}
		}
		room := face.Answers[0]
		if got := room.Defaults(facts); got["sessions"] != "1" || got["money"] != "yes" {
			t.Errorf("%s: the room opens at %v, want 1 with its money", tc.name, got)
		}
		res, err := room.Press(facts, nil, "")
		if err != nil || res.Action != cases.ActExtend || res.Args["sessions"] != 1 || res.Args["money"] != true || factoryd.HumanRefusal(facts.CaseFacts, res) != "" {
			t.Errorf("%s: the press = %+v, %v, refusal %q; want a room of 1 with money the table takes", tc.name, res, err, factoryd.HumanRefusal(facts.CaseFacts, res))
		}
	}
}

func TestBudgetFloorWithFindingsAsksOnce(t *testing.T) {
	f := cases.CaseFacts{Kind: casekinds.CaseBudgetFloor, Attempts: 3, SessionCap: 5, BudgetEUR: 4, SpentEUR: 4, LeftEUR: 0, FloorEUR: 2, CeilingEUR: 18,
		MonthLeftEUR: 40, Head: "7eaf7c73121dd332c52b95bb5b024a08b3757146", Checks: "red", FindingTexts: map[string]string{}}
	var texts []string
	for _, s := range []string{"a literal token in price_floor_test.go:88", "a literal token in price_floor_test.go:107", "secrets at price_floor_test.go:71",
		"secrets at price_floor_test.go:104", "secrets at price_floor_test.go:107", "loopback endpoint at price_floor_test.go:64",
		"loopback endpoint at price_floor_test.go:93", "test-only credential at pool_gateway_rig_test.go:41"} {
		id := carddigest.FindingID(s)
		f.Findings, f.ReviewFindings, f.FindingTexts[id] = append(f.Findings, id), append(f.ReviewFindings, id), s
		texts = append(texts, s)
	}
	c := cases.Case{Kind: casekinds.CaseBudgetFloor, Facts: map[string]any{}}
	face := factoryd.FaceOf(c, cases.Facts{CaseFacts: f, Card: kernel.Task{Kind: "agent", Objective: "Prove the three money faults end to end"}})
	if want := "The card's money left does not pay its next session, and 8 review findings are open. How should it go on?"; face.Ask != want {
		t.Errorf("ask %q, want %q", face.Ask, want)
	}
	shown := strings.Join([]string{face.Ask, face.Why, face.Story.Planned, face.Story.Happened, face.Story.Left}, "\n")
	for _, s := range texts {
		if strings.Contains(shown, s) {
			t.Errorf("the face names the finding %q:\n%s", s, shown)
		}
	}
	if got := labels(face.Answers); !slices.Equal(got, []string{"Give more room", "Start a fresh card on this work", "End the card", "Not now"}) {
		t.Errorf("answers %v", got)
	}
}

// A plan question's choices say from code what each costs: the planner's
// line of what it changes, then that the recommended one keeps the plan as
// filed, and that any other sends the plan back to the planner; the
// human's own words and the confirmation's Ask for changes say what the
// planner run that wrote the revision cost.
func TestAPlanAnswersEffectSaysTheRoundItCostsOrSaves(t *testing.T) {
	round := cardfaces.PlanFacts{Round: cardfaces.PlanRound{Revision: 1, Sessions: 3, Time: 98 * time.Minute, EUR: 1.94}}
	const back = "; the planner run that wrote revision 1 took 3 sessions, 98 minutes and 1.94 EUR."
	want := map[casekinds.CaseKind]map[string]string{
		casekinds.CasePlanQuestion: {
			"One day":             "The feed shows the last day of events. The plan goes back to the planner.",
			"One week":            "The feed shows the last week of events. The plan goes back to the planner.",
			"The 500 newest rows": "The feed shows the 500 newest events, whatever their age. The plan stays as filed.",
			"Answer in my words":  "The plan goes back to the planner with your words" + back,
		},
		casekinds.CasePlanConfirmation: {"Ask for changes": "The plan goes back to the planner with your note" + back},
	}
	seen := 0
	for _, fx := range facefixtures.All() {
		if fx.Group != facefixtures.GroupCase || fx.Case == nil || want[fx.Case.Kind] == nil {
			continue
		}
		c := factoryd.OnPlan(*fx.Case, round)
		face := factoryd.FaceOf(c, cases.Facts{CaseFacts: cases.FactsOf(c), Card: fx.Task})
		for _, a := range slices.Concat(face.Answers, face.Over, face.More) {
			if w, ok := want[c.Kind][a.Label]; ok {
				seen++
				if a.Effect != w {
					t.Errorf("%s %q: effect %q, want %q", c.Kind, a.Label, a.Effect, w)
				}
			}
		}
	}
	if seen != 5 {
		t.Errorf("%d of the 5 answers found", seen)
	}
}

// The card editor's sentence of a checked answer keeps code's sentence on
// how the answer stands to what was asked.
func TestAnEditedAnswerStillSaysHowItStandsToWhatWasAsked(t *testing.T) {
	const within = "This goes beyond what was asked."
	face := cardfaces.WithEdit(cardfaces.Face{Offers: []cases.AskOffer{
		{Value: "plan:SQLite", Label: "SQLite", Effect: "The store is SQLite. " + within, Within: within}, {Value: "revise", Label: "Ask for changes", Effect: "x"}}},
		&cases.CardEdit{Headline: "Which store?", Effects: map[string]string{"plan:SQLite": "The board keeps its rows in one file.", "revise": "The planner writes a new plan."}},
		cases.CaseAsk{}, "")
	if got := []string{face.Offers[0].Effect, face.Offers[1].Effect}; !slices.Equal(got, []string{"The board keeps its rows in one file. " + within, "The planner writes a new plan."}) {
		t.Fatalf("effects %q", got)
	}
}
