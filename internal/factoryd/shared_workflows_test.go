package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
)

// fakeWorkflows records workflow starts, signals and reopens.
type fakeWorkflows struct {
	started      []string
	signals      []string // "<task> <signal> <author> #<pr>: <body>"
	err          error    // returned by Signal when set
	signalFails  int      // Signal fails this many calls first
	onStart      func(taskID string)
	onReopen     func(taskID string) // runs on each reopen that started a run
	routineRuns  []RoutineRunInput
	reopens      []reopenCall // the reopens that started a run
	reopenFails  int          // Reopen fails this many calls first
	terminated   []string     // "<task> <reason>" per Terminate
	aliveErr     error
	terminateErr error             // returned by Terminate when set
	gone         map[string]bool   // tasks whose workflow does not run
	running      []RunningRun      // runs RunningRuns lists
	current      map[string]string // the run id each task runs now, when it is set
	lists        int               // RunningRuns calls
	// executionStatus is the status of a workflow execution, by
	// "<workflow id> <run id>"; one it does not name runs
	executionStatus map[string]string
}

func (w *fakeWorkflows) RunningRuns(ctx context.Context) ([]RunningRun, error) {
	w.lists++
	return w.running, nil
}

func (w *fakeWorkflows) Terminate(ctx context.Context, taskID, runID, reason string) error {
	if w.terminateErr != nil {
		return w.terminateErr
	}
	if now, ok := w.current[taskID]; ok && runID != "" && runID != now {
		return nil
	}
	w.terminated = append(w.terminated, taskID+" "+reason)
	return nil
}

func (w *fakeWorkflows) Alive(ctx context.Context, taskID string) (bool, error) {
	if w.aliveErr != nil {
		return false, w.aliveErr
	}
	return !w.gone[taskID], nil
}

func (w *fakeWorkflows) ExecutionStatus(ctx context.Context, workflowID, runID string) (string, error) {
	return cmp.Or(w.executionStatus[workflowID+" "+runID], ExecutionRunning), nil
}

// reopenCall is a Workflows.Reopen a fake took.
type reopenCall struct {
	taskID, signal string
	sig            TaskSignal
}

func (w *fakeWorkflows) Reopen(ctx context.Context, taskID, signal string, sig TaskSignal) error {
	if w.reopenFails > 0 {
		w.reopenFails--
		return errors.New("temporal down")
	}
	w.reopens = append(w.reopens, reopenCall{taskID, signal, sig})
	if w.onReopen != nil {
		w.onReopen(taskID)
	}
	return nil
}

func (w *fakeWorkflows) Start(ctx context.Context, taskID string) error {
	w.started = append(w.started, taskID)
	if w.onStart != nil {
		w.onStart(taskID)
	}
	return nil
}

func (w *fakeWorkflows) StartRoutineRun(ctx context.Context, in RoutineRunInput) error {
	w.routineRuns = append(w.routineRuns, in)
	return nil
}

func (w *fakeWorkflows) Signal(ctx context.Context, taskID, name string, sig TaskSignal) error {
	if w.signalFails > 0 {
		w.signalFails--
		return errors.New("temporal down")
	}
	if w.err != nil {
		return w.err
	}
	comment := ""
	if sig.Comment != 0 {
		comment = fmt.Sprintf(" c%d", sig.Comment)
	}
	w.signals = append(w.signals, fmt.Sprintf("%s %s %s #%d%s: %s", taskID, name, sig.Author, sig.PR, comment, sig.Body))
	return nil
}

func workflowsOf(in *Intake) *fakeWorkflows { return in.Workflows.(*fakeWorkflows) }
