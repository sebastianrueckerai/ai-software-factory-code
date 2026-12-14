package ladder_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// A case at the human gets the card editor's text, written by one model call
// on the project's chat task, never on the card; a refused call leaves the
// case without an edit, marked, so its card shows the composed face.
func TestTheCardEditorWritesACasesTextOnTheChatTask(t *testing.T) {
	w := newWorld(t)
	w.task("t-ed", "waiting-human")
	c := w.humanCase("t-ed", factoryd.CaseRollHeld, "the roll waits on a human")
	editor := func() *factoryd.CardEditor {
		return &factoryd.CardEditor{Store: w.pg, Current: func() policy.Version { return w.v }, Model: &factoryd.SupervisorModel{GatewayURL: w.gw.URL, Token: "gw-token", Budget: worker.TokenBudget{AnswerTokens: 2048, HeadroomTokens: 16384}},
			CardDigest: w.r.CardDigest, Scrub: w.r.Scrub, Clock: func() time.Time { return time.Now() }}
	}
	w.gw.refused(429, "refused_budget", "the budget is spent")
	if err := editor().Pass(t.Context()); err != nil {
		t.Logf("pass: %v", err)
	}
	if got := w.caseByID(c.ID); got.Edit != nil || got.EditError == "" {
		t.Fatalf("after a refused call the case holds edit %+v, error %q; want no edit and the mark", got.Edit, got.EditError)
	}
	w.gw.answer(`{"headline": "The roll waits for a human.", "summary": "The roll is held. A human decides whether it goes on.",
		"effects": ["The card waits on.", "The card ends."], "detail": ""}`)
	if err := editor().Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := w.caseByID(c.ID)
	if got.Edit == nil || !strings.HasPrefix(got.Edit.Headline, "The roll waits") {
		t.Fatalf("case edit %+v, want the model's text", got.Edit)
	}
	for _, call := range w.gw.asked() {
		if call.task == "t-ed" {
			t.Fatalf("a call was booked on the card %s, want the chat task", call.task)
		}
	}
}
