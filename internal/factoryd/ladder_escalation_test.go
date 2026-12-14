package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fakeSessions struct {
	err   error
	calls []string
	asks  []AgentAsk
}

func (f *fakeSessions) AdmitAsk(context.Context, Task, AgentAsk) ([]string, error) { return nil, nil }

func (f *fakeSessions) EscalateSession(_ context.Context, taskID string, a AgentAsk) error {
	f.calls = append(f.calls, strings.Join([]string{taskID, a.Kind, a.Question, a.Reason, a.Recommendation, a.Tried, a.Needs}, "|"))
	f.asks = append(f.asks, a)
	return f.err
}

// licenseAsk is an agent's escalate with its choices.
var licenseAsk = AgentAsk{Kind: AskEscalation, Question: "Which license applies?", Reason: "the issue names none", Recommendation: "MIT, as the other repositories",
	Choices: []string{"MIT", "Apache-2.0", "GPL-3.0"}}

// An escalation counts as delivered only once the session took it: one the
// session never reads before it ends is refused, never accepted and lost.
func TestEscalateSessionNeedsTheSessionToTakeIt(t *testing.T) {
	runner := assemble(&runnerBase{})
	esc, unregister := runner.liveSession("t1", sessionWorker{})
	go func() {
		time.Sleep(50 * time.Millisecond)
		unregister()
	}()
	if err := runner.EscalateSession(t.Context(), "t1", licenseAsk); !errors.Is(err, ErrNoLiveSession) {
		t.Fatalf("escalation to a session that ended without reading = %v, want ErrNoLiveSession", err)
	}
	select {
	case e := <-esc:
		t.Fatalf("escalation %+v left behind", e)
	default:
	}

	esc, unregister = runner.liveSession("t1", sessionWorker{})
	defer unregister()
	took := make(chan AgentAsk, 1)
	go func() { took <- <-esc }()
	if err := runner.EscalateSession(t.Context(), "t1", licenseAsk); err != nil {
		t.Fatalf("escalation to a reading session = %v", err)
	}
	if e := <-took; !reflect.DeepEqual(e, licenseAsk) {
		t.Fatalf("took %+v", e)
	}
}

// The check-in may close a card only where the run handles the close, the
// card is outside a plan, and the session starts from the card's base.
func TestCloseOfferedOnlyOutsideAPlanFromTheBase(t *testing.T) {
	for name, tc := range map[string]struct {
		s    sessionSpec
		want bool
	}{
		"from the base":      {sessionSpec{close: true, startRef: "b0", base: "b0"}, true},
		"a run from before":  {sessionSpec{startRef: "b0", base: "b0"}, false},
		"a plan's card":      {sessionSpec{close: true, cardRole: RoleFeature, startRef: "b0", base: "b0"}, false},
		"a branch with work": {sessionSpec{close: true, startRef: "c1", base: "b0"}, false},
	} {
		if got := closeOffered(tc.s); got != tc.want {
			t.Errorf("%s: closeOffered = %v, want %v", name, got, tc.want)
		}
	}
}

// An agent's recommendation names none of the factory's machinery where
// the escalate tool files it: a name refuses the ask and is named.
func TestAnEscalationsRecommendationNamesNoMachinery(t *testing.T) {
	a := AgentAsk{Kind: AskEscalation, Question: "Which store keeps the snapshots?", Reason: "Both stores fit.", Recommendation: "Keep them in S3, as factory-chat found."}
	if err := a.validate(); err == nil || !strings.Contains(err.Error(), `recommendation: The text holds "factory-chat", a name of the factory's own machinery. Say what it means for the reader.`) {
		t.Errorf("a recommendation with a decider's name = %v, want the fault named", err)
	}
	a.Recommendation = "Keep them in S3."
	if err := a.validate(); err != nil {
		t.Errorf("a plain recommendation = %v", err)
	}
}

// An escalation's facts stay typed from the call to the card's face. The case keeps
// the question, the why, the recommendation and the picked choice as fields, and no
// line of prose carries them.
func TestAnEscalationsFactsStayTypedToTheFace(t *testing.T) {
	card := Task{ID: "t1", Kind: "agent", Status: "waiting-human", Repository: "sf/repo", IssueNumber: 4, Track: "direct"}
	ask := AgentAsk{Kind: AskEscalation, Question: "Which license does the new package take?",
		Reason:         "The issue names no license, and the package cannot ship without one.",
		Recommendation: "Apache-2.0, as every other package of the repository uses it.",
		Choices:        []string{"MIT", "Apache-2.0"}, Choice: 2}
	in := TripInput{TaskID: "t1", Reason: ask.reason() + "\n\nDetector: agent_escalation (the agent escalated)\nProgress: none", Choices: ask.Choices, Kind: CaseAgentEscalate,
		Asked: ask.facts()}
	room := CaseFacts{Attempts: 1, SessionCap: 3, AgentTimeS: 600, AgentTimeCapS: 7200, SessionLeastS: 300, BudgetEUR: 2, LeftEUR: 1.5, FloorEUR: 0.3}
	c, err := TripCase(card, room, in, func(s string) string { return s })
	if err != nil || c.Kind != CaseAgentEscalate {
		t.Fatalf("case %s, %v; want %s", c.Kind, err, CaseAgentEscalate)
	}
	c = roundTripCase(t, c)
	got, ok := askedOf(c)
	if want := (AskFacts{Question: ask.Question, Why: ask.Reason, Recommendation: ask.Recommendation, Choice: 2}); !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("the case's facts %+v (%v), want %+v", got, ok, want)
	}
	if c.StateKey != caseStateKey(CaseAgentEscalate, ask.Question, "") {
		t.Errorf("state key %q, want the typed question's", c.StateKey)
	}
	face := FaceOf(c, Facts{CaseFacts: FactsOf(c), Card: card, Case: c})
	if face.Ask != ask.Question || face.Why != "The agent stopped because it needs a decision only a human can make." || face.Story.Reason != "The agent's reason: "+ask.Reason {
		t.Errorf("ask %q, why %q, reason %q; want the agent's question as typed, the kind's why line and the reason whole", face.Ask, face.Why, face.Story.Reason)
	}
	if face.Suggested != "say:Apache-2.0" || face.SuggestedBy != "the agent" || face.Grounds != ask.Recommendation {
		t.Errorf("suggested %q by %q on %q; want Apache-2.0 by the agent on its recommendation", face.Suggested, face.SuggestedBy, face.Grounds)
	}
	if q := caseQuestion(c); q != ask.Question {
		t.Errorf("the case's question %q, want %q", q, ask.Question)
	}
}

// A case stored before the typed facts shows its stored stop as it stands:
// its question line whole in the story, the kind's own ask and why, and no
// suggestion, for no code reads a pick or a why out of its prose.
func TestAnEscalationStoredBeforeItsFactsShowsItsStopAsItStands(t *testing.T) {
	card := Task{ID: "t1", Kind: "agent", Status: "waiting-human", Repository: "sf/repo", IssueNumber: 4, Track: "direct"}
	stored := AgentAsks + "Which license?\nChoice: 2 (Apache-2.0)\nWhy: none named\nRecommendation: MIT"
	c := Case{TaskID: "t1", Kind: CaseAgentEscalate, Status: CaseOpen,
		Facts: map[string]any{"source": "agent", "reason": stored, "face": stored, "choices": []any{"MIT", "Apache-2.0"}}}
	face := FaceOf(c, Facts{CaseFacts: FactsOf(c), Card: card, Case: c})
	if face.Ask != "The agent asked a question it cannot answer alone. How should it go on?" ||
		face.Why != "The agent stopped because it needs a decision only a human can make." {
		t.Errorf("ask %q, why %q; want the kind's own", face.Ask, face.Why)
	}
	if want := "The agent asks: Which license? Choice: 2 (Apache-2.0) Why: none named Recommendation: MIT."; face.Story.Happened != want {
		t.Errorf("story %q, want the stored stop whole %q", face.Story.Happened, want)
	}
	if face.Suggested != "" || face.Grounds != "" {
		t.Errorf("suggested %q on %q, want none", face.Suggested, face.Grounds)
	}
}

// roundTripCase is c as the store gives it back: its facts through JSON.
func roundTripCase(t *testing.T, c Case) Case {
	t.Helper()
	b, err := json.Marshal(c.Facts)
	if err != nil {
		t.Fatal(err)
	}
	c.Facts = nil
	if err := json.Unmarshal(b, &c.Facts); err != nil {
		t.Fatal(err)
	}
	return c
}
