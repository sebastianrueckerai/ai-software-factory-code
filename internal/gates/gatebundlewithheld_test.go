package gates_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// TestTheGateBundleWithholdsWhenTheTaskTokensAreUnreadable: the bundle the gate supervisor
// sends is scrubbed with the task's git tokens; when the tokens cannot be read the whole
// bundle is withheld, nothing unscrubbed leaves.
func TestTheGateBundleWithholdsWhenTheTaskTokensAreUnreadable(t *testing.T) {
	pp := storedCriterion(1, "c1")
	g := newGateRig(t, gateRigCriteria(testCriterion("c1")), pp)
	r := g.rig
	g.cluster.api.Put("/api/v1/namespaces/factory-agents-"+g.task+"/secrets/task-git", `{"data":{"k":"not base64!"}}`)
	// a pod that never starts keeps the gate's runner pod named for the supervisor while
	// the gate waits for it
	g.g5commit(map[string]string{pp.Path: pp.Code})
	g.cluster.script(podScript{status: `{"phase":"Pending"}`})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	var gateErr error
	go func() {
		defer close(done)
		_, gateErr = r.activity(ctx, stepnames.ActivityGateCriteria, g.task, g.pr, g.head, "")
	}()
	await(t, "the gate's runner pod", func() bool {
		select {
		case <-done:
			t.Logf("the gate ended early: %v", gateErr)
		default:
		}
		return len(g.cluster.created()) > 0
	})

	_, id, stop := g6liveRun(t, r)
	defer stop()
	alert, err := r.pg.InsertAlert(t.Context(), alerts.Alert{Kind: alerts.AlertGateBound, Source: stepnames.ActivityGateCriteria, TaskID: r.task, BoundS: 30})
	if err != nil {
		t.Fatal(err)
	}
	in := gateresults.GateSupervision{CanWait: true, CanRetry: true, Input: []any{"x"},
		Trip: gateresults.GateTrip{Activity: stepnames.ActivityGateCriteria, ActivityID: id, Attempt: 1, AlertID: alert,
			Started: time.Now().Add(-45 * time.Second), Bound: 30 * time.Second}}
	_, _ = run[gateresults.GateDecision](t, r, stepnames.ActivitySuperviseGate, r.task, in)
	calls := r.gateway.asked()
	if len(calls) == 0 {
		t.Fatal("the gate supervisor made no call")
	}
	var bundle map[string]any
	if err := json.Unmarshal([]byte(calls[len(calls)-1].user), &bundle); err != nil {
		t.Fatalf("bundle %s: %v", calls[len(calls)-1].user, err)
	}
	state, _ := bundle["state"].(map[string]any)
	if state == nil || state["withheld"] == nil {
		t.Fatalf("bundle state %v, want the bundle withheld", bundle["state"])
	}
	if in, _ := bundle["input"].(string); in != "" || bundle["timeline"] != nil || lastError(bundle) != "" {
		t.Fatalf("bundle %v, want input, timeline and last error withheld", bundle)
	}
	cancel()
	<-done
}

// lastError is the bundle's last error, "" when it is withheld or absent.
func lastError(bundle map[string]any) string {
	s, _ := bundle["last_error"].(string)
	return s
}
