package factoryd

import (
	"context"
)

// recordingWorkflows records the starts, signals, reopens and routines'
// runs that reached the workflow layer.
type recordingWorkflows struct {
	starts      []string
	signals     []string
	reopens     []reopenCall
	routineRuns []RoutineRunInput
}

func (w *recordingWorkflows) Start(ctx context.Context, taskID string) error {
	w.starts = append(w.starts, taskID)
	return nil
}

func (w *recordingWorkflows) Signal(ctx context.Context, taskID, name string, sig TaskSignal) error {
	w.signals = append(w.signals, taskID)
	return nil
}

func (w *recordingWorkflows) Reopen(ctx context.Context, taskID, signal string, sig TaskSignal) error {
	w.reopens = append(w.reopens, reopenCall{taskID, signal, sig})
	return nil
}

func (w *recordingWorkflows) StartRoutineRun(ctx context.Context, in RoutineRunInput) error {
	w.routineRuns = append(w.routineRuns, in)
	return nil
}

func (w *recordingWorkflows) Terminate(context.Context, string, string, string) error { return nil }

func (w *recordingWorkflows) Alive(context.Context, string) (bool, error) { return true, nil }

func (w *recordingWorkflows) ExecutionStatus(context.Context, string, string) (string, error) {
	return ExecutionRunning, nil
}

func (w *recordingWorkflows) RunningRuns(context.Context) ([]RunningRun, error) { return nil, nil }
