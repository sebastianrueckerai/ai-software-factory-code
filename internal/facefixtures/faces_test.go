package facefixtures_test

import (
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/facefixtures"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestEveryKindHasAFace(t *testing.T) {
	complete := func(name string, s factoryd.FaceSpec) {
		if s.Ask == nil || s.Why == nil || s.Answers == nil {
			t.Errorf("%s: the face lacks its ask, its why line or its answers", name)
		}
	}
	for _, k := range factoryd.CaseKinds() {
		s, ok := factoryd.CaseFaces[k]
		if !ok {
			t.Errorf("case kind %s has no face", k)
			continue
		}
		complete(string(k), s)
	}
	for _, k := range factoryd.ApprovalKinds() {
		s, ok := factoryd.ApprovalFaces[k]
		if !ok {
			t.Errorf("approval kind %s has no face", k)
			continue
		}
		complete(k, s)
	}
	for _, flag := range factoryd.MonitorFlags() {
		s, ok := factoryd.FlagFaces[flag]
		if !ok {
			t.Errorf("monitor flag %s has no face", flag)
			continue
		}
		complete(flag, s)
	}
}

func TestEveryActionHasOneLabel(t *testing.T) {
	for _, name := range factoryd.HumanActions() {
		var rows []factoryd.Answer
		for _, a := range factoryd.Vocabulary {
			if a.Action == name && a.Variant == "" {
				rows = append(rows, a)
			}
		}
		if len(rows) != 1 {
			t.Errorf("action %s has %d rows without a variant in the vocabulary, want 1", name, len(rows))
		}
	}
	keys := map[string]bool{}
	for _, a := range factoryd.Vocabulary {
		if keys[a.Key()] {
			t.Errorf("%s has two rows", a.Key())
		}
		keys[a.Key()] = true
		if a.Label == "" || a.Effect == "" {
			t.Errorf("%s: label %q, effect %q: each row has both", a.Key(), a.Label, a.Effect)
		}
		for _, f := range a.Fields {
			switch {
			case f.Label == "":
				t.Errorf("%s: field %s has no label", a.Key(), f.Name)
			case f.Required && f.Hint == "":
				t.Errorf("%s: the required field %s says nothing of what to write", a.Key(), f.Name)
			case !f.Required && f.Default == nil:
				t.Errorf("%s: field %s has no default", a.Key(), f.Name)
			case f.Required && f.Default != nil:
				t.Errorf("%s: the required field %s has a default", a.Key(), f.Name)
			}
		}
	}
}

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
	face := factoryd.FaceOf(c, factoryd.Facts{CaseFacts: f, Card: factoryd.Task{Kind: "agent", Objective: "Prove the three money faults end to end"}})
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

// A card that waits on a spending limit says when it goes on by itself:
// its Not now names the reset after the stop, and it offers no raise to
// go on. A stop at 18:00 on 30 November resets on the next day and month
// alike. The face keeps the reset beside its words, which a screen shows
// in the reader's zone, and a day cap's why line its clock.
func TestACapWaitSaysWhenItGoesOnByItself(t *testing.T) {
	opened := time.Date(2026, 11, 30, 18, 0, 0, 0, time.UTC)
	turn := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for kind, when := range map[factoryd.CaseKind]string{factoryd.CaseMonthCap: "1 December at 00:00 UTC", factoryd.CaseDayCap: "1 December at 00:00 UTC",
		factoryd.CaseProjectCap: "1 December at 00:00 UTC"} {
		face := factoryd.FaceOf(factoryd.Case{Kind: kind, OpenedAt: opened}, factoryd.Facts{Card: factoryd.Task{ID: "t1", Kind: "agent", IssueNumber: 3}})
		var keys []string
		for _, a := range face.Answers {
			keys = append(keys, a.Key())
		}
		if !slices.Equal(keys, []string{factoryd.ActNote, factoryd.ActClose}) {
			t.Fatalf("%s: answers %v, want not now and end the card", kind, keys)
		}
		if want := "The card waits and goes on by itself when the limit resets on " + when + "."; face.Answers[0].Effect != want {
			t.Errorf("%s: Not now says %q, want %q", kind, face.Answers[0].Effect, want)
		}
		want := factoryd.Moments{{At: turn, Layout: factoryd.LayoutWords}}
		if kind == factoryd.CaseDayCap {
			want = factoryd.Moments{{At: turn, Layout: factoryd.LayoutClock}, {At: turn, Layout: factoryd.LayoutWords}}
		}
		if !reflect.DeepEqual(face.Moments, want) {
			t.Errorf("%s: moments %+v, want %+v", kind, face.Moments, want)
		}
		// the inbox and the card's issue read the words in UTC
		row := factoryd.FaceKeys(face)
		poke, _ := factoryd.PokeOf(factoryd.Event{Kind: factoryd.EventQuestionAsked, TaskID: "t1", IssueNumber: 3, Detail: row}, factoryd.Task{ID: "t1", IssueNumber: 3}, factoryd.Task{})
		for where, text := range map[string]string{"the inbox": poke.Content, "the issue": factoryd.IssueAsk(row)} {
			if !strings.Contains(text, face.Why) {
				t.Errorf("%s: %s reads %q, want %q", kind, where, text, face.Why)
			}
		}
	}
	day := factoryd.FaceOf(factoryd.Case{Kind: factoryd.CaseDayCap, OpenedAt: opened}, factoryd.Facts{Card: factoryd.Task{ID: "t1", Kind: "agent", IssueNumber: 3}})
	if want := "Reset today's count in the status panel to resume it sooner, or it resumes at 00:00 UTC."; day.Why != want {
		t.Errorf("the day cap's why = %q, want %q", day.Why, want)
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

// No card has one button. A human card's question with one choice is born
// with the card's "Not now" beside it, unless that is its choice, and a
// face with one answer gets "End the card" where no answer ends the card:
// "I did it" gets "Not now", "Not now" gets "End the card".
func TestAOneAnswerFaceAddsNoSecondEnd(t *testing.T) {
	card := factoryd.Task{ID: "t1", Kind: "human", IssueNumber: 7, Source: factoryd.SourceWebhook}
	face := func(value, label string) []string {
		q := factoryd.HumanQuestion{Ask: "Is the bot token rotated?", Choices: []factoryd.QuestionChoice{{Value: value, Label: label}}}
		c := factoryd.Case{Kind: factoryd.CaseHumanCard, Facts: factoryd.HumanAsk{Q: q, By: "factoryd", Asker: factoryd.SourceWebhook, Via: factoryd.ViaFactoryd}.Event(card).Detail}
		return labels(factoryd.FaceOf(c, factoryd.Facts{Card: card}).Answers)
	}
	if got, want := face(factoryd.AnswerPark, "Not now"), []string{"Not now", "End the card"}; !slices.Equal(got, want) {
		t.Errorf("a card that keeps waiting: answers %v, want %v", got, want)
	}
	if got, want := face(factoryd.AnswerDone, "I did it"), []string{"I did it", "Not now"}; !slices.Equal(got, want) {
		t.Errorf("a card that ends: answers %v, want %v", got, want)
	}
}

// The agent's own answers start a session. Where none can start, the face
// is the cap's, one decision at a time: the cap's ask and answers, the
// agent's question as one story line, whole, and none of its answers. A
// draw there leaves the question open and says so. #2091 pushed nothing,
// so no fresh card can go on from its branch.
func TestAnAgentsAnswersLeaveAFaceWhereNoSessionCanStart(t *testing.T) {
	x := fixture(t, "case", string(factoryd.CaseAgentEscalate))
	f := x.facts
	f.Recommend = factoryd.Recommendation{}
	open := factoryd.FaceOf(x.c, f)
	if !slices.ContainsFunc(open.Answers, func(a factoryd.Answer) bool { return a.Variant == "say" }) {
		t.Fatalf("the open face's answers %v hold none of the agent's", labels(open.Answers))
	}
	if !slices.ContainsFunc(open.More, func(a factoryd.Answer) bool { return a.Key() == factoryd.ActContinue }) {
		t.Errorf("More %v lacks Go on with my note", labels(open.More))
	}
	f.Attempts, f.SessionCap = 3, 3
	capped := factoryd.FaceOf(x.c, f)
	if want := "The card used all 3 sessions. How should it go on?"; capped.Ask != want {
		t.Errorf("at the session cap the ask is %q, want %q", capped.Ask, want)
	}
	if got, want := labels(capped.Answers), []string{"Give more room", "End the card", "Not now"}; !slices.Equal(got, want) {
		t.Errorf("at the session cap the answers are %v, want %v", got, want)
	}
	if want := agentWords + "The weekly bump needs network access to the upstream registries and file hosts (docker.io, quay.io, ghcr.io, gcr.io, " +
		"registry.k8s.io, deb.debian.org, snapshot.debian.org, go.dev, github.com, objects.githubusercontent.com), none of which resolve in this sandbox. " +
		"How should the new digests, sha256 sums and versions be obtained?"; capped.Story.Happened != want {
		t.Errorf("at the session cap the story's line is %q, want the agent's question whole", capped.Story.Happened)
	}
	if want := "Gives the card more sessions' worth, and the agent's question comes back to you."; capped.Answers[0].Effect != want {
		t.Errorf("the extend's effect %q, want %q", capped.Answers[0].Effect, want)
	}
}

// Nothing suggests an answer on its own: a face suggests one only where a
// rung, a writer or the kind's own rule decided it with grounds.
func TestAFaceSuggestsOnlyWhatSomeoneDecided(t *testing.T) {
	for _, kind := range []string{string(factoryd.CaseSessionCap), string(factoryd.CaseScreeningSuspect), string(factoryd.CaseHumanCard), string(factoryd.CaseMonitorFlag)} {
		if x := fixture(t, "case", kind); x.face.Suggested != "" {
			t.Errorf("%s suggests %s by %s with no one deciding it", kind, x.face.Suggested, x.face.SuggestedBy)
		}
	}
	x := fixture(t, "case", string(factoryd.CasePlanQuestion))
	f := x.facts
	f.Recommend = factoryd.Recommendation{Action: factoryd.ActSalvage, By: "the factory agent", Grounds: "the run is gone"}
	if face := factoryd.FaceOf(x.c, f); face.Suggested != "plan:The 500 newest rows" || face.SuggestedBy != "the planner" {
		t.Errorf("a recommendation that cannot happen leaves %s by %s, want the planner's", face.Suggested, face.SuggestedBy)
	}
}

// A recommendation of an action the face holds in a card's own form leads
// with that form: one "Send back to the planner", the plan's.
func TestARecommendationLeadsWithTheFacesOwnForm(t *testing.T) {
	x := fixture(t, "case", string(factoryd.CaseRollHeld))
	f := x.facts
	f.Recommend = factoryd.Recommendation{Action: factoryd.ActReplan, By: "the factory agent", Grounds: "the plan is stuck"}
	face := factoryd.FaceOf(x.c, f)
	if got := labels(face.Answers); len(got) != 4 || got[0] != "Send back to the planner" || slices.Index(got[1:], got[0]) >= 0 {
		t.Fatalf("answers %v, want the plan's replan first and once", got)
	}
	if !strings.HasPrefix(face.Answers[0].Value, factoryd.AnswerReplanOnTop+":") {
		t.Errorf("the first answer posts %q, want the plan's replan", face.Answers[0].Value)
	}
}

// A gate stop's recommendation that opens with an answer the face holds
// leads as the suggested answer, with the words after it as its grounds.
// One that names no such answer is its writer's view, a story line.
func TestAGateStopSuggestsTheAnswerItsRecommendationNames(t *testing.T) {
	x := fixture(t, "case", string(factoryd.CaseGateStop))
	if x.face.Suggested != factoryd.ActReverify || x.face.SuggestedBy != "the gate supervisor" || x.face.Grounds != "the limiter in pulse.go:88 holds the bound" ||
		x.face.Answers[0].Label != "Check the work again" || x.face.Story.View != "" {
		t.Errorf("suggested %q by %q on %q, first answer %q, view %q; want reverify by the gate supervisor on its grounds, and no view",
			x.face.Suggested, x.face.SuggestedBy, x.face.Grounds, x.face.Answers[0].Label, x.face.Story.View)
	}
	// no answer, an answer the face does not hold, and an answer's name in
	// the words alone lead no answer
	for rec, answer := range map[string]string{"look at the gateway's log first": "", "start over on a fresh card": factoryd.ActSuccessor,
		"reverify: the limiter holds the bound": ""} {
		c := x.c
		c.Facts = maps.Clone(c.Facts)
		d := factoryd.GateDecision{Diagnosis: "the review hangs", Recommendation: rec, Answer: answer}
		stop := factoryd.GateStopReason(factoryd.GateTrip{Activity: factoryd.ActivityModelReview, Attempt: 3, Bound: 20 * time.Minute}, d)
		maps.Copy(c.Facts, stop.Facts)
		c.Facts["reason"] = stop.Reason
		c.Facts[factoryd.FactAsked] = *factoryd.GateAsked(d) // rec names one, so the facts are never nil
		delete(c.Facts, "face")
		f := x.facts
		f.Case, f.Recommend = c, factoryd.Recommendation{}
		face := factoryd.FaceOf(c, f)
		if want := "The gate supervisor's view: " + rec; face.Suggested != "" || face.Story.View != want {
			t.Errorf("%q: suggested %q, view %q; want none and %q", rec, face.Suggested, face.Story.View, want)
		}
	}
}

// Each extra promise's page asks for its own claim, so three promises of
// one plan ask three things under the same why line: a claim with room
// for the plan's name names the plan, a longer one drops it, and one past
// the ask's 110 runes is cut at a word.
func TestEachExtraPromiseAsksForItsOwnClaim(t *testing.T) {
	x := fixture(t, facefixtures.GroupVariant, "plan_approval on an extra promise's page")
	for i, c := range []struct{ claim, ask string }{
		{"A steer typed while the feed reloads still shows once.",
			"Keep the extra promise “A steer typed while the feed reloads still shows once” for plan “activity feed”?"},
		{"A filter by kind keeps the rows of that kind and drops every other row.",
			"Keep the extra promise “A filter by kind keeps the rows of that kind and drops every other row”?"},
		{"When the task store never comes up, the gateway retries it for the full 3 minutes and then gives up, exiting with a non-zero status instead of retrying forever.",
			"Keep the extra promise “When the task store never comes up, the gateway retries it for the full 3 minutes…”?"},
	} {
		page := factoryd.OnHoldout(x.c, factoryd.HoldoutFact{Idx: i + 1, Claim: c.claim})
		face := factoryd.FaceOf(page, factoryd.Facts{CaseFacts: factoryd.FactsOf(page), Card: x.fx.Task})
		if face.Ask != c.ask || face.Why != "The plan's cards start only once each extra promise is kept or dropped." {
			t.Errorf("extra promise %d: ask %q, why %q; want %q", i+1, face.Ask, face.Why, c.ask)
		}
	}
}

// A held production's replans name the plan by its name and its number.
func TestTheHoldsReplansNameThePlan(t *testing.T) {
	x := fixture(t, "case", string(factoryd.CaseRollHeld))
	want := map[string]string{
		"Send back to the planner": "The planner plans plan “empty commit fires gate” (#1947) again on top of what is merged.",
		"Take the plan off main":   "Reverts the merged cards of plan “empty commit fires gate” (#1947), then the planner plans it again.",
	}
	for _, a := range x.face.Answers {
		if effect, ok := want[a.Label]; ok {
			if a.Effect != effect {
				t.Errorf("%s: effect %q, want %q", a.Label, a.Effect, effect)
			}
			delete(want, a.Label)
		}
	}
	if len(want) > 0 {
		t.Errorf("the face lacks the answers %v", want)
	}
}

// A real gate stop names its step in plain words, never the activity's
// code name.
func TestAGateStopNamesItsStepInWords(t *testing.T) {
	x := fixture(t, "case", string(factoryd.CaseGateStop))
	if want := "The review ran past its time limit. How should the card go on?"; x.face.Ask != want {
		t.Errorf("ask %q, want %q", x.face.Ask, want)
	}
}

// A budget floor's question names its problem and no cure: the money left
// does not pay the next session, with the spend limit where the room's
// money would pass it and the open findings where there are any. The
// amount stays on the face: 0.00 EUR left and 4.00 EUR spent over 2
// sessions, a session's worth of 2.00 EUR, needs 2.00 EUR, which the why
// names and the room's ticked money adds. A budget of 4.00 EUR and 2.00
// EUR more passes a limit of 4.00 EUR by 2.00 EUR.
func TestBudgetFloorNamesItsProblemAndKeepsTheAmount(t *testing.T) {
	review, audit := factoryd.FindingID("the export skips archived cards"), factoryd.FindingID("a literal token in price_floor_test.go:88")
	const lead = "The card's money left does not pay its next session"
	for _, tc := range []struct {
		name          string
		ceiling       float64
		review, audit []string
		ask           string
		limit         int64
	}{
		{"under the limit", 18, nil, nil, lead + ". How should it go on?", 0},
		{"with a finding", 18, nil, []string{audit}, lead + ", and 1 audit finding is open. How should it go on?", 0},
		{"at the limit", 4, nil, nil, lead + ", and the card is at its spend limit. How should it go on?", 200},
		{"at the limit with findings", 4, []string{review}, []string{audit},
			lead + ", the card is at its spend limit, and 2 findings are open. How should it go on?", 200},
	} {
		f := factoryd.CaseFacts{Kind: factoryd.CaseBudgetFloor, Attempts: 2, SessionCap: 3, BudgetEUR: 4, SpentEUR: 4, LeftEUR: 0, FloorEUR: 2, CeilingEUR: tc.ceiling,
			MonthLeftEUR: 40, Head: "7eaf7c73121dd332c52b95bb5b024a08b3757146", PR: 9, PROpen: true, Pushed: true, Checks: "green",
			ReviewFindings: tc.review, AuditFindings: tc.audit, Findings: slices.Concat(tc.review, tc.audit),
			PoolLeft: policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60}, CardDrawLeft: policy.Draw{Sessions: 2, AgentTime: time.Hour, EUR: 4}}
		facts := factoryd.Facts{CaseFacts: f, Card: factoryd.Task{ID: "t1", Kind: "agent", IssueNumber: 5}}
		face := factoryd.FaceOf(factoryd.Case{Kind: factoryd.CaseBudgetFloor}, facts)
		if face.Ask != tc.ask {
			t.Errorf("%s: ask %q, want %q", tc.name, face.Ask, tc.ask)
		}
		if want := "The card has 0.00 EUR left and needs 2.00 EUR more to pay its next session."; face.Why != want {
			t.Errorf("%s: why %q, want %q", tc.name, face.Why, want)
		}
		room := factoryd.RoomFor(f, 1, true)
		if a := face.Answers[0]; a.Label != "Give more room" || a.Defaults(facts)["money"] != "yes" || factoryd.Cents(room.EUR) != 200 || factoryd.Cents(room.Limit) != tc.limit {
			t.Errorf("%s: the first answer is %+v with %+v, want the room adding 2.00 EUR and raising the limit by %d cents", tc.name, a, room, tc.limit)
		}
	}
}

// A human card whose ask is no question asks whether its titled work is
// done, the whole title quoted when that passes the ask's check, else the
// card's work: no part of a title is cut away.
func TestAHumanCardAsksWhetherItsTitledWorkIsDone(t *testing.T) {
	ask := func(title string) string {
		card := factoryd.Task{ID: "t1", Kind: "human", IssueNumber: 7, Objective: factoryd.IssueObjective(title, "Make a new one in Forgejo."), Source: factoryd.SourceWebhook}
		c := factoryd.Case{Kind: factoryd.CaseHumanCard, Facts: map[string]any{"offers": []any{map[string]any{"value": factoryd.ActClose, "label": "I did it"}}}}
		return factoryd.FaceOf(c, factoryd.Facts{Card: card}).Ask
	}
	for title, want := range map[string]string{
		"Rotate the bot token before Friday":       "Is \u201cRotate the bot token before Friday\u201d done?",
		"Rotate the bot token: it expires Friday":  "Is \u201cRotate the bot token: it expires Friday\u201d done?",
		"Rotate the bot token in `secrets.yaml`":   "Is the work of this card done?",
		"Fix the doClose refusal on arm64":         "Is the work of this card done?",
		"Merge the work of branch card/2084 first": "Is the work of this card done?",
	} {
		if got := ask(title); got != want {
			t.Errorf("%q asks %q, want %q", title, got, want)
		}
	}
}

// A human card that waits for cards names each filed one by its issue and
// counts the ones not filed yet.
func TestAHumanCardNamesTheCardsItWaitsFor(t *testing.T) {
	c := factoryd.Case{Kind: factoryd.CaseHumanCard}
	card := factoryd.Task{ID: "t1", Kind: "human", IssueNumber: 7, Objective: "Rotate the bot token"}
	filed := func(n int64) factoryd.DepFact {
		return factoryd.DepFact{TaskID: fmt.Sprintf("t-%d", n), Issue: n, Status: "queued"}
	}
	unfiled := factoryd.DepFact{TaskID: "t-unfiled", Status: "queued"}
	for _, tc := range []struct {
		deps []factoryd.DepFact
		want string
	}{
		{[]factoryd.DepFact{filed(2100)}, "It waits for #2100 to be done first."},
		{[]factoryd.DepFact{filed(2100), filed(2102)}, "It waits for #2100 and #2102 to be done first."},
		{[]factoryd.DepFact{unfiled}, "It waits for another card to be done first."},
		{[]factoryd.DepFact{unfiled, unfiled}, "It waits for 2 other cards to be done first."},
		{[]factoryd.DepFact{filed(2100), unfiled}, "It waits for #2100 and another card to be done first."},
		{[]factoryd.DepFact{filed(2100), filed(2102), unfiled, unfiled}, "It waits for #2100, #2102 and 2 other cards to be done first."},
	} {
		if got := factoryd.FaceOf(c, factoryd.Facts{Card: card, CaseFacts: factoryd.CaseFacts{Dependencies: tc.deps}}).Why; got != tc.want {
			t.Errorf("waits for %v: %q, want %q", tc.deps, got, tc.want)
		}
	}
}

// Clear the audit's findings clears the findings ticked and nothing else:
// a box per finding in More that posts the finding's id, no box ticked is
// refused before anything clears, and two ticked boxes name those two
// findings alone.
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

// An agent's question the ask cannot carry shows whole on the face: its
// last sentence asks, but no story line holds the sentence before it, so
// the ask falls back, and the story quotes the question, cut nowhere.
func TestAnAgentsQuestionShowsWholeOnItsFace(t *testing.T) {
	x := fixture(t, "case", string(factoryd.CaseAgentEscalate))
	if want := "The agent asked a question it cannot answer alone. How should it go on?"; x.face.Ask != want {
		t.Errorf("ask %q, want %q", x.face.Ask, want)
	}
	want := agentWords + "The weekly bump needs network access to the upstream registries and file hosts (docker.io, quay.io, ghcr.io, gcr.io, " +
		"registry.k8s.io, deb.debian.org, snapshot.debian.org, go.dev, github.com, objects.githubusercontent.com), none of which resolve in this sandbox. " +
		"How should the new digests, sha256 sums and versions be obtained?"
	if x.face.Story.Happened != want {
		t.Errorf("the story's line %q, want %q", x.face.Story.Happened, want)
	}
}

// A suggestion is the answer a writer stored, never one matched from its
// words: a human card's recommendation that names a label in words
// preselects nothing and shows as a story line naming its writer, words
// no one signs show nowhere, and the roller's stored pick leads its card.
func TestASuggestionIsTheStoredPickAlone(t *testing.T) {
	q := factoryd.HumanQuestion{Ask: "Is the bot token rotated?", Recommendation: "Rotate it now, the old one expires Friday", Source: "the project agent",
		Choices: []factoryd.QuestionChoice{{Value: "say:Rotate it now", Label: "Rotate it now"}, {Value: "say:Wait a week", Label: "Wait a week"}}}
	card := factoryd.Task{ID: "t1", Kind: "human", IssueNumber: 7, Source: factoryd.SourceChat}
	face := func(q factoryd.HumanQuestion) factoryd.AskFace {
		detail := factoryd.HumanAsk{Q: q, By: "sebastian", Asker: "agent", Via: factoryd.ViaChat}.Event(card).Detail
		return factoryd.FaceOf(factoryd.Case{Kind: factoryd.CaseHumanCard, Facts: detail}, factoryd.Facts{Card: card, Recommend: factoryd.RecommendationOf(detail)})
	}
	if got := face(q); got.Suggested != "" || got.Grounds != "" || got.SuggestedBy != "" || got.Story.View != "The project agent's view: Rotate it now, the old one expires Friday" {
		t.Errorf("words alone suggest %q, by %q on %q, view %q; want no suggestion and the words as the writer's view", got.Suggested, got.SuggestedBy, got.Grounds, got.Story.View)
	}
	detail := factoryd.HumanAsk{Q: q, By: "sebastian", Asker: "agent", Via: factoryd.ViaChat}.Event(card).Detail
	delete(detail, "recommended_by")
	if got := factoryd.FaceOf(factoryd.Case{Kind: factoryd.CaseHumanCard, Facts: detail}, factoryd.Facts{Card: card, Recommend: factoryd.RecommendationOf(detail)}); got.Story.View != "" || got.Grounds != "" {
		t.Errorf("words no one signs show as %q, %q", got.Story.View, got.Grounds)
	}
	q.Recommended = "say:Wait a week"
	if got := face(q); got.Suggested != "choice:say:Wait a week" || got.Answers[0].Label != "Wait a week" || got.Grounds != q.Recommendation {
		t.Errorf("the stored pick suggests %q first among %v on %q; want Wait a week", got.Suggested, labels(got.Answers), got.Grounds)
	}
	q.Recommended = "say:Rotate it later"
	if got := face(q); got.Suggested != "" {
		t.Errorf("a pick that is none of the choices suggests %q", got.Suggested)
	}
	if x := fixture(t, "source", factoryd.SourceRollFailed+"/"+facefixtures.Columns[0].Name); x.face.Suggested != "choice:"+factoryd.AnswerRetryRoll || x.face.SuggestedBy != "the roller" {
		t.Errorf("the roll card suggests %q by %q, want the roll again by the roller", x.face.Suggested, x.face.SuggestedBy)
	}
}

// At every cap that keeps a session off, the agent's question is the cap's
// face: the cap's ask and answers, the question whole as one story line, no
// answer of the agent's, and every answer one Act takes. #2091 pushed
// nothing, so no fresh card goes on from it; its budget leaves room under
// its ceiling, so a fund needs no raise. A limit that resets by itself
// says the question comes back when it does.
func TestAnAgentsQuestionAtEveryCapIsTheCapsFace(t *testing.T) {
	x := fixture(t, "case", string(factoryd.CaseAgentEscalate))
	question := agentWords + "The weekly bump needs network access to the upstream registries and file hosts (docker.io, quay.io, ghcr.io, gcr.io, " +
		"registry.k8s.io, deb.debian.org, snapshot.debian.org, go.dev, github.com, objects.githubusercontent.com), none of which resolve in this sandbox. " +
		"How should the new digests, sha256 sums and versions be obtained?"
	capWait := func(decision string) func(*factoryd.CaseFacts) {
		return func(f *factoryd.CaseFacts) {
			f.CapWait, _, _ = strings.Cut(factoryd.CapWaitReason(decision, "the gateway refused the spend", "state", time.Now().Add(time.Hour)), "\n")
			f.CapDecision = decision
		}
	}
	wait := []string{"Not now", "End the card"}
	for _, tc := range []struct {
		cap     string
		over    func(*factoryd.CaseFacts)
		ask     string
		answers []string
		why     string // a cap's, "" for another stop's
	}{
		{"day cap", capWait(policy.RefusedDayCap), "The factory's spending limit for today is reached. Wait for it to reset, or end the card?", wait,
			"Reset today's count in the status panel to have the agent's question back sooner, or it comes back at 00:00 UTC."},
		{"month cap", capWait(policy.RefusedMonthCap), "The factory's spending limit for this month is reached. Wait for it to reset, or end the card?", wait,
			"Reset the month's count in the status panel to have the agent's question back sooner, or it comes back when the month turns."},
		{"project cap", capWait(policy.RefusedProjectCap), "This project's spending limit for the month is reached. Wait for it to reset, or end the card?", wait,
			"Reset the project's month count in the status panel to have the agent's question back sooner, or it comes back when the month turns."},
		{"budget floor", func(f *factoryd.CaseFacts) { f.LeftEUR = 0.1 }, "The card's money left does not pay its next session. How should it go on?",
			[]string{"Give more room", "End the card", "Not now"}, ""},
		{"session cap", func(f *factoryd.CaseFacts) { f.Attempts = f.SessionCap }, "The card used all 3 sessions. How should it go on?",
			[]string{"Give more room", "End the card", "Not now"}, ""},
		{"agent time cap", func(f *factoryd.CaseFacts) { f.AgentTimeS = f.AgentTimeCapS }, "The card used its agent time of 2 hours. How should it go on?",
			[]string{"Give more room", "End the card", "Not now"}, ""},
	} {
		y := x
		tc.over(&y.facts.CaseFacts)
		y.facts.Recommend = factoryd.Recommendation{}
		face := factoryd.FaceOf(y.c, y.facts)
		if face.Ask != tc.ask || !slices.Equal(labels(face.Answers), tc.answers) || face.Story.Happened != question {
			t.Errorf("%s: %q with %v and the story line %q; want %q with %v and the question whole", tc.cap, face.Ask, labels(face.Answers), face.Story.Happened, tc.ask, tc.answers)
		}
		for _, a := range slices.Concat(face.Answers, face.Over, face.More) {
			if a.Variant == "say" {
				t.Errorf("%s: the agent's answer %q shows at the cap", tc.cap, a.Label)
			}
			if why := actRefusal(y, a); why != "" {
				t.Errorf("%s: the face offers %q, which Act refuses: %s", tc.cap, a.Label, why)
			}
		}
		if tc.why != "" && (!strings.HasPrefix(face.Answers[0].Effect, "The card waits, and the agent's question comes back to you when the limit resets on ") ||
			face.Why != tc.why) {
			t.Errorf("%s: Not now says %q and the why %q; want the question back at the reset and the why %q", tc.cap, face.Answers[0].Effect, face.Why, tc.why)
		}
	}
}

// A rung's recommendation leads, and the agent's own words still show as
// its view: one suggestion, and no writer's words lost.
func TestTheAgentsViewShowsBesideARungsRecommendation(t *testing.T) {
	c := factoryd.Case{Kind: factoryd.CaseAgentEscalate, Facts: map[string]any{"reason": factoryd.AgentAsks + "Which store keeps the snapshots?",
		factoryd.FactAsked: factoryd.AskFacts{Question: "Which store keeps the snapshots?", Why: "two fit", Recommendation: "SQLite, one file is enough"},
		"choices":          []any{"Postgres", "SQLite"}}}
	f := factoryd.Facts{CaseFacts: factoryd.CaseFacts{Kind: factoryd.CaseAgentEscalate, Attempts: 1, SessionCap: 3, AgentTimeS: 600, AgentTimeCapS: 7200, SessionLeastS: 300,
		BudgetEUR: 2, LeftEUR: 1.5, FloorEUR: 0.3, CeilingEUR: 18}, Card: factoryd.Task{ID: "t1", Kind: "agent", IssueNumber: 4},
		Recommend: factoryd.Recommendation{Action: factoryd.ActClose, By: "the factory agent", Grounds: "the work is on main"}}
	face := factoryd.FaceOf(c, f)
	if face.Suggested != factoryd.ActClose || face.Story.View != "The agent's view: SQLite, one file is enough" {
		t.Errorf("suggested %q, view %q; want the rung's close and the agent's view", face.Suggested, face.Story.View)
	}
}

// An information request's "Not now" names the day its wait ends: 14 days
// after the request, the issue closes as not reproducible.
func TestARequestsNotNowNamesTheDayItsWaitEnds(t *testing.T) {
	x := fixture(t, "case", string(factoryd.CaseAgentRequestInfo))
	face := factoryd.FaceOf(x.c, x.facts)
	i := slices.IndexFunc(face.Answers, func(a factoryd.Answer) bool { return a.Action == factoryd.ActNote })
	want := "The card keeps waiting for the author's answer until " + x.c.OpenedAt.Add(14*24*time.Hour).UTC().Format("2 January at 15:04 UTC") +
		", then its issue closes as not reproducible."
	if i < 0 || face.Answers[i].Effect != want {
		t.Errorf("answers %+v, want Not now with %q", face.Answers, want)
	}
}

// A pull request factoryd opened has no agent to send it back to: its merge
// face offers the merge and the close, on red checks the re-run and the
// close. An agent's pull request also goes back to its agent, and on red
// checks only goes back or closes: its agent fixes the checks. The question
// asks what the answers do.
func TestAFactoryPullRequestsMergeFaceClosesIt(t *testing.T) {
	for _, tc := range []struct {
		factory bool
		checks  string
		ask     string
		want    []string
	}{
		{true, "green", "Merge this card's pull request?", []string{"Merge it", "Reject and close it"}},
		{true, "red", "The checks of this card's pull request are red. Run them again, or close it?", []string{"Run the failed checks again", "Reject and close it"}},
		{false, "green", "Merge this card's pull request?", []string{"Merge it", "Send it back", "Reject and close it"}},
		{false, "red", "The checks of this card's pull request are red. Send it back to its agent?", []string{"Send it back", "Reject and close it"}},
	} {
		c := factoryd.Case{Kind: factoryd.CaseMergeApproval, Facts: map[string]any{"approval": 4, "pr": 31, "head": "def456", "pr_open": true,
			"checks": tc.checks, "factory": tc.factory}}
		face := factoryd.FaceOf(c, factoryd.Facts{CaseFacts: factoryd.FactsOf(c), Card: factoryd.Task{ID: "t1", Kind: "agent", IssueNumber: 4, PRNumber: 31}})
		if got := labels(face.Answers); face.Ask != tc.ask || !slices.Equal(got, tc.want) {
			t.Errorf("factory %v, checks %s: %q %v, want %q %v", tc.factory, tc.checks, face.Ask, got, tc.ask, tc.want)
		}
	}
}

// A face shows only grounds that pass the one check every writer of
// grounds meets at its door (GroundsFaults: the names of the factory's
// own machinery). Grounds filed before the check that fail it
// leave the face, live and stored alike, and the pick they came with
// still leads under its writer. Plain words stay: a case in English, a
// file's path and a commit's hash.
func TestAFaceShowsOnlyGroundsThatNameNoMachinery(t *testing.T) {
	c := factoryd.Case{ID: 3, TaskID: "t1", Kind: factoryd.CaseGateStop, Status: factoryd.CaseAtHuman, Facts: map[string]any{"gate": "review"}}
	card := factoryd.Task{ID: "t1", Kind: "agent", Status: "waiting-human", IssueNumber: 4}
	for grounds, want := range map[string]string{
		"The deciding rung (factory-chat) chose successor.":                  "",
		"Card t-e758758121d7 merged the fix.":                                "",
		"The gate_stop is the review's.":                                     "",
		"The case already holds the answer.":                                 "The case already holds the answer.",
		"The head 4d03448ea6d0 is red.":                                      "The head 4d03448ea6d0 is red.",
		"The findings at acceptance/price_floor_acceptance_test.go:71 hold.": "The findings at acceptance/price_floor_acceptance_test.go:71 hold.",
	} {
		rec := factoryd.Recommendation{Action: factoryd.ActClose, By: "the factory agent", Grounds: grounds}
		live := factoryd.FaceOf(c, factoryd.Facts{CaseFacts: factoryd.FactsOf(c), Card: card, Recommend: rec})
		stored := factoryd.CaseFace(c, card, factoryd.CaseAsk{Detail: map[string]any{"story": map[string]any{}, "offers": []any{},
			"preselected": map[string]any{"action": factoryd.ActClose}, "recommended_by": "the factory agent", "recommendation": grounds}})
		if live.Suggested != factoryd.ActClose || live.SuggestedBy != "the factory agent" || live.Grounds != want ||
			stored.Preselected != factoryd.ActClose || stored.Recommendation != want {
			t.Errorf("%q: live %q by %q with %q, stored %q with %q; want the close by the factory agent with %q", grounds, live.Suggested, live.SuggestedBy, live.Grounds,
				stored.Preselected, stored.Recommendation, want)
		}
		if faults := factoryd.GroundsFaults(grounds); (len(faults) == 0) != (want != "") {
			t.Errorf("GroundsFaults(%q) = %q", grounds, faults)
		}
	}
	if got, want := factoryd.GroundsFaults("The deciding rung (factory-chat) chose successor."), []string{
		`The text holds "factory-chat", a name of the factory's own machinery. Say what it means for the reader.`,
	}; !slices.Equal(got, want) {
		t.Errorf("the faults of a rung's name = %q, want %q", got, want)
	}
}

// A resource request's why line is the kind's own, and the purpose the
// agent wrote stands whole as the story's reason, whatever its words: a
// verb's, a thing's, or a sentence that no why line could hold.
func TestAResourceRequestsWhyIsTheKindsOwnAndItsPurposeWhole(t *testing.T) {
	for purpose, reason := range map[string]string{
		"load-test the feed cache": "The agent's reason: Load-test the feed cache.",
		"a load test of the event stream, for an hour, at 200 followers; the plan's envelope names 200, and the fixed versions were bumped last night": "The agent's reason: A load test of the event stream, for an hour, at 200 followers; the plan's envelope names 200, and the fixed versions were bumped last night.",
		"": "",
	} {
		c := factoryd.Case{TaskID: "t1", Facts: map[string]any{"approval": 3, "approval_kind": factoryd.ApprovalResource, "server_type": "cx33",
			"lease_minutes": 300, "reservation_eur": 0.072, "purpose": purpose}}
		face := factoryd.FaceOf(c, factoryd.Facts{CaseFacts: factoryd.FactsOf(c), Card: factoryd.Task{ID: "t1", Kind: "agent"}})
		if face.Why != "The card needs a server it may not rent without a human." || face.Story.Reason != reason {
			t.Errorf("purpose %q: why %q, reason %q; want the kind's why line and the purpose whole", purpose, face.Why, face.Story.Reason)
		}
	}
}

// A held plan's face follows what its close drops: with promises the last
// run on main did not meet, it asks to drop them, with a reason; where the
// run met some, it says the close drops only the others; where it met
// every open one, it asks a plain close, which takes no reason.
func TestAHeldPlansFaceFollowsWhatItsCloseDrops(t *testing.T) {
	face := func(met ...string) factoryd.AskFace {
		c := factoryd.Case{Kind: factoryd.CasePlanHeld, Status: factoryd.CaseAtHuman, Facts: map[string]any{
			"open": []string{"c1", "c2"}, "promises": []string{"A link is stored", "The pages read well"}, "met_on_main": met}}
		return factoryd.FaceOf(c, factoryd.Facts{Case: c})
	}
	labels := func(f factoryd.AskFace) (out []string) {
		for _, a := range f.Answers {
			required := ""
			if slices.ContainsFunc(a.Fields, func(x factoryd.Field) bool { return x.Required }) {
				required = " (a reason)"
			}
			out = append(out, a.Label+required)
		}
		return out
	}
	for _, tc := range []struct {
		met       []string
		ask, left string
		answers   []string
	}{
		{nil, "Close this plan and drop its 2 open promises?", "", []string{"Drop them and close (a reason)", "Keep the plan open"}},
		{[]string{"c1"}, "Close this plan and drop its 2 open promises?",
			"The last run of the plan's tests on main met 1 of them, so closing drops only the other 1.", []string{"Drop them and close (a reason)", "Keep the plan open"}},
		{[]string{"c1", "c2"}, "Close this plan now?",
			"The last run of the plan's tests on main met all of them, so closing drops none.", []string{"Close the plan now", "Keep the plan open"}},
	} {
		f := face(tc.met...)
		if f.Ask != tc.ask || f.Story.Left != tc.left || !slices.Equal(labels(f), tc.answers) {
			t.Errorf("met on main %v: the face asks %q, left %q, answers %q; want %q, %q, %q", tc.met, f.Ask, f.Story.Left, labels(f), tc.ask, tc.left, tc.answers)
		}
	}
}

// The retry of a card a provider freeze holds ends the freeze, and its
// answer says so; with a failed dependency open to a retry it files that
// card again, as on a card no freeze holds.
func TestARetryOnAFrozenCardReadsRetryNow(t *testing.T) {
	failed := factoryd.DepFact{TaskID: "t-a", Issue: 9, Status: "failed"}
	for _, tc := range []struct {
		name  string
		facts factoryd.CaseFacts
		label string
	}{
		{"a frozen card", factoryd.CaseFacts{FreezeCard: "t-fz"}, "Retry now"},
		{"a frozen card with a failed dependency", factoryd.CaseFacts{FreezeCard: "t-fz", Dependencies: []factoryd.DepFact{failed}}, "Try the failed card again"},
		{"no freeze", factoryd.CaseFacts{Dependencies: []factoryd.DepFact{failed}}, "Try the failed card again"},
	} {
		if a, ok := factoryd.AnswerFor(factoryd.ActRetry, factoryd.Facts{CaseFacts: tc.facts}); !ok || a.Label != tc.label {
			t.Errorf("%s: the retry reads %q (%v), want %q", tc.name, a.Label, ok, tc.label)
		}
	}
}

// A cap's why line is C47's: the count a human resets in the status panel
// to resume the card sooner, then the turn of the cap's UTC period, in one
// sentence within the contract's 160 runes.
func TestACapsWhyNamesTheResetAndTheTurn(t *testing.T) {
	for name, c := range map[string]struct {
		f    factoryd.Facts
		want string
	}{
		"day": {factoryd.Facts{CaseFacts: factoryd.CaseFacts{Kind: factoryd.CaseDayCap}},
			"Reset today's count in the status panel to resume it sooner, or it resumes at 00:00 UTC."},
		"month": {factoryd.Facts{CaseFacts: factoryd.CaseFacts{Kind: factoryd.CaseMonthCap}},
			"Reset the month's count in the status panel to resume it sooner, or it resumes when the month turns."},
		"project": {factoryd.Facts{CaseFacts: factoryd.CaseFacts{Kind: factoryd.CaseProjectCap, CapWait: "the month cap budget.month_eur in projects/demo-app.yaml is spent"}},
			"Reset the project's month count in the status panel to resume it sooner, or it resumes when the month turns."},
	} {
		c.f.Case = factoryd.Case{Kind: c.f.Kind}
		got := factoryd.FaceOf(c.f.Case, c.f).Why
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// pairAsk matches an ask whose question names two ways out.
var pairAsk = regexp.MustCompile(`, or [^.?]*\?$`)

// yesAndItsRefusals are the asks that yes or no answers on a face of more
// than two answers: each answer past the yes is a way to say no.
var yesAndItsRefusals = regexp.MustCompile(`^(Merge (this card's pull request|“.+”)|Is this promise (of the plan met|met by “.+”))\?$`)

// yesNoAsk says whether ask ends in a question that yes or no answers: one
// that opens with no question word and names no pair.
func yesNoAsk(ask string) bool {
	if !strings.HasSuffix(ask, "?") || pairAsk.MatchString(ask) {
		return false
	}
	question := ask[strings.LastIndex(ask, ". ")+1:]
	first, _, _ := strings.Cut(strings.TrimSpace(question), " ")
	return !slices.Contains([]string{"How", "What", "Which", "Who", "Where", "When", "Why"}, first)
}

// An ask whose face holds more answers than two names no pair of them: it
// keeps its facts and asks how the card goes on, so a pick may be any
// answer the face holds.
func TestTheAsksWithManyAnswersNameNoPair(t *testing.T) {
	pairs, yesNos := 0, 0
	for _, x := range facedFixtures(t) {
		pair, yesNo := pairAsk.MatchString(x.face.Ask), yesNoAsk(x.face.Ask)
		if pair {
			pairs++
		}
		if yesNo {
			yesNos++
		}
		ways := labels(x.face.Answers)
		ways = slices.DeleteFunc(ways, func(l string) bool { return l == "Not now" })
		if len(ways) <= 2 {
			continue
		}
		if pair {
			t.Errorf("%s/%s: the ask %q names a pair, and the face holds %v", x.fx.Group, x.fx.Kind, x.face.Ask, ways)
		}
		if yesNo && !yesAndItsRefusals.MatchString(x.face.Ask) {
			t.Errorf("%s/%s: the ask %q takes yes or no, and the face holds %v", x.fx.Group, x.fx.Kind, x.face.Ask, ways)
		}
	}
	if pairs == 0 || yesNos == 0 {
		t.Errorf("%d fixture asks name a pair and %d take yes or no, so a check reads nothing", pairs, yesNos)
	}
	for ask, f := range map[string]factoryd.Facts{
		"The checks ran past their time limit. How should the card go on?":       {CaseFacts: factoryd.CaseFacts{Kind: factoryd.CaseGateStop, Gate: factoryd.ActivityWaitChecks}},
		"No runner started the checks. How should the card go on?":               {CaseFacts: factoryd.CaseFacts{Kind: factoryd.CaseGateStop, Gate: factoryd.ActivityWaitChecks, NoRunner: true}},
		"The card used all 3 sessions. How should it go on?":                     {CaseFacts: factoryd.CaseFacts{Kind: factoryd.CaseSessionCap, SessionCap: 3}},
		"The review keeps raising the same findings. How should the card go on?": {CaseFacts: factoryd.CaseFacts{Kind: factoryd.CaseFindingsRepeated}},
	} {
		f.Case = factoryd.Case{Kind: f.Kind}
		if got := factoryd.FaceOf(f.Case, f).Ask; got != ask {
			t.Errorf("%s: the ask %q, want %q", f.Kind, got, ask)
		}
	}
	for kind, ask := range map[factoryd.CaseKind]string{
		factoryd.CaseCheckinHuman:     "The session's check found a question only you can settle. How should the card go on?",
		factoryd.CasePodNeverStarted:  "No machine could start the card's session. How should the card go on?",
		factoryd.CaseProviderRefused:  "The model provider refused the card's last starts. How should the card go on?",
		factoryd.CaseNoAnswer:         "The model gave no answer to the card's last starts. How should the card go on?",
		factoryd.CaseContentFilter:    "The provider's content filter refused the session. How should the card go on?",
		factoryd.CaseOther:            "The card stopped on a problem it cannot fix by itself. How should it go on?",
		factoryd.CaseDependencyFailed: "A card this one waits for failed. How should this card go on?",
		factoryd.CaseDependencyClosed: "A card this one waits for was closed. How should this card go on?",
		factoryd.CaseRollHeld:         "Deploys of code to production wait for an open plan. How should they go on?",
		factoryd.CasePolicyClass:      "The change touches files only a human may approve. How should the card go on?",
	} {
		if got := fixture(t, "case", string(kind)).face.Ask; got != ask {
			t.Errorf("%s: the ask %q, want %q", kind, got, ask)
		}
	}
	if got, ask := fixture(t, "source", factoryd.SourceChainStall+"/needs-you").face.Ask, "The deploy chain of sf/code stalled. How should it go on?"; got != ask {
		t.Errorf("the chain's stall: the ask %q, want %q", got, ask)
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

// The money stop answers with room: 0.70 - 0.30 = 0.40 EUR left for a
// session under a 0.50 EUR opening, so a room of 1 adds 1.20 - 0.40 = 0.80
// EUR, its money ticked; 4.30 + 0.80 = 5.10 EUR stays under the 8.00 EUR
// limit. Under a limit of 4.30 EUR the ask names the limit, and the same
// answer raises it. No answer adds money or raises the limit alone.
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
		facts := factoryd.Facts{CaseFacts: f, Card: factoryd.Task{ID: "t1", Kind: "agent", IssueNumber: 5}}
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

// A proposal opens the room at what it proposes and names who proposes
// it: the factory agent's 3 sessions' worth without money at the session
// cap, where 0 starts are left, so the press adds 3 starts and 3 x 14 - 18
// = 24 minutes. With no proposal the room opens at 1, its money unticked,
// as 1.20 EUR of the 2.10 EUR left pays for it.
func TestRoomOpensAtTheProposal(t *testing.T) {
	f := roomCard(factoryd.CaseSessionCap)
	f.SessionCap, f.AgentTimeCapS, f.BudgetEUR, f.LeftEUR = 3, 60*60, 6, 2.4
	detail := map[string]any{"preselected": map[string]any{"action": factoryd.ActExtend, "args": map[string]any{"sessions": 3.0, "money": false}},
		"recommendation": "The flaky checkout needs three more sessions.", "recommended_by": "the factory agent"}
	facts := factoryd.Facts{CaseFacts: f, Card: factoryd.Task{ID: "t1", Kind: "agent", IssueNumber: 5}, Recommend: factoryd.RecommendationOf(detail)}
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
	actions := func(task factoryd.Task) []string {
		var out []string
		for _, a := range factoryd.MoreOf(task, factoryd.Facts{}) {
			out = append(out, a.Action)
		}
		return out
	}
	card := factoryd.Task{ID: "t", Kind: "agent", Track: policy.TrackDirect, Process: "spec", IssueNumber: 5}
	plan := card
	plan.Track = policy.TrackPlan
	for _, c := range []struct {
		task   factoryd.Task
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

// A card that has started, running or queued to resume, gets the hold's
// started lines; a card that has not started keeps its own.
func TestMoreOfPicksTheHoldsVariantByWhetherTheCardStarted(t *testing.T) {
	then := time.Now().Add(-time.Hour)
	hold := &factoryd.CardHold{Reason: "wait", By: "sebastian"}
	effects := func(task factoryd.Task) map[string]string {
		out := map[string]string{}
		for _, a := range factoryd.MoreOf(task, factoryd.Facts{}) {
			out[a.Action] = a.Effect
		}
		return out
	}
	base := factoryd.Task{ID: "t", Kind: "agent", Track: policy.TrackDirect, Process: "spec", IssueNumber: 5}
	const (
		holdStarted    = "The session stops now and keeps its work. The card waits in Queued until you release it, or until the card you name is merged or done."
		releaseStarted = "The card goes on from its saved work, ahead of the cards that have not started."
	)
	running, resumed, fresh := base, base, base
	running.Status = "running"
	resumed.Status, resumed.ResumedAt, resumed.AdmittedAt, resumed.Hold = "queued", &then, &then, hold
	fresh.Status, fresh.Hold = "queued", hold
	if got := effects(running)[factoryd.AnswerHold]; got != holdStarted {
		t.Errorf("a running card's hold says %q, want %q", got, holdStarted)
	}
	if got := effects(resumed)[factoryd.AnswerRelease]; got != releaseStarted {
		t.Errorf("a held parked card's release says %q, want %q", got, releaseStarted)
	}
	if got, want := effects(fresh)[factoryd.AnswerRelease], "The card takes its turn to start again."; got != want {
		t.Errorf("a held card that has not started: release says %q, want %q", got, want)
	}
	// a card held while it ran keeps its hold through review and a wait on
	// a human, the poster or an image, and goes on from its saved work
	for _, status := range []string{"running", "in-review", "closing", "waiting-human", "waiting-poster", "waiting-image"} {
		ran := base
		ran.Status, ran.Hold = status, hold
		if got := effects(ran)[factoryd.AnswerRelease]; got != releaseStarted {
			t.Errorf("a held card %s: release says %q, want %q", status, got, releaseStarted)
		}
	}
	waiting := base
	waiting.Status, waiting.Hold = "waiting-deps", hold
	if got, want := effects(waiting)[factoryd.AnswerRelease], "The card takes its turn to start again."; got != want {
		t.Errorf("a held card waiting on its dependencies: release says %q, want %q", got, want)
	}
	fresh.Hold = nil
	if got, want := effects(fresh)[factoryd.AnswerHold], "The card does not start until you release it, or until the card you name is merged or done."; got != want {
		t.Errorf("a card that has not started: hold says %q, want %q", got, want)
	}
}

func TestDeathLinesReadPlainly(t *testing.T) {
	at := time.Date(2026, 11, 23, 14, 2, 0, 0, time.UTC)
	var records []factoryd.DeathRecord
	for _, rule := range []factoryd.DeathRule{factoryd.RuleGuardKill, factoryd.RuleNodeOOM, factoryd.RuleNodePressure, factoryd.RuleNodeRebooted,
		factoryd.RuleNodeNotReady, factoryd.RuleGoneAfterRestart, factoryd.RuleDeleted} {
		records = append(records, factoryd.DeathRecord{Class: factoryd.DeathPlatform, Rule: rule, At: at, Node: "sf-2", Resource: "memory"})
	}
	for _, reason := range []string{"PreemptionByScheduler", "DeletionByTaintManager", "EvictionByEvictionAPI", "DeletionByPodGC", "TerminationByKubelet", "SomeNewReason"} {
		records = append(records, factoryd.DeathRecord{Class: factoryd.DeathPlatform, Rule: factoryd.RuleDisruption, At: at, Condition: reason})
	}
	for _, r := range records {
		for _, l := range factoryd.GateLines(r, "abc1234def", true) {
			if faults := facefixtures.TextFaults(l); len(faults) > 0 {
				t.Errorf("%q: %v", l, faults)
			}
		}
		if faults := facefixtures.HumanFaults(r.Short()); len(faults) > 0 {
			t.Errorf("%q: %v", r.Short(), faults)
		}
	}
	if ask := factoryd.PlatformEndedReason(records[:3]).Reason; len(facefixtures.HumanFaults(ask)) > 0 {
		t.Errorf("%q: %v", ask, facefixtures.HumanFaults(ask))
	}
}
