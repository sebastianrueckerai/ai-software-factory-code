package routines_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A run is begun once per due time: a second start of the same due — a
// retry after the end, a racing trigger — returns the first's result and
// files, writes and pokes nothing.
func TestARunIsBegunOncePerDue(t *testing.T) {
	w := newWorld(t, bumpAsHuman(t), nil)
	w.templatePass()
	in := factoryd.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: at}
	first, err := w.r.RoutineRun(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	second, err := w.r.RoutineRun(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if first.Outcome != "filed" || second != first {
		t.Fatalf("the first run %+v, the second %+v, want the first's result again", first, second)
	}
	if cards := w.taskRows(); len(cards) != 1 {
		t.Fatalf("%d cards, want the one", len(cards))
	}
	if runs := w.runs(codeProject, "weekly-bump"); len(runs) != 1 {
		t.Fatalf("%d run rows, want the one", len(runs))
	}
	if ev := w.events(); len(ev) != 1 {
		t.Fatalf("%d run events, want the one", len(ev))
	}
}
