package digest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/digest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/fakemodel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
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
	got, _ := editAtHuman(t, nil, func(string, int) map[string]any {
		return map[string]any{"headline": "The card used its sessions.", "summary": "The card needs more room or an end.",
			"effects": []map[string]string{{"choice": "Not now", "effect": "The card keeps waiting."}, {"choice": "End the card", "effect": "The card ends."},
				{"choice": "Give more room", "effect": "The card gets one more session."}}}
	})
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

// longHeadline is one sentence of 122 characters, past the headline's
// slack of 121.
const longHeadline = "The card used all of its sessions on the counter and still skips the rows it should count, and a human gives it more room."

// sessionCapEdit is an edit of the session-cap case with headline and
// summary, an effect for each of its three choices and a detail.
func sessionCapEdit(headline, summary string) map[string]any {
	return map[string]any{"headline": headline, "summary": summary, "detail": "The counter lives in internal/rows.",
		"effects": []map[string]string{{"choice": "Not now", "effect": "The card keeps waiting."}, {"choice": "End the card", "effect": "The card ends."},
			{"choice": "Give more room", "effect": "The card gets one more session."}}}
}

// A headline past its cap is written again by one call on small that
// reads the headline and its fault alone; the summary and the detail stay
// as the editor wrote them.
func TestTheFieldRepairShortensALongHeadlineOnSmall(t *testing.T) {
	summary := "The card was to count the skipped rows. It stopped at its session cap."
	got, calls := editAtHuman(t, nil, func(purpose string, _ int) map[string]any {
		if purpose == policy.PurposeFieldRepair {
			return map[string]any{"text": "The card used its sessions and waits for more room."}
		}
		return sessionCapEdit(longHeadline, summary)
	})
	if len(calls) != 2 || calls[0].purpose != policy.PurposeBrief {
		t.Fatalf("calls %+v, want the edit and one field repair", calls)
	}
	repair := calls[1]
	if repair.model != policy.Small || repair.purpose != policy.PurposeFieldRepair {
		t.Errorf("repair call on %s under %s, want small under field-repair", repair.model, repair.purpose)
	}
	if want := `{"field":"headline","text":"` + longHeadline + `","faults":["headline: 122 characters, at most 110"]}`; repair.user != want {
		t.Errorf("repair input %s, want %s", repair.user, want)
	}
	if got.Edit.Headline != "The card used its sessions and waits for more room." || got.Edit.Summary != summary || got.Edit.Detail != "The counter lives in internal/rows." {
		t.Errorf("edit %+v, want the repaired headline beside the first answer's summary and detail", got.Edit)
	}
}

// A summary of four sentences is written again on small from its own
// text; the headline stays.
func TestTheFieldRepairCutsASummaryToThreeSentences(t *testing.T) {
	four := "The card was to count rows. It used its sessions. It stopped at the cap. A human decides."
	three := "The card was to count rows and used its sessions. It stopped at the cap. A human decides."
	got, calls := editAtHuman(t, nil, func(purpose string, _ int) map[string]any {
		if purpose == policy.PurposeFieldRepair {
			return map[string]any{"text": three}
		}
		return sessionCapEdit("The card used its sessions.", four)
	})
	if len(calls) != 2 || calls[1].model != policy.Small {
		t.Fatalf("calls %+v, want the edit and one field repair on small", calls)
	}
	if want := `{"field":"summary","text":"` + four + `","faults":["` + "`summary`" + ` holds 4 sentences: write at most three"]}`; calls[1].user != want {
		t.Errorf("repair input %s, want %s", calls[1].user, want)
	}
	if got.Edit.Summary != three || got.Edit.Headline != "The card used its sessions." {
		t.Errorf("edit %+v, want the three sentences under the first headline", got.Edit)
	}
}

// A sum of money in the summary is written again with the stop's money,
// the one fact a session's worth needs.
func TestTheFieldRepairOfASumReadsTheStopsMoney(t *testing.T) {
	summary := "The card spent 5.00 EUR on its sessions."
	_, calls := editAtHuman(t, &cases.CaseMoney{Kind: "task", BudgetEUR: 5, SpentEUR: 5}, func(purpose string, _ int) map[string]any {
		if purpose == policy.PurposeFieldRepair {
			return map[string]any{"text": "The card spent its whole budget on its sessions."}
		}
		return sessionCapEdit("The card used its sessions.", summary)
	})
	if len(calls) != 2 {
		t.Fatalf("calls %+v, want the edit and one field repair", calls)
	}
	want := `{"field":"summary","text":"` + summary + `","faults":["` + "`summary`" + ` names the sum \"5.00 EUR\": the card shows the money next to your text. Write a count of sessions, or a session's worth, not a sum"],` +
		`"facts":{"money":{"budget_eur":5,"kind":"task","spent_eur":5}}}`
	if calls[1].user != want {
		t.Errorf("repair input %s, want %s", calls[1].user, want)
	}
}

// A fault of substance climbs the answer ladder as before, its refusal
// naming that fault alone: the long headline beside it is the field
// repair's.
func TestAFaultOfSubstanceClimbsTheLadderWithoutTheFormFaults(t *testing.T) {
	short := "The card used its sessions."
	got, calls := editAtHuman(t, nil, func(purpose string, n int) map[string]any {
		switch {
		case purpose == policy.PurposeFieldRepair:
			return map[string]any{"text": short}
		case n == 0:
			edit := sessionCapEdit(longHeadline, "The card was to count rows.")
			edit["effects"] = edit["effects"].([]map[string]string)[:2]
			return edit
		}
		return sessionCapEdit(short, "The card was to count rows.")
	})
	if len(calls) != 3 || calls[1].purpose != policy.PurposeFieldRepair || calls[2].purpose != policy.PurposeBrief || calls[2].model != calls[0].model {
		t.Fatalf("calls %+v, want the edit, the headline's repair, and the edit again on its model", calls)
	}
	refusal := calls[2].last
	if !strings.Contains(refusal, "`effects` has no sentence for \"Give more room\"") || strings.Contains(refusal, "characters, at most") {
		t.Errorf("the climb's refusal %q, want the missing effect and no headline fault", refusal)
	}
	if got.Edit.Headline != short {
		t.Errorf("headline %q, want %q", got.Edit.Headline, short)
	}
}

// A headline three small calls leave too long is cut at its cap, at the
// last word that fits, and the edit makes no call on its own model again.
func TestAHeadlineTheFieldRepairCannotShortenIsCut(t *testing.T) {
	got, calls := editAtHuman(t, nil, func(purpose string, _ int) map[string]any {
		if purpose == policy.PurposeFieldRepair {
			return map[string]any{"text": longHeadline}
		}
		return sessionCapEdit(longHeadline, "The card was to count rows.")
	})
	var purposes []string
	for _, c := range calls {
		purposes = append(purposes, c.purpose)
	}
	if want := []string{policy.PurposeBrief, policy.PurposeFieldRepair, policy.PurposeFieldRepair, policy.PurposeFieldRepair}; !slices.Equal(purposes, want) {
		t.Fatalf("calls %v, want %v", purposes, want)
	}
	if !strings.Contains(calls[2].last, "headline: 122 characters, at most 110") {
		t.Errorf("the second repair call's refusal %q, want the headline's length", calls[2].last)
	}
	// "it" would end at character 111: the cut falls at the space before it
	if want := "The card used all of its sessions on the counter and still skips the rows it should count, and a human gives"; got.Edit.Headline != want {
		t.Errorf("headline %q, want %q", got.Edit.Headline, want)
	}
}

// A field repair the gateway refuses, as a gateway that predates the
// purpose does, leaves the long headline to the ladder: the edit is asked
// again on its own model with the headline's fault, and its second answer
// stands.
func TestARefusedFieldRepairLeavesTheFaultToTheLadder(t *testing.T) {
	short := "The card used its sessions."
	got, calls := editAtHuman(t, nil, func(purpose string, n int) map[string]any {
		switch {
		case purpose == policy.PurposeFieldRepair:
			return nil
		case n == 0:
			return sessionCapEdit(longHeadline, "The card was to count rows.")
		}
		return sessionCapEdit(short, "The card was to count rows.")
	})
	var purposes []string
	for _, c := range calls {
		purposes = append(purposes, c.purpose)
	}
	if want := []string{policy.PurposeBrief, policy.PurposeFieldRepair, policy.PurposeBrief}; !slices.Equal(purposes, want) || calls[2].model != calls[0].model {
		t.Fatalf("calls %+v, want the edit, the refused repair, and the edit again on its model", calls)
	}
	if !strings.Contains(calls[2].last, "headline: 122 characters, at most 110") {
		t.Errorf("the climb's refusal %q, want the headline's length", calls[2].last)
	}
	if got.Edit.Headline != short {
		t.Errorf("headline %q, want %q", got.Edit.Headline, short)
	}
}

// editCall is one call the editor's gateway took: its model, its purpose,
// its user message and the content of its last message.
type editCall struct{ model, purpose, user, last string }

// editAtHuman puts the session-cap case of the card, with money, at the
// human and runs one pass of the editor on a gateway that answers call n
// of a purpose with answer(purpose, n): the case after the pass and the
// calls.
func editAtHuman(t *testing.T, money *cases.CaseMoney, answer func(purpose string, n int) map[string]any) (cases.Case, []editCall) {
	t.Helper()
	g := newDigest(t, 10, func(c *kernel.Task) { c.Status = "waiting-human" })
	ctx := t.Context()
	c, _, err := g.pg.OpenCase(ctx, cases.Case{TaskID: cardID, Repository: "sf/app", Kind: casekinds.CaseSessionCap,
		StateKey: cardID, Problem: "the card used its sessions", Facts: map[string]any{"trip": true}, Money: money})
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
	var mu sync.Mutex
	var calls []editCall
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model    string `json:"model"`
			Messages []struct {
				Content any `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) < 2 {
			http.Error(w, "unreadable", http.StatusBadRequest)
			return
		}
		purpose := r.Header.Get(gateway.HeaderFactoryPurpose)
		mu.Lock()
		n := 0
		for _, c := range calls {
			if c.purpose == purpose {
				n++
			}
		}
		user, _ := body.Messages[1].Content.(string)
		last, _ := body.Messages[len(body.Messages)-1].Content.(string)
		calls = append(calls, editCall{body.Model, purpose, user, last})
		mu.Unlock()
		a := answer(purpose, n)
		if a == nil {
			http.Error(w, `{"error":{"message":"unknown purpose","type":"authentication_error"}}`, http.StatusUnauthorized)
			return
		}
		fakemodel.Answer(w, false, n+1, prompts.AnswerToolName, a, "")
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
	mu.Lock()
	defer mu.Unlock()
	return got, slices.Clone(calls)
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
		if len(faults) != 1 || faults[0].Line != tc.want {
			t.Errorf("%s: faults %v, want [%q]", tc.name, faults, tc.want)
		}
	}
}
