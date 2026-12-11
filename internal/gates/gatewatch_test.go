package gates_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"

	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g6signalled records the trips a GateWatch hands to workflows; onTrip,
// when set, answers each as the gate supervisor would, in process.
type g6signalled struct {
	mu     sync.Mutex
	trips  []factoryd.GateTrip
	wfIDs  []string
	onTrip func(workflowID string, trip factoryd.GateTrip)
}

func (s *g6signalled) signal(_ context.Context, workflowID string, trip factoryd.GateTrip) error {
	s.mu.Lock()
	s.trips = append(s.trips, trip)
	s.wfIDs = append(s.wfIDs, workflowID)
	on := s.onTrip
	s.mu.Unlock()
	if on != nil {
		on(workflowID, trip)
	}
	return nil
}

func (s *g6signalled) got() ([]factoryd.GateTrip, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.trips), slices.Clone(s.wfIDs)
}

// g6watchEnv is a test activity environment whose activities run under the
// watch g, over the rig's runner's registered activities when register is
// set.
func g6watchEnv(t *testing.T, g *factoryd.GateWatch, register func(*testsuite.TestActivityEnvironment)) *testsuite.TestActivityEnvironment {
	t.Helper()
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	env := suite.NewTestActivityEnvironment()
	env.SetWorkerOptions(worker.Options{Interceptors: []interceptor.WorkerInterceptor{g}})
	if register != nil {
		register(env)
	}
	return env
}

// g6watch is the rig's watch over its store, bound by bound, signalling to sig.
func g6watch(r *rig, bound func(context.Context, string, int64, int) time.Duration, sig *g6signalled) *factoryd.GateWatch {
	r.t.Helper()
	g := r.cfg.Gates
	g.Store = r.pg
	g.Bound = bound
	if sig != nil {
		g.Signal = sig.signal
	}
	return g
}

// g6exec runs activity name with args on env and fails the test on an error.
func g6exec(t *testing.T, env *testsuite.TestActivityEnvironment, name string, args ...any) {
	t.Helper()
	if _, err := env.ExecuteActivity(name, args...); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// g6alertRow is one alert row of the store, as the store keeps it.
type g6alertRow struct {
	ID     int64
	Kind   string
	Source string
	TaskID string
	BoundS int
	Detail map[string]any
}

// g6alerts are the store's gate_bound alerts, oldest first.
func g6alerts(t *testing.T, r *rig) []g6alertRow {
	t.Helper()
	rows, err := r.pg.DB().QueryContext(t.Context(), `SELECT id, kind, source, coalesce(task_id, ''), bound_s, detail FROM alerts ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []g6alertRow
	for rows.Next() {
		var a g6alertRow
		var detail []byte
		if err := rows.Scan(&a.ID, &a.Kind, &a.Source, &a.TaskID, &a.BoundS, &detail); err != nil {
			t.Fatal(err)
		}
		if len(detail) > 0 {
			if err := json.Unmarshal(detail, &a.Detail); err != nil {
				t.Fatal(err)
			}
		}
		out = append(out, a)
	}
	return out
}

// g6hold runs for d, or until the context ends.
func g6hold(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// g6hour bounds every activity at an hour.
func g6hour(context.Context, string, int64, int) time.Duration { return time.Hour }

func TestG6WatchMovesTheTaskToTheActivitysGate(t *testing.T) {
	r := newRig(t, nil)
	g := g6watch(r, g6hour, nil)
	env := g6watchEnv(t, g, func(env *testsuite.TestActivityEnvironment) {
		env.RegisterActivityWithOptions(func(context.Context, factoryd.SessionInput) error { return nil }, activity.RegisterOptions{Name: factoryd.ActivityRunSession})
		env.RegisterActivityWithOptions(func(context.Context, string, string) error { return nil }, activity.RegisterOptions{Name: factoryd.ActivitySetState})
		env.RegisterActivityWithOptions(func(context.Context, string, string) error { return nil }, activity.RegisterOptions{Name: factoryd.ActivityWaitChecks})
		env.RegisterActivityWithOptions(func(context.Context, string, factoryd.PullRequest, string, factoryd.GateResults) error { return nil }, activity.RegisterOptions{Name: factoryd.ActivityGateAudit})
	})
	before := time.Now()
	g6exec(t, env, factoryd.ActivityRunSession, factoryd.SessionInput{TaskID: r.task})
	g6exec(t, env, factoryd.ActivitySetState, r.task, "in-review")
	g6exec(t, env, factoryd.ActivityWaitChecks, r.task, "c1")
	// a gate beside the checks wait opens none: the wait holds the row
	g6exec(t, env, factoryd.ActivityGateAudit, r.task, r.pull(), r.head, factoryd.GateResults{Beside: true})
	task, _, err := r.pg.Task(t.Context(), r.task)
	if err != nil {
		t.Fatal(err)
	}
	if task.Gate != factoryd.GateChecks || task.GateSince.Before(before) || task.GateSince.After(time.Now()) {
		t.Fatalf("task in %q since %v, want checks since a moment of the run", task.Gate, task.GateSince)
	}
	if alerts := g6alerts(t, r); len(alerts) != 0 {
		t.Fatalf("alerts = %+v, want none within the bound", alerts)
	}
}

func TestG6WatchAlertsOncePerOverrun(t *testing.T) {
	r := newRig(t, nil)
	g := g6watch(r, func(context.Context, string, int64, int) time.Duration { return 50 * time.Millisecond }, nil)
	env := g6watchEnv(t, g, func(env *testsuite.TestActivityEnvironment) {
		env.RegisterActivityWithOptions(func(ctx context.Context, _, _ string) error { return g6hold(ctx, 300*time.Millisecond) }, activity.RegisterOptions{Name: factoryd.ActivityWaitChecks})
		env.RegisterActivityWithOptions(func(context.Context, string) error { return nil }, activity.RegisterOptions{Name: factoryd.ActivityEnsureIssue})
	})
	g6exec(t, env, factoryd.ActivityWaitChecks, r.task, "c1")
	g6exec(t, env, factoryd.ActivityEnsureIssue, r.task)
	alerts := g6alerts(t, r)
	if len(alerts) != 1 {
		t.Fatalf("alerts = %+v, want one for the overrun", alerts)
	}
	a := alerts[0]
	if a.Kind != factoryd.AlertGateBound || a.Source != factoryd.ActivityWaitChecks || a.TaskID != r.task || a.BoundS != 1 || a.Detail["attempt"] != float64(1) {
		t.Fatalf("alert = %+v; 50ms is reported in whole seconds, rounded up", a)
	}
}

func TestG6WatchSignalsAMachineGatesTrip(t *testing.T) {
	r := newRig(t, nil)
	sig := &g6signalled{}
	g := g6watch(r, func(context.Context, string, int64, int) time.Duration { return 50 * time.Millisecond }, sig)
	var mu sync.Mutex
	var ids []string
	env := g6watchEnv(t, g, nil)
	watch := func(name string) {
		env.RegisterActivityWithOptions(func(ctx context.Context, _, _ string) error {
			info := activity.GetInfo(ctx)
			mu.Lock()
			ids = append(ids, info.ActivityID)
			mu.Unlock()
			return g6hold(ctx, 300*time.Millisecond)
		}, activity.RegisterOptions{Name: name})
		g6exec(t, env, name, r.task, "x")
	}
	watch(factoryd.ActivityWaitChecks)
	watch(factoryd.ActivitySetState)
	watch(factoryd.ActivityOpenTrip)
	watch(factoryd.ActivityGatePolicy)
	alerts := g6alerts(t, r)
	if len(alerts) != 4 {
		t.Fatalf("alerts = %d, want one per overrun", len(alerts))
	}
	trips, wfIDs := sig.got()
	mu.Lock()
	checks := ids[0]
	mu.Unlock()
	if len(trips) != 1 || wfIDs[0] == "" {
		t.Fatalf("signals = %+v, want the check wait's only", trips)
	}
	tr := trips[0]
	if tr.Activity != factoryd.ActivityWaitChecks || tr.ActivityID != checks || tr.Attempt != 1 ||
		tr.AlertID != alerts[0].ID || tr.Bound != 50*time.Millisecond || tr.Started.IsZero() {
		t.Fatalf("trip = %+v, want the check wait's trip at its 50ms bound", tr)
	}
}

func TestG6WatchRetryEndsTheAttemptForARetry(t *testing.T) {
	r := newRig(t, nil)
	sig := &g6signalled{}
	g := g6watch(r, func(context.Context, string, int64, int) time.Duration { return 50 * time.Millisecond }, sig)
	var mu sync.Mutex
	running := false
	sig.onTrip = func(wf string, tr factoryd.GateTrip) {
		mu.Lock()
		// another attempt of the run is not the one that tripped
		running = g.Running(wf, tr.ActivityID, tr.Attempt) && !g.Running(wf, tr.ActivityID, tr.Attempt+1) && !g.Retry(wf, tr.ActivityID, tr.Attempt+1)
		mu.Unlock()
		g.Retry(wf, tr.ActivityID, tr.Attempt)
	}
	env := g6watchEnv(t, g, func(env *testsuite.TestActivityEnvironment) {
		env.RegisterActivityWithOptions(func(ctx context.Context, _, _ string) error { return g6hold(ctx, 5*time.Second) }, activity.RegisterOptions{Name: factoryd.ActivityWaitChecks})
	})
	_, err := env.ExecuteActivity(factoryd.ActivityWaitChecks, r.task, "c1")
	var app *temporal.ApplicationError
	mu.Lock()
	defer mu.Unlock()
	if !running || err == nil {
		t.Fatalf("running = %v, err = %v", running, err)
	}
	if !errors.As(err, &app) || app.Type() != "gate_supervisor_retry" || app.NonRetryable() {
		t.Fatalf("err = %v, want a retryable gate_supervisor_retry application error", err)
	}
}

// g6bound is the rig's PinnedBound over the version in force.
func g6bound(r *rig) func(context.Context, string, int64, int) time.Duration {
	return factoryd.PinnedBound(func() policy.Version { return r.v },
		func(context.Context, int64) (policy.Version, bool, error) { return r.v, true, nil })
}

// A tell that finds the timer fired is kept for the wait: the audit of
// five parts past a 30ms bound trips once, and the waves' tells raise no
// second trip.
