package freeze_test

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// outcomes is the sum of factory.task.outcome over every label.
func outcomes(t *testing.T, reader *metric.ManualReader) float64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	n := 0.0
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "factory.task.outcome" {
				continue
			}
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range d.DataPoints {
					n += float64(dp.Value)
				}
			case metricdata.Sum[float64]:
				for _, dp := range d.DataPoints {
					n += dp.Value
				}
			}
		}
	}
	return n
}

// logged runs fn and returns what the standard logger said.
func logged(fn func()) string {
	var b bytes.Buffer
	log.SetOutput(&b)
	defer log.SetOutput(os.Stderr)
	fn()
	return b.String()
}

// Each freeze card is counted once in factory.task.outcome, however its end comes: the press, a
// self-resume close or a human's close. A card the press closed and a refusal reopened counts its later
// end no second time.
func TestAFreezeCardsEndIsCountedOnceHoweverItComes(t *testing.T) {
	r := newRig(t, "sf/acme")
	reader := metric.NewManualReader()
	m, err := telemetry.New(metric.NewMeterProvider(metric.WithReader(reader)).Meter("factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	r.w.Metrics = m
	for _, c := range []string{"big", "small", "plain", "premium"} {
		r.frozen("sf/acme", c, 5*time.Hour)
	}
	r.check()
	r.press("sf/acme", "big", "sebastian")
	r.press("sf/acme", "small", "sebastian")
	if got := outcomes(t, reader); got != 2 {
		t.Fatalf("after two presses %v ends counted, want 2", got)
	}
	r.at(10 * time.Minute)
	r.frozen("sf/acme", "big", 6*time.Hour)
	r.frozen("sf/acme", "small", 6*time.Hour)
	r.resumed("sf/acme", "big")
	r.check()
	r.at(16 * time.Minute)
	r.check()
	if got := outcomes(t, reader); got != 2 {
		t.Fatalf("after the reopened card's self-resume close %v ends counted, want 2: it counted at its press", got)
	}
	r.resumed("sf/acme", "plain")
	r.check()
	r.at(22 * time.Minute)
	r.check()
	premium := r.cardOf("sf/acme", "premium")
	r.humanCloses(premium, "sebastian closed this card.", false)
	r.at(26 * time.Minute)
	r.check()
	if got := outcomes(t, reader); got != 4 {
		t.Fatalf("after a self-resume and a human's close %v ends counted, want 4", got)
	}
}

// When a freeze ends the card first withdraws its ask with the end as its reason and then closes itself;
// a press of Retry now and a card given up on its refused issue are the card's own answers, so neither
// writes a withdrawal row.
func TestAFreezeCardWithdrawsItsAskWhenItsFreezeEndsAndNotOnAPressOrAGiveUp(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 30*time.Hour)
	r.frozen("sf/acme", "small", 30*time.Hour)
	r.frozen("sf/acme", "plain", 30*time.Hour)
	r.check()
	big, small, plain := r.cardOf("sf/acme", "big"), r.cardOf("sf/acme", "small"), r.cardOf("sf/acme", "plain")
	r.at(25 * time.Hour)
	r.check()
	r.at(25*time.Hour + 5*time.Minute)
	r.resumed("sf/acme", "big")
	r.check()
	r.at(25*time.Hour + 11*time.Minute)
	r.check()
	got := events(t, r.s, big.ID, factoryd.EventQuestionWithdrawn)
	if r.card(big.ID).Status != "done" || len(got) != 1 || !strings.Contains(got[0].Detail["reason"].(string), "the freeze of the big class ended: the freeze held 25h 05m, and the card closes") {
		t.Fatalf("big is %s with withdrawals %+v, want done and one naming the held time", r.card(big.ID).Status, got)
	}

	r.press("sf/acme", "small", "sebastian")
	r.row("sf/acme", "class_resumed", "small", r.now, small.ID)
	r.fault.set(404, onIssue(plain.IssueNumber))
	r.at(26 * time.Hour)
	r.frozen("sf/acme", "plain", 40*time.Hour)
	r.check()
	for _, c := range []kernel.Task{small, plain} {
		if got := events(t, r.s, c.ID, factoryd.EventQuestionWithdrawn); len(got) != 0 {
			t.Errorf("%s's card has withdrawals %+v after a press or a give-up, want none", c.Objective[:60], got)
		}
	}
	if r.card(small.ID).Status != "done" || r.card(plain.ID).Status != "done" {
		t.Fatalf("small is %s and plain %s, want both done", r.card(small.ID).Status, r.card(plain.ID).Status)
	}
}

// The line a refused filing logs names the status and what follows: a 401 and a 403 name the bot's
// credential or rights, a 400 and a 423 say Forgejo will not take the request, and a 422 says it cannot
// process the filing as factoryd sends it.
func TestARefusedFilingLogsItsStatusAndWhatAHumanFixes(t *testing.T) {
	for code, want := range map[int]string{
		401: "a human fixes the bot's credential or its rights",
		403: "a human fixes the bot's credential or its rights",
		400: "Forgejo will not take the request with status 400: a human reads its answer above and restores what it names",
		423: "Forgejo will not take the request with status 423: a human reads its answer above and restores what it names",
		404: "a human restores the repository or the bot's access to it, and the class's next arm files the card",
		422: "Forgejo cannot process the filing as factoryd sends it",
	} {
		r := newRig(t, "sf/acme")
		r.fault.set(code, on("POST", "/issues"))
		r.frozen("sf/acme", "big", 5*time.Hour)
		if got := logged(func() { _ = r.pass() }); !strings.Contains(got, want) || !strings.Contains(got, "sf/acme") || !strings.Contains(got, "big") {
			t.Errorf("status %d logged\n%s\nwant %q", code, got, want)
		}
	}
}

// A watcher built anew over a card that stands adopts it whole: the reset and start on its face, the ask it
// spoke, and the close it was waiting on. It speaks once at 24 hours whether or not it restarts between,
// closes five minutes after the resume the old watcher saw, and asks nothing for a card whose case ended.
func TestAWatcherBuiltAnewAdoptsTheCardItFindsAsItStood(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.work("sf/acme", "w", "running", 2, "big")
	r.frozen("sf/acme", "big", 30*time.Hour)
	r.check()
	card := r.cardOf("sf/acme", "big")
	face := r.card(card.ID).Objective
	r.restart()
	r.at(31 * time.Minute)
	r.check()
	r.restart()
	r.check()
	if r.count(card, spokeLead) != 1 || strings.Count(r.card(card.ID).Objective, spokeLead) != 1 {
		t.Fatalf("the card spoke %d times on its issue and %d on its face, want once each", r.count(card, spokeLead), strings.Count(r.card(card.ID).Objective, spokeLead))
	}
	if got := r.card(card.ID).Objective; !strings.Contains(got, "The class resets at "+stamp(r.base.Add(30*time.Hour))) || !strings.Contains(got, "The freeze started at "+stamp(r.base)+".") {
		t.Fatalf("the adopted face lost its reset or start:\n%s\nwas\n%s", got, face)
	}
	r.at(40 * time.Minute)
	r.resumed("sf/acme", "big")
	r.check()
	r.restart()
	r.at(44 * time.Minute)
	r.check()
	if r.card(card.ID).Status != "waiting-human" {
		t.Fatalf("the card is %s four minutes after the resume, want waiting", r.card(card.ID).Status)
	}
	r.restart()
	r.at(46 * time.Minute)
	r.check()
	if r.card(card.ID).Status != "done" {
		t.Fatalf("the card is %s six minutes after the resume across a restart, want closed", r.card(card.ID).Status)
	}

	// a card whose case ended is asked no more, across a restart
	r2 := newRig(t, "sf/acme")
	r2.frozen("sf/acme", "big", 5*time.Hour)
	r2.check()
	c2 := r2.cardOf("sf/acme", "big")
	open, err := r2.s.OpenCasesOf(context.Background(), c2.ID)
	if err != nil || len(open) != 1 {
		t.Fatalf("the filed card's live cases = %+v, %v; want one", open, err)
	}
	if err := r2.s.WithdrawCase(context.Background(), open[0].ID, "answered"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		r2.restart()
		r2.at(time.Minute)
		r2.check()
	}
	if n := r2.asks(c2.ID); n != 1 {
		t.Fatalf("the card asked %d times, want its filing's one", n)
	}
}

// A human's close inside the five-minute hold, with or without its webhook, ends the card under its
// resumed face with one comment, and the resume that held wakes the frozen card once. A close whose note
// quotes the press is still the human's: a dated refusal of the same reset and a restart leave it done.
func TestAHumansCloseInsideTheHoldEndsTheCardAndWakesTheFrozenOnce(t *testing.T) {
	for _, webhook := range []bool{false, true} {
		r := newRig(t, "sf/acme")
		r.work("sf/acme", "w", "running", 1, "big")
		r.frozen("sf/acme", "big", 5*time.Hour)
		r.check()
		card := r.cardOf("sf/acme", "big")
		r.at(10 * time.Minute)
		r.resumed("sf/acme", "big")
		r.check()
		r.at(12 * time.Minute)
		r.humanCloses(r.card(card.ID), "sebastian closed this card.\n\n```\nsebastian's retry press cleared the big class's freeze\n```", webhook)
		r.backdate(card.ID, 10*time.Minute)
		r.at(13 * time.Minute)
		r.check()
		r.at(20 * time.Minute)
		r.check()
		got := r.card(card.ID)
		if got.Status != "done" || !strings.Contains(got.Objective, "The model class resumed on its own") || !strings.Contains(got.Objective, "the freeze held 0h 10m") {
			t.Fatalf("webhook %v: the card is %s:\n%s", webhook, got.Status, got.Objective)
		}
		if w := r.woken(); len(w) != 1 || w[0] != "w0" {
			t.Fatalf("webhook %v: woken %q, want the frozen card once", webhook, w)
		}
		if n := len(r.said(card)); n != 1 {
			t.Errorf("webhook %v: %d comments, want the human's one", webhook, n)
		}
		r.restart()
		r.at(21 * time.Minute)
		r.row("sf/acme", "class_frozen", "big", r.base.Add(5*time.Hour), "")
		r.check()
		if len(r.freezeCards("waiting-human")) != 0 || len(r.said(card)) != 1 {
			t.Fatalf("webhook %v: a refusal of the human-closed card's reset filed or said something: %+v", webhook, r.freezeCards("waiting-human"))
		}
	}
}

// A card that holds two freezes asks for its own: it asked once in the first, and after a press and a
// dated refusal the new freeze is too young to ask. When the new freeze is as old as waits.provider_limit
// the card asks a second time, once, and its face names the second freeze's start.
func TestAReopenedCardAsksForItsOwnFreezeAlone(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 80*time.Hour)
	r.check()
	card := r.cardOf("sf/acme", "big")
	r.at(31 * time.Minute)
	r.check()
	if r.count(card, spokeLead) != 1 {
		t.Fatalf("the first freeze asked %d times, want once", r.count(card, spokeLead))
	}
	r.at(40 * time.Minute)
	r.press("sf/acme", "big", "sebastian")
	r.row("sf/acme", "class_resumed", "big", r.now, card.ID)
	r.check()
	r.at(41 * time.Minute)
	r.frozen("sf/acme", "big", 80*time.Hour)
	r.check()
	r.at(60 * time.Minute)
	r.check()
	if r.count(card, spokeLead) != 1 {
		t.Fatalf("the card asked %d times 19 minutes into its second freeze, want only the first freeze's one", r.count(card, spokeLead))
	}
	r.at(72 * time.Minute)
	r.check()
	r.check()
	if got := r.card(card.ID).Objective; r.count(card, spokeLead) != 2 || strings.Count(got, spokeLead) != 1 || !strings.Contains(got, "The freeze started at "+stamp(r.base.Add(41*time.Minute))+".") {
		t.Fatalf("the card asked %d times:\n%s\nwant a second ask, its face naming the second freeze's start alone", r.count(card, spokeLead), got)
	}
}

// A Forgejo that fails one class's filing stops no other class: the failed class files on a later pass
// once Forgejo answers, with no new row, while the other class's card resumes and closes. A repository
// whose Forgejo answers 500 to every call stops no other repository's card.
func TestAFailedFilingStopsNoOtherClassOrRepository(t *testing.T) {
	r := newRig(t, "sf/acme", "sf/other")
	r.fault.set(500, func(q *http.Request) bool {
		return q.Method == "POST" && strings.Contains(q.URL.Path, "/sf/other/issues")
	})
	r.frozen("sf/other", "small", 5*time.Hour)
	r.frozen("sf/acme", "big", 5*time.Hour)
	_ = r.pass()
	if got := r.freezeCards("waiting-human"); len(got) != 1 || got[0].Repository != "sf/acme" {
		t.Fatalf("cards %+v, want sf/acme's alone while sf/other's Forgejo fails", got)
	}
	r.at(time.Minute)
	r.resumed("sf/acme", "big")
	_ = r.pass()
	r.at(7 * time.Minute)
	_ = r.pass()
	if r.cardOf("sf/acme", "big").Status != "done" {
		t.Fatalf("the healthy repository's card is %s, want closed on its own clock", r.cardOf("sf/acme", "big").Status)
	}
	r.fault.set(0, nil)
	r.at(8 * time.Minute)
	r.check()
	if got := r.cardOf("sf/other", "small"); got.Status != "waiting-human" || issues(r.f, "sf/other") != 1 {
		t.Fatalf("sf/other's card is %s over %d issues, want filed once", got.Status, issues(r.f, "sf/other"))
	}
}
