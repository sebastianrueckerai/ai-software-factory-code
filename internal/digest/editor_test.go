package digest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/digest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/fakemodel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// An answer whose effect pairs come in another order than the choices puts
// each sentence under its own button.
func TestTheCardEditorPutsEachEffectUnderItsOwnChoice(t *testing.T) {
	g := newDigest(t, 10, func(c *kernel.Task) { c.Status = "waiting-human" })
	ctx := t.Context()
	c, _, err := g.pg.OpenCase(ctx, cases.Case{TaskID: cardID, Repository: "sf/app", Kind: casekinds.CaseSessionCap,
		StateKey: cardID, Problem: "the card used its sessions", Facts: map[string]any{"trip": true}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.pg.AppendCaseStep(ctx, cases.CaseStep{CaseID: c.ID, Rung: 2,
		Actor: kernel.ChatUser, Outcome: cases.StepHandedUp, Decision: cases.ActClose, Grounds: "the rung ended it"}); err != nil {
		t.Fatal(err)
	}
	if err := g.pg.ToHuman(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fakemodel.Answer(w, false, 1, prompts.AnswerToolName, map[string]any{"headline": "The card used its sessions.", "summary": "The card needs more room or an end.",
			"effects": []map[string]string{{"choice": "Not now", "effect": "The card keeps waiting."}, {"choice": "End the card", "effect": "The card ends."},
				{"choice": "Give more room", "effect": "The card gets one more session."}}}, "")
	}))
	t.Cleanup(gw.Close)
	editor := &digest.CardEditor{Store: &digest.Store{PGStore: g.pg}, Current: func() policy.Version { return g.v },
		Model:      &factoryd.SupervisorModel{GatewayURL: gw.URL, Token: "gw-token", Budget: worker.TokenBudget{AnswerTokens: 8192, HeadroomTokens: 16384}},
		CardDigest: func(context.Context, string) (carddigest.CardDigest, error) { return carddigest.CardDigest{}, nil }}
	if err := editor.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := g.pg.CaseByID(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Edit == nil {
		t.Fatalf("no edit: %q", got.EditError)
	}
	want := map[string]string{
		cases.ActExtend: "The card gets one more session.",
		cases.ActClose:  "The card ends.",
		cases.ActNote:   "The card keeps waiting.",
	}
	for value, effect := range want {
		if got.Edit.Effects[value] != effect {
			t.Errorf("effect of %q = %q, want %q", value, got.Edit.Effects[value], effect)
		}
	}
}

func TestTheCardEditorRefusesEffectsThatDoNotNameTheChoices(t *testing.T) {
	facts := map[string]any{"choices": []map[string]string{{"label": "End the card"}, {"label": "Try the move again"}}}
	pair := func(choice string) digest.CardEffect {
		return digest.CardEffect{Choice: choice, Effect: "The card goes on."}
	}
	for _, tc := range []struct {
		name    string
		effects []digest.CardEffect
		want    string
	}{
		{"a choice has no sentence", []digest.CardEffect{pair("End the card")},
			"`effects` has no sentence for \"Try the move again\": add one for each, naming the choice by its label"},
		{"a choice is named twice", []digest.CardEffect{pair("End the card"), pair("Try the move again"), pair("End the card")},
			"`effects` names the choice \"End the card\" 2 times: keep one sentence for it"},
		{"a named choice is unknown", []digest.CardEffect{pair("End the card"), pair("Try the move again"), pair("Stop")},
			"`effects` names \"Stop\", which no choice is called: the choices are \"End the card\", \"Try the move again\", name each by its label"},
	} {
		answer := digest.CardEditAnswer{Headline: "The card waits.", Summary: "It needs you.", Effects: tc.effects}
		faults := answer.Faults(facts)
		if len(faults) != 1 || faults[0] != tc.want {
			t.Errorf("%s: faults %q, want [%q]", tc.name, faults, tc.want)
		}
	}
}
