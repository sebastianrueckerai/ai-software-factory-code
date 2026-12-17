package workflow_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"

	"go.temporal.io/sdk/client"
)

// fakeTemporal is the Temporal frontend the client side talks to, recording
// what the presses did and answering what a test set.
type fakeTemporal struct {
	client.Client
	started  []string
	signals  []string
	running  map[string]bool
	errStart error
	errSig   error
}

func (f *fakeTemporal) SignalWithStartWorkflow(_ context.Context, workflowID, signalName string, _ any, _ client.StartWorkflowOptions, _ any, _ ...any) (client.WorkflowRun, error) {
	if !f.running[workflowID] {
		f.started = append(f.started, workflowID)
		f.running[workflowID] = true
	}
	if f.errStart != nil {
		return nil, f.errStart
	}
	f.signals = append(f.signals, workflowID+" "+signalName)
	return nilRun{}, nil
}

func (f *fakeTemporal) SignalWorkflow(_ context.Context, workflowID, _ string, _ string, _ any) error {
	if f.errSig != nil {
		return f.errSig
	}
	f.signals = append(f.signals, workflowID+" pressed")
	return nil
}

type nilRun struct{ client.WorkflowRun }

func (nilRun) Get(context.Context, any) error { return nil }

// A signal to a dead workflow starts it, so a merge or a close is never
// lost; a press the frontend refuses is retried once and no more.
func TestSignalStartsADeadWorkflowAndRetriesOnce(t *testing.T) {
	ft := &fakeTemporal{running: map[string]bool{}}
	wf := factoryd.TemporalWorkflows{Client: ft}
	if err := wf.Signal(context.Background(), cardID, stepnames.SignalPRMerged, activityio.TaskSignal{Author: "sebastian"}); err != nil {
		t.Fatalf("Signal: %v", err)
	}
	if len(ft.started) != 1 || ft.started[0] != kernel.WorkflowID(cardID) {
		t.Fatalf("starts = %v, want the dead run started once", ft.started)
	}
	if len(ft.signals) != 1 {
		t.Fatalf("signals = %v, want the merge pressed once", ft.signals)
	}
	// the press that the frontend refuses twice ends after one retry, its
	// refusal swallowed: the heal re-presses a lost press
	ft.errSig = context.DeadlineExceeded
	if err := wf.Signal(context.Background(), cardID, stepnames.SignalPRMerged, activityio.TaskSignal{Author: "sebastian"}); err != nil {
		t.Fatalf("Signal: %v", err)
	}
	if len(ft.signals) != 2 {
		t.Fatalf("signals = %d, want the second press and its one retry", len(ft.signals))
	}
}
