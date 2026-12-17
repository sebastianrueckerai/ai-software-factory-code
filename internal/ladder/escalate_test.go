package ladder_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

type askRecorder struct{ asks []cases.AgentAsk }

func (a *askRecorder) EscalateSession(_ context.Context, _ string, ask cases.AgentAsk) error {
	a.asks = append(a.asks, ask)
	return nil
}

func (a *askRecorder) AdmitAsk(context.Context, kernel.Task, cases.AgentAsk) ([]string, error) {
	return nil, nil
}

// The door an agent's escalate reaches the factory through: a valid ask for
// a running card is taken once and recorded as one intake row; a malformed
// ask, a choice outside the offered ones, an unknown card and a card that
// is not running reach no session and leave no row.
func TestTheEscalationDoorTakesAValidAskOnceAndRefusesTheRest(t *testing.T) {
	w := newWorldFor(t, nil)
	w.repo()
	w.task("t-run", "running")
	w.task("t-wait", "waiting-human")
	sessions := &askRecorder{}
	door := factoryd.EscalationHandler(w.pg, sessions)
	post := func(body map[string]any) int {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		door(rec, httptest.NewRequest(http.MethodPost, "/internal/escalations", bytes.NewReader(raw)))
		return rec.Code
	}
	ask := func(task string, change map[string]any) map[string]any {
		m := map[string]any{"task_id": task, "kind": cases.AskEscalation, "question": "Which image tag?",
			"reason": "two tags exist", "recommendation": "take the newer tag"}
		for k, v := range change {
			m[k] = v
		}
		return m
	}
	intake := func(task string) int {
		events, err := w.pg.IntakeEvents(t.Context(), task)
		if err != nil {
			t.Fatal(err)
		}
		return len(events)
	}

	for name, c := range map[string]struct {
		body map[string]any
		want int
		task string
	}{
		"no task id":         {ask("", nil), http.StatusBadRequest, ""},
		"an invalid ask":     {ask("t-run", map[string]any{"question": ""}), http.StatusBadRequest, "t-run"},
		"a choice past all":  {ask("t-run", map[string]any{"choices": []string{"a", "b"}, "choice": 3}), http.StatusBadRequest, "t-run"},
		"an unknown task":    {ask("t-none", nil), http.StatusNotFound, "t-none"},
		"a task not running": {ask("t-wait", nil), http.StatusConflict, "t-wait"},
	} {
		if got := post(c.body); got != c.want {
			t.Errorf("%s: status %d, want %d", name, got, c.want)
		}
		if len(sessions.asks) != 0 || (c.task != "" && intake(c.task) != 0) {
			t.Fatalf("%s: %d asks reached the session, %d intake rows, want none", name, len(sessions.asks), intake(c.task))
		}
	}

	if got := post(ask("t-run", map[string]any{"choices": []string{"newer", "older"}, "choice": 1})); got != http.StatusAccepted {
		t.Fatalf("a valid ask: status %d, want %d", got, http.StatusAccepted)
	}
	if len(sessions.asks) != 1 || sessions.asks[0].Choice != 1 {
		t.Fatalf("the session got %+v, want the one ask with choice 1", sessions.asks)
	}
	events, err := w.pg.IntakeEvents(t.Context(), "t-run")
	if err != nil || len(events) != 1 || events[0].Kind != factoryd.IntakeAgentEscalation {
		t.Fatalf("intake rows %+v, %v; want one of kind %s", events, err, factoryd.IntakeAgentEscalation)
	}
}
