package intake_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const (
	// clearedFires and clearedCleared are fp1's ask while it fires and once
	// it cleared.
	clearedFires   = "SigNoz fires the alert “5xx rate above 5 %” on demo-staging"
	clearedCleared = "SigNoz cleared the alert “5xx rate above 5 %” on demo-staging"
	// clearedFiled ends the body of an alert's issue before the sections
	// factoryd read for it.
)

// clearedAskRow is the detail of card id's newest question_asked row.
func clearedAskRow(t *testing.T, r *alertRig, id string) map[string]any {
	t.Helper()
	rows := clearedEvents(t, r, id, kernel.EventQuestionAsked)
	if len(rows) == 0 {
		t.Fatalf("card %s has no question_asked row", id)
	}
	return rows[0].Detail
}

// clearedLiveAsk is card id's live ask.
func clearedLiveAsk(t *testing.T, r *alertRig, id string) factoryd.Case {
	t.Helper()
	c, err := r.pg.NewestAskCase(context.Background(), id)
	if err != nil || c.ID == 0 {
		t.Fatalf("the card's live ask: %+v, %v", c, err)
	}
	return c
}

// A human card names what fires where. Once the alert clears, a card a human
// keeps says it cleared and when it fired, and a firing after that says it
// fires again. The title and why line match the ask.
func TestAnAlertsHumanCardSaysWhatHappened(t *testing.T) {
	r := clearedHeld(t)
	id := clearedRow(t, r, "fp1").TaskID
	face := func() factoryd.AskFace {
		t.Helper()
		c := clearedLiveAsk(t, r, id)
		return factoryd.FaceOf(c, factoryd.Facts{CaseFacts: factoryd.FactsOf(c), Card: clearedTask(t, r, id)})
	}
	head := func(ask, why string) {
		t.Helper()
		card := clearedTask(t, r, id)
		if factoryd.CardTitle(card) != ask || card.Why != why || !strings.HasSuffix(card.Objective, "Filed by the factory.") {
			t.Fatalf("the card's title %q, why %q, text %q; want %q, %q and the text as filed", factoryd.CardTitle(card), card.Why, card.Objective, ask, why)
		}
		// the board reads the card's newest ask row, whose face is stored again
		row := clearedAskRow(t, r, id)
		if _, _, q := factoryd.BoardAsk(clearedLiveAsk(t, r, id), row); q == nil || q.Ask != ask || q.Why != why {
			t.Fatalf("the board's question %+v, want ask %q and why %q", q, ask, why)
		}
		// and Act reads its choices from that row
		var choices []string
		for _, o := range factoryd.AskOffers(row) {
			choices = append(choices, o.Value)
		}
		if want := []string{factoryd.AnswerNoted, factoryd.AnswerPark}; !slices.Equal(choices, want) {
			t.Fatalf("the ask row offers %v, want %v", choices, want)
		}
	}
	answers := func(f factoryd.AskFace) []string {
		var out []string
		for _, a := range f.Answers {
			out = append(out, a.Label)
		}
		return out
	}
	firing := face()
	if firing.Ask != clearedFires || firing.Why != "It may point at a fault on demo-staging, and the project runs no agents." ||
		!slices.Equal(answers(firing), []string{"Noted", "Not now"}) {
		t.Fatalf("the firing card asks %q, why %q, answers %v", firing.Ask, firing.Why, answers(firing))
	}
	head(firing.Ask, firing.Why)
	clearedPost(t, r, sigAlert("resolved", "fp1", "demo-staging", clearedFiredAt, clearedResolvedAt))
	cleared := face()
	if cleared.Ask != clearedCleared || cleared.Why != "The fault behind it may still be there, though the alert no longer fires." ||
		cleared.Story.Happened != "It fired from 28 September at 20:01 UTC until 28 September at 20:40 UTC." || !slices.Equal(answers(cleared), []string{"Noted", "Not now"}) {
		t.Fatalf("the cleared card asks %q, why %q, happened %q, answers %v", cleared.Ask, cleared.Why, cleared.Story.Happened, answers(cleared))
	}
	head(cleared.Ask, cleared.Why)
	clearedPost(t, r, sigAlert("firing", "fp1", "demo-staging", "2026-09-28T21:10:00Z", clearedNever))
	again := face()
	if again.Ask != firing.Ask || again.Why != firing.Why || again.Story.Happened != "It has fired since 28 September at 21:10 UTC, at 14.29." {
		t.Fatalf("the card fired again asks %q, why %q, happened %q", again.Ask, again.Why, again.Story.Happened)
	}
	head(firing.Ask, firing.Why)
}
