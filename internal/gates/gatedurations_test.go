package gates_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A criteria gate whose proofs pod takes 2s to answer its log records the
// whole seconds of the proofs' run, with the sandbox's setup and the pod's
// start beside it.
func TestTheCriteriaGateRecordsHowLongItsProofsRan(t *testing.T) {
	r := newGateRig(t, gateRigCriteria(testCriterion("size_bound")), storedCriterion(1, "size_bound"))
	r.cluster.mu.Lock()
	r.cluster.logDelay = 2 * time.Second
	r.cluster.mu.Unlock()
	r.cluster.script(podRuns(proofLog(passCriterion(t, "size_bound", "Testsize_bound"))))
	if _, err := r.gate(); err != nil {
		t.Fatal(err)
	}
	step := r.timelineStep("gate_criteria")
	if s, _ := step["proofs_s"].(float64); s < 2 || s > 60 {
		t.Errorf("proofs_s = %v; want at least 2, the log's delay", step["proofs_s"])
	}
	for _, k := range []string{"sandbox_s", "pod_start_s"} {
		if v, ok := step[k].(float64); !ok || v < 0 {
			t.Errorf("%s = %v; want a count of seconds", k, step[k])
		}
	}
}

// A gate that ran no proofs has no sandbox, pod or run to time.
func TestTheCriteriaGateThatRanNoProofsRecordsNoDurations(t *testing.T) {
	r := newGateRig(t, gateRigCriteria(testCriterion("no_proof")))
	if _, err := r.gate(); err != nil {
		t.Fatal(err)
	}
	step := r.timelineStep("gate_criteria")
	for _, k := range []string{"sandbox_s", "pod_start_s", "proofs_s"} {
		if _, ok := step[k]; ok {
			t.Errorf("%s = %v; want none", k, step[k])
		}
	}
}

// A gate's wait step records the seconds it waited: none for a node with
// room, less than a poll's 10s, and for a full node at least the 10s of
// the wait's first poll.
func TestAGatesWaitStepRecordsHowLongItWaitedForANode(t *testing.T) {
	for _, tc := range []struct {
		name     string
		full     bool
		min, max float64
	}{{"room at once", false, 0, 9}, {"a full node", true, 10, 60}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, nil)
			g2Pods(t, r)
			nodes := &fillableNodes{}
			nodes.full.Store(tc.full)
			r.runner.Placer = &factoryd.Placer{Kube: nodes, Repos: func(context.Context) ([]factoryd.CIRepo, error) { return nil, nil },
				Need: r.runner.TrackNeed, Namespace: r.runner.SessionNamespace}
			g2ReproCard(r, "go test ./internal/x -run TestY")
			synctest.Test(t, func(t *testing.T) {
				time.AfterFunc(time.Second, func() { nodes.full.Store(false) })
				if _, err := r.activity(t.Context(), stepnames.ActivityAwaitRoom, r.task, time.Now()); err != nil {
					t.Fatal(err)
				}
			})
			if w, _ := r.timelineStep("gate_room")["wait_s"].(float64); w < tc.min || w > tc.max {
				t.Errorf("wait_s = %v; want %v to %v", w, tc.min, tc.max)
			}
		})
	}
}
