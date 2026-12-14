package engine_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// Boot keeps only the namespaces of live work: a task that ended takes its
// namespace with it, an unknown one goes too, and the CI spawner's
// namespaces live across restarts.
func TestBootKeepsOnlyLiveTaskNamespaces(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 1, nil)
	base := time.Now()
	card := func(id, status string, issue int64) factoryd.Task {
		return factoryd.Task{ID: id, Kind: "agent", Track: "direct", Repository: repo,
			Status: status, CreatedAt: base, IssueNumber: issue}
	}
	for _, id := range []string{"t-running", "t-queued", "t-review", "t-done", "t-ghost", "ci-87"} {
		if err := w.kube.CreateNamespace(ctx, "factory-agents-"+id, map[string]string{"factory.ai/task": id}); err != nil {
			t.Fatal(err)
		}
	}
	w.task(card("t-running", "running", 1))
	w.task(card("t-queued", "queued", 2))
	w.task(card("t-review", "in-review", 3))
	w.task(card("t-done", "done", 4))
	w.r.BootSweep(ctx)
	live, err := w.kube.NamespacesByLabel(ctx, "factory.ai/task", "")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(live)
	want := []string{"factory-agents-ci-87", "factory-agents-t-queued", "factory-agents-t-running"}
	if !slices.Equal(live, want) {
		t.Fatalf("namespaces kept = %v, want %v: a ended task's namespace goes, the CI spawner's stays", live, want)
	}
}
