package roll_test

import (
	"strings"
	"testing"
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
