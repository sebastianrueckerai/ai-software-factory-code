package roll_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// rtTask files a roll task row in status.
func (w *rtWorld) rtTask(id, source, status string) {
	w.t.Helper()
	t := kernel.Task{ID: id, Repository: rtCode, Kind: "agent", Track: "direct", Source: source, Status: status, Objective: "o " + id}
	if source == factoryd.SourceRollFailed || source == factoryd.SourceRollRefused {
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
	w.rtTask("t1", factoryd.SourceRoll, "queued")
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

// RollRuns of a repository with no request is zero, and a skipped request
// counts as the first run but carries nothing.
func TestRollRunsSeparateTheFirstRunFromTheCarriedOne(t *testing.T) {
	w := newRtWorld(t)
	ctx := context.Background()
	if first, carried, err := w.store.RollRuns(ctx, rtCode); err != nil || first != 0 || carried != 0 {
		t.Fatalf("RollRuns of nothing = %d, %d, %v", first, carried, err)
	}
	w.rtReq("s1", 3, factoryd.RollSkipped, "")
	w.rtTask("t1", factoryd.SourceRoll, "queued")
	w.rtReq("o1", 8, factoryd.RollOpened, "t1")
	if first, carried, err := w.store.RollRuns(ctx, rtCode); err != nil || first != 3 || carried != 8 {
		t.Fatalf("RollRuns = %d, %d, %v; want 3, 8", first, carried, err)
	}
}

// A commit's rolls are marked committed with the branch head, the head is
// the newest committed one's, and a rebase onto a head that one request
// holds clears the others.
func TestCommittedRollsKeepTheBranchHeadAndRebaseOntoTheRecordedOne(t *testing.T) {
	w := newRtWorld(t)
	ctx := context.Background()
	w.rtTask("t1", factoryd.SourceRoll, "running")
	w.rtReq("a", 1, factoryd.RollOpened, "t1")
	w.rtReq("b", 2, factoryd.RollOpened, "t1")
	if head, err := w.store.RollHead(ctx, "t1"); err != nil || head != "" {
		t.Fatalf("RollHead before = %q, %v", head, err)
	}
	if err := w.store.MarkRollsCommitted(ctx, "t1", []string{"a"}, "h1"); err != nil {
		t.Fatal(err)
	}
	if err := w.store.MarkRollsCommitted(ctx, "t1", []string{"b"}, "h2"); err != nil {
		t.Fatal(err)
	}
	if head, err := w.store.RollHead(ctx, "t1"); err != nil || head != "h2" {
		t.Fatalf("RollHead = %q, %v; want h2", head, err)
	}
	if un, err := w.store.UncommittedRolls(ctx, "t1"); err != nil || len(un) != 0 {
		t.Fatalf("UncommittedRolls = %v, %v", un, err)
	}
	if ok, err := w.store.RebaseRolls(ctx, "t1", "nowhere"); err != nil || ok {
		t.Fatalf("RebaseRolls onto an unrecorded head = %v, %v", ok, err)
	}
	if un, _ := w.store.UncommittedRolls(ctx, "t1"); len(un) != 0 {
		t.Fatalf("a rebase onto an unrecorded head cleared %v", un)
	}
	if ok, err := w.store.RebaseRolls(ctx, "t1", "h1"); err != nil || !ok {
		t.Fatalf("RebaseRolls onto h1 = %v, %v", ok, err)
	}
	un, err := w.store.UncommittedRolls(ctx, "t1")
	if err != nil || len(un) != 1 || un[0].SHA != "b" {
		t.Fatalf("UncommittedRolls after the rebase = %+v, %v; want b alone", un, err)
	}
}

// The roller settles an open request by its task's end: merged for a done
// task, failed for a failed one, and a failed one ends its release's window.
func TestARollRequestSettlesByItsTasksEnd(t *testing.T) {
	w := newRtWorld(t)
	ctx := context.Background()
	w.rtTask("t1", factoryd.SourceRoll, "running")
	w.rtTask("t2", factoryd.SourceRoll, "running")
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

// A request whose task is gone is forgotten, one whose card never got
// filed leaves no trace, and a retry's request falls back to the failure it
// overwrote.
func TestARollRequestWhoseTaskIsGoneIsForgottenAndARetryFallsBack(t *testing.T) {
	w := newRtWorld(t)
	ctx := context.Background()
	w.rtTask("t-gone", factoryd.SourceRoll, "queued")
	w.rtReq("ghost", 1, factoryd.RollOpened, "t-gone")
	if _, err := w.store.DB().ExecContext(ctx, `DELETE FROM tasks WHERE id = 't-gone'`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.PGStore.SettleRollRequests(ctx); err != nil {
		t.Fatal(err)
	}
	if seen, _ := w.store.RollRequestSeen(ctx, "ghost"); seen {
		t.Fatal("the request of a missing task stayed")
	}

	w.rtTask("t1", factoryd.SourceRoll, "failed")
	w.rtReq("c", 4, factoryd.RollOpened, "t1")
	if _, err := w.store.PGStore.SettleRollRequests(ctx); err != nil {
		t.Fatal(err)
	}
	w.rtTask("t2", factoryd.SourceRoll, "queued")
	w.rtReq("c", 4, factoryd.RollOpened, "t2")
	if err := w.store.ForgetRollRequest(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	failed, err := w.store.FailedRolls(ctx, rtCode)
	if err != nil || len(failed) != 1 || failed[0].SHA != "c" || failed[0].TaskID != "t1" || len(failed[0].FailedTasks) != 0 {
		t.Fatalf("FailedRolls after the fall back = %+v, %v; want c failed at t1", failed, err)
	}
	if err := w.store.ForgetRollRequest(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if seen, _ := w.store.RollRequestSeen(ctx, "c"); seen {
		t.Fatal("a request with no earlier failure stayed after ForgetRollRequest")
	}
	w.rtReq("d", 9, factoryd.RollSkipped, "")
	if err := w.store.DeleteRollRequest(ctx, "d"); err != nil {
		t.Fatal(err)
	}
	if seen, _ := w.store.RollRequestSeen(ctx, "d"); seen {
		t.Fatal("DeleteRollRequest left the request")
	}
}

// A failed newest request is retried once its backoff passed, no roll is
// open, and fewer failed attempts than the bound stand since the last merge.
func TestRetryableRollNeedsBackoffNoOpenRollAndAttemptsUnderTheBound(t *testing.T) {
	w := newRtWorld(t)
	ctx := context.Background()
	w.rtTask("t1", factoryd.SourceRoll, "failed")
	w.rtReq("a", 1, factoryd.RollOpened, "t1")
	if _, err := w.store.PGStore.SettleRollRequests(ctx); err != nil {
		t.Fatal(err)
	}
	if sha, ok, err := w.store.RetryableRoll(ctx, rtCode, time.Hour, 3); err != nil || ok || sha != "" {
		t.Fatalf("retryable within the backoff = %q, %v, %v", sha, ok, err)
	}
	if sha, ok, err := w.store.RetryableRoll(ctx, rtCode, 0, 3); err != nil || !ok || sha != "a" {
		t.Fatalf("retryable past the backoff = %q, %v, %v", sha, ok, err)
	}
	if _, ok, _ := w.store.RetryableRoll(ctx, rtCode, 0, 1); ok {
		t.Fatal("a roll retried at the bound")
	}
	w.rtTask("t2", factoryd.SourceRoll, "queued")
	w.rtReq("b", 2, factoryd.RollOpened, "t2")
	if _, ok, _ := w.store.RetryableRoll(ctx, rtCode, 0, 3); ok {
		t.Fatal("a roll retried while another is open")
	}
}

// The cards a merged roll leaves behind are the failed roll cards before
// it, the roll-failed card, and the refused card of an older run; a card
// the factory closed already is left out.
func TestRollRetireesAreTheCardsTheMergedRollTookTheReasonOf(t *testing.T) {
	w := newRtWorld(t)
	ctx := context.Background()
	if roll, cards, err := w.store.RollRetirees(ctx, rtCode); err != nil || roll.ID != "" || len(cards) != 0 {
		t.Fatalf("RollRetirees of nothing = %q, %v, %v", roll.ID, cards, err)
	}
	w.rtTask("t-old", factoryd.SourceRoll, "running")
	w.rtReq("a", 1, factoryd.RollOpened, "t-old")
	w.rtSetStatus("t-old", "failed")
	w.rtTask("t-ask", factoryd.SourceRollFailed, "waiting-human")
	w.rtTask("t-ref", factoryd.SourceRollRefused, "waiting-human")
	w.rtReq("r", 2, factoryd.RollRefused, "t-ref")
	if _, err := w.store.PGStore.SettleRollRequests(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	w.rtTask("t-new", factoryd.SourceRoll, "running")
	w.rtReq("m", 3, factoryd.RollOpened, "t-new")
	if err := w.store.MarkRollsCommitted(ctx, "t-new", []string{"m"}, "h"); err != nil {
		t.Fatal(err)
	}
	w.rtSetStatus("t-new", "done")
	if _, err := w.store.PGStore.SettleRollRequests(ctx); err != nil {
		t.Fatal(err)
	}
	roll, cards, err := w.store.RollRetirees(ctx, rtCode)
	if err != nil || roll.ID != "t-new" {
		t.Fatalf("RollRetirees roll = %q, %v", roll.ID, err)
	}
	var ids []string
	for _, c := range cards {
		ids = append(ids, c.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"t-ask", "t-old", "t-ref"}) {
		t.Fatalf("retirees = %v, want t-ask t-old t-ref", ids)
	}
}
