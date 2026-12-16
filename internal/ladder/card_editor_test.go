package ladder_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// An answer whose effect pairs come in another order than the choices puts
// each sentence under its own button.
func TestTheCardEditorPutsEachEffectUnderItsOwnChoice(t *testing.T) {
	w := newWorld(t)
	w.task("t-edit", "waiting-human")
	c := w.tripCapCase("t-edit")
	w.gw.replies = []gwReply{{tool: prompts.AnswerToolName, args: `{"headline":"The card used its sessions.","summary":"The card needs more room or an end.",` +
		`"effects":[{"choice":"Not now","effect":"The card keeps waiting."},{"choice":"End the card","effect":"The card ends."},{"choice":"Give more room","effect":"The card gets one more session."}]}`}}
	editor := &factoryd.CardEditor{Store: w.pg, Current: func() policy.Version { return w.v },
		Model:      &factoryd.SupervisorModel{GatewayURL: w.gw.URL, Token: "gw-token", Budget: worker.TokenBudget{AnswerTokens: 8192, HeadroomTokens: 16384}},
		CardDigest: func(context.Context, string) (factoryd.CardDigest, error) { return factoryd.CardDigest{}, nil }}
	if err := editor.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := w.caseByID(c.ID)
	if got.Edit == nil {
		t.Fatalf("no edit: %q", got.EditError)
	}
	want := map[string]string{
		factoryd.ActExtend: "The card gets one more session.",
		factoryd.ActClose:  "The card ends.",
		factoryd.ActNote:   "The card keeps waiting.",
	}
	for value, effect := range want {
		if got.Edit.Effects[value] != effect {
			t.Errorf("effect of %q = %q, want %q", value, got.Edit.Effects[value], effect)
		}
	}
}

func TestTheCardEditorRefusesEffectsThatDoNotNameTheChoices(t *testing.T) {
	facts := map[string]any{"choices": []map[string]string{{"label": "End the card"}, {"label": "Try the move again"}}}
	pair := func(choice string) factoryd.CardEffect {
		return factoryd.CardEffect{Choice: choice, Effect: "The card goes on."}
	}
	for _, tc := range []struct {
		name    string
		effects []factoryd.CardEffect
		want    string
	}{
		{"a choice has no sentence", []factoryd.CardEffect{pair("End the card")},
			"`effects` has no sentence for \"Try the move again\": add one for each, naming the choice by its label"},
		{"a choice is named twice", []factoryd.CardEffect{pair("End the card"), pair("Try the move again"), pair("End the card")},
			"`effects` names the choice \"End the card\" 2 times: keep one sentence for it"},
		{"a named choice is unknown", []factoryd.CardEffect{pair("End the card"), pair("Try the move again"), pair("Stop")},
			"`effects` names \"Stop\", which no choice is called: the choices are \"End the card\", \"Try the move again\", name each by its label"},
	} {
		answer := factoryd.CardEditAnswer{Headline: "The card waits.", Summary: "It needs you.", Effects: tc.effects}
		faults := answer.Faults(facts)
		if len(faults) != 1 || faults[0] != tc.want {
			t.Errorf("%s: faults %q, want [%q]", tc.name, faults, tc.want)
		}
	}
}
