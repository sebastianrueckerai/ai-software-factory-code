package harness_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
)

// The worker's stdout lines are the whole transport between any harness
// adapter and factoryd: an event with its detail, the result and the push
// request come out of a line as the worker wrote them.
func TestWorkerLinesCarryEventsAndTheResult(t *testing.T) {
	for _, in := range []harness.WorkerEnvelope{
		{Type: "event", Event: &harness.Event{Time: time.Date(2026, 9, 24, 12, 0, 0, 123, time.UTC), Kind: harness.EventToolCall,
			Detail: map[string]any{"tool": "bash", "exit_code": float64(0)}}},
		{Type: "result", Result: &harness.Result{Success: false, Summary: "start failed: clone: 502", Step: "clone", Transient: true}},
		{Type: "push", Push: &harness.PushRequest{Commit: "3f786850e387550fdab836ed7e6dc881de23001b", Own: 2}},
	} {
		line, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		var out harness.WorkerEnvelope
		if err := json.Unmarshal(line, &out); err != nil || !reflect.DeepEqual(out, in) {
			t.Errorf("%s line %s read back as %+v, %v", in.Type, line, out, err)
		}
	}
}
