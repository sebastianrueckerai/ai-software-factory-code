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
