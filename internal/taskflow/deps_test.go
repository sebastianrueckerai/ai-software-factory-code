package taskflow_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A closed dependency whose replan's revision carries its work on in no
// card asks with that fact. The human's answer that makes the card wait for
// another puts it back in its wait, and it starts once that card is done,
// with no dependencies_started: the answer started nothing.
func TestADependencyAnswerPutsTheCardBackInItsWait(t *testing.T) {
	closed := plans.Dependency{TaskID: "t-60", Issue: 60, Key: "release-e2e-binary", Status: "closed", Replan: &plans.DepReplan{Plan: 1, Revision: 19}}
	h := newRig(t, func(h *rig) {
		h.taskCfg = &activityio.TaskConfig{Process: "spec", Track: policy.TrackDirect, Class: policy.ClassCoder, Session: policy.SessionCode,
			Stages: rigStages(), Queue: policy.QueueNone, SupervisorTimeout: 30 * time.Minute, Dependencies: &policy.Dependencies{}}
		h.depStates = []plans.DepState{{Ended: &closed}, {Waiting: []int64{66}}, {}}
		h.sessionResults = []activityio.SessionResult{pushed("s1", "c1")}
		h.reviewResults = []gateresults.Review{{Verdict: "approve", Commit: "c1"}}
	})
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(stepnames.SignalCaseResolved, activityio.TaskSignal{Author: "sebastian", At: h.env.Now(),
			Case: &activityio.CaseSignal{CaseID: 701, Rung: 3, By: "sebastian",
				Res: cases.Resolution{Action: cases.ActSetDependency, Args: map[string]any{"task_id": "t1", "depends_on": "66"}}}})
	}, 30*time.Minute)
	h.signalAfter(time.Hour, plans.SignalDepEnded, activityio.TaskSignal{})
	h.signalAfter(4*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q; want done", final)
	}
	const ask = "dependency #60 (release-e2e-binary) ended closed, stopped for the replan of plan #1, whose revision 19 carries its work on in no card: close this card, or answer to start it anyway"
	if len(h.tripInputs) != 1 || h.tripInputs[0].Kind != casekinds.CaseDependencyClosed || h.asks[0] != ask {
		t.Fatalf("trips %+v; want the one closed-dependency ask %q", h.tripInputs, ask)
	}
	if h.depAsks != 3 || len(h.sessions) != 1 || slices.Contains(h.recorded, plans.StepDepsStarted) {
		t.Fatalf("%d dependency reads, %d sessions, steps %q; want three reads, then the one session, and no dependencies_started",
			h.depAsks, len(h.sessions), h.recorded)
	}
}
