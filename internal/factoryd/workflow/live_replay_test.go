package workflow_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	taskqueuepb "go.temporal.io/api/taskqueue/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
	"google.golang.org/protobuf/proto"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The histories in testdata/live are recorded runs of the live cluster,
// one per distinct sequence of commands. Each replays unchanged against
// today's workflows, and the input of each scheduled activity decodes into
// the argument types its registered activity takes today.
func TestLiveHistoriesReplayUnchanged(t *testing.T) {
	files, _ := filepath.Glob("testdata/live/*.json")
	if len(files) == 0 {
		t.Fatal("no live histories")
	}
	params := registeredParams()
	dc := converter.GetDefaultDataConverter()
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			hist := liveHistory(t, f)
			if err := replayLive(hist); err != nil {
				t.Fatal(err)
			}
			for _, e := range hist.Events {
				a := e.GetActivityTaskScheduledEventAttributes()
				if a == nil {
					continue
				}
				name := a.GetActivityType().GetName()
				args, ok := params[name]
				if !ok {
					t.Errorf("event %d: no activity %s is registered", e.EventId, name)
					continue
				}
				for i, p := range a.GetInput().GetPayloads()[:min(len(a.GetInput().GetPayloads()), len(args))] {
					if err := dc.FromPayload(p, reflect.New(args[i]).Interface()); err != nil {
						t.Errorf("event %d: %s argument %d does not decode into %s: %v", e.EventId, name, i+1, args[i], err)
					}
				}
			}
		})
	}
}

// A history whose first activity has another name fails the replay, so a
// pass of the test above means the commands matched.
func TestALiveHistoryWithARenamedActivityFailsTheReplay(t *testing.T) {
	files, _ := filepath.Glob("testdata/live/*.json")
	for _, f := range files {
		hist := liveHistory(t, f)
		i := slices.IndexFunc(hist.Events, func(e *historypb.HistoryEvent) bool {
			return e.GetActivityTaskScheduledEventAttributes() != nil
		})
		if i < 0 {
			continue
		}
		hist.Events[i].GetActivityTaskScheduledEventAttributes().ActivityType.Name = "NoSuchActivity"
		if err := replayLive(hist); err == nil || !strings.Contains(err.Error(), "NoSuchActivity") {
			t.Errorf("%s: replay of a renamed activity = %v, want an error naming it", filepath.Base(f), err)
		}
	}
}

// The live run of a prover from before its case failed on its RunReport.
// The same history with that RunReport answering Unproved, as a worker
// from before the case would have taken it, replays too: the version gate
// keeps such a run on its old end, with no case.
func TestAProverRunFromBeforeItsCaseReplaysOnAnUnprovedAnswer(t *testing.T) {
	hist := liveHistory(t, "testdata/live/task-t-19b647493d2b.json")
	i := slices.IndexFunc(hist.Events, func(e *historypb.HistoryEvent) bool { return e.GetActivityTaskFailedEventAttributes() != nil })
	if i < 0 {
		t.Fatal("the prover's history holds no failed activity")
	}
	failed := hist.Events[i].GetActivityTaskFailedEventAttributes()
	result, err := converter.GetDefaultDataConverter().ToPayloads(activityio.ReportResult{Unproved: &activityio.Unproved{Why: "no last message", Owed: 5}})
	if err != nil {
		t.Fatal(err)
	}
	hist.Events[i].EventType = enumspb.EVENT_TYPE_ACTIVITY_TASK_COMPLETED
	hist.Events[i].Attributes = &historypb.HistoryEvent_ActivityTaskCompletedEventAttributes{ActivityTaskCompletedEventAttributes: &historypb.ActivityTaskCompletedEventAttributes{
		Result: result, ScheduledEventId: failed.ScheduledEventId, StartedEventId: failed.StartedEventId, Identity: failed.Identity}}
	if err := replayLive(hist); err != nil {
		t.Fatal(err)
	}
}

// A prover that was mid-session at the roll replays on the new worker,
// and its session's Unproved end, the new worker's answer, takes the case:
// the version marker, then the case's trip.
func TestAProverMidSessionAtTheRollAsksOnItsCase(t *testing.T) {
	hist := liveHistory(t, "testdata/live/task-t-19b647493d2b.json")
	i := slices.IndexFunc(hist.Events, func(e *historypb.HistoryEvent) bool { return e.GetActivityTaskFailedEventAttributes() != nil })
	if i < 0 || i+3 > len(hist.Events) {
		t.Fatal("the prover's history holds no failed activity")
	}
	failed := hist.Events[i].GetActivityTaskFailedEventAttributes()
	dc := converter.GetDefaultDataConverter()
	payloads := func(v any) *commonpb.Payloads {
		p, err := dc.ToPayloads(v)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// the history up to the session's start is the running workflow's
	// at the roll; the session ends after it
	events := slices.Clone(hist.Events[:i])
	events = append(events, &historypb.HistoryEvent{EventId: int64(i + 1), EventType: enumspb.EVENT_TYPE_ACTIVITY_TASK_COMPLETED,
		Attributes: &historypb.HistoryEvent_ActivityTaskCompletedEventAttributes{ActivityTaskCompletedEventAttributes: &historypb.ActivityTaskCompletedEventAttributes{
			Result: payloads(activityio.ReportResult{Unproved: &activityio.Unproved{Why: "no last message", Owed: 5}}), ScheduledEventId: failed.ScheduledEventId,
			StartedEventId: failed.StartedEventId, Identity: failed.Identity}}})
	events = append(events, hist.Events[i+1], hist.Events[i+2])
	completed := hist.Events[i+3]
	if completed.GetWorkflowTaskCompletedEventAttributes() == nil {
		t.Fatalf("event %d is %s, want the workflow task's completion", completed.EventId, completed.EventType)
	}
	marker := &historypb.HistoryEvent{EventId: completed.EventId + 1, EventType: enumspb.EVENT_TYPE_MARKER_RECORDED,
		Attributes: &historypb.HistoryEvent_MarkerRecordedEventAttributes{MarkerRecordedEventAttributes: &historypb.MarkerRecordedEventAttributes{
			MarkerName: "Version", WorkflowTaskCompletedEventId: completed.EventId,
			Details: map[string]*commonpb.Payloads{"change-id": payloads("prover-unproved"), "version": payloads(1)}}}}
	// the change versions the run upserts, the newest list and this one
	var sa *commonpb.SearchAttributes
	for _, e := range events {
		if u := e.GetUpsertWorkflowSearchAttributesEventAttributes(); u != nil {
			sa = proto.Clone(u.GetSearchAttributes()).(*commonpb.SearchAttributes)
		}
	}
	var versions []string
	if err := json.Unmarshal(sa.GetIndexedFields()["TemporalChangeVersion"].GetData(), &versions); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(append(versions, "prover-unproved-1"))
	if err != nil {
		t.Fatal(err)
	}
	sa.IndexedFields["TemporalChangeVersion"].Data = data
	upsert := &historypb.HistoryEvent{EventId: completed.EventId + 2, EventType: enumspb.EVENT_TYPE_UPSERT_WORKFLOW_SEARCH_ATTRIBUTES,
		Attributes: &historypb.HistoryEvent_UpsertWorkflowSearchAttributesEventAttributes{UpsertWorkflowSearchAttributesEventAttributes: &historypb.UpsertWorkflowSearchAttributesEventAttributes{
			WorkflowTaskCompletedEventId: completed.EventId, SearchAttributes: sa}}}
	trip := &historypb.HistoryEvent{EventId: completed.EventId + 3, EventType: enumspb.EVENT_TYPE_ACTIVITY_TASK_SCHEDULED,
		Attributes: &historypb.HistoryEvent_ActivityTaskScheduledEventAttributes{ActivityTaskScheduledEventAttributes: &historypb.ActivityTaskScheduledEventAttributes{
			ActivityId: strconv.FormatInt(completed.EventId+3, 10), ActivityType: &commonpb.ActivityType{Name: stepnames.ActivityOpenTrip},
			TaskQueue: hist.Events[i-2].GetActivityTaskScheduledEventAttributes().GetTaskQueue(), WorkflowTaskCompletedEventId: completed.EventId}}}
	for _, e := range []*historypb.HistoryEvent{events[i], marker, upsert, trip} {
		e.EventTime = completed.EventTime
	}
	hist.Events = append(events, completed, marker, upsert, trip)
	if err := replayLive(hist); err != nil {
		t.Fatal(err)
	}
}

func liveHistory(t *testing.T, f string) *historypb.History {
	t.Helper()
	data, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	hist, err := client.HistoryFromJSON(bytes.NewReader(data), client.HistoryJSONOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return hist
}

func replayLive(hist *historypb.History) error {
	r := worker.NewWorkflowReplayer()
	r.RegisterWorkflowWithOptions(taskflow.TaskWorkflow{Config: func() activityio.WorkflowConfig { return activityio.WorkflowConfig{} }}.Run, workflow.RegisterOptions{Name: "TaskWorkflow"})
	upkeep.Register(replayer{r}, &upkeep.Jobs{})
	return r.ReplayWorkflowHistory(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), hist)
}

// replayer replays workflows: their activities' results come from the
// history.
type replayer struct{ worker.WorkflowReplayer }

func (replayer) RegisterActivityWithOptions(any, activity.RegisterOptions) {}

// paramRegistry holds each activity's parameter types by its name.
type paramRegistry map[string][]reflect.Type

func (paramRegistry) RegisterWorkflowWithOptions(any, workflow.RegisterOptions) {}

func (p paramRegistry) RegisterActivityWithOptions(fn any, o activity.RegisterOptions) {
	t := reflect.TypeOf(fn)
	for i := 1; i < t.NumIn(); i++ {
		p[o.Name] = append(p[o.Name], t.In(i))
	}
}

func registeredParams() paramRegistry {
	p := paramRegistry{}
	(&factoryd.Runner{}).RegisterActivities(p)
	upkeep.Register(p, &upkeep.Jobs{})
	return p
}

// The live prover queued for its next session at the roll (its case
// answered, its RunReport scheduled): the new worker's session stores a
// filing and answers Filed, and the run reads the version marker of the
// run after the session and waits for room for the filing's run first.
func TestAProverQueuedAtTheRollRunsItsFilingAfterTheSessionOnRoom(t *testing.T) {
	hist := liveHistory(t, "testdata/live/task-t-19b647493d2b-queued.json")
	n := len(hist.Events)
	last := hist.Events[n-1].GetActivityTaskScheduledEventAttributes()
	if last.GetActivityType().GetName() != stepnames.ActivityRunReport {
		t.Fatalf("the history ends on %s, want the RunReport the roll finds scheduled", hist.Events[n-1].EventType)
	}
	dc := converter.GetDefaultDataConverter()
	payloads := func(v any) *commonpb.Payloads {
		p, err := dc.ToPayloads(v)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// the last workflow task's three events and an activity's start, to copy
	find := func(from int, kind enumspb.EventType) *historypb.HistoryEvent {
		for i := from; i >= 0; i-- {
			if hist.Events[i].EventType == kind {
				return proto.Clone(hist.Events[i]).(*historypb.HistoryEvent)
			}
		}
		t.Fatalf("no %s in the history", kind)
		return nil
	}
	id := int64(n)
	next := func(e *historypb.HistoryEvent) *historypb.HistoryEvent {
		id++
		e.EventId, e.EventTime = id, hist.Events[n-1].EventTime
		return e
	}
	started := next(find(n-1, enumspb.EVENT_TYPE_ACTIVITY_TASK_STARTED))
	started.GetActivityTaskStartedEventAttributes().ScheduledEventId = int64(n)
	completed := next(&historypb.HistoryEvent{EventType: enumspb.EVENT_TYPE_ACTIVITY_TASK_COMPLETED,
		Attributes: &historypb.HistoryEvent_ActivityTaskCompletedEventAttributes{ActivityTaskCompletedEventAttributes: &historypb.ActivityTaskCompletedEventAttributes{
			Result: payloads(activityio.ReportResult{Filed: true}), ScheduledEventId: int64(n), StartedEventId: started.EventId,
			Identity: started.GetActivityTaskStartedEventAttributes().Identity}}})
	wftScheduled := next(find(n-1, enumspb.EVENT_TYPE_WORKFLOW_TASK_SCHEDULED))
	wftStarted := next(find(n-1, enumspb.EVENT_TYPE_WORKFLOW_TASK_STARTED))
	wftStarted.GetWorkflowTaskStartedEventAttributes().ScheduledEventId = wftScheduled.EventId
	wftCompleted := next(find(n-1, enumspb.EVENT_TYPE_WORKFLOW_TASK_COMPLETED))
	wftCompleted.GetWorkflowTaskCompletedEventAttributes().ScheduledEventId = wftScheduled.EventId
	wftCompleted.GetWorkflowTaskCompletedEventAttributes().StartedEventId = wftStarted.EventId
	marker := next(&historypb.HistoryEvent{EventType: enumspb.EVENT_TYPE_MARKER_RECORDED,
		Attributes: &historypb.HistoryEvent_MarkerRecordedEventAttributes{MarkerRecordedEventAttributes: &historypb.MarkerRecordedEventAttributes{
			MarkerName: "Version", WorkflowTaskCompletedEventId: wftCompleted.EventId,
			Details: map[string]*commonpb.Payloads{"change-id": payloads("prover-after-session"), "version": payloads(1)}}}})
	var sa *commonpb.SearchAttributes
	for _, e := range hist.Events {
		if u := e.GetUpsertWorkflowSearchAttributesEventAttributes(); u != nil {
			sa = proto.Clone(u.GetSearchAttributes()).(*commonpb.SearchAttributes)
		}
	}
	var versions []string
	if err := json.Unmarshal(sa.GetIndexedFields()["TemporalChangeVersion"].GetData(), &versions); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(append(versions, "prover-after-session-1"))
	if err != nil {
		t.Fatal(err)
	}
	sa.IndexedFields["TemporalChangeVersion"].Data = data
	upsert := next(&historypb.HistoryEvent{EventType: enumspb.EVENT_TYPE_UPSERT_WORKFLOW_SEARCH_ATTRIBUTES,
		Attributes: &historypb.HistoryEvent_UpsertWorkflowSearchAttributesEventAttributes{UpsertWorkflowSearchAttributesEventAttributes: &historypb.UpsertWorkflowSearchAttributesEventAttributes{
			WorkflowTaskCompletedEventId: wftCompleted.EventId, SearchAttributes: sa}}})
	room := next(&historypb.HistoryEvent{EventType: enumspb.EVENT_TYPE_ACTIVITY_TASK_SCHEDULED,
		Attributes: &historypb.HistoryEvent_ActivityTaskScheduledEventAttributes{ActivityTaskScheduledEventAttributes: &historypb.ActivityTaskScheduledEventAttributes{
			ActivityId: stepnames.ActivityAwaitRoom + "-4", ActivityType: &commonpb.ActivityType{Name: stepnames.ActivityAwaitRoom},
			TaskQueue: last.GetTaskQueue(), WorkflowTaskCompletedEventId: wftCompleted.EventId}}})
	hist.Events = append(hist.Events, started, completed, wftScheduled, wftStarted, wftCompleted, marker, upsert, room)
	if err := replayLive(hist); err != nil {
		t.Fatal(err)
	}
	// the same end with RunFiledProofs at once in place of the wait is
	// another command: the wait for room comes first
	room.GetActivityTaskScheduledEventAttributes().ActivityId = stepnames.ActivityRunFiledProofs + "-1"
	room.GetActivityTaskScheduledEventAttributes().ActivityType.Name = stepnames.ActivityRunFiledProofs
	if err := replayLive(hist); err == nil {
		t.Fatal("a run at once replays, want the wait for room first")
	}
}

// The live card whose merge request the synchronize to its own head withdrew stood in its
// approval wait, through a human's comment, until a human merged it. Cut before that merge, the
// heal pass's ask_again reaches the new worker: the run reads the ask-again marker and reads the
// branch's head, the first step of its new request.
func TestALiveApprovalWaitWithItsRequestWithdrawnTakesTheAskAgain(t *testing.T) {
	hist := liveHistory(t, "testdata/live/task-t-0163915d7191.json")
	i := slices.IndexFunc(hist.Events, func(e *historypb.HistoryEvent) bool {
		return e.GetWorkflowExecutionSignaledEventAttributes().GetSignalName() == stepnames.SignalPRMerged
	})
	if i < 4 || hist.Events[i-1].GetWorkflowTaskCompletedEventAttributes() == nil {
		t.Fatal("the card's history holds no merge after a quiet workflow task")
	}
	dc := converter.GetDefaultDataConverter()
	payloads := func(v any) *commonpb.Payloads {
		p, err := dc.ToPayloads(v)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	events := slices.Clone(hist.Events[:i])
	at := events[i-1].EventTime
	next := func(e *historypb.HistoryEvent) *historypb.HistoryEvent {
		e.EventId, e.EventTime = int64(len(events)+1), at
		events = append(events, e)
		return e
	}
	next(&historypb.HistoryEvent{EventType: enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_SIGNALED,
		Attributes: &historypb.HistoryEvent_WorkflowExecutionSignaledEventAttributes{WorkflowExecutionSignaledEventAttributes: &historypb.WorkflowExecutionSignaledEventAttributes{
			SignalName: stepnames.SignalAskAgain, Input: payloads(activityio.TaskSignal{Author: "factoryd"})}}})
	scheduled := next(proto.Clone(events[i-3]).(*historypb.HistoryEvent))
	started := next(proto.Clone(events[i-2]).(*historypb.HistoryEvent))
	started.GetWorkflowTaskStartedEventAttributes().ScheduledEventId = scheduled.EventId
	completed := next(proto.Clone(events[i-1]).(*historypb.HistoryEvent))
	completed.GetWorkflowTaskCompletedEventAttributes().ScheduledEventId = scheduled.EventId
	completed.GetWorkflowTaskCompletedEventAttributes().StartedEventId = started.EventId
	next(&historypb.HistoryEvent{EventType: enumspb.EVENT_TYPE_MARKER_RECORDED,
		Attributes: &historypb.HistoryEvent_MarkerRecordedEventAttributes{MarkerRecordedEventAttributes: &historypb.MarkerRecordedEventAttributes{
			MarkerName: "Version", WorkflowTaskCompletedEventId: completed.EventId,
			Details: map[string]*commonpb.Payloads{"change-id": payloads("ask-again"), "version": payloads(1)}}}})
	var sa *commonpb.SearchAttributes
	var queue *taskqueuepb.TaskQueue
	for _, e := range events {
		if u := e.GetUpsertWorkflowSearchAttributesEventAttributes(); u != nil {
			sa = proto.Clone(u.GetSearchAttributes()).(*commonpb.SearchAttributes)
		}
		if a := e.GetActivityTaskScheduledEventAttributes(); a != nil {
			queue = a.GetTaskQueue()
		}
	}
	var versions []string
	if err := json.Unmarshal(sa.GetIndexedFields()["TemporalChangeVersion"].GetData(), &versions); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(append(versions, "ask-again-1"))
	if err != nil {
		t.Fatal(err)
	}
	sa.IndexedFields["TemporalChangeVersion"].Data = data
	next(&historypb.HistoryEvent{EventType: enumspb.EVENT_TYPE_UPSERT_WORKFLOW_SEARCH_ATTRIBUTES,
		Attributes: &historypb.HistoryEvent_UpsertWorkflowSearchAttributesEventAttributes{UpsertWorkflowSearchAttributesEventAttributes: &historypb.UpsertWorkflowSearchAttributesEventAttributes{
			WorkflowTaskCompletedEventId: completed.EventId, SearchAttributes: sa}}})
	next(&historypb.HistoryEvent{EventType: enumspb.EVENT_TYPE_ACTIVITY_TASK_SCHEDULED,
		Attributes: &historypb.HistoryEvent_ActivityTaskScheduledEventAttributes{ActivityTaskScheduledEventAttributes: &historypb.ActivityTaskScheduledEventAttributes{
			ActivityId: strconv.Itoa(len(events) + 1), ActivityType: &commonpb.ActivityType{Name: stepnames.ActivityBranchHead},
			TaskQueue: queue, WorkflowTaskCompletedEventId: completed.EventId}}})
	hist.Events = events
	if err := replayLive(hist); err != nil {
		t.Fatal(err)
	}
}
