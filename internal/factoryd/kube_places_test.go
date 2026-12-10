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
	r := assemble(&runnerBase{cfg: testRunnerConfig()})
	return &Placer{Kube: kube, Repos: func(context.Context) ([]CIRepo, error) { return repos, nil },
		Need: func(track string) PodNeed {
			if track == "light" {
				return r.sessionNeed("planner-cards")
			}
			return r.sessionNeed("coding-card")
		},
		Namespace: func(id string) string { return "ns-" + id }}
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
