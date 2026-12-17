package console

import (
	"maps"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// Roadmap 210: a card that outlives its budget has a human's path: an
// approver's "Give more room" on the card, with its money, which raises
// budget_eur through Act and lands in the event spine as its own row; on
// the card's case its press is the answer, so the card resumes at once.

// budgetRefusal is what the floor answers for a card whose remaining
// budget cannot fund a call (factoryd's Runner.SessionFunded).
const budgetRefusal = "the remaining budget cannot fund a call: 0.17 EUR of the 2.00 EUR budget remains, and the cheapest call needs more. Raise the budget (Fund on the board) and answer, or close the card."

// cappedCard is a waiting card of sf/code whose remaining budget of 2 EUR
// cannot fund a call.
func cappedCard(r *rig, t *testing.T) {
	t.Helper()
	r.replaceCards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-e", Kind: "agent", Status: "waiting-human",
		Repository: "sf/code", IssueNumber: 13, Objective: "Use a replica?", BudgetEUR: 2, ModelAlias: "factory/small"},
		Escalation: budgetRefusal, AskKind: casekinds.CaseBudgetFloor})
}

// A card whose remaining budget cannot fund a session's opening calls offers "Give more room"
// with the money ticked. A press acts on the card's case as the human on rung 3 and posts the
// readout's guard.
func TestTheMoneyStopOpensGiveMoreRoom(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	cappedCard(r, t)
	seated := seatAsk(t, r, "t-e", casekinds.CaseBudgetFloor, roomyFacts(func(f *cases.CaseFacts) { f.Attempts, f.LeftEUR = 1, 0.2 }))
	room := answerForm(t, drawer(t, r, ck, "t-e", "overview"), cases.ActExtend)
	if room.Action != "/tasks/t-e/resolve" || room.Label != "Give more room" || room.Values.Get("extend.sessions") != "1" || room.Values.Get("extend.money") != "yes" {
		t.Fatalf("the card's room is %+v, want Give more room at 1 session's worth with its money on the case's resolve", room)
	}
	rec := r.do(htmxPost(room.Action, room.Values), ck)
	if !pressRefreshes(rec) {
		t.Fatalf("the room by htmx = %d (%q): %s", rec.Code, rec.Header().Get("HX-Trigger"), rec.Body)
	}
	got, posts := actedOnce(t, r)
	want := roomOf(seated.ID, 1, true, "", 3, kernel.ViaButton)
	maps.Copy(want.Res.Args, map[string]any{"shown_now": "0", "shown_starts": "0", "shown_agent_time_s": "0", "shown_eur": "0.10", "shown_limit": "0.00"})
	equal(t, "the room", []any{got, posts}, []any{want, true})
	if got, want := r.fg.comments["/api/v1/repos/sf/code/issues/13/comments"], "“Give more room”: 1 session's worth"; got != want {
		t.Fatalf("the room posted %q on the issue, want the answer in its words %q", got, want)
	}
}

// roomOf is the room of sessions' worth, with its money when money, that
// Act takes with note on case caseID, the live case of a card waiting on
// a human: the project agent's on rung 2, sebastian's on rung 3.
func roomOf(caseID int64, sessions int, money bool, note string, rung int, via string) factoryd.ActInput {
	by := "sebastian"
	if rung == 2 {
		by = kernel.ChatUser
	}
	return factoryd.ActInput{TaskID: "t-e", CaseID: caseID, By: by, Via: via, Rung: rung,
		Res: cases.Resolution{Action: cases.ActExtend, Args: map[string]any{"sessions": sessions, "money": money}, Note: note}}
}
