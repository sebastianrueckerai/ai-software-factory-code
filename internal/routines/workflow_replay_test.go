package routines_test

import (
	"io"
	"log/slog"
	"testing"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	taskqueuepb "go.temporal.io/api/taskqueue/v1"
	"go.temporal.io/sdk/converter"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A run that a factoryd from before the bump's loop recorded — its
// activity's result holds no loop — replays on this one and ends as it
// ran: the loop runs only for a result that hands one over.
func TestAHistoryFromBeforeTheLoopReplays(t *testing.T) {
	dc := converter.GetDefaultDataConverter()
	in := factoryd.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: time.Date(2026, 11, 30, 5, 0, 0, 0, time.UTC)}
	input, err := dc.ToPayloads(in)
	if err != nil {
		t.Fatal(err)
	}
	// the result as the factoryd before the loop wrote it, with no Bump
	result, err := dc.ToPayloads(map[string]any{"Outcome": "filed", "Note": "", "TaskID": "t-01a4856e5050", "Issue": 2388})
	if err != nil {
		t.Fatal(err)
	}
	queue := &taskqueuepb.TaskQueue{Name: "factory"}
	at := timestamppb.New(in.Due)
	task := func(id int64) []*historypb.HistoryEvent {
		return []*historypb.HistoryEvent{
			{EventId: id, EventTime: at, EventType: enumspb.EVENT_TYPE_WORKFLOW_TASK_SCHEDULED, Attributes: &historypb.HistoryEvent_WorkflowTaskScheduledEventAttributes{
				WorkflowTaskScheduledEventAttributes: &historypb.WorkflowTaskScheduledEventAttributes{TaskQueue: queue, StartToCloseTimeout: durationpb.New(10 * time.Second), Attempt: 1}}},
			{EventId: id + 1, EventTime: at, EventType: enumspb.EVENT_TYPE_WORKFLOW_TASK_STARTED, Attributes: &historypb.HistoryEvent_WorkflowTaskStartedEventAttributes{
				WorkflowTaskStartedEventAttributes: &historypb.WorkflowTaskStartedEventAttributes{ScheduledEventId: id, Identity: "recorder@devserver"}}},
			{EventId: id + 2, EventTime: at, EventType: enumspb.EVENT_TYPE_WORKFLOW_TASK_COMPLETED, Attributes: &historypb.HistoryEvent_WorkflowTaskCompletedEventAttributes{
				WorkflowTaskCompletedEventAttributes: &historypb.WorkflowTaskCompletedEventAttributes{ScheduledEventId: id, StartedEventId: id + 1, Identity: "recorder@devserver"}}},
		}
	}
	events := []*historypb.HistoryEvent{{EventId: 1, EventTime: at, EventType: enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_STARTED,
		Attributes: &historypb.HistoryEvent_WorkflowExecutionStartedEventAttributes{WorkflowExecutionStartedEventAttributes: &historypb.WorkflowExecutionStartedEventAttributes{
			WorkflowType: &commonpb.WorkflowType{Name: "RoutineRunWorkflow"}, TaskQueue: queue, Input: input, WorkflowTaskTimeout: durationpb.New(10 * time.Second)}}}}
	events = append(events, task(2)...)
	events = append(events,
		&historypb.HistoryEvent{EventId: 5, EventTime: at, EventType: enumspb.EVENT_TYPE_ACTIVITY_TASK_SCHEDULED, Attributes: &historypb.HistoryEvent_ActivityTaskScheduledEventAttributes{
			ActivityTaskScheduledEventAttributes: &historypb.ActivityTaskScheduledEventAttributes{ActivityId: "5", ActivityType: &commonpb.ActivityType{Name: factoryd.ActivityRoutineRun},
				TaskQueue: queue, Input: input, WorkflowTaskCompletedEventId: 4}}},
		&historypb.HistoryEvent{EventId: 6, EventTime: at, EventType: enumspb.EVENT_TYPE_ACTIVITY_TASK_STARTED, Attributes: &historypb.HistoryEvent_ActivityTaskStartedEventAttributes{
			ActivityTaskStartedEventAttributes: &historypb.ActivityTaskStartedEventAttributes{ScheduledEventId: 5, Identity: "recorder@devserver", Attempt: 1}}},
		&historypb.HistoryEvent{EventId: 7, EventTime: at, EventType: enumspb.EVENT_TYPE_ACTIVITY_TASK_COMPLETED, Attributes: &historypb.HistoryEvent_ActivityTaskCompletedEventAttributes{
			ActivityTaskCompletedEventAttributes: &historypb.ActivityTaskCompletedEventAttributes{ScheduledEventId: 5, StartedEventId: 6, Result: result, Identity: "recorder@devserver"}}})
	events = append(events, task(8)...)
	events = append(events, &historypb.HistoryEvent{EventId: 11, EventTime: at, EventType: enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_COMPLETED,
		Attributes: &historypb.HistoryEvent_WorkflowExecutionCompletedEventAttributes{WorkflowExecutionCompletedEventAttributes: &historypb.WorkflowExecutionCompletedEventAttributes{WorkflowTaskCompletedEventId: 10}}})
	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflowWithOptions(factoryd.RoutineRunWorkflow, workflow.RegisterOptions{Name: "RoutineRunWorkflow"})
	if err := replayer.ReplayWorkflowHistory(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), &historypb.History{Events: events}); err != nil {
		t.Fatalf("the run from before the loop must replay: %v", err)
	}
}
