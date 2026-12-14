package factoryd

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// A card's console link names its project and its issue number; a card
// without an issue, or one whose project has no name, keeps its task id.
func TestCardLink(t *testing.T) {
	for _, c := range []struct {
		project, id string
		issue       int64
		want        string
	}{
		{"ai-software-factory-code", "t-1", 2442, "ai-software-factory-code/2442"},
		{"ai-software-factory-code", "t-1", 0, "t-1"},
		{"", "t-1", 2442, "t-1"},
	} {
		if got := CardLink(c.project, c.id, c.issue); got != c.want {
			t.Errorf("CardLink(%q, %q, %d) = %q, want %q", c.project, c.id, c.issue, got, c.want)
		}
	}
}

// resolveFails is a store whose ResolveCase finds its case ended.
type resolveFails struct {
	*fakeStore
	ended Case
}

func (s resolveFails) ResolveCase(context.Context, int64, CaseResolution, *CaseDraw, *CaseStep, *TaskSignal) error {
	return ErrCaseEnded{Case: s.ended}
}

// readable puts card id on the rig's one process, so its config, which a
// room is worked out from, reads.
func readable(store *fakeStore, id string) {
	k := store.tasks[id]
	k.Process = "maintenance"
	store.tasks[id] = k
}

// End the card says that the cards waiting for a human card ask first
// wherever such cards wait, in a plan or outside one, by the card's facts.
func TestEndTheCardSaysTheWaitingCardsAsk(t *testing.T) {
	card := Task{ID: "h", Kind: "human", Repository: "demo-app/demo-app", IssueNumber: 21, Status: "waiting-human", Source: SourceWebhook}
	c, err := CaseFromAsk(card, HumanAsk{Q: IssueQuestion("Rotate the bot token", "The token leaked.", "alice", false)}.Event(card), "")
	if err != nil {
		t.Fatal(err)
	}
	for waiters, want := range map[int]string{0: "Ends the card and closes its issue. Nothing more runs.",
		1: "Ends the card and closes its issue. The cards that wait for it ask you first."} {
		f := FactsOf(c)
		f.Waiters = waiters
		face := FaceOf(c, Facts{CaseFacts: f, Card: card})
		i := slices.IndexFunc(slices.Concat(face.Answers, face.Over, face.More), func(a Answer) bool { return a.Key() == ActClose })
		if i < 0 || slices.Concat(face.Answers, face.Over, face.More)[i].Effect != want {
			t.Errorf("End the card with %d cards waiting: %+v, want %q", waiters, slices.Concat(face.Answers, face.Over, face.More), want)
		}
	}
}

// A human card's answer draws nothing and takes no args: Act refuses a room or
// args beside a choice, whichever entry sent it.
func TestHumanChoiceTakesNoRoomAndNoArgs(t *testing.T) {
	r := assemble(&runnerBase{})
	task := Task{ID: "t1", IssueNumber: 12}
	for name, res := range map[string]Resolution{"room": {Action: ActClose, Room: &RoomAsk{Sessions: 1}}, "args": {Action: ActClose, Args: map[string]any{"sessions": 1}}} {
		why, _ := r.humanChoice(context.Background(), task, Case{Kind: CaseHumanCard}, ActInput{Rung: 3, Res: res})
		if !strings.Contains(why, "card #12 is a human card") {
			t.Errorf("%s: refusal %q; want a human card's refusal", name, why)
		}
	}
}

// The pass stores a question's face only on facts read whole: with the
// card's events or its checks unread, a cap's face would lose the draw
// that lifts it, and nothing would repair it.
func TestAQuestionsFaceWaitsForWholeReads(t *testing.T) {
	f := CaseFacts{Kind: CaseAgentEscalate, Attempts: 3, SessionCap: 3, AgentTimeS: 300, AgentTimeCapS: 7200, SessionLeastS: 300, LeftEUR: 1, FloorEUR: 0.3}
	if !f.readWhole() {
		t.Error("facts read whole read as partial")
	}
	for _, partial := range []string{"events", "checks", "floor"} {
		g := f
		g.Partial = []string{partial}
		if g.readWhole() {
			t.Errorf("with %s unread the facts read as whole", partial)
		}
	}
	g := f
	g.Partial = []string{"siblings"}
	if !g.readWhole() {
		t.Error("an unread plan's siblings keep a question's face from its store")
	}
}

// laterAsk holds press "door"'s read of t1's newest ask, which finds none,
// until the press on the ask that opens then has ended, or 300 ms passed:
// the door's press reads the card from before the ask's press gave room.
// laterAsk pauses the door's press between its first read of the card's
// asks and the rest of its work.
type laterAsk struct {
	Store
	read chan struct{} // closed once the door read the card's asks
	go_  chan struct{} // closed once the ask's press ended
}
