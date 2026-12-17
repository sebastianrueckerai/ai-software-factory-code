package roll_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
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
	err := rtActivity(w.t, w.rtRunnerOf("", nil, nil), stepnames.ActivityRollCommit, &head, task)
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

// OpenPull opens the roll's pull request from its branch, as the roll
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
