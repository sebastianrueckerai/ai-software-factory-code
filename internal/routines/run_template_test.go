package routines_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// policy.yaml's template pass runs the registrar's pass over every
// project: the card count is the run's note, no event and no poke, and a
// failed pass leaves the run open for the retry.
func TestTheTemplatePassRunsAndRetries(t *testing.T) {
	w := newWorld(t, fixtureTree(t), nil)
	w.templatePass()
	due := func(n int) time.Time { return at.Add(time.Duration(n) * time.Hour) }
	for i, tt := range []struct {
		cards int
		note  string
	}{
		{2, "2 cards"},
		{1, "1 card"},
		{0, ""},
	} {
		w.cards = tt.cards
		res, err := w.run("", "template-pass", "cron", due(i))
		if err != nil {
			t.Fatal(err)
		}
		want := factoryd.RoutineRunResult{Outcome: "filed", Note: tt.note}
		if tt.cards == 0 {
			want = factoryd.RoutineRunResult{Outcome: "no change"}
		}
		if res != want {
			t.Fatalf("%d cards: the run %+v, want %+v", tt.cards, res, want)
		}
		if runs := w.runs("", "template-pass"); len(runs) != i+1 || runs[i].Note != tt.note || runs[i].Ended.IsZero() {
			t.Fatalf("%d cards: the run rows %+v, want run %d ended", tt.cards, runs, i+1)
		}
	}
	if ev := w.events(); len(ev) != 0 {
		t.Fatalf("the factory's routine recorded %+v, want no event and no poke", ev)
	}

	// a failed pass leaves the run open; the retry files it
	in := factoryd.RoutineRunInput{Routine: "template-pass", Trigger: "cron", Due: due(3)}
	w.cards, w.passErr = 0, errors.New("forgejo: 502")
	if _, err := w.r.RoutineRun(t.Context(), in); err == nil {
		t.Fatal("the failed pass raised nothing")
	}
	if runs := w.runs("", "template-pass"); len(runs) != 4 || runs[3].Outcome != "" || !runs[3].Ended.IsZero() {
		t.Fatalf("the run rows %+v, want run 4 open", runs)
	}
	w.cards, w.passErr = 3, nil
	if res, err := w.r.RoutineRun(t.Context(), in); err != nil || res.Outcome != "filed" || res.Note != "3 cards" || w.passes != 5 {
		t.Fatalf("the retry %+v (%v, %d passes), want 3 cards on the second try", res, err, w.passes)
	}
	if runs := w.runs("", "template-pass"); len(runs) != 4 {
		t.Fatalf("the retry made run %+v, want the same run filed", runs)
	}
}
