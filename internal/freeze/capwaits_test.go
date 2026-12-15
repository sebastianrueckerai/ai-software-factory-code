package freeze_test

import (
	"bytes"
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// capLog captures the standard log until the test ends.
func capLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(prev) })
	return &b
}

// capCards stores cards with their cases: a month wait on rung 0 (m1), a day wait on rung 1 (d1), an
// agent's ask (a1), a month wait rung 2 holds on a running card (r1), a month wait a human
// resolved (l1), a month wait withdrawn when it ended on its own (w1), a card with two live
// cap waits, the project's and the month's (b1), and a done card whose month wait is still live
// (x1). Cases open in that order, so their ids run in it.
func capCards(t *testing.T, s *factoryd.PGStore) {
	t.Helper()
	ctx := context.Background()
	for id, status := range map[string]string{"m1": "waiting-human", "d1": "waiting-human", "a1": "waiting-human", "r1": "running",
		"l1": "waiting-human", "w1": "running", "b1": "waiting-human", "x1": "done"} {
		create(t, s, kernel.Task{ID: id, Status: status, Track: "direct"})
	}
	open := func(id string, kind factoryd.CaseKind, key string) int64 {
		c, opened, err := s.OpenCase(ctx, factoryd.Case{TaskID: id, Kind: kind, StateKey: key, Problem: "p"})
		if err != nil || !opened {
			t.Fatalf("OpenCase %s %s = %v, %v", id, kind, opened, err)
		}
		return c.ID
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	due := time.Now().Add(time.Hour)
	rung := func(id int64, rung int) {
		_, err := s.StartRungStep(ctx, factoryd.CaseStep{CaseID: id, Rung: rung, Actor: kernel.FactoryDecider, DueAt: &due})
		must(err)
	}
	open("m1", factoryd.CaseMonthCap, "k")
	rung(open("d1", factoryd.CaseDayCap, "k"), 1)
	open("a1", factoryd.CaseAgentEscalate, "k")
	rung(open("r1", factoryd.CaseMonthCap, "k"), 2)
	l := open("l1", factoryd.CaseMonthCap, "k")
	must(s.ResolveCase(ctx, l, factoryd.CaseResolution{By: "sebastian", Rung: 3, Action: factoryd.ActContinue}, nil, nil, nil))
	must(s.WithdrawCase(ctx, open("w1", factoryd.CaseMonthCap, "k"), "the wait ended on its own: the cap no longer binds a session"))
	open("b1", factoryd.CaseProjectCap, "k")
	open("b1", factoryd.CaseMonthCap, "k2")
	open("x1", factoryd.CaseMonthCap, "k")
}

// A wake signals every card a live cap wait holds, whatever rung holds it, oldest case first
// and each card once. It signals no agent's ask, no answered or withdrawn wait and no ended
// card. A failed signal leaves the others signalled and Wake failing, naming its card.
func TestAWakeSignalsEveryCardAliveCapWaitHoldsOnce(t *testing.T) {
	s := pgStore(t)
	capCards(t, s)
	var sent []string
	var broken string
	w := &factoryd.CapWaits{Store: s, Signal: func(_ context.Context, id string) error {
		if id == broken {
			return errors.New("frontend down")
		}
		sent = append(sent, id)
		return nil
	}}
	lines := capLog(t)
	if err := w.Wake(context.Background(), "console: alice reset the month cap's count (reset 4)"); err != nil || !slices.Equal(sent, []string{"m1", "d1", "r1", "b1"}) {
		t.Fatalf("Wake = %v, signalled %v; want m1, d1, r1 and b1", err, sent)
	}
	if want := "console: alice reset the month cap's count (reset 4), 4 cap waits woken\n"; !strings.HasSuffix(lines.String(), want) {
		t.Fatalf("Wake logged %q, want it to end %q", lines.String(), want)
	}
	sent, broken = nil, "r1"
	err := w.Wake(context.Background(), "config: version 8 loaded")
	if err == nil || !strings.Contains(err.Error(), "task r1") || !slices.Equal(sent, []string{"m1", "d1", "b1"}) {
		t.Fatalf("Wake with r1 failing = %v, signalled %v; want m1, d1 and b1 signalled and r1 named", err, sent)
	}
	if want := "config: version 8 loaded, 3 cap waits woken\n"; !strings.HasSuffix(lines.String(), want) {
		t.Fatalf("Wake logged %q, want it to end %q", lines.String(), want)
	}
}

// A day turn at the last day of a month and a month turn in December roll over: the day cap
// resets on the 1st, the month cap on 1 January of the next year.
func TestACapTurnRollsOverTheMonthAndTheYear(t *testing.T) {
	for _, tc := range []struct {
		decision string
		at, want time.Time
	}{
		{policy.RefusedDayCap, time.Date(2026, 10, 31, 23, 59, 59, 0, time.UTC), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)},
		{policy.RefusedMonthCap, time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		{policy.RefusedMonthCap, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
	} {
		if got := factoryd.CapTurn(tc.decision, tc.at); !got.Equal(tc.want) {
			t.Errorf("CapTurn(%s, %v) = %v, want %v", tc.decision, tc.at, got, tc.want)
		}
	}
}
