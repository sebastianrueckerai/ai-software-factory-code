package console

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// caseCard files agent card t-e on sf/code, waiting on a human for the
// agent's ask on #13, with its live cases: 5, at the human, and the merge
// case 9, which its own door answers.
func caseCard(r *rig) {
	r.tasks.set(factoryd.AgentAsks+"Use a replica?", kernel.Task{ID: "t-e", Kind: "agent", Status: "waiting-human", Repository: "sf/code",
		IssueNumber: 13, BudgetEUR: 2})
	r.openCases = map[string][]factoryd.Case{"t-e": {
		{ID: 5, TaskID: "t-e", Kind: factoryd.CaseAgentEscalate, Status: factoryd.CaseAtHuman},
		{ID: 9, TaskID: "t-e", Kind: factoryd.CaseMergeApproval, Status: factoryd.CaseOpen},
	}}
}

// actedOnce is the rig's one Act call with its Post dropped, so it
// compares, and whether it carried a Post.
func actedOnce(t *testing.T, r *rig) (factoryd.ActInput, bool) {
	t.Helper()
	if len(r.acted) != 1 {
		t.Fatalf("Act calls = %+v, want one", r.acted)
	}
	in := r.acted[0]
	posts := in.Post != nil || in.Work != nil
	in.Post, in.Work = nil, nil
	return in, posts
}

// runTool runs the chat tool name as a turn of sebastian's chat on sf/code,
// decided by decider: the agent unconfirmed, or the human.
func runTool(t *testing.T, r *rig, name, decider string, in toolInput) (string, error) {
	t.Helper()
	_, s := r.loggedIn(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	tool, ok := r.c.chatTool(name)
	if !ok {
		t.Fatalf("there is no %s tool", name)
	}
	note, _, err := runWriteOn(tool, &turn{c: r.c, r: req, a: actor{s: s, repository: "sf/code", via: kernel.ViaChat, decider: decider},
		p: kernel.Project{Name: "ai-software-factory-code", Repository: "sf/code"}}, in)
	return note, err
}

// Words alone raise no spend limit, which only a press of Give more room does. Past the
// limit the words give a session's worth without its money, and under it they give both.
func TestWordsAloneRaiseNoSpendLimit(t *testing.T) {
	for limit, money := range map[float64]bool{4.5: false, 5: true} {
		r := newRig(t)
		ck, s := r.loggedIn(t)
		caseCard(r)
		r.openCases["t-e"][0].Kind = factoryd.CaseSessionCap
		r.roomFacts = map[string]factoryd.CaseFacts{"t-e": {Kind: factoryd.CaseSessionCap, Attempts: 3, SessionCap: 3, AgentTimeS: 42 * 60, AgentTimeCapS: 60 * 60,
			SpentEUR: 3.6, BudgetEUR: 4.1, LeftEUR: 0.5, FloorEUR: 0.3, CeilingEUR: limit, MonthLeftEUR: 50}}
		if rec := r.do(post("/tasks/t-e/answer", url.Values{"csrf": {s.csrf}, "answer": {"use the replica"}}), ck); rec.Code != http.StatusSeeOther {
			t.Fatalf("under %.2f: answer = %d: %s", limit, rec.Code, rec.Body)
		}
		want := factoryd.Resolution{Action: factoryd.ActExtend, Args: map[string]any{"sessions": 1, "money": money}, Note: "use the replica"}
		if got, _ := actedOnce(t, r); !reflect.DeepEqual(got.Res, want) {
			t.Errorf("under a limit of %.2f: Act took %+v, want %+v", limit, got.Res, want)
		}
	}
}

// roomCard is an agent card of sf/code on the room's rig: its row, the
// sessions and the agent time its runs left on it, and the stop its case
// waits at, none for a card waiting on no case.
type roomCard struct {
	task      kernel.Task
	attempts  int
	agentTime time.Duration
	stop      factoryd.CaseKind
}

// roomRig is the console rig on the real Act and the real store, with
// linkshort at level, and cards in both, each a direct card of the
// maintenance process, on sf/code unless it names its repository, whose
// policy sets 3 sessions, 20 minutes of agent time, a spend limit of 5.00
// EUR, a gate reserve of 0.40 EUR, no session floor and a month of 50.00
// EUR. Each stop's case stands at the human after its trip's step;
// roomRig answers the cases by card.
func roomRig(t *testing.T, level string, cards ...roomCard) (*rig, *realAct, map[string]int64) {
	t.Helper()
	ctx := context.Background()
	r := newRig(t)
	ra := newRealRunner(t, level)
	cases := map[string]int64{}
	var tasks []kernel.Task
	for _, k := range cards {
		card := k.task
		card.Kind, card.Track, card.Process, card.Objective = "agent", policy.TrackDirect, "maintenance", "Speed up the board."
		card.Repository = cmp.Or(card.Repository, "sf/code")
		if err := ra.pg.CreateTask(ctx, card); err != nil {
			t.Fatal(err)
		}
		if _, err := ra.pg.DB().ExecContext(ctx, `UPDATE tasks SET attempts = $2, agent_time_ns = $3 WHERE id = $1`, card.ID, k.attempts, int64(k.agentTime)); err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, card)
		if k.stop == "" {
			continue
		}
		c, _, err := ra.pg.OpenCase(ctx, factoryd.Case{TaskID: card.ID, Repository: card.Repository, Kind: k.stop, StateKey: "cap",
			Problem: fmt.Sprintf("Card #%d stopped at its cap", card.IssueNumber)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ra.pg.DB().ExecContext(ctx, `UPDATE cases SET status = 'at_human', owner_rung = 3, next_wake_at = NULL WHERE id = $1`, c.ID); err != nil {
			t.Fatal(err)
		}
		// the trip's own step, which tells Act the run reads its raise from the card's row
		if _, err := ra.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: c.ID, Rung: 0, Actor: kernel.FactoryDecider, Found: "no resolver fits",
			Outcome: factoryd.StepHandedUp}); err != nil {
			t.Fatal(err)
		}
		cases[card.ID] = c.ID
	}
	r.tasks.set("", tasks...)
	ra.wire(r, "", false)
	return r, ra, cases
}

// stored is card id as the real store holds it.
func (ra *realAct) stored(t *testing.T, id string) kernel.Task {
	t.Helper()
	k, ok, err := ra.pg.Task(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("card %s: %v %v", id, ok, err)
	}
	return k
}

// A human's room for a card is an approver's on every door. The opened card's Give more room
// and the chat's give_room give one verdict for the same human: a writer is refused on both
// and Act takes nothing, an approver reaches Act on both, on rung 3.
func TestGiveRoomNeedsAnApprover(t *testing.T) {
	const words = "Only the approvers of project ai-software-factory-code may give a card room."
	for _, tc := range []struct {
		who  string
		acts int
	}{{"alice", 0}, {"sebastian", 2}} {
		r := newRig(t)
		r.openCases = map[string][]factoryd.Case{"t-g": {{ID: 91, TaskID: "t-g", Kind: factoryd.CaseGateStop, Status: factoryd.CaseAtHuman,
			Facts: roomyFacts(func(f *factoryd.CaseFacts) { f.Kind, f.Gate, f.Attempts = factoryd.CaseGateStop, "review", 1 })}}}
		r.tasks.tasks = append(r.tasks.tasks,
			factoryd.BoardTask{Task: kernel.Task{ID: "t-g", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 24, BudgetEUR: 2}})
		r.fg.user, r.repoWriters["sf/code"] = tc.who, []string{"sebastian", "alice"}
		r.forgetWriters()
		ck, s := r.loggedIn(t)
		press := r.do(post("/tasks/t-g/resolve", url.Values{"csrf": {s.csrf}, "case_id": {"91"}, "action": {factoryd.ActExtend},
			"extend.sessions": {"1"}, "extend.money": {"yes"}}), ck)
		_, err := runTool(t, r, "give_room", "member", toolInput{TaskID: "t-g", Sessions: 1, Money: true, Text: "Go on"})
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		trn := &turn{c: r.c, r: req.WithContext(context.WithValue(req.Context(), ctxKey{}, s)),
			a: actor{s: s, repository: "sf/code", via: kernel.ViaChat}, p: kernel.Project{Name: "ai-software-factory-code", Repository: "sf/code"}}
		if door := trn.admitTool("give_room", toolInput{TaskID: "t-g"}); door != nil {
			t.Errorf("%s, a writer of the card: the chat's door = %v, want it admitted", tc.who, door)
		}
		var no *refusal
		switch {
		case tc.acts == 0 && (press.Code != http.StatusForbidden || strings.TrimSpace(press.Body.String()) != words ||
			!errors.As(err, &no) || no.status != http.StatusForbidden || no.msg != words):
			t.Errorf("%s, a writer: the press = %d %q, the chat's give_room = %v; want both refused with 403 %q", tc.who, press.Code, press.Body, err, words)
		case tc.acts > 0 && (press.Code != http.StatusSeeOther || err != nil):
			t.Errorf("%s, an approver: the press = %d: %s, the chat's give_room = %v; want both taken", tc.who, press.Code, press.Body, err)
		}
		if len(r.acted) != tc.acts {
			t.Fatalf("%s: Act took %+v, want %d answers", tc.who, r.acted, tc.acts)
		}
		for _, in := range r.acted {
			if in.Rung != 3 || in.CaseID != 91 || in.Res.Action != factoryd.ActExtend || in.Res.Args["sessions"] != 1 || in.Res.Args["money"] != true {
				t.Errorf("%s: Act took %+v, want the human's room of 1 session's worth with its money on case 91", tc.who, in)
			}
		}
	}
}
