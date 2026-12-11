package gates_test

import (
	"context"
	"sync"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// g6Workflows records the starts, signals and reopens of the task
// workflows, over the rig's noWorkflows.
type g6Workflows struct {
	factoryd.Workflows
	mu         sync.Mutex
	started    []string
	reopened   []string
	terminated []string
}

func (w *g6Workflows) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

func (w *g6Workflows) Reopen(_ context.Context, id, _ string, _ factoryd.TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reopened = append(w.reopened, id)
	return nil
}

func (w *g6Workflows) Terminate(_ context.Context, id, _, _ string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.terminated = append(w.terminated, id)
	return nil
}

func (w *g6Workflows) Alive(context.Context, string) (bool, error) { return false, nil }
