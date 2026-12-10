package factoryd_test

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
	r.RegisterWorkflowWithOptions(factoryd.TaskWorkflow{Config: func() factoryd.WorkflowConfig { return factoryd.WorkflowConfig{} }}.Run, workflow.RegisterOptions{Name: "TaskWorkflow"})
	r.RegisterWorkflowWithOptions(factoryd.RoutineRunWorkflow, workflow.RegisterOptions{Name: "RoutineRunWorkflow"})
	r.RegisterWorkflowWithOptions(factoryd.FollowMoveWorkflow, workflow.RegisterOptions{Name: "FollowMove"})
	return r.ReplayWorkflowHistory(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), hist)
}

type paramRegistry map[string][]reflect.Type

func (p paramRegistry) RegisterActivityWithOptions(fn any, o activity.RegisterOptions) {
	t := reflect.TypeOf(fn)
	for i := 1; i < t.NumIn(); i++ {
		p[o.Name] = append(p[o.Name], t.In(i))
	}
}

func registeredParams() paramRegistry {
	p := paramRegistry{}
	(&factoryd.Runner{}).RegisterActivities(p)
	return p
}
