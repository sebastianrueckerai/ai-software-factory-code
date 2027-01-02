package session_test

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	failurepb "go.temporal.io/api/failure/v1"
	"go.temporal.io/api/serviceerror"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/activity"
	temporalclient "go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// frontend is a Temporal frontend with one activity task to hand out. It
// answers each heartbeat with beat and each workflow description with
// describe.
type frontend struct {
	workflowservice.UnimplementedWorkflowServiceServer
	handed   atomic.Bool
	beat     func() (*workflowservice.RecordActivityTaskHeartbeatResponse, error)
	describe func() (*workflowservice.DescribeWorkflowExecutionResponse, error)
}

func (f *frontend) GetSystemInfo(context.Context, *workflowservice.GetSystemInfoRequest) (*workflowservice.GetSystemInfoResponse, error) {
	return &workflowservice.GetSystemInfoResponse{}, nil
}

func (f *frontend) DescribeNamespace(context.Context, *workflowservice.DescribeNamespaceRequest) (*workflowservice.DescribeNamespaceResponse, error) {
	return &workflowservice.DescribeNamespaceResponse{}, nil
}

func (f *frontend) PollActivityTaskQueue(ctx context.Context, _ *workflowservice.PollActivityTaskQueueRequest) (*workflowservice.PollActivityTaskQueueResponse, error) {
	if f.handed.Swap(true) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	now := timestamppb.Now()
	return &workflowservice.PollActivityTaskQueueResponse{TaskToken: []byte("t"), ActivityId: "a", ActivityType: &commonpb.ActivityType{Name: "Run"},
		WorkflowExecution: &commonpb.WorkflowExecution{WorkflowId: "w", RunId: "r"}, WorkflowType: &commonpb.WorkflowType{Name: "W"}, Attempt: 1,
		ScheduledTime: now, StartedTime: now, CurrentAttemptScheduledTime: now, StartToCloseTimeout: durationpb.New(time.Hour),
		ScheduleToCloseTimeout: durationpb.New(time.Hour), HeartbeatTimeout: durationpb.New(2 * time.Minute)}, nil
}

func (f *frontend) RecordActivityTaskHeartbeat(context.Context, *workflowservice.RecordActivityTaskHeartbeatRequest) (*workflowservice.RecordActivityTaskHeartbeatResponse, error) {
	return f.beat()
}

func (f *frontend) DescribeWorkflowExecution(context.Context, *workflowservice.DescribeWorkflowExecutionRequest) (*workflowservice.DescribeWorkflowExecutionResponse, error) {
	return f.describe()
}

// The SDK cancels an activity's context for one of an attempt that Temporal
// gave up, exactly as for a cancel the workflow asked for, and tells them
// apart in the cause alone. For a heartbeat Temporal did not take for one
// throttle interval it cancels nothing: the attempt runs on, and the cancel
// for a lost Temporal comes later, when the server gives the attempt up.
func TestTheSDKCancelsAnActivityWhoseHeartbeatIsLost(t *testing.T) {
	for name, tc := range map[string]struct {
		beat    func() (*workflowservice.RecordActivityTaskHeartbeatResponse, error)
		cancels bool
		asked   bool
	}{
		"Temporal is away": {func() (*workflowservice.RecordActivityTaskHeartbeatResponse, error) {
			return nil, status.Error(codes.Unavailable, "restarting")
		}, false, false},
		"the attempt timed out": {func() (*workflowservice.RecordActivityTaskHeartbeatResponse, error) {
			return nil, status.Error(codes.NotFound, "activity task not found")
		}, true, false},
		"the workflow cancels": {func() (*workflowservice.RecordActivityTaskHeartbeatResponse, error) {
			return &workflowservice.RecordActivityTaskHeartbeatResponse{CancelRequested: true}, nil
		}, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			srv := grpc.NewServer()
			workflowservice.RegisterWorkflowServiceServer(srv, &frontend{beat: tc.beat})
			go srv.Serve(ln)
			defer srv.Stop()
			c, err := temporalclient.Dial(temporalclient.Options{HostPort: ln.Addr().String()})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			causes := make(chan error, 1)
			w := worker.New(c, "q", worker.Options{DisableWorkflowWorker: true, MaxHeartbeatThrottleInterval: time.Second, MaxConcurrentActivityTaskPollers: 1})
			w.RegisterActivityWithOptions(func(ctx context.Context) error {
				activity.RecordHeartbeat(ctx, "alive")
				select {
				case <-ctx.Done():
					causes <- context.Cause(ctx)
				case <-time.After(20 * time.Second):
					causes <- nil
				}
				return nil
			}, activity.RegisterOptions{Name: "Run"})
			if err := w.Start(); err != nil {
				t.Fatal(err)
			}
			defer w.Stop()
			cause := <-causes
			if !tc.cancels {
				if cause != nil {
					t.Fatalf("the context's cause = %T %v, want no cancel", cause, cause)
				}
				return
			}
			if cause == nil || cause == context.Canceled || temporal.IsCanceledError(cause) != tc.asked {
				t.Fatalf("the context's cause = %T %v, want a cancel asked for: %v", cause, cause, tc.asked)
			}
		})
	}
}

// factoryd reads a workflow's pending activities and its status with the
// SDK's deprecated DescribeWorkflowExecution. Its replacement,
// DescribeWorkflow, dereferences the search attributes of Temporal's answer
// without a guard, so it panics on a server that sends none. A workflow
// Temporal does not know is no error: it is neither alive nor completed.
// Any other fault of Temporal's is the error.
func TestTheWorkflowStatusAndLastFailureAreWhatTemporalSaid(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &frontend{}
	srv := grpc.NewServer()
	workflowservice.RegisterWorkflowServiceServer(srv, f)
	go srv.Serve(ln)
	defer srv.Stop()
	c, err := temporalclient.Dial(temporalclient.Options{HostPort: ln.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	w, ctx := factoryd.TemporalWorkflows{Client: c}, t.Context()

	f.describe = func() (*workflowservice.DescribeWorkflowExecutionResponse, error) {
		return &workflowservice.DescribeWorkflowExecutionResponse{
			WorkflowExecutionInfo: &workflowpb.WorkflowExecutionInfo{Status: enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING},
			PendingActivities:     []*workflowpb.PendingActivityInfo{{ActivityId: "a", LastFailure: &failurepb.Failure{Message: "boom"}}},
		}, nil
	}
	if s, err := w.LastFailure(ctx, "w", "a"); s != "boom" || err != nil {
		t.Fatalf("LastFailure of a pending activity = %q, %v, want \"boom\" and no error", s, err)
	}
	if ok, err := w.Alive(ctx, "t"); !ok || err != nil {
		t.Fatalf("Alive of a running workflow = %v, %v, want true and no error", ok, err)
	}
	if ok, err := w.Completed(ctx, "t"); ok || err != nil {
		t.Fatalf("Completed of a running workflow = %v, %v, want false and no error", ok, err)
	}

	// an activity that is not pending has no failure and is no error
	f.describe = func() (*workflowservice.DescribeWorkflowExecutionResponse, error) {
		return &workflowservice.DescribeWorkflowExecutionResponse{}, nil
	}
	if s, err := w.LastFailure(ctx, "w", "a"); s != "" || err != nil {
		t.Fatalf("LastFailure of an activity not pending = %q, %v, want \"\" and no error", s, err)
	}

	// a workflow Temporal does not know: no error, not alive, not completed
	f.describe = func() (*workflowservice.DescribeWorkflowExecutionResponse, error) {
		return nil, status.Error(codes.NotFound, "no such workflow")
	}
	if ok, err := w.Alive(ctx, "t"); ok || err != nil {
		t.Fatalf("Alive of a missing workflow = %v, %v, want false and no error", ok, err)
	}
	if ok, err := w.Completed(ctx, "t"); ok || err != nil {
		t.Fatalf("Completed of a missing workflow = %v, %v, want false and no error", ok, err)
	}

	// any other fault of Temporal's is the error
	f.describe = func() (*workflowservice.DescribeWorkflowExecutionResponse, error) {
		return nil, status.Error(codes.PermissionDenied, "no")
	}
	if _, err := w.LastFailure(ctx, "w", "a"); err == nil {
		t.Fatal("LastFailure over a fault of Temporal's = no error")
	}
	if _, err := w.Alive(ctx, "t"); err == nil {
		t.Fatal("Alive over a fault of Temporal's = no error")
	}
}

// A session whose heartbeat Temporal lost runs on in its pod, and the
// activity's next attempt takes it over and reads its result. A cancel the
// workflow asked for, and a workflow that is gone, end the pod.
func TestALostHeartbeatDetachesTheSession(t *testing.T) {
	for name, tc := range map[string]struct {
		cause  error
		alive  bool
		detach bool
	}{
		"Temporal is away":       {serviceerror.NewUnavailable("restarting"), false, true},
		"the attempt timed out":  {serviceerror.NewNotFound("activity task not found"), true, true},
		"the workflow is gone":   {serviceerror.NewNotFound("workflow execution already completed"), false, false},
		"the workflow cancelled": {temporal.NewCanceledError(), true, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.flows.alive = tc.alive
			w.task(kernel.Task{ID: "t1", Status: "running", Objective: "write the board parser", Repository: repo, SHA: "abc123", BudgetEUR: 5, Track: "direct"})
			in := activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}
			var cancel context.CancelCauseFunc
			_, err := w.runWith(in, []string{commands(0, 3)}, func(env *testsuite.TestActivityEnvironment) {
				var ctx context.Context
				ctx, cancel = context.WithCancelCause(context.Background())
				env.SetWorkerOptions(worker.Options{BackgroundActivityContext: ctx})
			}, func(done <-chan struct{}) {
				pollFor(done, func() bool {
					var lines int
					return w.pg.DB().QueryRow(`SELECT lines FROM live_sessions WHERE task_id = 't1'`).Scan(&lines) == nil && lines == 3
				})
				cancel(tc.cause)
			})
			if err == nil {
				t.Fatal("RunSession of a cancelled activity = nil error")
			}
			_, runs := w.kube.Object(w.lastPod("t1"))
			live, row, rerr := w.pg.LiveSession(t.Context(), "t1")
			if rerr != nil || runs != tc.detach || row != tc.detach || live.Briefed != tc.detach {
				t.Fatalf("after %v: the pod runs %v, its row stands %v, briefed %v (%v), want each %v", err, runs, row, live.Briefed, rerr, tc.detach)
			}
			if !tc.detach {
				return
			}
			if timeline := timelineOf(t, w, "t1"); strings.Contains(timeline, `"step":"session_end"`) || !strings.Contains(timeline, `"step":"session_detached"`) {
				t.Fatalf("timeline = %s, want the session detached and not ended", timeline)
			}
			first := w.lastPod("t1")
			w.moreLog("t1", pushedLine("t1", "c0ffee")+"\n"+resultLine(true, "pushed")+"\n")
			res, err := w.run(in)
			if err != nil || res.Outcome != activityio.OutcomePushed || w.lastPod("t1") != first {
				t.Fatalf("the next attempt = %+v, %v in pod %s, want the result of the first pod %s", res, err, w.lastPod("t1"), first)
			}
			if n := len(w.worker.Briefs()); n != 1 {
				t.Fatalf("the pod got %d briefs over both attempts, want the one", n)
			}
		})
	}
}

// A report session, a screening's, detaches as a coding session does: the
// pod runs on past the lost heartbeat, and the next attempt takes it over
// with no second pod and no second brief. An answer that the session filed
// while no attempt watched it is the report, and its pod goes.
func TestALostHeartbeatDetachesAReportSession(t *testing.T) {
	const verdict = `{"verdict":"clear","reasons":[]}`
	for name, filedAway := range map[string]bool{"filed after the reattach": false, "filed in between": true} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			reportSeed(t, w)
			attempt := func(mid func(done <-chan struct{}, cancel context.CancelCauseFunc)) error {
				var err error
				synctest.Test(t, func(t *testing.T) {
					done, ended := make(chan struct{}), make(chan struct{})
					ctx, cancel := context.WithCancelCause(context.Background())
					go func() { defer close(ended); mid(done, cancel) }()
					env := w.actEnv()
					env.SetTestTimeout(24 * time.Hour)
					env.SetWorkerOptions(worker.Options{BackgroundActivityContext: ctx})
					_, err = env.ExecuteActivity(stepnames.ActivityRunReport, "t1", "factory/small", int64(0), []string(nil), false)
					close(done)
					<-ended
					cancel(nil)
				})
				return err
			}
			file := func() {
				if res, err := w.runner.FileAnswer(context.Background(), "t1", policy.ToolFileScreening, json.RawMessage(verdict)); err != nil || len(res.Findings) != 0 {
					t.Errorf("file_screening = %v, %v", res.Findings, err)
				}
			}
			err := attempt(func(done <-chan struct{}, cancel context.CancelCauseFunc) {
				w.runPod(t, done, "t1", []string{commands(0, 3)})
				pollFor(done, func() bool {
					var lines int
					return w.pg.DB().QueryRow(`SELECT lines FROM live_sessions WHERE task_id = 't1'`).Scan(&lines) == nil && lines == 3
				})
				cancel(serviceerror.NewUnavailable("restarting"))
			})
			first := w.lastPod("t1")
			if _, runs := w.kube.Object(first); err == nil || !runs {
				t.Fatalf("RunReport = %v, its pod runs %v, want the pod detached", err, runs)
			}
			if filedAway {
				file()
			}
			if err := attempt(func(done <-chan struct{}, _ context.CancelCauseFunc) {
				if filedAway || !pollFor(done, func() bool {
					b, _ := w.store.Object("sessions/t1/timeline.jsonl")
					return strings.Contains(string(b), `"step":"session_reattached"`)
				}) {
					return
				}
				file()
				w.moreLog("t1", resultLine(true, "file_screening stored")+"\n")
			}); err != nil {
				t.Fatalf("the next attempt = %v", err)
			}
			got, _, _ := w.pg.Task(t.Context(), "t1")
			_, row, _ := w.pg.LiveSession(t.Context(), "t1")
			if _, runs := w.kube.Object(first); got.AgentSummary != verdict || w.lastPod("t1") != first || runs || row || len(w.worker.Briefs()) != 1 {
				t.Fatalf("report %q, last pod %s (the first runs %v, its row %v), %d briefs; want the verdict, the first pod alone and gone, one brief",
					got.AgentSummary, w.lastPod("t1"), runs, row, len(w.worker.Briefs()))
			}
		})
	}
}
