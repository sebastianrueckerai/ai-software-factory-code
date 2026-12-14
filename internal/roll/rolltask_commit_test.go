package roll_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// rolled pushes a green commit whose images are pins, lets the roller file
// its roll and answers the commit and the roll task.
func (w *rtWorld) rolled(message string, files map[string]string, pins rtPins) (sha, task string) {
	w.t.Helper()
	sha = w.push(message, files, "success", true)
	w.publishCommit(sha, pins)
	w.polls(2)
	t, ok, err := w.store.OpenRollTask(context.Background(), rtCode)
	if err != nil || !ok {
		w.t.Fatalf("no roll task for %s: %v %v\nlog: %s", sha, ok, err, w.logged())
	}
	return sha, t.ID
}

func (w *rtWorld) rollCommit(task string) (string, error) {
	w.t.Helper()
	var head string
	err := rtActivity(w.t, w.rtRunnerOf("", nil, nil), factoryd.ActivityRollCommit, &head, task)
	return head, err
}

func (w *rtWorld) forkFile(branch, path string) string {
	w.t.Helper()
	full := w.f.BotUser + "/ai-software-factory-code"
	got, _ := w.f.File(full, branch, path)
	return got
}

// RollCommit cuts the roll's branch on the bot's fork at the rolled commit
// and writes one commit that pins the new images and names the commit.
func TestRollCommitCutsTheBranchAtTheRolledCommitAndPinsItsImages(t *testing.T) {
	w := newRtWorld(t)
	next := w.pins.with(1, "att-1", "factory-gateway", "opencode-worker")
	sha, task := w.rolled("Keys are no longer blocked", map[string]string{"main.go": "package main // v2\n"}, next)
	head, err := w.rollCommit(task)
	if err != nil || head == "" {
		t.Fatalf("RollCommit = %q, %v", head, err)
	}
	branch := "factory/" + task
	wantRef := rtRegistry + "factory-gateway@" + next["factory-gateway"].digest("factory-gateway")
	for _, file := range []string{"k8s/factoryd.yaml", "k8s/deployment.yaml"} {
		if got := w.forkFile(branch, file); !strings.Contains(got, wantRef) {
			t.Fatalf("%s on the roll's branch does not pin %s:\n%s", file, wantRef, got)
		}
	}
	if got := w.forkFile(branch, "k8s/factoryd.yaml"); !strings.Contains(got, `value: "`+sha+`"`) {
		t.Fatalf("FACTORY_COMMIT is not %s:\n%s", sha, got)
	}
	if got := w.forkFile(branch, "main.go"); got != "package main // v2\n" {
		t.Fatalf("the branch lacks the rolled commit's code: %q", got)
	}
	if head2, err := w.rollCommit(task); err != nil || head2 != head {
		t.Fatalf("a second RollCommit = %q, %v; want the same head %q", head2, err, head)
	}
	rolls, err := w.store.TaskRolls(context.Background(), task)
	if err != nil || len(rolls) != 1 || !rolls[0].Committed {
		t.Fatalf("TaskRolls = %+v, %v; want one committed", rolls, err)
	}
	if got, _ := w.store.RollHead(context.Background(), task); got != head {
		t.Fatalf("RollHead = %q, want %q", got, head)
	}
}

// RollCommit refuses a task that is no roll task, and for good.
func TestRollCommitRefusesATaskThatIsNoRoll(t *testing.T) {
	w := newRtWorld(t)
	w.rtTask("t-agent", "webhook", "queued")
	_, err := w.rollCommit("t-agent")
	var app *temporal.ApplicationError
	if err == nil || !errors.As(err, &app) || !app.NonRetryable() || !strings.Contains(err.Error(), "is no roll task") {
		t.Fatalf("RollCommit = %v, want a non-retryable refusal", err)
	}
}

// openPull opens the roll's pull request from its branch, as the roll
// workflow does after RollCommit.
func (w *rtWorld) openPull(task string) int64 {
	w.t.Helper()
	pr, err := w.fj.CreatePullRequest(context.Background(), "sf", "ai-software-factory-code", w.f.BotUser+":factory/"+task, "main", "roll", "body")
	if err != nil {
		w.t.Fatal(err)
	}
	if err := w.store.SetTaskPR(context.Background(), task, pr.Number); err != nil {
		w.t.Fatal(err)
	}
	return pr.Number
}

// A newer green run folds into the open roll whose pull request is open:
// its request joins the task, the workflow is signalled and the commit reads
// pending. The next RollCommit closes the old pull request, cuts the branch
// again at the newer run and opens a fresh one.
func TestANewerRunFoldsIntoTheOpenRollAndRollCommitRefilesIt(t *testing.T) {
	w := newRtWorld(t)
	first, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, w.pins.with(1, "att-1", "factory-gateway"))
	head1, err := w.rollCommit(task)
	if err != nil {
		t.Fatal(err)
	}
	pr1 := w.openPull(task)

	next := w.pins.with(2, "att-2", "factory-gateway", "opencode-worker")
	second := w.push("two", map[string]string{"b.go": "package b\n"}, "success", true)
	w.publishCommit(second, next)
	w.polls(2)
	r, ok := w.request(second)
	if !ok || r.State != factoryd.RollOpened || r.TaskID != task {
		t.Fatalf("request of the newer run = %+v, %v; want folded into %s", r, ok, task)
	}
	if st, d := w.status(second); st != "pending" || !strings.Contains(d, "folded into roll task "+task) {
		t.Fatalf("status = %q %q", st, d)
	}
	if !strings.Contains(strings.Join(w.wf.signals, "\n"), task+" "+factoryd.SignalRollFolded) {
		t.Fatalf("signals = %v", w.wf.signals)
	}
	if un, _ := w.store.UncommittedRolls(context.Background(), task); len(un) != 1 || un[0].SHA != second {
		t.Fatalf("uncommitted = %+v, want the folded run alone", un)
	}

	head2, err := w.rollCommit(task)
	if err != nil || head2 == head1 || head2 == "" {
		t.Fatalf("RollCommit after the fold = %q, %v", head2, err)
	}
	if got := w.forkFile("factory/"+task, "k8s/factoryd.yaml"); !strings.Contains(got, `value: "`+second+`"`) || !strings.Contains(got, next["opencode-worker"].digest("opencode-worker")) {
		t.Fatalf("the branch is not cut at the newer run:\n%s", got)
	}
	cur, _, err := w.store.Task(context.Background(), task)
	if err != nil || cur.PRNumber == 0 || cur.PRNumber == pr1 {
		t.Fatalf("task pull request = %d, %v; want a fresh one, not #%d", cur.PRNumber, err, pr1)
	}
	if _, state, _, _ := w.fj.Issue(context.Background(), "sf", "ai-software-factory-code", pr1); state != "closed" {
		t.Fatalf("the superseded pull request is %q", state)
	}
	_ = first
}

// A roll whose newest run builds main's pins in every image has nothing to
// roll: its open pull request closes and the activity answers that.
func TestRollCommitEndsWithNothingToRollWhenTheCutBuildsMainsImages(t *testing.T) {
	w := newRtWorld(t)
	_, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, w.pins.with(1, "att-1", "factory-gateway"))
	if _, err := w.rollCommit(task); err != nil {
		t.Fatal(err)
	}
	pr := w.openPull(task)
	back := w.push("revert of one", map[string]string{"a.go": "package a // back\n"}, "success", true)
	w.publishCommit(back, w.pins)
	w.polls(2)
	if r, ok := w.request(back); !ok || r.TaskID != task {
		t.Fatalf("the run was not folded in: %+v, %v", r, ok)
	}
	_, err := w.rollCommit(task)
	if err == nil || !strings.Contains(err.Error(), "nothing to roll: the images of "+textutil.ShortSHA(back)+" are main's pins") {
		t.Fatalf("RollCommit = %v, want nothing to roll", err)
	}
	if _, state, _, _ := w.fj.Issue(context.Background(), "sf", "ai-software-factory-code", pr); state != "closed" {
		t.Fatalf("the roll's pull request is %q", state)
	}
}

// tweak merges an edit of a file the roll edits to main, as a human's merge
// would, its own check reported.
func (w *rtWorld) tweak() string {
	w.t.Helper()
	cur, _ := w.f.File(rtCode, "main", "k8s/deployment.yaml")
	sha := w.f.Commit(rtCode, "main", "k8s: raise the gateway's replicas", map[string]string{"k8s/deployment.yaml": cur + "# tweaked\n"})
	w.f.AddStatus(rtCode, sha, "ci / lint (push)", "success")
	return sha
}

// A run that predates a change to a file a roll edits waits: nothing is
// filed for it, the log says why once, and the next run that holds the
// change rolls.
func TestARunBehindAChangeToMainsFilesWaitsForOneThatHoldsIt(t *testing.T) {
	w := newRtWorld(t)
	next := w.pins.with(1, "att-1", "factory-gateway")
	old := w.push("feature", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(old, next)
	w.tweak()
	w.polls(3)
	if _, ok := w.request(old); ok {
		t.Fatalf("the run behind the change was judged\nlog: %s", w.logged())
	}
	if n := strings.Count(w.logged(), "predates a change on main to k8s/deployment.yaml"); n != 1 || !strings.Contains(w.logged(), "raise the gateway's replicas") {
		t.Fatalf("the wait was logged %d times: %s", n, w.logged())
	}
	newer := w.push("feature two", map[string]string{"b.go": "package b\n"}, "success", true)
	w.publishCommit(newer, next)
	w.polls(2)
	if r, ok := w.request(newer); !ok || r.State != factoryd.RollOpened {
		t.Fatalf("the run holding the change = %+v, %v", r, ok)
	}
}

// A run that died between writing the commit and recording it finds its own
// commit on the branch: it adopts it and records it, writing nothing new.
func TestRollCommitAdoptsItsOwnUnrecordedCommit(t *testing.T) {
	w := newRtWorld(t)
	_, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, w.pins.with(1, "att-1", "factory-gateway"))
	head, err := w.rollCommit(task)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.store.DB().ExecContext(context.Background(), `UPDATE roll_requests SET committed = false, head = NULL WHERE task_id = $1`, task); err != nil {
		t.Fatal(err)
	}
	got, err := w.rollCommit(task)
	if err != nil || got != head {
		t.Fatalf("RollCommit = %q, %v; want the adopted head %q", got, err, head)
	}
	if h, _ := w.store.RollHead(context.Background(), task); h != head {
		t.Fatalf("RollHead = %q, want %q", h, head)
	}
}

// A commit on the roll's branch that is not the one factoryd writes is
// refused for good: a roll adopts only its own.
func TestRollCommitRefusesABranchItDidNotWrite(t *testing.T) {
	w := newRtWorld(t)
	_, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, w.pins.with(1, "att-1", "factory-gateway"))
	if _, err := w.rollCommit(task); err != nil {
		t.Fatal(err)
	}
	w.f.Commit(w.f.BotUser+"/ai-software-factory-code", "factory/"+task, "a stranger's", map[string]string{"x.txt": "x\n"})
	_, err := w.rollCommit(task)
	if err == nil || !strings.Contains(err.Error(), "a roll adopts only the commit it writes on its cut") {
		t.Fatalf("RollCommit = %v", err)
	}
}

// An empty commit on the written one, the re-fire of the checks, holds what
// the roll wrote: RollCommit answers it as the head without writing again.
func TestRollCommitKeepsAnEmptyCommitOnItsWrite(t *testing.T) {
	w := newRtWorld(t)
	_, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, w.pins.with(1, "att-1", "factory-gateway"))
	written, err := w.rollCommit(task)
	if err != nil {
		t.Fatal(err)
	}
	empty := w.f.Commit(w.f.BotUser+"/ai-software-factory-code", "factory/"+task, "re-run the checks", map[string]string{})
	got, err := w.rollCommit(task)
	if err != nil || got != empty || got == written {
		t.Fatalf("RollCommit = %q, %v; want the empty commit %q over %q", got, err, empty, written)
	}
}
