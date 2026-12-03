package factoryd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	nodeMem = 13240272 << 10 // a production node's allocatable memory
	gib     = int64(1) << 30
)

func placesOf(t *testing.T, kube *fakeKube, repos ...CIRepo) int {
	t.Helper()
	r := &Runner{cfg: testRunnerConfig()}
	p := &SessionPlaces{Kube: kube, Repos: func(context.Context) ([]CIRepo, error) { return repos, nil },
		Session: r.SessionNeed(), Runner: (&CISpawner{cfg: CIConfig{Label: "x"}}).RunnerNeed()}
	n, err := p.Count(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A session requests 22 GiB, 250m and 4Gi; the runner pod one gate needs
// requests 15 GiB, 1000m and 1Gi. Per node, memory 13240272Ki is 12.627Gi:
//
//	a: other pods 4Gi -> room 12.627-4-1 = 7.627Gi, 1 session; storage (80-20-15)/22 = 2
//	b: other pods 5Gi and one session (4Gi, 22 GiB, 250m, not other) -> 12.627-5-1 = 6.627Gi, 1; storage (80-10-15)/22 = 2
//	c: nothing -> 12.627-1 = 11.627Gi, 2; storage (100-15)/22 = 3
//	d: as c, tainted NoSchedule -> 0
//
// So 1 + 1 + 2 + 0 = 4.
func TestSessionPlacesAreWhatEachNodeHoldsBesideItsOtherPods(t *testing.T) {
	kube := newFakeKube()
	kube.nodes = []NodeStorage{
		{Name: "a", Allocatable: 80 * gib, Requested: 20 * gib, AllocatableCPU: 4000, RequestedCPU: 500, AllocatableMemory: nodeMem, RequestedMemory: 4 * gib},
		{Name: "b", Allocatable: 80 * gib, Requested: 32 * gib, AllocatableCPU: 4000, RequestedCPU: 750, AllocatableMemory: nodeMem, RequestedMemory: 9 * gib,
			Sessions: podRequests{22 * gib, 250, 4 * gib}},
		{Name: "c", Allocatable: 100 * gib, AllocatableCPU: 4000, AllocatableMemory: nodeMem},
		{Name: "d", Allocatable: 100 * gib, AllocatableCPU: 4000, AllocatableMemory: nodeMem, Taints: []NodeTaint{{"k", "v", "NoSchedule"}}},
	}
	if got := placesOf(t, kube); got != 4 {
		t.Fatalf("places = %d, want 4 (1 + 1 + 2 + 0)", got)
	}
	kube.nodes[3].Taints = []NodeTaint{{"k", "v", "NoExecute"}}
	if got := placesOf(t, kube); got != 4 {
		t.Fatalf("places with a NoExecute taint = %d, want 4", got)
	}
	kube.nodes[3].Taints = []NodeTaint{{"k", "v", "PreferNoSchedule"}}
	if got := placesOf(t, kube); got != 6 {
		t.Fatalf("places with a PreferNoSchedule taint = %d, want 6 (d holds 2)", got)
	}
}

// Each resource can be the one that binds; the caches' reserve takes storage.
func TestSessionPlacesAreBoundByTheScarcestResource(t *testing.T) {
	big := int64(nodeMem) * 4
	for _, c := range []struct {
		name  string
		node  NodeStorage
		repos []CIRepo
		want  int
	}{
		// (50-15)/22 = 1 against 7 by memory
		{"storage", NodeStorage{Allocatable: 50 * gib, AllocatableCPU: 8000, AllocatableMemory: big}, nil, 1},
		// (1500-1000)/250 = 2 against 6 by memory and 20 by storage
		{"cpu", NodeStorage{Allocatable: 500 * gib, AllocatableCPU: 1500, AllocatableMemory: big}, nil, 2},
		// 85 - 20 reserve (two caches of 10 GiB) - 15 = 50 -> 2; without the reserve 70/22 = 3
		{"reserve", NodeStorage{Allocatable: 85 * gib, AllocatableCPU: 8000, AllocatableMemory: big}, []CIRepo{{Cache: "c", AgentCache: "a", CacheGiB: 10}}, 2},
		// less than the runner pod's room: none, never negative
		{"no room", NodeStorage{Allocatable: 10 * gib, AllocatableCPU: 8000, AllocatableMemory: big}, nil, 0},
	} {
		kube := newFakeKube()
		kube.nodes = []NodeStorage{c.node}
		if got := placesOf(t, kube, c.repos...); got != c.want {
			t.Errorf("%s: places = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestSessionPlacesFailWhenTheNodesCannotBeRead(t *testing.T) {
	kube := newFakeKube()
	kube.nodesErr = errors.New("api down")
	p := &SessionPlaces{Kube: kube, Repos: func(context.Context) ([]CIRepo, error) { return nil, nil }}
	if _, err := p.Count(context.Background()); err == nil {
		t.Fatal("no error for an unreadable node list")
	}
}

// places is a fixed count of sessions the nodes hold.
func places(n int) func(context.Context) (int, error) {
	return func(context.Context) (int, error) { return n, nil }
}

func multiTree(wip int) policy.Tree {
	return policy.Tree{Projects: map[string]policy.ProjectConfig{
		"a": {Repository: "a/app", WorkInProgress: wip},
		"b": {Repository: "b/app", WorkInProgress: wip}}}
}

func inRepo(task Task, repo string) Task { task.Repository = repo; return task }

func placesFixture(wip, n int, tasks ...Task) (*fakeStore, *recordingWorkflows, BoundedWorkflows) {
	store := newFakeStore()
	for _, task := range tasks {
		store.tasks[task.ID] = task
	}
	rec := &recordingWorkflows{}
	return store, rec, BoundedWorkflows{Workflows: rec, Store: store, Policy: func() policy.Tree { return multiTree(wip) }, Places: places(n)}
}

func queuedCard(id, repo string, issue int64) Task {
	return Task{ID: id, Repository: repo, Kind: "agent", Track: "direct", Status: "queued", IssueNumber: issue}
}

// Project a holds one slot and project b one; the nodes hold two. Each
// project is under its work_in_progress of 5, yet a new card of a waits.
func TestBoundedHoldsACardWhenTheNodesHoldNoMorePlaces(t *testing.T) {
	ctx := context.Background()
	store, rec, bounded := placesFixture(5, 2,
		inRepo(parkedCard("ra", "running"), "a/app"), inRepo(parkedCard("rb", "running"), "b/app"), queuedCard("qa", "a/app", 1))
	if err := bounded.Start(ctx, "qa"); err != nil {
		t.Fatal(err)
	}
	if len(rec.starts) != 0 {
		t.Fatalf("starts = %v, want none at 2 live of 2 places", rec.starts)
	}
	if q, _, _ := store.Task(ctx, "qa"); q.QueueReason != "work bound 2 of 2 on the nodes" {
		t.Fatalf("reason = %q", q.QueueReason)
	}
	bounded.Places = places(3)
	if err := bounded.Start(ctx, "qa"); err != nil {
		t.Fatal(err)
	}
	if len(rec.starts) != 1 {
		t.Fatalf("starts = %v, want qa at 2 live of 3 places", rec.starts)
	}
}

// A resumed card of project b waits for the one place; a never-started card
// of project a, whose project has room, waits behind it; once b's card
// runs, a's card still finds no place.
func TestAResumedCardOfAnotherProjectGoesBeforeANeverStartedOne(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	w := inRepo(parkedCard("wb", "queued"), "b/app")
	w.AdmittedAt, w.ResumedAt = &at, &at
	store, rec, bounded := placesFixture(5, 2,
		inRepo(parkedCard("ra", "running"), "a/app"), w, queuedCard("qa", "a/app", 1))
	if err := bounded.Start(ctx, "qa"); err != nil {
		t.Fatal(err)
	}
	if len(rec.starts) != 0 {
		t.Fatalf("starts = %v, want none while a resumed card of b waits", rec.starts)
	}
	if q, _, _ := store.Task(ctx, "qa"); q.QueueReason != "work bound 1 of 5, 1 resumed first" {
		t.Fatalf("reason = %q", q.QueueReason)
	}
	if err := store.MarkStarted(ctx, "wb"); err != nil {
		t.Fatal(err)
	}
	bounded.Places = places(2)
	if err := bounded.Start(ctx, "qa"); err != nil {
		t.Fatal(err)
	}
	if len(rec.starts) != 0 {
		t.Fatalf("starts = %v, want none at 2 live of 2 places", rec.starts)
	}
}

// A resumed card of a full project takes no place, so it is ahead of no one.
func TestAResumedCardOfAFullProjectBlocksNoOtherProject(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	w := inRepo(parkedCard("wb", "queued"), "b/app")
	w.ResumedAt = &at
	_, rec, bounded := placesFixture(1, 9,
		inRepo(parkedCard("rb", "running"), "b/app"), w, queuedCard("qa", "a/app", 1))
	if err := bounded.Start(ctx, "qa"); err != nil {
		t.Fatal(err)
	}
	if len(rec.starts) != 1 {
		t.Fatalf("starts = %v, want qa: b is at its own bound, so wb takes no place", rec.starts)
	}
}

// Two resumed cards of different projects, both queued at the factory-wide
// bound, keep one order, the oldest resumption first: when a place frees,
// the newer one asks first and waits behind the older.
func TestResumedCardsKeepOneOrderAcrossProjects(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	pa, pb := inRepo(parkedCard("pa", "waiting-human"), "a/app"), inRepo(parkedCard("pb", "waiting-human"), "b/app")
	store, _, _ := placesFixture(5, 1, pa, pb, inRepo(parkedCard("r", "running"), "a/app"))
	r := surgeRunner(store, multiTree(5))
	r.Places = places(1)
	for _, c := range []struct {
		id    string
		since time.Time
	}{{"pa", at}, {"pb", at.Add(time.Minute)}} {
		if s, err := r.AdmitResume(ctx, c.id, c.since); err != nil || s.Granted {
			t.Fatalf("%s: granted %v, err %v; want a wait at 1 live of 1 place", c.id, s.Granted, err)
		}
	}
	r.Places = places(2)
	if s, err := r.AdmitResume(ctx, "pb", time.Time{}); err != nil || s.Granted || s.Ahead != 1 {
		t.Fatalf("pb: granted %v, ahead %d, err %v; want a wait behind pa", s.Granted, s.Ahead, err)
	}
	if s, err := r.AdmitResume(ctx, "pa", time.Time{}); err != nil || !s.Granted {
		t.Fatalf("pa: granted %v, err %v; want the free place", s.Granted, err)
	}
}

// A resumed card at the nodes' bound waits queued, however many places its
// own project has left; no surge lets it overshoot.
func TestAResumedCardGetsNoRoomBeyondThePlaces(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	store.tasks["r1"] = inRepo(parkedCard("r1", "running"), "b/app")
	store.tasks["p"] = inRepo(parkedCard("p", "waiting-human"), "a/app")
	r := surgeRunner(store, multiTree(5))
	r.Places = places(1)
	s, err := r.AdmitResume(ctx, "p", time.Time{})
	if err != nil || s.Granted {
		t.Fatalf("granted %v, err %v; want a wait at 1 live of 1 place", s.Granted, err)
	}
	if p, _, _ := store.Task(ctx, "p"); p.QueueReason != "resumed: work bound 1 of 1 on the nodes, 0 ahead" {
		t.Fatalf("reason = %q", p.QueueReason)
	}
}

// An unreadable node list admits nothing new and logs once until a read
// succeeds.
func TestAnUnreadableNodeListAdmitsNothingAndLogsOnce(t *testing.T) {
	ctx := context.Background()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func(out io.Writer) func() { return func() { log.SetOutput(out) } }(log.Writer()))
	placesFailing.Store(false)
	fail := true
	store, rec, bounded := placesFixture(5, 0, inRepo(parkedCard("p", "waiting-human"), "a/app"), queuedCard("q1", "a/app", 1), queuedCard("q2", "a/app", 2))
	bounded.Places = func(context.Context) (int, error) {
		if fail {
			return 0, errors.New("api down")
		}
		return 3, nil
	}
	for _, id := range []string{"q1", "q2"} {
		if err := bounded.Start(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	r := surgeRunner(store, multiTree(5))
	r.Places = bounded.Places
	if s, err := r.AdmitResume(ctx, "p", time.Time{}); err != nil || s.Granted {
		t.Fatalf("resumed: granted %v, err %v; want a wait", s.Granted, err)
	}
	if len(rec.starts) != 0 {
		t.Fatalf("starts = %v, want none", rec.starts)
	}
	if q, _, _ := store.Task(ctx, "q1"); q.QueueReason != "work bound nodes unreadable" {
		t.Fatalf("reason = %q", q.QueueReason)
	}
	if n := strings.Count(logs.String(), "the nodes cannot be read"); n != 1 {
		t.Fatalf("logged %d times, want once:\n%s", n, logs.String())
	}
	fail = false
	if s, err := r.AdmitResume(ctx, "p", time.Time{}); err != nil || !s.Granted {
		t.Fatalf("resumed: granted %v, err %v; want a start once the nodes can be read", s.Granted, err)
	}
	if err := bounded.Start(ctx, "q1"); err != nil {
		t.Fatal(err)
	}
	if len(rec.starts) == 0 {
		t.Fatal("no start once the nodes can be read")
	}
}
