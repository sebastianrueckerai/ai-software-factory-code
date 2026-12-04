package factoryd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	nodeMem = 13240272 << 10 // a production node's allocatable memory
	gib     = int64(1) << 30
)

// A session requests 22 GiB of storage and 250m; the runner pod one gate
// needs 15 GiB, 1000m and 1Gi. Heavy sessions (coding) request 4Gi of
// memory, light ones (planner-cards) 1Gi.
func testPlaces(kube *fakeKube, repos ...CIRepo) *SessionPlaces {
	r := &Runner{cfg: testRunnerConfig()}
	return &SessionPlaces{Kube: kube, Repos: func(context.Context) ([]CIRepo, error) { return repos, nil },
		Need: func(track string) podNeed {
			if track == "light" {
				return r.sessionNeed("planner-cards")
			}
			return r.sessionNeed("coding-card")
		},
		Namespace: func(id string) string { return "ns-" + id },
		Runner:    (&CISpawner{cfg: CIConfig{Label: "x"}}).RunnerNeed()}
}

func roomOf(t *testing.T, kube *fakeKube, repos ...CIRepo) *nodeRoom {
	t.Helper()
	room, err := testPlaces(kube, repos...).Room(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return room
}

func holder(id, track string) Task { return Task{ID: id, Track: track} }

// capacity is how many more cards of track the room admits beside holders:
// each admitted card holds a slot and has no pod yet.
func capacity(room *nodeRoom, holders []Task, track string) int {
	n := 0
	for {
		if !room.admits(slices.Concat(holders, slices.Repeat([]Task{holder("x", track)}, n)), holder("new", track)) {
			return n
		}
		n++
	}
}

// Three nodes of production memory (13240272Ki, 12.627Gi), 250 GiB of
// storage and 4 CPU; the runner pod takes 1Gi, 15 GiB and 1000m of each.
// Memory left per node is 11.627Gi = 12191696Ki, storage 235 GiB, CPU 3000m.
// A heavy session (4Gi = 4194304Ki, 7 GiB, 500m): memory gives 2, storage
// 33, CPU 6, so 2 per node and 6 in all. A light one (1Gi, 2 GiB, 250m):
// memory 11, storage 117, CPU 12, so 11 per node and 33 in all.
func threeNodes() *fakeKube {
	kube := newFakeKube()
	for _, n := range []string{"a", "b", "c"} {
		kube.nodes = append(kube.nodes, NodeStorage{Name: n, Allocatable: 250 * gib, AllocatableCPU: 4000, AllocatableMemory: nodeMem})
	}
	return kube
}

func TestAdmissionHoldsMoreLightCardsThanHeavyOnes(t *testing.T) {
	room := roomOf(t, threeNodes())
	if got := capacity(room, nil, "heavy"); got != 6 {
		t.Errorf("heavy cards admitted = %d, want 6 (2 per node)", got)
	}
	if got := capacity(room, nil, "light"); got != 33 {
		t.Errorf("light cards admitted = %d, want 33 (11 per node)", got)
	}
}

// Four heavy cards hold slots, placed two on a and two on b. a and b have
// 12191696Ki - 8388608Ki = 3803088Ki (3.63Gi) of memory and 2000m of CPU
// left, so 3 light cards each by memory; c holds 11: 17 in all. Heavy
// cards: only c's 2 are left.
func TestAdmissionPlacesEachHolderOnANodeBeforeTheNewCard(t *testing.T) {
	room := roomOf(t, threeNodes())
	holders := []Task{holder("h1", "heavy"), holder("h2", "heavy"), holder("h3", "heavy"), holder("h4", "heavy")}
	if got := capacity(room, holders, "light"); got != 17 {
		t.Errorf("light cards beside 4 heavy = %d, want 17 (3 + 3 + 11)", got)
	}
	if got := capacity(room, holders, "heavy"); got != 2 {
		t.Errorf("heavy cards beside 4 heavy = %d, want 2", got)
	}
}

// One node. h1's pod runs and its requests (4Gi, 22 GiB, 250m) sit in the
// node's requested: room 13240272Ki - 4194304Ki - 1048576Ki = 7997392Ki. h2
// holds a slot and has no pod: it reserves 4194304Ki, leaving 3803088Ki, so
// a new heavy card (4194304Ki) is refused and a light one (1048576Ki) is
// not. Without h2 the new heavy card fits.
func TestASlotHolderWithoutAPodReservesItsNeed(t *testing.T) {
	kube := newFakeKube()
	kube.nodes = []NodeStorage{{Name: "a", Allocatable: 250 * gib, Requested: 22 * gib, AllocatableCPU: 4000, RequestedCPU: 250,
		AllocatableMemory: nodeMem, RequestedMemory: 4 * gib, SessionPods: []string{"ns-h1"}}}
	room := roomOf(t, kube)
	h1, h2 := holder("h1", "heavy"), holder("h2", "heavy")
	if room.admits([]Task{h1, h2}, holder("new", "heavy")) {
		t.Error("a heavy card was admitted beside a running session and a holder without a pod: 3803088Ki left")
	}
	if !room.admits([]Task{h1, h2}, holder("new", "light")) {
		t.Error("a light card was refused with 3803088Ki left")
	}
	if !room.admits([]Task{h1}, holder("new", "heavy")) {
		t.Error("a heavy card was refused beside one running session: 7997392Ki left")
	}
}

func TestAdmissionRefusesWhenTheNodesCannotBeRead(t *testing.T) {
	if (&nodeRoom{}).admits(nil, holder("new", "light")) {
		t.Fatal("a card was admitted on nodes that were not read")
	}
}

// Taints keep sessions off a node: only c is untainted, so 2 heavy cards.
func TestAdmissionSkipsTaintedNodes(t *testing.T) {
	kube := threeNodes()
	kube.nodes[0].Taints = []NodeTaint{{"k", "v", "NoSchedule"}}
	kube.nodes[1].Taints = []NodeTaint{{"k", "v", "NoExecute"}}
	if got := capacity(roomOf(t, kube), nil, "heavy"); got != 2 {
		t.Fatalf("heavy cards with two tainted nodes = %d, want 2", got)
	}
	kube.nodes[1].Taints = []NodeTaint{{"k", "v", "PreferNoSchedule"}}
	if got := capacity(roomOf(t, kube), nil, "heavy"); got != 4 {
		t.Fatalf("heavy cards with a PreferNoSchedule taint = %d, want 4", got)
	}
}

// Each resource can be the one that binds; the caches' reserve takes storage.
func TestAdmissionIsBoundByTheScarcestResource(t *testing.T) {
	big := int64(nodeMem) * 4
	for _, c := range []struct {
		name  string
		node  NodeStorage
		repos []CIRepo
		want  int
	}{
		// (50-15)/7 = 5 against 12 by memory
		{"storage", NodeStorage{Allocatable: 50 * gib, AllocatableCPU: 8000, AllocatableMemory: big}, nil, 5},
		// (1500-1000)/500 = 1 against 6 by memory and 68 by storage
		{"cpu", NodeStorage{Allocatable: 500 * gib, AllocatableCPU: 1500, AllocatableMemory: big}, nil, 1},
		// 85 - 20 reserve (two caches of 10 GiB) - 15 = 50 -> 7; without the reserve 70/7 = 10
		{"reserve", NodeStorage{Allocatable: 85 * gib, AllocatableCPU: 8000, AllocatableMemory: big}, []CIRepo{{Cache: "c", AgentCache: "a", CacheGiB: 10}}, 7},
		// less than the runner pod's room: none, never negative
		{"no room", NodeStorage{Allocatable: 10 * gib, AllocatableCPU: 8000, AllocatableMemory: big}, nil, 0},
	} {
		kube := newFakeKube()
		kube.nodes = []NodeStorage{c.node}
		if got := capacity(roomOf(t, kube, c.repos...), nil, "heavy"); got != c.want {
			t.Errorf("%s: cards admitted = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestAdmissionRoomFailsWhenTheNodesCannotBeRead(t *testing.T) {
	kube := newFakeKube()
	kube.nodesErr = errors.New("api down")
	if _, err := testPlaces(kube).Room(context.Background()); err == nil {
		t.Fatal("no error for an unreadable node list")
	}
}

// places is a room of n nodes that each hold exactly one session.
func places(n int) func(context.Context) (*nodeRoom, error) {
	need := podNeed{storage: 22 * gib, cpu: 250, mem: 4 * gib}
	room := &nodeRoom{read: true, running: map[string]bool{}, need: func(string) podNeed { return need },
		namespace: func(id string) string { return "ns-" + id }}
	for range n {
		room.free = append(room.free, need)
	}
	return func(context.Context) (*nodeRoom, error) { return room, nil }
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
	bounded.Places = func(ctx context.Context) (*nodeRoom, error) {
		if fail {
			return nil, errors.New("api down")
		}
		return places(3)(ctx)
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
