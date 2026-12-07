package factoryd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	nodeMem  = 13240272 << 10 // a production node's allocatable memory, 12929.95Mi
	nodeDisk = 89671164575    // its allocatable ephemeral storage, 83.51 GiB
	nodeCPU  = 7950
	gib      = int64(1) << 30
)

// The needs of a small session (a planner step), a coding session and a
// heavy CI job (the code repository's test job, as its project file sizes
// it).
var (
	smallNeed   = PodNeed{Storage: 2 * gib, CPU: 250, Memory: gib}
	codingNeed  = PodNeed{Storage: 7 * gib, CPU: 500, Memory: 4 * gib}
	heavyCINeed = PodNeed{Storage: 6 * gib, CPU: 2000, Memory: 4500 * mib}
)

// testPlacer places on kube's nodes beside repos' caches. A card on track
// "light" runs small sessions, any other track coding sessions.
func testPlacer(kube *fakeKube, repos ...CIRepo) *Placer {
	r := &Runner{cfg: testRunnerConfig()}
	return &Placer{Kube: kube, Repos: func(context.Context) ([]CIRepo, error) { return repos, nil },
		Need: func(track string) PodNeed {
			if track == "light" {
				return r.sessionNeed("planner-cards")
			}
			return r.sessionNeed("coding-card")
		},
		Namespace: func(id string) string { return "ns-" + id }}
}

func roomOf(t *testing.T, kube *fakeKube, repos ...CIRepo) *nodeRoom {
	t.Helper()
	room, err := testPlacer(kube, repos...).Read(context.Background())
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

// prodNodes are the three production nodes, sf-0 to sf-2, whose platform
// pods request 6451Mi, 5837Mi and 5018Mi of memory (6.3, 5.7 and 4.9 GiB):
// 6478.95Mi, 7092.95Mi and 7911.95Mi are left. The code repository's two
// caches of 10 GiB leave 83.51 - 20 = 63.51 GiB of storage on each.
func prodNodes() *fakeKube {
	kube := newFakeKube()
	for i, mem := range []int64{6451, 5837, 5018} {
		kube.nodes = append(kube.nodes, NodeStorage{Name: fmt.Sprintf("sf-%d", i), Allocatable: nodeDisk, AllocatableCPU: nodeCPU,
			AllocatableMemory: nodeMem, RequestedMemory: mem * mib})
	}
	return kube
}

var codeCaches = CIRepo{AgentCache: "cache-agent-code", CacheGiB: 10}

// take promises need on p until a node has no room for it, and says how
// many it placed on each node.
func take(t *testing.T, p *Placer, need PodNeed) map[string]int {
	t.Helper()
	placed := map[string]int{}
	for range 100 {
		node, release, _, err := p.Take(context.Background(), fmt.Sprintf("ns/pod-%d", len(placed)), need)
		if err != nil {
			t.Fatal(err)
		}
		if release == nil {
			return placed
		}
		placed[node]++
	}
	t.Fatalf("100 pods of %+v placed", need)
	return nil
}

// Alone, the nodes hold floor(free / need) of each kind, bound by memory:
// small sessions 6 + 6 + 7 = 19 (6478.95/1024, 7092.95/1024,
// 7911.95/1024), coding sessions 1 + 1 + 1 and heavy CI jobs 1 + 1 + 1
// (4096Mi and 4500Mi each). Storage (63.51 GiB) and CPU (7950m) bind none.
func TestPlacerOnProductionNodesAlone(t *testing.T) {
	for name, c := range map[string]struct {
		need PodNeed
		want map[string]int
	}{
		"small sessions":  {smallNeed, map[string]int{"sf-0": 6, "sf-1": 6, "sf-2": 7}},
		"coding sessions": {codingNeed, map[string]int{"sf-0": 1, "sf-1": 1, "sf-2": 1}},
		"heavy CI jobs":   {heavyCINeed, map[string]int{"sf-0": 1, "sf-1": 1, "sf-2": 1}},
	} {
		if got := take(t, testPlacer(prodNodes(), codeCaches), c.need); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s placed %v, want %v", name, got, c.want)
		}
	}
}

// Mixed: each pod goes to the node with the most memory free. Three coding
// sessions take sf-2, sf-1 and sf-0 and leave 2382.95Mi, 2996.95Mi and
// 3815.95Mi: 2 + 2 + 3 small sessions, no heavy CI job. Two heavy CI jobs
// first take sf-2 (3411.95Mi left) and sf-1 (2592.95Mi left): one coding
// session fits, on sf-0 (2382.95Mi left), then 2 + 2 + 3 small sessions.
func TestPlacerOnProductionNodesMixed(t *testing.T) {
	p := testPlacer(prodNodes(), codeCaches)
	if got := take(t, p, codingNeed); !reflect.DeepEqual(got, map[string]int{"sf-0": 1, "sf-1": 1, "sf-2": 1}) {
		t.Fatalf("coding sessions placed %v", got)
	}
	if got := take(t, p, heavyCINeed); len(got) != 0 {
		t.Errorf("heavy CI jobs beside 3 coding sessions placed %v, want none", got)
	}
	if got := take(t, p, smallNeed); !reflect.DeepEqual(got, map[string]int{"sf-0": 2, "sf-1": 2, "sf-2": 3}) {
		t.Errorf("small sessions beside 3 coding sessions placed %v, want 2, 2 and 3", got)
	}
	p = testPlacer(prodNodes(), codeCaches)
	for i, want := range []string{"sf-2", "sf-1"} {
		if node, release, why, err := p.Take(context.Background(), fmt.Sprintf("factory-agents-ci-%d/ci-runner", i+1), heavyCINeed); err != nil || release == nil || node != want {
			t.Fatalf("a heavy CI job placed on %q (%s, %v), want %s", node, why, err, want)
		}
	}
	if got := take(t, p, codingNeed); !reflect.DeepEqual(got, map[string]int{"sf-0": 1}) {
		t.Errorf("coding sessions beside 2 heavy CI jobs placed %v, want 1 on sf-0", got)
	}
	if got := take(t, p, smallNeed); !reflect.DeepEqual(got, map[string]int{"sf-0": 2, "sf-1": 2, "sf-2": 3}) {
		t.Errorf("small sessions placed %v, want 2, 2 and 3", got)
	}
}

// sf-2 alone takes work: it has 7911.95Mi free, room for one heavy CI job
// of 4500Mi and not two. The second is refused while the first is
// promised, and after the first pod is created and counts on its node,
// its promise still standing: the pod counts once. A small session still
// fits beside it.
func TestPlacerPutsNoSecondHeavyCIJobOnANodeWithRoomForOne(t *testing.T) {
	kube := prodNodes()
	for i := range 2 {
		kube.nodes[i].Taints = []NodeTaint{{"k", "v", "NoSchedule"}}
	}
	p := testPlacer(kube, codeCaches)
	node, release, _, err := p.Take(context.Background(), "factory-agents-ci-1/ci-runner", heavyCINeed)
	if err != nil || node != "sf-2" {
		t.Fatalf("first heavy CI job placed on %q, %v; want sf-2", node, err)
	}
	const why = "no node has 4500Mi of memory free"
	if _, second, got, err := p.Take(context.Background(), "factory-agents-ci-2/ci-runner", heavyCINeed); err != nil || second != nil || got != why {
		t.Fatalf("second heavy CI job beside a promised one: placed %v, why %q, err %v; want %q", second != nil, got, err, why)
	}
	kube.nodes[2].RequestedMemory += heavyCINeed.Memory
	kube.nodes[2].RequestedCPU += heavyCINeed.CPU
	kube.nodes[2].Requested += heavyCINeed.Storage
	kube.nodes[2].Pods = append(kube.nodes[2].Pods, "factory-agents-ci-1/ci-runner")
	if _, second, got, err := p.Take(context.Background(), "factory-agents-ci-2/ci-runner", heavyCINeed); err != nil || second != nil || got != why {
		t.Fatalf("second heavy CI job beside a running one: placed %v, why %q, err %v; want %q", second != nil, got, err, why)
	}
	if _, second, _, _ := p.Take(context.Background(), "factory-agents-t1/worker-s-1", smallNeed); second == nil {
		t.Fatal("a small session was refused beside the heavy CI job: 3411.95Mi left")
	}
	release()
}

// A pod no node holds yet (unplaced) takes its room as a new pod would:
// sf-2's 7911.95Mi hold one heavy CI job beside a Pending one.
func TestPlacerCountsPendingPods(t *testing.T) {
	kube := prodNodes()
	kube.nodes = kube.nodes[2:]
	kube.unplaced = []UnplacedPod{{Pod: "factory-agents-ci-9/ci-runner", Need: heavyCINeed}}
	if got := take(t, testPlacer(kube, codeCaches), heavyCINeed); len(got) != 0 {
		t.Errorf("heavy CI jobs beside a Pending one placed %v, want none", got)
	}
}

// Alone, the production nodes admit 3 cards on the direct track, which
// runs coding sessions, and 19 on the plan track, whose steps are small.
func TestAdmissionHoldsMoreLightCardsThanHeavyOnes(t *testing.T) {
	room := roomOf(t, prodNodes(), codeCaches)
	if got := capacity(room, nil, "heavy"); got != 3 {
		t.Errorf("heavy cards admitted = %d, want 3 (1 per node)", got)
	}
	if got := capacity(room, nil, "light"); got != 19 {
		t.Errorf("light cards admitted = %d, want 19 (6 + 6 + 7)", got)
	}
}

// Two heavy cards hold slots with no pod: they are placed on sf-2 and sf-1
// and leave 3815.95Mi and 2996.95Mi; sf-0 keeps 6478.95Mi. Light cards:
// 6 + 2 + 3 = 11. Heavy cards: only sf-0's 1.
func TestAdmissionPlacesEachHolderOnANodeBeforeTheNewCard(t *testing.T) {
	room := roomOf(t, prodNodes(), codeCaches)
	holders := []Task{holder("h1", "heavy"), holder("h2", "heavy")}
	if got := capacity(room, holders, "light"); got != 11 {
		t.Errorf("light cards beside 2 heavy = %d, want 11 (6 + 2 + 3)", got)
	}
	if got := capacity(room, holders, "heavy"); got != 1 {
		t.Errorf("heavy cards beside 2 heavy = %d, want 1", got)
	}
}

// One node whose platform requests 1024Mi. h1's pod runs and its 4096Mi
// sit in the node's requested: 12929.95 - 1024 - 4096 = 7809.95Mi left. h2
// holds a slot and has no pod: it reserves 4096Mi, leaving 3713.95Mi, so a
// new heavy card (4096Mi) is refused and a light one (1024Mi) is not.
// Without h2 the new heavy card fits.
func TestASlotHolderWithoutAPodReservesItsNeed(t *testing.T) {
	kube := newFakeKube()
	kube.nodes = []NodeStorage{{Name: "a", Allocatable: nodeDisk, Requested: 7 * gib, AllocatableCPU: nodeCPU, RequestedCPU: 500,
		AllocatableMemory: nodeMem, RequestedMemory: (1024 + 4096) * mib, Pods: []string{"ns-h1/worker-s-h1"}}}
	room := roomOf(t, kube)
	h1, h2 := holder("h1", "heavy"), holder("h2", "heavy")
	if room.admits([]Task{h1, h2}, holder("new", "heavy")) {
		t.Error("a heavy card was admitted beside a running session and a holder without a pod: 3713.95Mi left")
	}
	if !room.admits([]Task{h1, h2}, holder("new", "light")) {
		t.Error("a light card was refused with 3713.95Mi left")
	}
	if !room.admits([]Task{h1}, holder("new", "heavy")) {
		t.Error("a heavy card was refused beside one running session: 7809.95Mi left")
	}
}

func TestAdmissionRefusesWhenTheNodesCannotBeRead(t *testing.T) {
	if (&nodeRoom{}).admits(nil, holder("new", "light")) {
		t.Fatal("a card was admitted on nodes that were not read")
	}
}

// Taints keep sessions off a node: only sf-2 is untainted, so 1 heavy card;
// a PreferNoSchedule taint keeps none off, so 2.
func TestAdmissionSkipsTaintedNodes(t *testing.T) {
	kube := prodNodes()
	kube.nodes[0].Taints = []NodeTaint{{"k", "v", "NoSchedule"}}
	kube.nodes[1].Taints = []NodeTaint{{"k", "v", "NoExecute"}}
	if got := capacity(roomOf(t, kube), nil, "heavy"); got != 1 {
		t.Fatalf("heavy cards with two tainted nodes = %d, want 1", got)
	}
	kube.nodes[1].Taints = []NodeTaint{{"k", "v", "PreferNoSchedule"}}
	if got := capacity(roomOf(t, kube), nil, "heavy"); got != 2 {
		t.Fatalf("heavy cards with a PreferNoSchedule taint = %d, want 2", got)
	}
}

// Each resource can be the one that binds a coding session (7 GiB, 500m,
// 4Gi) on a node with 4 nodes' memory (12 sessions by memory); the caches'
// reserve takes storage.
func TestAdmissionIsBoundByTheScarcestResource(t *testing.T) {
	big := int64(nodeMem) * 4
	for _, c := range []struct {
		name  string
		node  NodeStorage
		repos []CIRepo
		want  int
	}{
		// 50/7 = 7
		{"storage", NodeStorage{Allocatable: 50 * gib, AllocatableCPU: 8000, AllocatableMemory: big}, nil, 7},
		// 1500/500 = 3
		{"cpu", NodeStorage{Allocatable: 500 * gib, AllocatableCPU: 1500, AllocatableMemory: big}, nil, 3},
		// 85 - 10 reserve (the agents' cache; a CI job's is its pod's own) = 75 -> 10; without the reserve 12 by storage and memory
		{"reserve", NodeStorage{Allocatable: 85 * gib, AllocatableCPU: 8000, AllocatableMemory: big}, []CIRepo{codeCaches}, 10},
		// less than one session: none, never negative
		{"no room", NodeStorage{Allocatable: 5 * gib, AllocatableCPU: 8000, AllocatableMemory: big}, nil, 0},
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
	if _, err := testPlacer(kube).Read(context.Background()); err == nil {
		t.Fatal("no error for an unreadable node list")
	}
}

// places is a room of n nodes that each hold exactly one session.
func places(n int) func(context.Context) (*nodeRoom, error) {
	need := codingNeed
	room := &nodeRoom{read: true, running: map[string]bool{}, need: func(string) PodNeed { return need },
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
	down := newFakeKube()
	down.nodesErr = errors.New("api down")
	bounded.Places = func(ctx context.Context) (*nodeRoom, error) {
		if fail {
			return testPlacer(down).Read(ctx)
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
