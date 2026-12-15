package facefixtures_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/facefixtures"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
	c     factoryd.Case
	facts factoryd.Facts
	face  factoryd.AskFace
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
		f := factoryd.Facts{CaseFacts: factoryd.FactsOf(*c), Card: fx.Task}
		if fx.Case != nil {
			f.CaseFacts = fx.Facts
		}
		if fx.Ask != nil {
			f.Recommend = factoryd.RecommendationOf(fx.Ask.Detail)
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
	gateNames = regexp.MustCompile(`\b(` + strings.Join([]string{factoryd.ActivityRunSession, factoryd.ActivityWaitChecks, factoryd.ActivityGateReproduction,
		factoryd.ActivityGateCriteria, factoryd.ActivityModelReview, factoryd.ActivityGateAudit}, "|") + `)\b`)
)

// agentWords leads the story line that quotes the agent's question whole:
// the words are the agent's, so no bound or guide of the face's own copy
// holds them.
const agentWords = "The agent asks: "

// viewLine is a writer's view: the writer named, then the words as they
// wrote them, which no bound or guide of the face's own copy holds.
var viewLine = regexp.MustCompile(`^The [a-z ]+'s view: \S`)

func TestFaceContract(t *testing.T) {
	for _, x := range facedFixtures(t) {
		name, face := x.fx.Group+"/"+x.fx.Kind, x.face
		if refusals := factoryd.CheckBrief(factoryd.BriefText{Title: face.Ask, Why: face.Why}, factoryd.BriefAsk, anyRefs{}); len(refusals) > 0 {
			t.Errorf("%s: ask %q, why %q: %v", name, face.Ask, face.Why, refusals)
		}
		if n := utf8.RuneCountInString(face.Why); n == 0 || n > 160 {
			t.Errorf("%s: the why line %q has %d runes", name, face.Why, n)
		}
		if n := len(face.Answers); n < 2 || n > 4 {
			t.Errorf("%s: %d answers %v, want 2 to 4", name, n, labels(face.Answers))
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
func actRefusal(x faced, a factoryd.Answer) string {
	_, table := factoryd.ActionByName(a.Action)
	switch {
	case a.Value != "", !table:
		return ""
	case factoryd.ChoiceKind(x.c.Kind) && a.Action != factoryd.ActClose:
		return "a human card takes one of its choices"
	}
	res, err := a.Press(x.facts, written(a), "")
	if err != nil {
		return err.Error()
	}
	return factoryd.HumanRefusal(x.facts.CaseFacts, res)
}

func labels(as []factoryd.Answer) []string {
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
func written(a factoryd.Answer) map[string]string {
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
			for _, o := range factoryd.AskOffers(x.fx.Ask.Detail) {
				stored = append(stored, o.Value)
			}
		}
		for _, a := range factoryd.SpecAnswers(x.c, x.facts) {
			switch _, table := factoryd.ActionByName(a.Action); {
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
	x := fixture(t, "case", string(factoryd.CaseBudgetFloor))
	i := slices.IndexFunc(x.face.More, func(a factoryd.Answer) bool { return a.Action == factoryd.ActConfirmAudit })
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
	two := factoryd.FindingID("secrets at acceptance/price_floor_acceptance_test.go:71") + "\n" + factoryd.FindingID("loopback endpoint at acceptance/price_floor_acceptance_test.go:64")
	for _, o := range clear.Fields[0].Options {
		if o.Value != factoryd.FindingID(o.Label) {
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
func roomCard(kind factoryd.CaseKind) factoryd.CaseFacts {
	return factoryd.CaseFacts{Kind: kind, Attempts: 3, SessionCap: 5, AgentTimeS: 42 * 60, AgentTimeCapS: 72 * 60, SessionLeastS: 300,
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
		f := roomCard(factoryd.CaseBudgetFloor)
		f.CeilingEUR = tc.ceiling
		facts := factoryd.Facts{CaseFacts: f, Card: kernel.Task{ID: "t1", Kind: "agent", IssueNumber: 5}}
		face := factoryd.FaceOf(factoryd.Case{Kind: factoryd.CaseBudgetFloor}, facts)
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
		if err != nil || res.Action != factoryd.ActExtend || res.Args["sessions"] != 1 || res.Args["money"] != true || factoryd.HumanRefusal(facts.CaseFacts, res) != "" {
			t.Errorf("%s: the press = %+v, %v, refusal %q; want a room of 1 with money the table takes", tc.name, res, err, factoryd.HumanRefusal(facts.CaseFacts, res))
		}
	}
}

// A proposal opens the room at what it proposes and names who proposes it. With no
// proposal the room opens at one session with its money unticked.
func TestRoomOpensAtTheProposal(t *testing.T) {
	f := roomCard(factoryd.CaseSessionCap)
	f.SessionCap, f.AgentTimeCapS, f.BudgetEUR, f.LeftEUR = 3, 60*60, 6, 2.4
	detail := map[string]any{"preselected": map[string]any{"action": factoryd.ActExtend, "args": map[string]any{"sessions": 3.0, "money": false}},
		"recommendation": "The flaky checkout needs three more sessions.", "recommended_by": "the factory agent"}
	facts := factoryd.Facts{CaseFacts: f, Card: kernel.Task{ID: "t1", Kind: "agent", IssueNumber: 5}, Recommend: factoryd.RecommendationOf(detail)}
	face := factoryd.FaceOf(factoryd.Case{Kind: factoryd.CaseSessionCap}, facts)
	if face.Suggested != factoryd.ActExtend || face.SuggestedBy != "the factory agent" || face.Answers[0].Label != "Give more room" {
		t.Fatalf("face suggests %q by %q, first %q; want the room by the factory agent", face.Suggested, face.SuggestedBy, face.Answers[0].Label)
	}
	room := face.Answers[0]
	if got := room.Defaults(facts); got["sessions"] != "3" || got["money"] != "" {
		t.Errorf("the room opens at %v, want 3 without money", got)
	}
	res, err := room.Press(facts, nil, "")
	if err != nil || res.Args["sessions"] != 3 || res.Args["money"] != false || factoryd.HumanRefusal(facts.CaseFacts, res) != "" {
		t.Errorf("the press = %+v, %v, refusal %q; want the proposal's room", res, err, factoryd.HumanRefusal(facts.CaseFacts, res))
	}
	facts.Recommend = factoryd.Recommendation{}
	if got := room.Defaults(facts); got["sessions"] != "1" || got["money"] != "" {
		t.Errorf("with no proposal the room opens at %v, want 1 without money", got)
	}
	if res, _ := room.Press(facts, map[string]string{"sessions": "2", "money": ""}, ""); res.Args["sessions"] != 2 || res.Args["money"] != false {
		t.Errorf("a press of 2 with the box left clear = %+v, want 2 without money", res)
	}
	if res, _ := room.Press(facts, map[string]string{"sessions": "2", "money": "yes"}, ""); res.Args["money"] != true {
		t.Errorf("a press with the box ticked = %+v, want the money", res)
	}
}

// A done or closed card offers its thread alone, and a done plan its close
// before it; a failed card keeps its brief and its colour for the retry.
func TestMoreOfLeavesADoneCardOnlyItsThread(t *testing.T) {
	actions := func(task kernel.Task) []string {
		var out []string
		for _, a := range factoryd.MoreOf(task, factoryd.Facts{}) {
			out = append(out, a.Action)
		}
		return out
	}
	card := kernel.Task{ID: "t", Kind: "agent", Track: policy.TrackDirect, Process: "spec", IssueNumber: 5}
	plan := card
	plan.Track = policy.TrackPlan
	for _, c := range []struct {
		task   kernel.Task
		status string
		want   []string
	}{
		{card, "done", []string{factoryd.AnswerThread}},
		{card, "closed", []string{factoryd.AnswerThread}},
		{plan, "done", []string{factoryd.ActClose, factoryd.AnswerThread}},
		{card, "failed", []string{factoryd.ActRetry, factoryd.ActClose, factoryd.AnswerEditBrief, factoryd.AnswerAccent, factoryd.AnswerThread}},
	} {
		c.task.Status = c.status
		if got := actions(c.task); !slices.Equal(got, c.want) {
			t.Errorf("a %s %s card offers %v, want %v", c.status, c.task.Track, got, c.want)
		}
	}
}

func TestBudgetFloorWithFindingsAsksOnce(t *testing.T) {
	f := factoryd.CaseFacts{Kind: factoryd.CaseBudgetFloor, Attempts: 3, SessionCap: 5, BudgetEUR: 4, SpentEUR: 4, LeftEUR: 0, FloorEUR: 2, CeilingEUR: 18,
		MonthLeftEUR: 40, Head: "7eaf7c73121dd332c52b95bb5b024a08b3757146", Checks: "red", FindingTexts: map[string]string{}}
	var texts []string
	for _, s := range []string{"a literal token in price_floor_test.go:88", "a literal token in price_floor_test.go:107", "secrets at price_floor_test.go:71",
		"secrets at price_floor_test.go:104", "secrets at price_floor_test.go:107", "loopback endpoint at price_floor_test.go:64",
		"loopback endpoint at price_floor_test.go:93", "test-only credential at pool_gateway_rig_test.go:41"} {
		id := factoryd.FindingID(s)
		f.Findings, f.ReviewFindings, f.FindingTexts[id] = append(f.Findings, id), append(f.ReviewFindings, id), s
		texts = append(texts, s)
	}
	c := factoryd.Case{Kind: factoryd.CaseBudgetFloor, Facts: map[string]any{}}
	face := factoryd.FaceOf(c, factoryd.Facts{CaseFacts: f, Card: kernel.Task{Kind: "agent", Objective: "Prove the three money faults end to end"}})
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
