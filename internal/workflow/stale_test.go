package workflow_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// staleWorld answers the sweep's reads from rows a test set.
type staleWorld struct {
	tasks  map[string]string   // task id -> status
	events map[string]struct { // task id -> its newest event
		kind string
		at   time.Time
	}
	dead  map[string]bool // task id -> the workflow is dead
	calls []string        // the signals the sweep pressed
}

func (w *staleWorld) ListTasksByStatus(_ context.Context, status string) ([]kernel.Task, error) {
	var out []kernel.Task
	for id, st := range w.tasks {
		if st == status {
			out = append(out, kernel.Task{ID: id, Status: st})
		}
	}
	return out, nil
}

func (w *staleWorld) NewestTaskEvents(_ context.Context, tasks []string) (map[string]kernel.Event, error) {
	out := map[string]kernel.Event{}
	for _, id := range tasks {
		if e, ok := w.events[id]; ok {
			out[id] = kernel.Event{Kind: e.kind, At: e.at}
		}
	}
	return out, nil
}

type staleWorkflows struct {
	factoryd.Workflows
	w *staleWorld
}

func (s staleWorkflows) Alive(_ context.Context, taskID string) (bool, error) {
	return !s.w.dead[taskID], nil
}

func (s staleWorkflows) Signal(ctx context.Context, taskID, name string, sig factoryd.TaskSignal) error {
	s.w.calls = append(s.w.calls, name)
	return nil
}

// StaleSweep nudges a card quiet past the window whose workflow is dead,
// never a live one, and never twice inside a window.
func TestStaleSweepNudgesQuietDeadCards(t *testing.T) {
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	w := &staleWorld{
		tasks: map[string]string{"t1900": "running", "t1901": "running"},
		events: map[string]struct {
			kind string
			at   time.Time
		}{
			"t1900": {"session_end", now.Add(-2 * factoryd.StaleWindow)},
			"t1901": {"session_end", now.Add(-time.Minute)},
		},
		dead: map[string]bool{"t1900": true},
	}
	nudged := map[string]time.Time{}
	factoryd.StaleSweep(context.Background(), w, staleWorkflows{w: w}, nil,
		func(_ context.Context, taskID string) (bool, error) { return w.dead[taskID], nil }, nudged)
	if len(w.calls) != 1 {
		t.Fatalf("nudges = %v, want the quiet dead card nudged once", w.calls)
	}
	// a card nudged a moment ago is left alone
	nudged["t1900"] = now.Add(-time.Minute)
	w.calls = nil
	factoryd.StaleSweep(context.Background(), w, staleWorkflows{w: w}, nil,
		func(_ context.Context, taskID string) (bool, error) { return w.dead[taskID], nil }, nudged)
	if len(w.calls) != 0 {
		t.Fatalf("nudges = %v, want none inside the window", w.calls)
	}
}
