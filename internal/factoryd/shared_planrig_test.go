package factoryd

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The plan rigs other parts' tests run: the harness on a plan card, the
// rigs of the filing, the switch and the rounds. Nothing here is a test.

func newPlanHarness(t *testing.T, results ...PlanResult) *planHarness {
	h := &planHarness{workflowHarness: newWorkflowHarness(t)}
	h.taskConfig = &TaskConfig{Process: "spec", Track: policy.TrackPlan, Class: "planner", Session: policy.SessionPlan, PlanShape: &testShape, Stages: testStages(),
		PlanSessionTime: 20 * time.Minute}
	fn := func(ctx context.Context, taskID, model string, pin int64, findings []string, room, added time.Duration, info []string, comments []int64, remaining time.Duration, roomWaited bool) (PlanResult, error) {
		h.plans, h.models, h.rooms, h.added = append(h.plans, findings), append(h.models, model), append(h.rooms, room), append(h.added, added)
		if len(info) > 0 {
			h.answers = append(h.answers, fmt.Sprintf("%s|%v", strings.Join(info, "|"), comments))
		}
		if err := h.fail[len(h.plans)]; err != nil {
			return PlanResult{}, err
		}
		return results[min(len(h.plans), len(results))-1], nil
	}
	h.env.OnActivity(ActivityRunPlan, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(fn).After(planSession)
	h.env.OnActivity(ActivityRequestPlan, mock.Anything, "t1", mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID string, revision int, pin int64) (PlanRef, error) {
			h.requests, h.pins = append(h.requests, revision), append(h.pins, pin)
			if h.requestPlan != nil {
				return h.requestPlan(taskID, revision)
			}
			if revision == 0 {
				revision = 1
			}
			ref := PlanRef{Revision: revision, SHA256: "sha-" + strconv.Itoa(revision)}
			switch {
			case h.refuse[revision] != nil:
				ref.Refused = h.refuse[revision]
			case h.file[revision]:
				ref.Filed = []int64{2, 3, 4}
			case h.answered[revision]:
				ref.Answered = true
			default:
				ref.Comment = int64(699 + revision)
			}
			return ref, nil
		})
	h.env.OnActivity(ActivityOpenPlanQuestions, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, revision int) (int, error) {
			h.asked = append(h.asked, revision)
			n := h.open[0]
			h.open = h.open[1:]
			if n == 0 {
				if h.answered == nil {
					h.answered = map[int]bool{}
				}
				h.answered[revision] = true
			}
			return n, nil
		})
	return h
}

type planHarness struct {
	*workflowHarness
	plans       [][]string // RunPlan's findings, per call
	models      []string
	rooms       []time.Duration // RunPlan's raise headroom, per call
	added       []time.Duration // RunPlan's agent time added to the cap at the scheduling, per call
	answers     []string        // RunPlan's answers and their comments, "|"-joined, per call with answers
	requests    []int
	pins        []int64          // RequestPlan's pins, per call
	file        map[int]bool     // the revisions RequestPlan files
	refuse      map[int][]string // the revisions RequestPlan refuses, with why
	answered    map[int]bool     // the revisions whose answers are all in: RequestPlan sends them back answered
	open        []int            // OpenPlanQuestions' answers, in order
	asked       []int            // the revisions OpenPlanQuestions was asked about
	requestPlan func(taskID string, revision int) (PlanRef, error)
	fail        map[int]error
}

var (
	testShape  = policy.PlanShape{MaxCards: 12, Foundation: true, Integration: true}
	testLimits = policy.Limits{AgentTime: 20 * time.Minute, Steps: 200}
)

// toPlanHarness is the plan harness on a direct coding card: RunSession
// answers sessions, the pull request's checks are green, Reconcile takes a
// minute. BecomePlan records its calls and answers become; a switch turns
// TaskConfig to the plan card's and zeroes the usage Reconcile reads, as
// the activity does.
func (h *planHarness) toPlanAfter(d time.Duration, sig TaskSignal) {
	h.env.RegisterDelayedCallback(func() { h.env.SignalWorkflow(SignalToPlan, sig) }, d)
}

const planSession = 5 * time.Minute

// planHarness is the workflow harness on a plan card: its RunPlan answers
// results in order, the calls in fail, from 1, failing with their error;
// RequestPlan answers what requestPlan returns when set,
// else revision n (1 for 0) refused with refuse[n] where set, filed as
// issues 2 to 4 where file[n], else waiting on its answers as comment
// 699+n; OpenPlanQuestions answers open in order.

// planHarness is the workflow harness on a plan card: its RunPlan answers
// results in order, the calls in fail, from 1, failing with their error;
// RequestPlan answers what requestPlan returns when set,
// else revision n (1 for 0) refused with refuse[n] where set, filed as
// issues 2 to 4 where file[n], else waiting on its answers as comment
// 699+n; OpenPlanQuestions answers open in order.
func TestPlanLoopFindingsCommentsAndClose(t *testing.T) {
	invalid := []string{"plan: no fenced json block in the last message"}
	h := newPlanHarness(t, PlanResult{Findings: invalid}, PlanResult{Revision: 1, SHA256: "sha-1"}, PlanResult{Revision: 2, SHA256: "sha-2"})
	h.signalAfter(2*time.Hour, SignalHumanComment, TaskSignal{Author: "alice", Body: "split the web card", Comment: 703})
	h.signalAfter(3*time.Hour, SignalHumanComment, TaskSignal{Author: "alice", Body: "a redelivered old remark", Comment: 699})
	h.signalAfter(4*time.Hour, SignalIssueClosed, TaskSignal{Author: "alice"})
	if final := h.run(t); final != "closed" || h.finals[0][1] != ReasonIssueClosed+" before the plan filed its cards" {
		t.Fatalf("finals %v", h.finals)
	}
	want := [][]string{nil, invalid, {"writer alice asked for changes to the plan: split the web card"}}
	if len(h.plans) != 3 || !slices.Equal(h.plans[0], want[0]) || !slices.Equal(h.plans[1], want[1]) || !slices.Equal(h.plans[2], want[2]) {
		t.Fatalf("RunPlan findings %q, want %q", h.plans, want)
	}
	if !slices.Equal(h.requests, []int{1, 2}) || len(h.escalated) != 0 {
		t.Fatalf("requests %v escalated %q", h.requests, h.escalated)
	}
	var ignored []string
	for _, s := range h.recorded {
		if s.step == "signal" && s.detail["signal"] == SignalHumanComment && s.detail["ignored"] != nil {
			ignored = append(ignored, fmt.Sprintf("%v %v", s.detail["comment"], s.detail["ignored"]))
		}
	}
	if !slices.Equal(ignored, []string{"699 older than the plan or question the planner answered"}) {
		t.Fatalf("ignored comments %q", ignored)
	}
}

func (h *planHarness) beforeSessionTime() {
	h.env.OnGetVersion("plan-session-time", workflow.DefaultVersion, versionPlanSessionTime).Return(workflow.DefaultVersion)
}
