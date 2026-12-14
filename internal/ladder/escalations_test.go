package ladder_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// sessionsSpy is the SessionEscalator the handler hands the asks to.
type sessionsSpy struct {
	mu    sync.Mutex
	calls []string
}

func (s *sessionsSpy) AdmitAsk(context.Context, kernel.Task, factoryd.AgentAsk) ([]string, error) {
	return nil, nil
}

func (s *sessionsSpy) EscalateSession(_ context.Context, taskID string, a factoryd.AgentAsk) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, taskID+"|"+a.Kind+"|"+a.Question+"|"+a.Reason+"|"+a.Recommendation)
	return nil
}

func (s *sessionsSpy) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

func post(t *testing.T, h http.HandlerFunc, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/escalations", strings.NewReader(body)))
	return rec
}

// The escalation handler takes the session's asks: an escalation and an
// info request reach the live session and their intake rows, and a body
// that names no question, kind or recommendation is refused.
func TestTheEscalationHandlerTakesTheAgentsAsks(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-run", "running")
	s := &sessionsSpy{}
	h := factoryd.EscalationHandler(w.pg, s)
	esc := func(task string) string {
		return fmt.Sprintf(`{"task_id":%q,"kind":"escalation","question":"Which license?","reason":"none named","recommendation":"MIT"}`, task)
	}
	if rec := post(t, h, esc("t-run")); rec.Code != http.StatusAccepted {
		t.Fatalf("the escalation = %d %s, want accepted", rec.Code, rec.Body.String())
	}
	if rec := post(t, h, `{"task_id":"t-run","kind":"info_request","question":"Which browser?","tried":"the steps","needs":"the version"}`); rec.Code != http.StatusAccepted {
		t.Fatalf("the info request = %d %s, want accepted", rec.Code, rec.Body.String())
	}
	calls := s.asked()
	if len(calls) != 2 || calls[0] != "t-run|escalation|Which license?|none named|MIT" {
		t.Fatalf("the session took %+v, want the two asks", calls)
	}
	rows, err := w.pg.IntakeEvents(ctx, "t-run")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Kind != factoryd.IntakeAgentEscalation || rows[0].Author != "agent" {
		t.Fatalf("the intake rows are %+v, want the escalation's and the request's", rows)
	}
	for _, body := range []string{
		`{"task_id":"t-run","kind":"escalation","question":" ","reason":"r","recommendation":"x"}`,
		fmt.Sprintf(`{"task_id":"t-run","kind":"escalation","question":%q,"reason":"r","recommendation":"x"}`, strings.Repeat("q", 4001)),
		`{"task_id":"t-run","kind":"escalation","question":"q","reason":"r"}`,
		`{"task_id":"t-run","kind":"info_request","question":"q","tried":"t"}`,
		`{"task_id":"t-run","kind":"chat","question":"q","reason":"r","recommendation":"x"}`,
		`{"task_id":"t-run","question":"q","reason":"r","recommendation":"x"}`,
	} {
		if rec := post(t, h, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d, want refused", body, rec.Code)
		}
	}
}

// A run-session stop maps to its kind on the table: the agent's escalation
// stops with the escalation kind, an info request with the request's kind,
// and the trip those stops open names the same kind on the case.
func TestARunSessionStopMapsToItsKind(t *testing.T) {
	esc := factoryd.AgentAsk{Kind: factoryd.AskEscalation, Question: "Which license applies?", Reason: "the issue names none"}
	if got, want := esc.Stop().Kind, factoryd.CaseAgentEscalate; got != want {
		t.Fatalf("an escalation's stop is %s, want %s", got, want)
	}
	info := factoryd.AgentAsk{Kind: factoryd.AskInfo, Question: "Which browser?", Tried: "the steps", Needs: "the version"}
	if got, want := info.Stop().Kind, factoryd.CaseAgentRequestInfo; got != want {
		t.Fatalf("an info request's stop is %s, want %s", got, want)
	}
	w := newWorldFor(t, func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Autonomy = policy.AutonomyManual
		p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
		tree.Projects[demoProject] = p
	})
	w.repo()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the session stopped", "work")
	w.task("t-stop", "waiting-agent", func(c *kernel.Task) { c.IssueNumber = issue.Number })
	in := esc.Stop().Input()
	in.TaskID = "t-stop"
	out := w.trip(in)
	if out.Rung != 2 {
		t.Fatalf("the stop's trip = %+v, want the case at rung 2", out)
	}
	out = w.rung2Up("t-stop", out)
	if got := w.caseByID(out.CaseID); got.Kind != factoryd.CaseAgentEscalate {
		t.Fatalf("the stop's case is %s, want the escalation kind", got.Kind)
	}
}

// An escalation counts as delivered only once the session took it: to a
// card with no live session it is refused with ErrNoLiveSession.
func TestAnEscalationWithNoLiveSessionIsRefused(t *testing.T) {
	w := newWorld(t)
	w.task("t-none", "waiting-agent")
	err := w.r.EscalateSession(w.t.Context(), "t-none", factoryd.AgentAsk{Kind: factoryd.AskEscalation, Question: "Which license applies?"})
	if err != factoryd.ErrNoLiveSession {
		t.Fatalf("the escalation = %v, want ErrNoLiveSession", err)
	}
}
