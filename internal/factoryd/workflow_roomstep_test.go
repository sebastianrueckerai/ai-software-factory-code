package factoryd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

// A card of 50 minutes, 42 used, waits 3 hours in the room step. The
// session's window is the 150 minutes the card's agent time gives it, not
// shortened by the wait, and the 50 minute cap does not end the card: no
// clock of the card ran in the step.
func TestTheRoomWaitIsAStepBeforeTheSessionAndRunsNoClockOfTheCard(t *testing.T) {
	cfg := testWorkflowConfig
	cfg.MaxSessions, cfg.WallClockCap = 4, 50*time.Minute
	h := newWorkflowHarness(t, TaskWorkflow{Config: func() WorkflowConfig { return cfg }})
	h.state = RunState{Status: "running", Usage: TaskUsage{AgentTime: 42 * time.Minute, Attempts: 3, ExtraTime: 10 * time.Minute}}
	order := h.activityOrder()
	h.env.OnActivity(ActivityAwaitRoom, mock.Anything, "t1").After(3 * time.Hour).Return(nil)
	h.env.OnActivity(ActivityRunSession, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, in SessionInput) (SessionResult, error) {
			h.sessions = append(h.sessions, in)
			h.windows = append(h.windows, activity.GetInfo(ctx).StartToCloseTimeout)
			return pushed("s4", "c4"), nil
		})
	h.onChecks(ChecksResult{State: ChecksSuccess})
	h.signalAfter(6*time.Hour, SignalPRMerged, TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(t); final != "done" {
		t.Fatalf("final = %q, finals %v", final, h.finals)
	}
	i := slices.Index(*order, ActivityAwaitRoom)
	if i < 0 || i+1 >= len(*order) || (*order)[i+1] != ActivityRunSession || slices.Contains((*order)[i+2:], ActivityAwaitRoom) {
		t.Fatalf("activities %q, want one AwaitRoom right before the one RunSession", *order)
	}
	if len(h.sessions) != 1 || !h.sessions[0].RoomWaited || h.windows[0] != 150*time.Minute {
		t.Fatalf("sessions %+v, windows %v; want one session that waited for room, with the window of 150m", h.sessions, h.windows)
	}
}

// A session activity that finds its room gone ends with errRoomLost and
// no result: the card waits for room again and schedules the session
// again, once, with no attempt spent.
func TestASessionThatLostItsRoomWaitsForRoomAgain(t *testing.T) {
	h := newWorkflowHarness(t)
	order := h.activityOrder()
	calls := 0
	h.env.OnActivity(ActivityRunSession, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, in SessionInput) (SessionResult, error) {
			h.sessions = append(h.sessions, in)
			if calls++; calls == 1 {
				return SessionResult{}, temporal.NewNonRetryableApplicationError("waits for a node: no node has 4Gi of memory free", errRoomLost, nil)
			}
			return pushed("s1", "c1"), nil
		})
	h.onChecks(ChecksResult{State: ChecksSuccess})
	h.signalAfter(3*time.Hour, SignalPRMerged, TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(t); final != "done" {
		t.Fatalf("final = %q, finals %v", final, h.finals)
	}
	var seq []string
	for _, a := range *order {
		if a == ActivityAwaitRoom || a == ActivityRunSession {
			seq = append(seq, a)
		}
	}
	if want := []string{ActivityAwaitRoom, ActivityRunSession, ActivityAwaitRoom, ActivityRunSession}; !slices.Equal(seq, want) {
		t.Fatalf("room and session activities %q, want %q", seq, want)
	}
	if h.sessions[0].Attempt != h.sessions[1].Attempt {
		t.Fatalf("attempts %d then %d, want the same: the lost room spent none", h.sessions[0].Attempt, h.sessions[1].Attempt)
	}
}

// A run from before the step has no AwaitRoom in its sequence and its
// session activity waits for the room itself.
func TestARunFromBeforeTheRoomStepHasNoRoomStep(t *testing.T) {
	h := newWorkflowHarness(t)
	h.env.OnGetVersion("room-step", workflow.DefaultVersion, versionRoomStep).Return(workflow.DefaultVersion)
	order := h.activityOrder()
	h.onSessions(pushed("s1", "c1"))
	h.onChecks(ChecksResult{State: ChecksSuccess})
	h.signalAfter(3*time.Hour, SignalPRMerged, TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(t); final != "done" {
		t.Fatalf("final = %q, finals %v", final, h.finals)
	}
	if slices.Contains(*order, ActivityAwaitRoom) || h.sessions[0].RoomWaited {
		t.Fatalf("activities %q, RoomWaited %v; want no room step", *order, h.sessions[0].RoomWaited)
	}
}

// The planner's session and the report session wait in the step too.
func TestThePlannerAndTheReportSessionWaitInTheRoomStep(t *testing.T) {
	p := newPlanHarness(t, PlanResult{Revision: 1, SHA256: "sha-1"})
	p.file = map[int]bool{1: true}
	porder := p.activityOrder()
	if final := p.run(t); final != "done" {
		t.Fatalf("plan finals %v", p.finals)
	}
	if i := slices.Index(*porder, ActivityRunPlan); i < 1 || (*porder)[i-1] != ActivityAwaitRoom {
		t.Fatalf("plan activities %q, want AwaitRoom right before RunPlan", *porder)
	}
	h := newWorkflowHarness(t)
	h.state.Report = true
	rorder := h.activityOrder()
	h.env.OnActivity(ActivityRunReport, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(ReportResult{}, nil)
	h.run(t)
	if i := slices.Index(*rorder, ActivityRunReport); i < 1 || (*rorder)[i-1] != ActivityAwaitRoom {
		t.Fatalf("report activities %q, want AwaitRoom right before RunReport", *rorder)
	}
}

// A run recorded on a dev server with the room step replays: the recording
// holds the room-step marker and AwaitRoom right before RunSession, and the
// replay schedules the same activities.
func TestWorkflowReplaysARunRecordedWithTheRoomStep(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "devserver-room-step.json"))
	if err != nil {
		t.Fatal(err)
	}
	base, err := client.HistoryFromJSON(bytes.NewReader(data), client.HistoryJSONOptions{})
	if err != nil {
		t.Fatal(err)
	}
	marked := false
	var recorded []string
	for _, e := range base.Events {
		if id := e.GetMarkerRecordedEventAttributes().GetDetails()["change-id"].GetPayloads(); len(id) == 1 && string(id[0].GetData()) == `"room-step"` {
			marked = true
		}
		if name := e.GetActivityTaskScheduledEventAttributes().GetActivityType().GetName(); name != "" {
			recorded = append(recorded, name)
		}
	}
	if i := slices.Index(recorded, ActivityAwaitRoom); !marked || i < 0 || recorded[i+1] != ActivityRunSession {
		t.Fatalf("the recording has the room-step marker %v and activities %q; want the marker and AwaitRoom right before RunSession", marked, recorded)
	}
	var got []string
	replaySplice(t, base.Events, &activitiesSeen{got: &got})
	if !slices.Equal(got, recorded) {
		t.Fatalf("the replay scheduled %q, the recording %q", strings.Join(got, " "), strings.Join(recorded, " "))
	}
}
