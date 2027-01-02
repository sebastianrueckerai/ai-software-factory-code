package gates_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// fillableNodes is one node of 16 GiB, full while full is set and with 8
// GiB free after.
type fillableNodes struct{ full atomic.Bool }

func (n *fillableNodes) NodeStorage(context.Context) ([]kube.NodeStorage, []kube.PodRequest, error) {
	used := int64(8 << 30)
	if n.full.Load() {
		used = 16 << 30
	}
	return []kube.NodeStorage{{Name: "n1", Allocatable: 100 << 30, AllocatableCPU: 8000, AllocatableMemory: 16 << 30, RequestedMemory: used}}, nil, nil
}

// A gate whose runner pod waits for a node shows the wait on its card as a
// session's wait shows it, in the card's own state: the in-review card
// carries "waits for a node: a check needs 4Gi of memory, and no node has it free."
// and that other pods hold the nodes while they are full, and none once the pod has its room.
func TestAGatesPodWaitingForANodeShowsTheWaitOnItsCardUntilItStarts(t *testing.T) {
	r := newRig(t, nil)
	c := g2Pods(t, r)
	nodes := &fillableNodes{}
	nodes.full.Store(true)
	r.runner.Placer = &factoryd.Placer{Kube: nodes, Repos: func(context.Context) ([]factoryd.CIRepo, error) { return nil, nil },
		Need: r.runner.TrackNeed, Namespace: r.runner.SessionNamespace}
	g2ReproCard(r, "go test ./internal/x -run TestY")
	c.script(podRuns(g2ReproLine(2, "--- FAIL: TestY at the base")), podRuns(g2ReproLine(0, "ok")))
	synctest.Test(t, func(t *testing.T) {
		done := make(chan error, 1)
		go func() { _, err := g2Reproduction(t, r); done <- err }()
		want := sessionfacts.NodeWaitReason + "a check needs 4Gi of memory, and no node has it free. " + sessionfacts.RoomStaysFull
		await(t, "the card shows the node wait", func() bool {
			row, _, err := r.pg.Task(t.Context(), r.task)
			return err == nil && row.QueueReason == want && row.QueueFactory
		})
		row, _, _ := r.pg.Task(t.Context(), r.task)
		if row.Status != "in-review" || len(c.created()) != 0 {
			t.Fatalf("while it waits the card is %s with %d pods; want in-review and none", row.Status, len(c.created()))
		}
		nodes.full.Store(false)
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Minute):
			t.Fatal("the reproduction did not end after the node had room")
		}
		if row, _, err := r.pg.Task(t.Context(), r.task); err != nil || row.QueueReason != "" || row.QueueFactory || row.Status != "in-review" {
			t.Fatalf("after the pods started the card is %s with %q, %v; want in-review and no wait", row.Status, row.QueueReason, err)
		}
	})
}

// tripCount counts the gate_bound alerts of a watch and the trips it signals
// to the supervisor, the one path that asks a model.
type tripCount struct {
	factoryd.GateStore
	alerts, signals atomic.Int32
}

func (c *tripCount) InsertAlert(ctx context.Context, a alerts.Alert) (int64, error) {
	c.alerts.Add(1)
	return c.GateStore.InsertAlert(ctx, a)
}

// reproWatched runs the reproduction under a watch whose bound is 3s, with
// a node full until the first poll of its wait (10s) and each pod's log
// answering after logDelay, and counts what the watch raised.
func reproWatched(t *testing.T, logDelay time.Duration) *tripCount {
	t.Helper()
	r := newRig(t, nil)
	c := g2Pods(t, r)
	c.mu.Lock()
	c.logDelay = logDelay
	c.mu.Unlock()
	nodes := &fillableNodes{}
	nodes.full.Store(true)
	r.runner.Placer = &factoryd.Placer{Kube: nodes, Repos: func(context.Context) ([]factoryd.CIRepo, error) { return nil, nil },
		Need: r.runner.TrackNeed, Namespace: r.runner.SessionNamespace}
	g2ReproCard(r, "go test ./internal/x -run TestY")
	c.script(podRuns(g2ReproLine(2, "--- FAIL: TestY at the base")), podRuns(g2ReproLine(0, "ok")))
	trips := &tripCount{GateStore: r.pg}
	g := &factoryd.GateWatch{Store: trips,
		Bound: func(context.Context, string, int64, int) time.Duration { return 3 * time.Second },
		Signal: func(context.Context, string, gateresults.GateTrip) error {
			trips.signals.Add(1)
			return nil
		}}
	synctest.Test(t, func(t *testing.T) {
		env := g6watchEnv(t, g, func(env *testsuite.TestActivityEnvironment) { r.runner.RegisterActivities(env) })
		go func() {
			time.Sleep(time.Second)
			nodes.full.Store(false)
		}()
		if _, err := env.ExecuteActivity(stepnames.ActivityGateReproduction, r.task, r.pr, r.head); err != nil {
			t.Fatal(err)
		}
	})
	return trips
}

// A reproduction whose first pod waits for a node past its bound of 3s (the
// wait's first poll is 10s) and then runs instantly raises no gate_bound and
// signals no supervisor, so no model is asked.
func TestAGateWhosePodWaitsPastItsBoundRaisesNoTrip(t *testing.T) {
	trips := reproWatched(t, 0)
	if a, s := trips.alerts.Load(), trips.signals.Load(); a != 0 || s != 0 {
		t.Fatalf("alerts %d, signals %d after a wait of 10s and a run of none; want none", a, s)
	}
}

// A reproduction whose pods wait 10s for a node and then run 4s each, past
// the bound of 3s, trips: the alert comes as it does for a gate that never
// waited, once per pod's run, and its supervisor is signalled.
func TestAGateWhosePodRunsPastItsBoundAfterTheWaitRaisesTheTrip(t *testing.T) {
	trips := reproWatched(t, 4*time.Second)
	if a, s := trips.alerts.Load(), trips.signals.Load(); a != 1 || s != 1 {
		t.Fatalf("alerts %d, signals %d after a wait of 10s and runs of 4s; want one each", a, s)
	}
}

// roomNodes is one node of 16 GiB of memory with free of it free.
type roomNodes struct{ free atomic.Int64 }

func (n *roomNodes) NodeStorage(context.Context) ([]kube.NodeStorage, []kube.PodRequest, error) {
	return []kube.NodeStorage{{Name: "n1", Allocatable: 100 << 30, AllocatableCPU: 8000, AllocatableMemory: 16 << 30, RequestedMemory: 16<<30 - n.free.Load()}}, nil, nil
}

// A gate the workflow runs with a wait step of its own waits for no node
// inside its activity: with the node full the reproduction ends at once,
// its room lost and the shortfall named, before any pod, and its card shows
// no wait of the gate's own.
func TestAGateWhosePodFindsNoRoomEndsItsActivityAtOnce(t *testing.T) {
	r := newRig(t, nil)
	c := g2Pods(t, r)
	nodes := &roomNodes{}
	r.runner.Placer = &factoryd.Placer{Kube: nodes, Repos: func(context.Context) ([]factoryd.CIRepo, error) { return nil, nil },
		Need: r.runner.TrackNeed, Namespace: r.runner.SessionNamespace}
	g2ReproCard(r, "go test ./internal/x -run TestY")
	began, line := time.Now(), time.Now()
	_, err := run[gateresults.ReproResult](t, r, stepnames.ActivityGateReproduction, r.task, r.pr, r.head, line)
	var app *temporal.ApplicationError
	if !errors.As(err, &app) || app.Type() != sessionfacts.ErrRoomLost || !strings.Contains(app.Message(), "a check needs 4Gi of memory, and no node has it free.") {
		t.Fatalf("err = %v; want room_lost naming 4Gi of memory", err)
	}
	if d := time.Since(began); d > 5*time.Second || len(c.created()) != 0 {
		t.Fatalf("the gate took %s and created %d pods; want no wait (a wait polls every 10s) and none", d, len(c.created()))
	}
	if row, _, err := r.pg.Task(t.Context(), r.task); err != nil || row.QueueReason != "" {
		t.Fatalf("queue reason %q, %v; want none", row.QueueReason, err)
	}
}

// The gate's wait step waits for a runner pod's room with the card in
// review and the wait on its row, and holds the room it took for the gate:
// the reproduction then runs both its pods, the head's after the base's
// ahead of a card that waits for room since an hour before the gate, as
// the gate's turn came at its step.
func TestAGatesWaitStepHoldsItsRoomAndTheGateRunsItsPodsOnItsTurn(t *testing.T) {
	r := newRig(t, nil)
	c := g2Pods(t, r)
	nodes := &roomNodes{}
	var older atomic.Bool
	var since time.Time
	r.runner.Placer = &factoryd.Placer{Kube: nodes, Repos: func(context.Context) ([]factoryd.CIRepo, error) { return nil, nil },
		Need: r.runner.TrackNeed, Namespace: r.runner.SessionNamespace,
		Cards: func(context.Context) ([]kernel.Task, error) {
			if !older.Load() {
				return nil, nil
			}
			return []kernel.Task{{ID: "t-older", Status: "queued", QueueSince: &since}}, nil
		}}
	const command = "go test ./internal/x -run TestY"
	g2ReproCard(r, command)
	c.script(podRuns(g2ReproLine(2, "--- FAIL: TestY at the base")), podRuns(g2ReproLine(0, "ok")))
	synctest.Test(t, func(t *testing.T) {
		done := make(chan error, 1)
		line := time.Now()
		since = line.Add(-time.Hour)
		go func() { _, err := r.activity(t.Context(), stepnames.ActivityAwaitRoom, r.task, line); done <- err }()
		want := sessionfacts.NodeWaitReason + "a check needs 4Gi of memory, and no node has it free. " + sessionfacts.RoomStaysFull
		await(t, "the card shows the node wait", func() bool {
			row, _, err := r.pg.Task(t.Context(), r.task)
			return err == nil && row.QueueReason == want && row.QueueFactory
		})
		if row, _, _ := r.pg.Task(t.Context(), r.task); row.Status != "in-review" || len(c.created()) != 0 {
			t.Fatalf("while the step waits the card is %s with %d pods; want in-review and none", row.Status, len(c.created()))
		}
		nodes.free.Store(4 << 30)
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Minute):
			t.Fatal("the wait step did not end after the node had room")
		}
		older.Store(true)
		res, err := run[gateresults.ReproResult](t, r, stepnames.ActivityGateReproduction, r.task, r.pr, r.head, line)
		if err != nil {
			t.Fatal(err)
		}
		if w := (gateresults.ReproResult{Ran: true, Command: command, Exit: 0, Output: "ok", BaseExit: 2}); res != w || len(c.created()) != 2 {
			t.Fatalf("result %+v with %d pods; want %+v with 2", res, len(c.created()), w)
		}
		if row, _, err := r.pg.Task(t.Context(), r.task); err != nil || row.QueueReason != "" || row.QueueFactory || row.Status != "in-review" {
			t.Fatalf("after the gate the card is %s with %q, %v; want in-review and no wait", row.Status, row.QueueReason, err)
		}
	})
}

// livePodNodes is one node of 16 GiB of memory with room for one runner
// pod of 4 GiB beside the rig's runner pods that the cluster still holds
// and that have not ended, as the node read counts them.
type livePodNodes struct{ c *podCluster }

func (n livePodNodes) NodeStorage(context.Context) ([]kube.NodeStorage, []kube.PodRequest, error) {
	n.c.mu.Lock()
	paths := make([]string, 0, len(n.c.labels))
	for p := range n.c.labels {
		paths = append(paths, p)
	}
	n.c.mu.Unlock()
	used := int64(12 << 30)
	for _, p := range paths {
		if o, ok := n.c.api.Object(p); ok {
			if phase, _ := o["status"].(map[string]any)["phase"].(string); phase != "Succeeded" && phase != "Failed" {
				used += 4 << 30
			}
		}
	}
	return []kube.NodeStorage{{Name: "n1", Allocatable: 100 << 30, AllocatableCPU: 8000, AllocatableMemory: 16 << 30, RequestedMemory: used}}, nil, nil
}

// On a node with room for one runner pod the reproduction's head pod does
// not compete with the base pod before it, which still runs once its
// report is read: the base pod leaves the node first, the head pod takes
// its room, and the gate ends in one activity with both runs.
func TestAGatesNextPodTakesTheRoomItsFinishedPodLeaves(t *testing.T) {
	r := newRig(t, nil)
	c := g2Pods(t, r)
	r.runner.Placer = &factoryd.Placer{Kube: livePodNodes{c}, Repos: func(context.Context) ([]factoryd.CIRepo, error) { return nil, nil },
		Need: r.runner.TrackNeed, Namespace: r.runner.SessionNamespace}
	const command = "go test ./internal/x -run TestY"
	g2ReproCard(r, command)
	c.script(podRuns(g2ReproLine(2, "--- FAIL: TestY at the base")), podRuns(g2ReproLine(0, "ok")))
	line := time.Now()
	if _, err := r.activity(t.Context(), stepnames.ActivityAwaitRoom, r.task, line); err != nil {
		t.Fatal(err)
	}
	res, err := run[gateresults.ReproResult](t, r, stepnames.ActivityGateReproduction, r.task, r.pr, r.head, line)
	if err != nil {
		t.Fatal(err)
	}
	if w := (gateresults.ReproResult{Ran: true, Command: command, Exit: 0, Output: "ok", BaseExit: 2}); res != w || len(c.created()) != 2 {
		t.Fatalf("result %+v with %d pods; want %+v with 2", res, len(c.created()), w)
	}
}

// The gate's wait step stands in line from the gate's place, the time of
// its first run, not from the step's own schedule: a card that began to
// wait for room after the gate's first run stays behind it, and the step
// takes the node's one free runner pod's room at once.
func TestAGatesWaitStepKeepsTheGatesPlaceInLine(t *testing.T) {
	r := newRig(t, nil)
	g2Pods(t, r)
	nodes := &roomNodes{}
	nodes.free.Store(4 << 30)
	line := time.Now().Add(-time.Hour)
	since := line.Add(time.Minute)
	r.runner.Placer = &factoryd.Placer{Kube: nodes, Repos: func(context.Context) ([]factoryd.CIRepo, error) { return nil, nil },
		Need: r.runner.TrackNeed, Namespace: r.runner.SessionNamespace,
		Cards: func(context.Context) ([]kernel.Task, error) {
			return []kernel.Task{{ID: "t-later", Status: "queued", QueueSince: &since}}, nil
		}}
	g2ReproCard(r, "go test ./internal/x -run TestY")
	began := time.Now()
	if _, err := r.activity(t.Context(), stepnames.ActivityAwaitRoom, r.task, line); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(began); d > 5*time.Second {
		t.Fatalf("the step took %s; want the room at once, ahead of the card that waits since a minute after the gate", d)
	}
}

// A gate's runner pod the scheduler refuses room on the node it was pinned
// to ends the activity with its room lost, and the pod is gone.
func TestAGatesPodTheSchedulerRefusesRoomLosesItsRoom(t *testing.T) {
	r := newRig(t, nil)
	c := g2Pods(t, r)
	nodes := &roomNodes{}
	nodes.free.Store(4 << 30)
	r.runner.Placer = &factoryd.Placer{Kube: nodes, Repos: func(context.Context) ([]factoryd.CIRepo, error) { return nil, nil },
		Need: r.runner.TrackNeed, Namespace: r.runner.SessionNamespace}
	g2ReproCard(r, "go test ./internal/x -run TestY")
	refused := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	c.script(podScript{status: `{"phase":"Pending","conditions":[{"type":"PodScheduled","status":"False","reason":"Unschedulable",` +
		`"message":"0/1 nodes are available: 1 Insufficient memory.","lastTransitionTime":"` + refused + `"}]}`})
	_, err := run[gateresults.ReproResult](t, r, stepnames.ActivityGateReproduction, r.task, r.pr, r.head, time.Now())
	var app *temporal.ApplicationError
	if !errors.As(err, &app) || app.Type() != sessionfacts.ErrRoomLost || !strings.Contains(app.Message(), "the scheduler refused pod repro-") {
		t.Fatalf("err = %v; want room_lost on the scheduler's refusal", err)
	}
	if pods := c.created(); len(pods) != 1 {
		t.Fatalf("pods %q; want the one refused", pods)
	} else if _, ok := c.api.Object("/api/v1/namespaces/" + r.runner.SessionNamespace(r.task) + "/pods/" + pods[0]); ok {
		t.Fatalf("the refused pod %s is left", pods[0])
	}
}

// A gate's pod before the next that stays terminating once deleted holds
// the next pod no longer than its grace and a minute: the activity then
// ends with its room lost, naming the pod that did not leave, so the wait
// for the node goes on outside it.
func TestAGatesPodThatDoesNotLeaveEndsTheActivityRoomLost(t *testing.T) {
	r := newRig(t, nil)
	c := g2Pods(t, r)
	c.mu.Lock()
	c.stuck = true
	c.mu.Unlock()
	r.runner.Placer = &factoryd.Placer{Kube: livePodNodes{c}, Repos: func(context.Context) ([]factoryd.CIRepo, error) { return nil, nil },
		Need: r.runner.TrackNeed, Namespace: r.runner.SessionNamespace}
	g2ReproCard(r, "go test ./internal/x -run TestY")
	c.script(podRuns(g2ReproLine(2, "--- FAIL: TestY at the base")), podRuns(g2ReproLine(0, "ok")))
	synctest.Test(t, func(t *testing.T) {
		line := time.Now()
		if _, err := r.activity(t.Context(), stepnames.ActivityAwaitRoom, r.task, line); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		_, err := run[gateresults.ReproResult](t, r, stepnames.ActivityGateReproduction, r.task, r.pr, r.head, line)
		took := time.Since(began)
		var app *temporal.ApplicationError
		if !errors.As(err, &app) || app.Type() != sessionfacts.ErrRoomLost || !strings.HasPrefix(app.Message(), sessionfacts.NodeWaitReason) ||
			!strings.Contains(app.Message(), "did not leave the node within 2m0s of its deletion") {
			t.Fatalf("err = %v; want room_lost on the base pod that did not leave", err)
		}
		if took < 2*time.Minute || took > 3*time.Minute || len(c.created()) != 1 {
			t.Fatalf("the gate ended after %s with %d pods; want after its 2m bound with the base pod alone", took, len(c.created()))
		}
	})
}
