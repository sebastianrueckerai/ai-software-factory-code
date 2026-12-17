package upkeep_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// The merge pass counts the merges after its cursor into their projects'
// state rows — a repository of no project counts for none — starts each
// routine whose count is reached due now, keeps the count's remainder, and
// a start that failed tries again at the next pass.
func TestTheMergePassCountsMergesAndFiresTheCount(t *testing.T) {
	w := newWorld(t, fixtureTree(t), nil)
	ctx := t.Context()
	svc := w.routines(&fakeSchedules{})
	if err := w.pg.SetRoutineMerges(ctx, codeProject, "audit", 19); err != nil {
		t.Fatal(err)
	}
	last := int64(0)
	for _, e := range []kernel.Event{
		{Repository: "sf/" + codeProject, Kind: kernel.EventPullRequestMerged},
		{Repository: "other/other", Kind: kernel.EventPullRequestMerged},
		{Repository: "sf/" + codeProject, Kind: kernel.EventTaskEnded},
		{Repository: "sf/" + codeProject, Kind: kernel.EventPullRequestMerged},
	} {
		id, err := w.pg.Record(ctx, e)
		if err != nil {
			t.Fatal(err)
		}
		last = id
	}
	if err := svc.MergePass(ctx); err != nil {
		t.Fatal(err)
	}
	want := activityio.RoutineRunInput{Project: codeProject, Routine: "audit", Trigger: "merges", Due: at}
	if len(w.wf.runs) != 1 || !reflect.DeepEqual(w.wf.runs[0], want) {
		t.Fatalf("the pass started %+v, want the audit's run due now", w.wf.runs)
	}
	st, err := w.pg.RoutineState(ctx, codeProject, "audit")
	if err != nil || st.Merges != 1 {
		t.Fatalf("the state kept %d merges (%v), want the count's remainder 1", st.Merges, err)
	}
	if cursor, err := w.pg.RoutineMergeCursor(ctx); err != nil || cursor != last {
		t.Fatalf("the cursor stands at %d (%v), want %d", cursor, err, last)
	}

	// nothing new: no second run
	if err := svc.MergePass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(w.wf.runs) != 1 {
		t.Fatalf("a pass without merges started %+v", w.wf.runs[1:])
	}

	// a start that fails keeps the count, and the next pass starts the run
	if err := w.pg.SetRoutineMerges(ctx, codeProject, "audit", 20); err != nil {
		t.Fatal(err)
	}
	w.wf.fail = errors.New("temporal down")
	if err := svc.MergePass(ctx); err == nil {
		t.Fatal("the failed start raised nothing")
	}
	if st, _ := w.pg.RoutineState(ctx, codeProject, "audit"); st.Merges != 20 {
		t.Fatalf("the failed pass spent the count: %d merges", st.Merges)
	}
	w.wf.fail = nil
	w.wf.runs = nil
	if err := svc.MergePass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(w.wf.runs) != 1 {
		t.Fatalf("the next pass started %+v, want the audit's run", w.wf.runs)
	}
	if st, _ := w.pg.RoutineState(ctx, codeProject, "audit"); st.Merges != 0 {
		t.Fatalf("the started run kept %d merges, want the remainder 0", st.Merges)
	}
}
