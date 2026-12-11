package factoryd

import (
	"context"
	"testing"
	"time"
)

// A routine's card that ends ends the run that filed it, with the card's final
// state as its outcome and its spend as the run's cost. A later held run stays
// as it was.
func TestTaskEndedFinishesTheRun(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	due := time.Now().Truncate(time.Minute)
	filed, _, _ := store.BeginRoutineRun(ctx, RoutineRun{Project: codeProject, Routine: "weekly-bump", Due: due.Add(-7 * 24 * time.Hour), Trigger: "cron"}, true)
	if err := store.RoutineRunFiled(ctx, codeProject, "weekly-bump", filed.Run, "t-781", 781, ""); err != nil {
		t.Fatal(err)
	}
	held, _, _ := store.BeginRoutineRun(ctx, RoutineRun{Project: codeProject, Routine: "weekly-bump", Due: due, Trigger: "cron"}, true)
	if err := store.EndRoutineRun(ctx, codeProject, "weekly-bump", held.Run, "held", "held: #781 is still open", "", 0, 0); err != nil {
		t.Fatal(err)
	}
	card := Task{ID: "t-781", Kind: "agent", Status: "done", Repository: "sf/ai-software-factory-code", IssueNumber: 781, Source: SourceRoutine, SpentEUR: 1.25,
		FinishedAt: &due}
	store.tasks[card.ID] = card
	taskEnded(ctx, nil, store, nil, nil, card, "done", "")
	runs := store.routineRuns[codeProject+"/weekly-bump"]
	if r := runs[0]; r.Outcome != "done" || r.Ended.IsZero() || r.CostEUR != 1.25 || r.TaskID != "t-781" || r.Issue != 781 || r.Note != "" {
		t.Fatalf("the filing run %+v", r)
	}
	if r := runs[1]; r.Outcome != "held" || r.Note != "held: #781 is still open" || r.TaskID != "" || r.CostEUR != 0 {
		t.Fatalf("the held run %+v", r)
	}
}
