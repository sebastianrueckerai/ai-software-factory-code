package roll_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A green push run whose images differ from main's pins files one roll task
// that names the changed images, and the roller files nothing twice.
func TestARollerFilesOneRollTaskForACommitWithNewImages(t *testing.T) {
	w := newRtWorld(t)
	next := w.pins.with(1, "att-1", "factory-gateway")
	sha := w.push("Keys are no longer blocked", map[string]string{"main.go": "package main // v2\n"}, "success", true)
	w.publishCommit(sha, next)
	w.polls(2)

	ctx := context.Background()
	task, open, err := w.store.OpenRollTask(ctx, rtCode)
	if err != nil || !open {
		t.Fatalf("OpenRollTask = %v, %v, %v; want the filed roll task\nlog: %s", task.ID, open, err, w.logged())
	}
	if task.Source != factoryd.SourceRoll || task.SHA != sha {
		t.Fatalf("task source %q sha %q, want roll at %s", task.Source, task.SHA, sha)
	}
	if !strings.Contains(task.Objective, "factoryd") || !strings.Contains(task.Objective, "gateway") {
		t.Fatalf("objective %q does not name factoryd and gateway", task.Objective)
	}
	if got := len(w.rolls()); got != 1 {
		t.Fatalf("%d roll requests, want 1", got)
	}
	if len(w.wf.started) != 1 {
		t.Fatalf("workflows started %v, want one", w.wf.started)
	}
}
