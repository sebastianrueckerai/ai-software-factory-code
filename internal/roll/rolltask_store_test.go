package roll_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// rtTask files a roll task row in status.
func (w *rtWorld) rtTask(id, source, status string) {
	w.t.Helper()
	t := kernel.Task{ID: id, Repository: rtCode, Kind: "agent", Track: "direct", Source: source, Status: status, Objective: "o " + id}
	if source == kernel.SourceRollFailed || source == kernel.SourceRollRefused {
		t.Kind, t.Track = "human", ""
	}
	err := w.store.CreateTask(context.Background(), t)
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *rtWorld) rtSetStatus(id, status string) {
	w.t.Helper()
	if _, err := w.store.DB().ExecContext(context.Background(), `UPDATE tasks SET status = $2, finished_at = now() WHERE id = $1`, id, status); err != nil {
		w.t.Fatal(err)
	}
}

func (w *rtWorld) rtReq(sha string, run int64, state, task string) factoryd.RollRequest {
	w.t.Helper()
	r := factoryd.RollRequest{SHA: sha, Repository: rtCode, RunID: run, State: state, TaskID: task, PRs: []int64{3}, Changes: map[string]string{"factoryd": "sha256:aa"}, Summary: "roll " + sha}
	if err := w.store.InsertRollRequest(context.Background(), r); err != nil {
		w.t.Fatal(err)
	}
	return r
}

// A roll request is seen once written, read back by its task, and a second
// request for the same commit is refused while the first has not failed.
func TestARollRequestIsWrittenSeenAndReadBackByItsTask(t *testing.T) {
	w := newRtWorld(t)
	ctx := context.Background()
	w.rtTask("t1", kernel.SourceRoll, "queued")
	if seen, err := w.store.RollRequestSeen(ctx, "aaa"); err != nil || seen {
		t.Fatalf("seen before = %v, %v", seen, err)
	}
	w.rtReq("aaa", 5, factoryd.RollOpened, "t1")
	if seen, err := w.store.RollRequestSeen(ctx, "aaa"); err != nil || !seen {
		t.Fatalf("seen after = %v, %v", seen, err)
	}
	got, err := w.store.TaskRolls(ctx, "t1")
	if err != nil || len(got) != 1 || got[0].SHA != "aaa" || got[0].RunID != 5 || got[0].Changes["factoryd"] != "sha256:aa" || !slices.Equal(got[0].PRs, []int64{3}) || got[0].Committed {
		t.Fatalf("TaskRolls = %+v, %v", got, err)
	}
	if err := w.store.InsertRollRequest(ctx, factoryd.RollRequest{SHA: "aaa", Repository: rtCode, RunID: 6, State: factoryd.RollOpened, TaskID: "t1"}); err == nil {
		t.Fatal("a second request for an open commit was written")
	}
	first, carried, err := w.store.RollRuns(ctx, rtCode)
	if err != nil || first != 5 || carried != 5 {
		t.Fatalf("RollRuns = %d, %d, %v; want 5, 5", first, carried, err)
	}
	open, ok, err := w.store.OpenRollTask(ctx, rtCode)
	if err != nil || !ok || open.ID != "t1" {
		t.Fatalf("OpenRollTask = %q, %v, %v", open.ID, ok, err)
	}
	if prs, err := w.store.RollTaskPRs(ctx, rtCode); err != nil || len(prs) != 0 {
		t.Fatalf("RollTaskPRs = %v, %v; want none before a pull request", prs, err)
	}
	if err := w.store.SetTaskPR(ctx, "t1", 41); err != nil {
		t.Fatal(err)
	}
	if prs, err := w.store.RollTaskPRs(ctx, rtCode); err != nil || !slices.Equal(prs, []int64{41}) {
		t.Fatalf("RollTaskPRs = %v, %v; want [41]", prs, err)
	}
}

// The roller settles an open request by its task's end: merged for a done
// task, failed for a failed one, and a failed one ends its release's window.
func TestARollRequestSettlesByItsTasksEnd(t *testing.T) {
	w := newRtWorld(t)
	ctx := context.Background()
	w.rtTask("t1", kernel.SourceRoll, "running")
	w.rtTask("t2", kernel.SourceRoll, "running")
	w.rtReq("a", 1, factoryd.RollOpened, "t1")
	w.rtReq("b", 2, factoryd.RollOpened, "t2")
	if got, err := w.store.PGStore.SettleRollRequests(ctx); err != nil || len(got) != 0 {
		t.Fatalf("settled %v, %v with both tasks running", got, err)
	}
	if err := w.store.MarkRollsCommitted(ctx, "t1", []string{"a"}, "h"); err != nil {
		t.Fatal(err)
	}
	w.rtSetStatus("t1", "done")
	w.rtSetStatus("t2", "failed")
	got, err := w.store.PGStore.SettleRollRequests(ctx)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]string{}
	for _, r := range got {
		states[r.SHA] = r.State
	}
	if states["a"] != factoryd.RollMerged || states["b"] != factoryd.RollFailed || len(states) != 2 {
		t.Fatalf("settled %v, want a merged and b failed", states)
	}
	if again, _ := w.store.PGStore.SettleRollRequests(ctx); len(again) != 0 {
		t.Fatalf("settled again: %v", again)
	}
}
