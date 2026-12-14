package factoryd

import (
	"bytes"
	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"google.golang.org/protobuf/types/known/timestamppb"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Recorded histories (devserver-*.json and any history-*.json) replay against today's
// workflow. The newest input of each activity decodes into today's activity of that
// name. A recording with a renamed first activity fails with a nondeterminism error.
func TestWorkflowReplaysDevServerHistories(t *testing.T) {
	files, _ := filepath.Glob("testdata/devserver-*.json")
	live, _ := filepath.Glob("testdata/history-*.json")
	files = append(files, live...)
	if len(files) == 0 {
		t.Fatal("no dev server histories")
	}
	newest := map[string]recordedInput{}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			replayHistory(t, f)
			newestInputs(newest, filepath.Base(f), loadHistory(t, f))
			renamed := loadHistory(t, f)
			if err := withDrainedMarker(renamed); err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(renamed.Events, func(e *historypb.HistoryEvent) bool { return e.GetActivityTaskScheduledEventAttributes() != nil })
			renamed.Events[i].GetActivityTaskScheduledEventAttributes().ActivityType.Name = "NoSuchActivity"
			if err := replayEvents(renamed); err == nil || !strings.Contains(err.Error(), "NoSuchActivity") {
				t.Fatalf("replay of a renamed activity = %v, want a nondeterminism error naming it", err)
			}
		})
	}
	if bad := undecodableInputs(newest, activityParams(), retyped); len(bad) != 0 {
		t.Fatalf("recorded inputs the worker cannot decode: %q", bad)
	}
}

// A history recorded before the cases gate carries no marker for it, and
// the workflow's minimum for the change refuses it with the version error:
// the replay of such a run is no longer possible.
func TestReplayOfAHistoryWithoutTheCasesMarkerIsRefused(t *testing.T) {
	f := "testdata/unmarked-t-104cc3af2bbb-gate-escalate-closed.json"
	hist := loadHistory(t, f)
	if err := withDrainedMarker(hist); err != nil {
		t.Fatal(err)
	}
	if err := replayEvents(hist); err == nil || !strings.Contains(err.Error(), `Workflow code removed support of version -1. for "cases" changeID. The oldest supported version is 1`) {
		t.Fatalf("replay error = %v, want the version error of the cases change", err)
	}
}

// The newest GateAudit input decides. An input recorded with the old pin fails while
// undeclared. Once declared, the workflow waits for a history after the declaration, and
// an input still with the pin fails again.
func TestUndecodableInputsDecodeTheNewestInput(t *testing.T) {
	audit := func(id int64, at time.Time, last any) *historypb.History {
		input, err := converter.GetDefaultDataConverter().ToPayloads("t1", PullRequest{Number: 9, URL: "https://git.example/sf/repo/pulls/9"}, "c1", last)
		if err != nil {
			t.Fatal(err)
		}
		return &historypb.History{Events: []*historypb.HistoryEvent{{EventId: id, EventTime: timestamppb.New(at), EventType: enumspb.EVENT_TYPE_ACTIVITY_TASK_SCHEDULED,
			Attributes: &historypb.HistoryEvent_ActivityTaskScheduledEventAttributes{ActivityTaskScheduledEventAttributes: &historypb.ActivityTaskScheduledEventAttributes{
				ActivityType: &commonpb.ActivityType{Name: ActivityGateAudit}, Input: input}}}}}
	}
	day := time.Date(2026, 10, 15, 6, 0, 0, 0, time.UTC)
	pinFails := []string{"pin.json event 5: GateAudit argument 4 does not decode into factoryd.GateResults: unable to decode: json: cannot unmarshal number into Go value of type factoryd.GateResults"}
	for _, tc := range []struct {
		name           string
		pinAt, gatesAt time.Time
		retyped        []retype
		want           []string
	}{
		{"undeclared", day, day.Add(-time.Hour), nil, pinFails},
		{"declared", day, day.Add(-time.Hour), []retype{{ActivityGateAudit, "5c250e7", day.Add(time.Hour)}}, nil},
		{"declared before a newer pin", day, day.Add(-time.Hour), []retype{{ActivityGateAudit, "5c250e7", day.Add(-time.Minute)}}, pinFails},
		{"refreshed", day, day.Add(time.Hour), nil, nil},
	} {
		newest := map[string]recordedInput{}
		newestInputs(newest, "pin.json", audit(5, tc.pinAt, int64(656)))
		newestInputs(newest, "gates.json", audit(7, tc.gatesAt, GateResults{Pin: 656}))
		if got := undecodableInputs(newest, activityParams(), tc.retyped); !slices.Equal(got, tc.want) {
			t.Errorf("%s: undecodable = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Runs restarted at closing, recorded before the move to closing stored its end, hold no end
// in the Reconcile answer. The replay schedules the activities the recording did. A plain
// card's Finish fails it for the interrupted completion, and a report card runs its report.
func TestWorkflowReplaysRunsRestartedAtClosing(t *testing.T) {
	for _, tc := range []struct {
		file   string
		calls  []string
		finish string
	}{
		{"devserver-closing-restart.json", []string{ActivityTaskConfig, ActivityEnsureIssue, ActivityReconcile, ActivityFinish},
			`"t1"` + "\n" + `"failed"` + "\n" + `"completion resumed after an interrupted run"`},
		{"devserver-report-closing-restart.json", []string{ActivityTaskConfig, ActivityEnsureIssue, ActivityReconcile, ActivitySetState, ActivityFinish},
			`"t1"` + "\n" + `"failed"` + "\n" + `"set running: task t1 is closing, cannot move to running"`},
	} {
		t.Run(tc.file, func(t *testing.T) {
			hist := loadHistory(t, filepath.Join("testdata", tc.file))
			calls, inputs := scheduledActivities(hist)
			if !slices.Equal(calls, tc.calls) || inputs[len(inputs)-1] != tc.finish {
				t.Fatalf("the recording schedules %q, its Finish %q; want %q and %q", calls, inputs[len(inputs)-1], tc.calls, tc.finish)
			}
			st := reconciled(t, hist)
			if _, stored := st["ClosingFinal"]; st["Status"] != "closing" || stored {
				t.Fatalf("the recorded Reconcile answer %v: want a closing card with no stored end", st)
			}
			var got, gotInputs []string
			replaySplice(t, hist.Events, &activitiesSeen{got: &got, inputs: &gotInputs})
			if !slices.Equal(got, calls) || !slices.Equal(gotInputs, inputs) {
				t.Fatalf("the replay scheduled %q with %q, the recording %q with %q", got, gotInputs, calls, inputs)
			}
		})
	}
}

// A report card's run restarted at an open stop, recorded on a dev server
// before the change: it ran the report at once, and the replay schedules
// the activities it recorded with the inputs it recorded.
func TestWorkflowReplaysAReportRestartedAtAnOpenStopFromBefore(t *testing.T) {
	hist := loadHistory(t, filepath.Join("testdata", "devserver-report-open-stop.json"))
	calls, inputs := scheduledActivities(hist)
	want := []string{ActivityTaskConfig, ActivityEnsureIssue, ActivityReconcile, ActivitySetState, ActivityRunReport, ActivityFinish}
	if !slices.Equal(calls, want) {
		t.Fatalf("the recording schedules %q, want %q", calls, want)
	}
	if st := reconciled(t, hist); st["Report"] != true || st["Status"] != "waiting-human" || st["Question"] == "" {
		t.Fatalf("the recorded Reconcile answer %v: want a report card waiting at its stop", st)
	}
	var got, gotInputs []string
	replaySplice(t, hist.Events, &activitiesSeen{got: &got, inputs: &gotInputs})
	if !slices.Equal(got, calls) || !slices.Equal(gotInputs, inputs) {
		t.Fatalf("the replay scheduled %q with %q, the recording %q with %q", got, gotInputs, calls, inputs)
	}
}

// A report run whose gate supervisor escalated, recorded on a dev server
// before the change: it failed with the escalation, and the replay
// schedules the activities it recorded with the inputs it recorded.
func TestWorkflowReplaysAReportGateEscalationFromBefore(t *testing.T) {
	hist := loadHistory(t, filepath.Join("testdata", "devserver-report-gate-escalate.json"))
	calls, inputs := scheduledActivities(hist)
	want := []string{ActivityTaskConfig, ActivityEnsureIssue, ActivityReconcile, ActivitySetState, ActivityRunReport, ActivitySuperviseGate, ActivityFinish}
	finish := `"t1"` + "\n" + `"failed"` + "\n" + `"The gate supervisor stopped RunReport (attempt 1) past its bound of 10m0s: the report session's pod waits for an image it cannot pull\nRecommendation: check the registry pull secret"`
	if !slices.Equal(calls, want) || inputs[len(inputs)-1] != finish {
		t.Fatalf("the recording schedules %q, its Finish %q; want %q and %q", calls, inputs[len(inputs)-1], want, finish)
	}
	if st := reconciled(t, hist); st["Report"] != true {
		t.Fatalf("the recorded Reconcile answer %v: want a report card", st)
	}
	var got, gotInputs []string
	replaySplice(t, hist.Events, &activitiesSeen{got: &got, inputs: &gotInputs})
	if !slices.Equal(got, calls) || !slices.Equal(gotInputs, inputs) {
		t.Fatalf("the replay scheduled %q with %q, the recording %q with %q", got, gotInputs, calls, inputs)
	}
}

// A roll recorded before the change, whose RollCommit failed with a terminal error, replays on
// today's code. The test refuses a recording without that failure.
func TestWorkflowReplaysARollRecordedBeforeNothingToRoll(t *testing.T) {
	f := "testdata/devserver-roll-commit-failed.json"
	hist := loadHistory(t, f)
	failed := false
	for _, e := range hist.Events {
		if a := e.GetActivityTaskFailedEventAttributes(); a != nil && strings.Contains(a.GetFailure().GetMessage(), "the next run that holds it rolls") {
			failed = true
		}
	}
	if !failed {
		t.Fatal("the recording holds no failed RollCommit")
	}
	replayHistory(t, f)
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

// A run recorded on a dev server before the change, whose issue step refused a card with no
// issue while a close was pending, replays on today's code. The test refuses a history that
// stops before the issue step.
func TestWorkflowReplaysAHistoryRecordedBeforeTheEnsureIssueClose(t *testing.T) {
	f := "testdata/devserver-ensure-issue-refused.json"
	hist := loadHistory(t, f)
	var failed bool
	for _, e := range hist.Events {
		if a := e.GetActivityTaskFailedEventAttributes(); a != nil && strings.Contains(a.GetFailure().GetMessage(), "has no linked issue") {
			failed = true
		}
	}
	if !failed {
		t.Fatal("the recording holds no failed EnsureIssue: it never reaches the issue step")
	}
	replayHistory(t, f)
}
