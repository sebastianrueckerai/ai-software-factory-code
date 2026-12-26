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
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// caseCard files agent card t-e on sf/code, waiting on a human for the
// agent's ask on #13, with its live cases: the ask's, at the human, and a
// merge case, which its own door answers.
func caseCard(t testing.TB, r *rig) {
	t.Helper()
	r.set(t, sessionfacts.AgentAsks+"Use a replica?", kernel.Task{ID: "t-e", Kind: "agent", Status: "waiting-human", Repository: "sf/code",
		IssueNumber: 13, BudgetEUR: 2})
	r.seat(t, cases.Case{TaskID: "t-e", Kind: casekinds.CaseMergeApproval}, false)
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
		caseCard(t, r)
		if _, err := r.pg.DB().Exec(`UPDATE cases SET kind = 'session_cap' WHERE task_id = 't-e' AND status = 'at_human'`); err != nil {
			t.Fatal(err)
		}
		r.roomFacts = map[string]cases.CaseFacts{"t-e": {Kind: casekinds.CaseSessionCap, Attempts: 3, SessionCap: 3, AgentTimeS: 42 * 60, AgentTimeCapS: 60 * 60,
			SpentEUR: 3.6, BudgetEUR: 4.1, LeftEUR: 0.5, FloorEUR: 0.3, CeilingEUR: limit, MonthLeftEUR: 50}}
		if rec := r.do(post("/tasks/t-e/answer", url.Values{"csrf": {s.csrf}, "answer": {"use the replica"}}), ck); rec.Code != http.StatusSeeOther {
			t.Fatalf("under %.2f: answer = %d: %s", limit, rec.Code, rec.Body)
		}
		want := cases.Resolution{Action: cases.ActExtend, Args: map[string]any{"sessions": 1, "money": money}, Note: "use the replica"}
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
	stop      casekinds.CaseKind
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
	caseIDs := map[string]int64{}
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
		if k.stop == "" {
			continue
		}
		c, _, err := ra.pg.OpenCase(ctx, cases.Case{TaskID: card.ID, Repository: card.Repository, Kind: k.stop, StateKey: "cap",
			Problem: fmt.Sprintf("Card #%d stopped at its cap", card.IssueNumber)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ra.pg.DB().ExecContext(ctx, `UPDATE cases SET status = 'at_human', owner_rung = 3, next_wake_at = NULL WHERE id = $1`, c.ID); err != nil {
			t.Fatal(err)
		}
		// the trip's own step, which tells Act the run reads its raise from the card's row
		if _, err := ra.pg.AppendCaseStep(ctx, cases.CaseStep{CaseID: c.ID, Rung: 0, Actor: kernel.FactoryDecider, Found: "no resolver fits",
			Outcome: cases.StepHandedUp}); err != nil {
			t.Fatal(err)
		}
		caseIDs[card.ID] = c.ID
	}
	ra.wire(r, "", false)
	return r, ra, caseIDs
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
		r.replaceCards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-g", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 24, BudgetEUR: 2}})
		gateFacts := roomyFacts(func(f *cases.CaseFacts) { f.Kind, f.Gate, f.Attempts = casekinds.CaseGateStop, "review", 1 })
		seated := seatAsk(t, r, "t-g", casekinds.CaseGateStop, gateFacts)
		r.fg.user, r.repoWriters["sf/code"] = tc.who, []string{"sebastian", "alice"}
		r.forgetWriters()
		ck, s := r.loggedIn(t)
		press := r.do(post("/tasks/t-g/resolve", url.Values{"csrf": {s.csrf}, "case_id": {strconv.FormatInt(seated.ID, 10)}, "action": {cases.ActExtend},
			"extend.sessions": {"1"}, "extend.money": {"yes"}}), ck)
		again := seatAsk(t, r, "t-g", casekinds.CaseGateStop, gateFacts)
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
		for i, in := range r.acted {
			if in.Rung != 3 || in.CaseID != []int64{seated.ID, again.ID}[i] || in.Res.Action != cases.ActExtend || in.Res.Args["sessions"] != 1 || in.Res.Args["money"] != true {
				t.Errorf("%s: Act took %+v, want the human's room of 1 session's worth with its money on its case", tc.who, in)
			}
		}
	}
}

// The plan's test-writing card has no issue, and room reaches it as it
// reaches any live agent card.
func TestGiveRoomReachesACardWithoutAnIssue(t *testing.T) {
	r := newRig(t)
	r.replaceCards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-g", Kind: "agent", Status: "waiting-human", Repository: "sf/code", BudgetEUR: 2}})
	seated := seatAsk(t, r, "t-g", casekinds.CaseGateStop, roomyFacts(func(f *cases.CaseFacts) { f.Kind, f.Gate, f.Attempts = casekinds.CaseGateStop, "review", 1 }))
	r.fg.user, r.repoWriters["sf/code"] = "sebastian", []string{"sebastian"}
	r.forgetWriters()
	r.loggedIn(t)
	if _, err := runTool(t, r, "give_room", "member", toolInput{TaskID: "t-g", Sessions: 1, Money: true, Text: "Go on"}); err != nil {
		t.Fatalf("give_room on a card without an issue = %v, want it taken", err)
	}
	if len(r.acted) != 1 || r.acted[0].CaseID != seated.ID || r.acted[0].Res.Action != cases.ActExtend {
		t.Fatalf("Act took %+v, want one extend on case %d", r.acted, seated.ID)
	}
}

// The project agent's answer on a case carries its refutations of the
// card's review findings to Act, which reads and stores them; refutations
// with no case_id answer nothing and are refused.
func TestTheAgentsAnswerOnACaseCarriesItsRefutations(t *testing.T) {
	r := newRig(t)
	caseCard(t, r)
	var id int64
	if err := r.pg.DB().QueryRowContext(context.Background(), `SELECT id FROM cases WHERE task_id = 't-e' AND status = 'at_human'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	refutations := []answers.Refutation{{Finding: "1006937116ea", Evidence: []answers.CheckEvidence{{Kind: "step", Step: 3}}, Why: "The step shows the scripted provider's 500s."}}
	if _, err := runTool(t, r, "answer", "agent", toolInput{TaskID: "t-e", CaseID: id, Action: cases.ActNote, Text: "The review's premise is wrong.", Refutations: refutations}); err != nil {
		t.Fatal(err)
	}
	if in, _ := actedOnce(t, r); in.Rung != 2 || !reflect.DeepEqual(in.Refutations, refutations) {
		t.Fatalf("Act took rung %d with refutations %+v, want rung 2 with %+v", in.Rung, in.Refutations, refutations)
	}
	_, err := runTool(t, r, "answer", "agent", toolInput{TaskID: "t-e", Text: "The review's premise is wrong.", Refutations: refutations})
	if want := "`refutations` ride an answer on a case: give its `case_id`."; err == nil || !strings.Contains(err.Error(), want) || len(r.acted) != 1 {
		t.Fatalf("refutations with no case: %v after %d Act calls, want %q and no Act", err, len(r.acted), want)
	}
}

// Only the answer tool holds a final act for its confirm: its action field
// names the act, which the agent may read as the topic it answers. At full
// auto the agent's answer of close on a card's stop acts on nothing, while
// the close tool, whose name is its act, closes the card at once, and the
// replan tool sends a card back at once.
func TestOnlyTheAnswerToolHoldsAFinalActForItsConfirm(t *testing.T) {
	r, ra, ids := roomRig(t, policy.AutonomyFullAuto, roomCard{task: kernel.Task{ID: "t-c", Status: "waiting-human", Repository: raRepo, IssueNumber: 41, BudgetEUR: 2},
		attempts: 3, stop: casekinds.CaseSessionCap})
	_, s := r.loggedIn(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	agentTool := func(name string, in toolInput) (string, error) {
		tool, _ := r.c.chatTool(name)
		said, _, err := runWriteOn(tool, &turn{c: r.c, r: req, a: actor{s: s, repository: raRepo, via: kernel.ViaChat, decider: "agent", level: policy.AutonomyFullAuto},
			p: kernel.Project{Name: "linkshort", Repository: raRepo}}, in)
		return said, err
	}
	said, err := agentTool("answer", toolInput{TaskID: "t-c", CaseID: ids["t-c"], Action: cases.ActClose, Text: "The work is done elsewhere."})
	if err != nil || !strings.HasPrefix(said, "Nothing is done yet. ") {
		t.Fatalf("the answer tool's close = %q, %v; want it held", said, err)
	}
	if k, _ := r.pg.CaseByID(t.Context(), ids["t-c"]); k.Status != cases.CaseAtHuman {
		t.Fatalf("after the held answer the case is %s, want at_human", k.Status)
	}
	said, err = agentTool("close", toolInput{TaskID: "t-c", Note: "The work is done elsewhere."})
	want := "The session cap on #41 (\"Card #41 stopped at its cap\") (`case_id " + strconv.FormatInt(ids["t-c"], 10) + "`) is resolved with “End the card”. Closed #41."
	if k, _ := r.pg.CaseByID(t.Context(), ids["t-c"]); err != nil || said != want || k.Status != cases.CaseResolved {
		t.Fatalf("the close tool = %q, %v, the case %s; want %q and the case resolved", said, err, k.Status, want)
	}
	if !slices.Contains(ra.comments, "PATCH /api/v1/repos/linkshort/linkshort/issues/41") {
		t.Fatalf("the close tool's Forgejo calls %q, want the close of issue 41", ra.comments)
	}

	var replanned []string
	r.c.cfg.Replan = func(_ context.Context, id, by, note string, _ bool) (string, error) {
		replanned = append(replanned, id+" "+by+" "+note)
		return "Card #42 stops its session and goes to the planner.", nil
	}
	if err := ra.pg.CreateTask(t.Context(), kernel.Task{ID: "t-r", Kind: "agent", Status: "running", Repository: raRepo, Track: policy.TrackDirect,
		Process: "maintenance", Objective: "Speed up the board.", IssueNumber: 42}); err != nil {
		t.Fatal(err)
	}
	said, err = agentTool("replan", toolInput{TaskID: "t-r", Note: "Cut it in two."})
	if err != nil || said != "Card #42 stops its session and goes to the planner." || !slices.Equal(replanned, []string{"t-r " + kernel.ChatUser + " Cut it in two."}) {
		t.Fatalf("the replan tool = %q, %v, replans %q; want it sent back at once by the factory agent", said, err, replanned)
	}
}
