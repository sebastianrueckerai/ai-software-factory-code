package gates_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
// carries "waits for a node: no node has 4Gi of memory free" while the
// nodes are full, and none once the pod has its room.
func TestAGatesPodWaitingForANodeShowsTheWaitOnItsCardUntilItStarts(t *testing.T) {
	r := newRig(t, nil)
	c := g2Pods(t, r)
	nodes := &fillableNodes{}
	nodes.full.Store(true)
	r.runner.Placer = &factoryd.Placer{Kube: nodes, Repos: func(context.Context) ([]factoryd.CIRepo, error) { return nil, nil },
		Need: r.runner.TrackNeed, Namespace: r.runner.SessionNamespace}
	g2ReproCard(r, "go test ./internal/x -run TestY")
	c.script(podRuns(g2ReproLine(2, "--- FAIL: TestY at the base")), podRuns(g2ReproLine(0, "ok")))
	done := make(chan error, 1)
	go func() { _, err := g2Reproduction(t, r); done <- err }()
	want := sessionfacts.NodeWaitReason + "no node has 4Gi of memory free"
	await(t, "the card shows the node wait", func() bool {
		row, _, err := r.pg.Task(t.Context(), r.task)
		return err == nil && row.QueueReason == want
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
	if row, _, err := r.pg.Task(t.Context(), r.task); err != nil || row.QueueReason != "" || row.Status != "in-review" {
		t.Fatalf("after the pods started the card is %s with %q, %v; want in-review and no wait", row.Status, row.QueueReason, err)
	}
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
	env := g6watchEnv(t, g, func(env *testsuite.TestActivityEnvironment) { r.runner.RegisterActivities(env) })
	go func() {
		time.Sleep(time.Second)
		nodes.full.Store(false)
	}()
	if _, err := env.ExecuteActivity(stepnames.ActivityGateReproduction, r.task, r.pr, r.head); err != nil {
		t.Fatal(err)
	}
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
