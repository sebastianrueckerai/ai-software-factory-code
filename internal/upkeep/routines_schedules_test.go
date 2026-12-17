package upkeep_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/mocks"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// A schedule a human paused in Temporal stays paused while the factory
// updates its spec and its policy, and a written schedule reads back with
// the cron, zone, catch-up window and input it was written with.
func TestTemporalSchedulesKeepAPauseAndReadBackTheirSpec(t *testing.T) {
	ctx := context.Background()
	want := upkeep.ScheduleSpec{ID: "routine/" + codeProject + "/weekly-bump/0", Cron: "0 6 * * 1", TimeZone: "Europe/Berlin",
		CatchupWindow: 24 * time.Hour, Input: activityio.RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron"}}
	sc, h := &mocks.ScheduleClient{}, &mocks.ScheduleHandle{}
	c := &mocks.Client{}
	c.On("ScheduleClient").Return(sc)
	sched := upkeep.TemporalSchedules{Client: c}
	var created client.ScheduleOptions
	sc.On("Create", mock.Anything, mock.Anything).Run(func(a mock.Arguments) {
		created = a.Get(1).(client.ScheduleOptions)
	}).Return(nil, nil)
	if err := sched.Create(ctx, want); err != nil {
		t.Fatal(err)
	}
	action := created.Action.(*client.ScheduleWorkflowAction)
	if created.ID != want.ID || created.Overlap != enumspb.SCHEDULE_OVERLAP_POLICY_SKIP || action.ID != "routine/"+codeProject+"/weekly-bump" ||
		action.Workflow != "RoutineRunWorkflow" || action.TaskQueue != factoryd.TaskQueue || !reflect.DeepEqual(created.Spec.CronExpressions, []string{"0 6 * * 1"}) {
		t.Fatalf("the create wrote %+v with action %+v", created, action)
	}
	// described as the frontend answers: the spec without its cron, the
	// action's args and memo as payloads
	described := func(s client.Schedule) *client.ScheduleDescription {
		a := s.Action.(*client.ScheduleWorkflowAction)
		arg, err := converter.GetDefaultDataConverter().ToPayload(a.Args[0])
		if err != nil {
			t.Fatal(err)
		}
		memo := map[string]any{}
		for k, v := range a.Memo {
			if memo[k], err = converter.GetDefaultDataConverter().ToPayload(v); err != nil {
				t.Fatal(err)
			}
		}
		return &client.ScheduleDescription{Schedule: client.Schedule{
			Action: &client.ScheduleWorkflowAction{ID: a.ID, Workflow: a.Workflow, TaskQueue: a.TaskQueue, Args: []any{arg}, Memo: memo},
			Spec:   &client.ScheduleSpec{Calendars: []client.ScheduleCalendarSpec{{}}, TimeZoneName: s.Spec.TimeZoneName},
			Policy: s.Policy, State: s.State}}
	}
	desc := described(client.Schedule{Action: created.Action, Spec: &created.Spec,
		Policy: &client.SchedulePolicies{Overlap: created.Overlap, CatchupWindow: created.CatchupWindow}, State: &client.ScheduleState{}})
	sc.On("GetHandle", mock.Anything, want.ID).Return(h)
	h.On("Describe", mock.Anything).Return(func(context.Context) (*client.ScheduleDescription, error) { return desc, nil })
	sc.On("List", mock.Anything, mock.Anything).Return(func(context.Context, client.ScheduleListOptions) (client.ScheduleListIterator, error) {
		return &scheduleList{{ID: "nightly-backup"}, {ID: want.ID}}, nil
	})
	if got, err := sched.List(ctx); err != nil || !reflect.DeepEqual(got, map[string]upkeep.ScheduleSpec{want.ID: want}) {
		t.Fatalf("List = %+v, %v; want the routine's spec alone, the other schedule not routine's", got, err)
	}

	// the update replaces spec and policy and keeps the human's pause
	desc.Schedule.State = &client.ScheduleState{Paused: true, Note: "held for the release"}
	desc.Schedule.Policy.Overlap = enumspb.SCHEDULE_OVERLAP_POLICY_ALLOW_ALL
	h.On("Update", mock.Anything, mock.Anything).Run(func(a mock.Arguments) {
		up, err := a.Get(1).(client.ScheduleUpdateOptions).DoUpdate(client.ScheduleUpdateInput{Description: *desc})
		if err != nil {
			t.Fatal(err)
		}
		desc = described(*up.Schedule)
	}).Return(nil)
	changed := want
	changed.Cron, changed.CatchupWindow = "0 7 * * 1", 10*time.Second
	if err := sched.Update(ctx, changed); err != nil {
		t.Fatal(err)
	}
	if !desc.Schedule.State.Paused || desc.Schedule.Policy.Overlap != enumspb.SCHEDULE_OVERLAP_POLICY_SKIP {
		t.Fatalf("after the update the state is %+v and the policy %+v, want the pause kept and the overlap back", desc.Schedule.State, desc.Schedule.Policy)
	}
	if got, err := sched.List(ctx); err != nil || !reflect.DeepEqual(got, map[string]upkeep.ScheduleSpec{changed.ID: changed}) {
		t.Fatalf("List after the update = %+v, %v", got, err)
	}
}

// scheduleList is a schedule listing's iterator over its entries.
type scheduleList []*client.ScheduleListEntry

func (l *scheduleList) HasNext() bool { return len(*l) > 0 }

func (l *scheduleList) Next() (*client.ScheduleListEntry, error) {
	e := (*l)[0]
	*l = (*l)[1:]
	return e, nil
}
