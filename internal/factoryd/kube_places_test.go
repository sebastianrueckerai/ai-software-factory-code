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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

func multiTree(wip int) policy.Tree {
	return policy.Tree{Projects: map[string]policy.ProjectConfig{
		"a": {Repository: "a/app", WorkInProgress: wip},
		"b": {Repository: "b/app", WorkInProgress: wip}}}
}

func inRepo(task Task, repo string) Task { task.Repository = repo; return task }

func queuedCard(id, repo string, issue int64) Task {
	return Task{ID: id, Repository: repo, Kind: "agent", Track: "direct", Status: "queued", IssueNumber: issue}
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

func placesFixture(t *testing.T, wip, n int, tasks ...Task) (*PGStore, *recordingWorkflows, BoundedWorkflows) {
	store, err := OpenStore(context.Background(), schematest.Scratch(t, "places"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	ctx := context.Background()
	for _, task := range tasks {
		if err := store.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	rec := &recordingWorkflows{}
	return store, rec, BoundedWorkflows{Workflows: rec, Store: store, Policy: func() policy.Tree { return multiTree(wip) }, Places: places(n)}
}

// Project a holds one slot and project b one; the nodes hold two. Each
// project is under its work_in_progress of 5, yet a new card of a waits.
func TestBoundedHoldsACardWhenTheNodesHoldNoMorePlaces(t *testing.T) {
	ctx := context.Background()
	store, rec, bounded := placesFixture(t, 5, 2,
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

// A resumed card of a full project takes no place, so it is ahead of no one.
func TestAResumedCardOfAFullProjectBlocksNoOtherProject(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	w := inRepo(parkedCard("wb", "queued"), "b/app")
	w.ResumedAt = &at
	_, rec, bounded := placesFixture(t, 1, 9,
		inRepo(parkedCard("rb", "running"), "b/app"), w, queuedCard("qa", "a/app", 1))
	if err := bounded.Start(ctx, "qa"); err != nil {
		t.Fatal(err)
	}
	if len(rec.starts) != 1 {
		t.Fatalf("starts = %v, want qa: b is at its own bound, so wb takes no place", rec.starts)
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
	store, rec, bounded := placesFixture(t, 5, 0, inRepo(parkedCard("p", "waiting-human"), "a/app"), queuedCard("q1", "a/app", 1), queuedCard("q2", "a/app", 2))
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
	r := assemble(&runnerBase{cfg: testRunnerConfig(), store: store, forgejo: &Forgejo{BotUser: "factory-agent"}})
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
