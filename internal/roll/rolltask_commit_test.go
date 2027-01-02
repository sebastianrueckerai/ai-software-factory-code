package roll_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/roll"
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

// checksOf adds a running run of the pull request's checks on head.
func (w *rtWorld) checksOf(pr int64, head string) *forgetest.Run {
	w.t.Helper()
	return w.f.AddRun(rtCode, forgetest.Run{Event: "pull_request", CommitSHA: head, EventPayload: fmt.Sprintf(`{"number":%d}`, pr), Status: "running"})
}

// A newer run joins the roll, and the factory closes its pull request for a
// fresh one: the closed one's checks are cancelled and give their node back,
// and the fresh one's run on.
func TestTheChecksOfASupersededRollPullRequestAreCancelled(t *testing.T) {
	w := newRtWorld(t)
	_, task := w.rolled("one", map[string]string{"one.go": "package main\n"}, w.pins.with(1, "att-1", "factory-gateway"))
	head, err := w.rollCommit(task)
	if err != nil {
		t.Fatal(err)
	}
	pr := w.openPull(task)
	first := w.checksOf(pr, head)

	newer, _ := w.rolled("two", map[string]string{"two.go": "package main\n"}, w.pins.with(2, "att-2", "factory-gateway"))
	head, err = w.rollCommit(task)
	if err != nil || w.f.Issue(rtCode, pr).State != "closed" {
		t.Fatalf("RollCommit on %s = %v, the first pull request is %s; want it closed", newer, err, w.f.Issue(rtCode, pr).State)
	}
	if first.Status != "cancelled" || first.Cancels != 1 {
		t.Errorf("the superseded pull request's run is %s after %d cancels, want cancelled by one", first.Status, first.Cancels)
	}

	card, _, err := w.store.Task(t.Context(), task)
	if err != nil || card.PRNumber == pr {
		t.Fatalf("the roll names pull request #%d, %v; want a fresh one", card.PRNumber, err)
	}
	fresh := w.checksOf(card.PRNumber, head)
	if _, err := w.rollCommit(task); err != nil || fresh.Status != "running" {
		t.Fatalf("the open pull request's run is %s, %v; want it running", fresh.Status, err)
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
	if r, ok := w.request(newer); !ok || r.State != roll.RollOpened {
		t.Fatalf("the run holding the change = %+v, %v", r, ok)
	}
}

// Two changes merge while a roll is open, and the roll merges after them.
// The factoryd it starts marks the roll's merge with a status of its own. The
// run of the newer change rolls as soon as its images are green, cut at the
// roll's merge, and its pins replace the roll's; the older change's run waits.
func TestTheRunBelowARollsMergeRollsFromThatMerge(t *testing.T) {
	w := newRtWorld(t)
	live := w.pins.with(1, "att-1", "factory-gateway")
	base := w.push("base", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(base, live)
	w.f.SetBranch(rtCode, "roll", base)
	pin := w.f.Commit(rtCode, "roll", "roll the base's images", rtManifests(live, base))
	older := w.push("older", map[string]string{"b.go": "package b\n"}, "running", false)
	newer := w.push("newer", map[string]string{"c.go": "package c\n"}, "running", false)
	merge := w.f.CommitMerge(rtCode, "main", "Merge the roll", rtManifests(live, base), newer, pin)
	w.f.AddStatus(rtCode, merge, "factory/upstream", "success")
	w.polls(2)

	w.publishCommit(older, w.pins.with(2, "att-2", "factory-gateway"))
	w.f.AddStatus(rtCode, older, rtGreen, "success")
	w.polls(2)
	if r, ok := w.request(older); ok || !strings.Contains(w.logged(), older+") predates a change on main") {
		t.Fatalf("the older run = %+v, %v; want it waiting\nlog: %s", r, ok, w.logged())
	}

	next := w.pins.with(3, "att-3", "factory-gateway")
	w.publishCommit(newer, next)
	w.f.AddStatus(rtCode, newer, rtGreen, "success")
	w.polls(2)
	r, ok := w.request(newer)
	if !ok || r.State != roll.RollOpened || strings.Contains(w.logged(), newer+") predates") {
		t.Fatalf("the newer run = %+v, %v; want it rolled without a wait\nlog: %s", r, ok, w.logged())
	}
	head, err := w.rollCommit(r.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if parents, err := w.fj.CommitParents(t.Context(), w.f.BotUser, "ai-software-factory-code", head); err != nil || len(parents) != 1 || parents[0] != merge {
		t.Fatalf("the roll's commit is on %v, %v; want the roll's merge %s", parents, err, merge)
	}
	for path, want := range rtManifests(next, newer) {
		if got := w.forkFile("factory/"+r.TaskID, path); got != want {
			t.Errorf("%s on the roll's branch:\n%s\nwant\n%s", path, got, want)
		}
	}
}

// A merge after the run changes code and a manifest a roll edits: the run
// waits, whatever status factoryd posts on that merge.
func TestARunBehindACodeChangeThatEditsAManifestWaits(t *testing.T) {
	w := newRtWorld(t)
	old := w.push("feature", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(old, w.pins.with(1, "att-1", "factory-gateway"))
	cur, _ := w.f.File(rtCode, "main", "k8s/deployment.yaml")
	merge := w.push("a flag and its manifest", map[string]string{"b.go": "package b\n", "k8s/deployment.yaml": cur + "# a new flag\n"}, "running", false)
	w.f.AddStatus(rtCode, merge, "factory/upstream", "success")
	w.polls(3)
	if r, ok := w.request(old); ok || !strings.Contains(w.logged(), old+") predates a change on main to k8s/deployment.yaml") {
		t.Fatalf("the run behind the manifest change = %+v, %v; want it waiting\nlog: %s", r, ok, w.logged())
	}
}
