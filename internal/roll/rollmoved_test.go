package roll_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// When main's files moved past every run the roll holds, RollCommit ends the
// roll for good, names the moved file, and gives every request back with a
// success status, so the next run that holds main's files rolls its change.
func TestRollCommitEndsWhenMainsFilesMovedPastEveryRun(t *testing.T) {
	w := newRtWorld(t)
	sha, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, w.pins.with(1, "att-1", "factory-gateway"))
	w.tweak()
	_, err := w.rollCommit(task)
	if err == nil || !strings.Contains(err.Error(), "main changed k8s/deployment.yaml (") || !strings.Contains(err.Error(), "the next run that holds it rolls") {
		t.Fatalf("RollCommit = %v", err)
	}
	if _, ok := w.request(sha); ok {
		t.Fatal("the request stayed after the roll ended")
	}
	if st, d := w.status(sha); st != "success" || !strings.Contains(d, "held: main changed k8s/deployment.yaml") {
		t.Fatalf("status = %q %q", st, d)
	}
}

// A newer request the cut does not carry is taken back: its commit reads
// pending with the reason, and its request goes so the roller judges it again.
// Main's files are the first run's again after a revert, which the second
// run's own edit of them does not hold.
func TestRollCommitTakesBackANewerRequestTheCutDoesNotCarry(t *testing.T) {
	w := newRtWorld(t)
	original, _ := w.f.File(rtCode, "main", "k8s/deployment.yaml")
	first, task := w.rolled("one", map[string]string{"a.go": "package a\n"}, w.pins.with(1, "att-1", "factory-gateway"))
	if _, err := w.rollCommit(task); err != nil {
		t.Fatal(err)
	}
	w.openPull(task)
	second := w.push("two", map[string]string{"b.go": "package b\n", "k8s/deployment.yaml": original + "# edit\n"}, "success", true)
	w.publishCommit(second, w.pins.with(2, "att-2", "factory-gateway"))
	w.polls(2)
	if r, ok := w.request(second); !ok || r.TaskID != task {
		t.Fatalf("the second run did not fold in: %+v, %v\nlog: %s", r, ok, w.logged())
	}
	back := w.f.Commit(rtCode, "main", "revert the edit", map[string]string{"k8s/deployment.yaml": original})
	w.f.AddStatus(rtCode, back, "ci / lint (push)", "success")
	if _, err := w.rollCommit(task); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.request(second); ok {
		t.Fatal("the second request stayed")
	}
	if st, d := w.status(second); st != "pending" || !strings.Contains(d, "main's files changed since this commit") {
		t.Fatalf("status of the second run = %q %q", st, d)
	}
	if _, ok := w.request(first); !ok {
		t.Fatal("the carried request went")
	}
}

// A refused or failed roll card that stands keeps the ladder's one question:
// a second failure while it stands files no second card.
func TestAStandingRollFailedCardKeepsTheLadderToOneQuestion(t *testing.T) {
	w := newRtWorld(t)
	w.rtFailedAttempts("aaaaaaa5", 3)
	w.polls(2)
	if got := len(w.rtCards(factoryd.SourceRollFailed)); got != 1 {
		t.Fatalf("%d cards after the first ladder end", got)
	}
	w.rtFailedAttempts("bbbbbbb5", 3)
	w.polls(2)
	if got := len(w.rtCards(factoryd.SourceRollFailed)); got != 1 {
		t.Fatalf("%d roll-failed cards, want the standing one alone", got)
	}
	_ = context.Background
}
