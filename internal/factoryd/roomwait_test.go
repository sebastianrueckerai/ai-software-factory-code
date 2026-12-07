package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// A coding session pod's own need: 4Gi of memory, 500m, 7 GiB; a node of M
// Gi has M free.
func roomKube(memGi int64) *fakeKube {
	kube := newFakeKube()
	kube.nodes = []NodeStorage{{Name: "a", Allocatable: 250 * gib, AllocatableCPU: 4000, AllocatableMemory: memGi * gib}}
	return kube
}

func setNodeMem(kube *fakeKube, memGi int64) {
	kube.mu.Lock()
	defer kube.mu.Unlock()
	kube.nodes[0].AllocatableMemory = memGi * gib
}

// nodeWaits records the lines the runner shows on its card.
type nodeWaits struct {
	*fakeStore
	mu    sync.Mutex
	lines []string
}

func (n *nodeWaits) SetResumeWait(ctx context.Context, id, reason string, now time.Time) (bool, error) {
	parked, err := n.fakeStore.SetResumeWait(ctx, id, reason, now)
	n.mu.Lock()
	n.lines = append(n.lines, reason)
	n.mu.Unlock()
	return parked, err
}

func (n *nodeWaits) last() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.lines) == 0 {
		return "<none>"
	}
	return n.lines[len(n.lines)-1]
}

func roomRunner(t *testing.T, kube *fakeKube) (*Runner, *nodeWaits) {
	t.Helper()
	runner, _, store := newTestRunner(t, supervisedTask("t2"), kube, &fakeObjectStore{})
	waits := &nodeWaits{fakeStore: store}
	runner.store = waits
	runner.Placer = testPlacer(kube)
	runner.roomPoll = 5 * time.Millisecond
	return runner, waits
}

// 3Gi of memory on the only node: the session's 4Gi pod waits and no pod
// exists; the card shows the scarcest resource. At 5Gi the pod is created,
// the card is queued with that line and running again after, and
// the session starts after the wait: the wait is neither agent time nor a
// session that did not start.
func TestRunSessionWaitsForRoomBeforeItsPod(t *testing.T) {
	kube := roomKube(3)
	runner, store := roomRunner(t, kube)
	(&fakeWorkerEndpoint{status: http.StatusNoContent}).start(t, runner)
	type done struct {
		res SessionResult
		err error
	}
	out := make(chan done, 1)
	begun := time.Now()
	go func() {
		res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
			pushedLine("c1")+"\n"+resultLine(true, "pushed"))
		out <- done{res, err}
	}()
	want := NodeWaitReason + "no node has 4Gi of memory free"
	for deadline := time.Now().Add(5 * time.Second); store.last() != want; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("queue reason = %q, want %q", store.last(), want)
		}
	}
	if row, _, _ := store.Task(context.Background(), "t2"); row.Status != "queued" || row.ResumedAt == nil || row.QueueReason != want {
		t.Fatalf("card while it waits = %s %q resumed %v, want queued, resumed, with %q", row.Status, row.QueueReason, row.ResumedAt, want)
	}
	time.Sleep(50 * time.Millisecond)
	kube.mu.Lock()
	pods := len(kube.podOrder)
	kube.mu.Unlock()
	if pods != 0 {
		t.Fatalf("%d pods created while no node had room", pods)
	}
	freed := time.Now()
	setNodeMem(kube, 5)
	d := <-out
	if d.err != nil || d.res.Outcome != OutcomePushed {
		t.Fatalf("result = (%+v, %v), want the pushed session", d.res, d.err)
	}
	if d.res.Started.Before(freed) || !d.res.Started.After(begun) {
		t.Fatalf("session started %v, want after the room was found at %v", d.res.Started, freed)
	}
	if row, _, _ := store.Task(context.Background(), "t2"); row.Status != "running" || row.QueueReason != "" || row.ResumedAt != nil {
		t.Fatalf("card after the pod = %s %q resumed %v, want running with no reason", row.Status, row.QueueReason, row.ResumedAt)
	}
}

func TestTakeRoomEndsOnCancelAndOnWorkerStop(t *testing.T) {
	kube := roomKube(3)
	runner, _ := roomRunner(t, kube)
	task := supervisedTask("t2")
	s := sessionSpec{id: "s-1", step: "coding"}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(30 * time.Millisecond); cancel() }()
	if _, err := runner.takeRoom(ctx, task, s, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("takeRoom after cancel = %v, want context.Canceled", err)
	}
	stop := make(chan struct{})
	go func() { time.Sleep(30 * time.Millisecond); close(stop) }()
	if _, err := runner.takeRoom(context.Background(), task, s, stop); !errors.Is(err, errWorkerStop) {
		t.Fatalf("takeRoom after workerStop = %v, want errWorkerStop", err)
	}
	if n := len(runner.rooms.waiters); n != 0 {
		t.Fatalf("%d waiters left after both ended", n)
	}
}

func TestTakeRoomWaitsWhileTheNodesCannotBeRead(t *testing.T) {
	kube := roomKube(6)
	kube.nodesErr = errors.New("apiserver says no")
	runner, store := roomRunner(t, kube)
	s := sessionSpec{id: "s-1", step: "coding"}
	got := make(chan error, 1)
	go func() {
		release, err := runner.takeRoom(context.Background(), supervisedTask("t2"), s, nil)
		if release != nil {
			release()
		}
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("takeRoom returned %v with the nodes unreadable", err)
	case <-time.After(100 * time.Millisecond):
	}
	if r := store.last(); r != NodeWaitReason+"the nodes cannot be read" {
		t.Fatalf("queue reason = %q, want a node wait", r)
	}
	kube.mu.Lock()
	kube.nodesErr = nil
	kube.mu.Unlock()
	if err := <-got; err != nil {
		t.Fatalf("takeRoom after the nodes were readable = %v", err)
	}
}

// One node with 5Gi of memory fits one 4Gi pod. A waits first; B, a
// resumed card's, enters later and goes first: A is told one session is
// ahead. While B's promise stands A waits though the node shows the room
// free; once B's pod is created and counts on the node, A still waits;
// when B's pod is gone A gets the room.
func TestRoomQueueServesAResumedCardFirst(t *testing.T) {
	var q roomQueue
	kube := newFakeKube()
	kube.nodes = []NodeStorage{{Name: "a", Allocatable: 100 * gib, AllocatableCPU: 1000, AllocatableMemory: 5 * gib}}
	p := testPlacer(kube)
	ctx := context.Background()
	a := q.enter("a", "ns-a/worker-s-a", codingNeed)
	time.Sleep(time.Millisecond)
	q.markResumed("b")
	b := q.enter("b", "ns-b/worker-s-b", codingNeed)
	if release, why := q.try(ctx, a, p); release != nil || why != "1 sessions ahead in line for a node" {
		t.Fatalf("A = (%v, %q), want to wait behind the resumed B", release != nil, why)
	}
	releaseB, why := q.try(ctx, b, p)
	if releaseB == nil {
		t.Fatalf("B did not get the room: %q", why)
	}
	if release, why := q.try(ctx, a, p); release != nil || why != "no node has 4Gi of memory free" {
		t.Fatalf("A = (%v, %q), want to wait: B's promise leaves 1Gi", release != nil, why)
	}
	kube.nodes[0].RequestedMemory = 4 * gib
	kube.nodes[0].Pods = append(kube.nodes[0].Pods, "ns-b/worker-s-b")
	if release, why := q.try(ctx, a, p); release != nil || why != "no node has 4Gi of memory free" {
		t.Fatalf("A = (%v, %q), want to wait: B's pod takes 4Gi", release != nil, why)
	}
	kube.nodes[0].RequestedMemory = 0
	kube.nodes[0].Pods = nil
	if release, why := q.try(ctx, a, p); release == nil {
		t.Fatalf("A did not get the room once B's pod was gone: %q", why)
	}
}

func TestRoomQueueServesTheOldestWaitFirst(t *testing.T) {
	var q roomQueue
	kube := newFakeKube()
	kube.nodes = []NodeStorage{{Name: "a", Allocatable: 100 * gib, AllocatableCPU: 1000, AllocatableMemory: 8 * gib}}
	p := testPlacer(kube)
	ctx := context.Background()
	a := q.enter("a", "ns-a/worker-s-a", codingNeed)
	time.Sleep(time.Millisecond)
	b := q.enter("b", "ns-b/worker-s-b", codingNeed)
	if release, _ := q.try(ctx, b, p); release != nil {
		t.Fatal("B went before the older A")
	}
	if release, _ := q.try(ctx, a, p); release == nil {
		t.Fatal("A, first in line with room for one pod, waited")
	}
	if release, _ := q.try(ctx, b, p); release == nil {
		t.Fatal("B waited though 8Gi hold A's 4Gi and its own")
	}
}

// ranBefore puts a session_end line on taskID's timeline at at, of a
// session that ran ran: an earlier step or attempt of the activity when at
// is past its schedule.
func ranBefore(t *testing.T, r *Runner, taskID string, ran time.Duration, at time.Time) {
	t.Helper()
	line, err := json.Marshal(map[string]any{"step": EventSessionEnd, "time": at, ranKey: ran.Milliseconds()})
	if err != nil {
		t.Fatal(err)
	}
	key := "sessions/" + taskID + "/timeline.jsonl"
	prev, err := r.timeline.Objects.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.timeline.Objects.Put(context.Background(), key, append(append(prev, line...), '\n')); err != nil {
		t.Fatal(err)
	}
}

// pendingFor holds every pod the cluster creates Pending for d after its
// creation, then lets it run.
func pendingFor(kube *fakeKube, d time.Duration) {
	created := map[*fakePod]time.Time{}
	kube.onCreatePod = func() {
		p := kube.podOrder[len(kube.podOrder)-1]
		p.phase, created[p] = "Pending", time.Now()
	}
	kube.onDiagnosis = func() {
		for p, at := range created {
			if p.phase == "Pending" && time.Since(at) >= d {
				p.phase = "Running"
			}
		}
	}
}

// ranFromThePod is the live row's run once the pod ran: it ran at least
// the 300 ms Pending after the row's creation, and its deadline is the
// session's agent time from there.
func ranFromThePod(t *testing.T, spy *placeSpy, left time.Duration) {
	t.Helper()
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.puts) != 1 || len(spy.rows) != 1 || spy.rows[0].RunningAt == nil {
		t.Fatalf("rows put %+v, rows at the pod's start %+v; want one of each, the second with its run", spy.puts, spy.rows)
	}
	created, running, deadline := spy.puts[0].StartedAt, *spy.rows[0].RunningAt, spy.rows[0].Deadline
	if running.Sub(created) < 300*time.Millisecond || !deadline.Equal(running.Add(left)) {
		t.Fatalf("pod created %v, running %v, deadline %v; want running 300ms or more after the creation and the deadline %v after the run",
			created, running, deadline, left)
	}
}

// A plan run's steps share the card's agent time by what they ran: the
// run was scheduled with 5 minutes, an earlier step of it ran 2, and the
// planner step's pod waited 300 ms Pending. The step's deadline is its pod
// running plus the 3 minutes left, not the schedule plus 5: the wait spent
// none of them.
func TestAPlanStepGetsTheRunsTimeLeftFromItsPodRunning(t *testing.T) {
	r, store, kube := filePlanRig(t)
	spy := &placeSpy{Store: store}
	r.store = spy
	pendingFor(kube, 300*time.Millisecond)
	kube.nextLogs = []string{resultLine(true, "no plan")}
	ranBefore(t, r, "t-plan", 2*time.Minute, time.Now().Add(time.Minute))
	if _, err := execRunPlan(t, r, "t-plan", "factory/big", int64(7), []string(nil), time.Duration(0), time.Duration(0), []string(nil), []int64(nil), 5*time.Minute); err != nil {
		t.Fatalf("RunPlan: %v", err)
	}
	ranFromThePod(t, spy, 3*time.Minute)
}

// A coding session's agent time runs from its pod running, less what an
// earlier attempt of its activity ran: scheduled with 5 minutes of the
// card's, an earlier attempt ran 2, and its pod waited 300 ms Pending. Its
// deadline is the pod running plus 3 minutes, and its session_end line
// records the time it ran, not the wait.
func TestASessionsAgentTimeRunsFromItsPodRunning(t *testing.T) {
	kube := newFakeKube()
	runner, _, store := newTestRunner(t, supervisedTask("t2"), kube, &fakeObjectStore{})
	spy := &placeSpy{Store: store}
	runner.store = spy
	(&fakeWorkerEndpoint{status: http.StatusNoContent}).start(t, runner)
	pendingFor(kube, 300*time.Millisecond)
	ranBefore(t, runner, "t2", 2*time.Minute, time.Now().Add(time.Minute))
	begun := time.Now()
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m", Remaining: 5 * time.Minute}, nil,
		pushedLine("c1")+"\n"+resultLine(true, "pushed"))
	took := time.Since(begun)
	if err != nil || res.Outcome != OutcomePushed {
		t.Fatalf("result = (%+v, %v), want the pushed session", res, err)
	}
	ranFromThePod(t, spy, 3*time.Minute)
	ran, err := runner.RunningTime(context.Background(), "t2", begun)
	if ran -= 2 * time.Minute; err != nil || ran > took-300*time.Millisecond {
		t.Fatalf("the session ran %v, %v; want at most the %v the activity took less the 300 ms Pending", ran, err, took)
	}
}

// A retry that starts once the activity's window is over creates no pod
// and ends the session as not started: the window ended 49.3 s before, so
// the line says that and no wait is negative.
func TestASessionWhoseWindowIsOverCreatesNoPod(t *testing.T) {
	kube := newFakeKube()
	runner, _, _ := newTestRunner(t, supervisedTask("t2"), kube, &fakeObjectStore{})
	task, _, err := runner.task(context.Background(), "t2")
	if err != nil {
		t.Fatal(err)
	}
	s := sessionSpec{id: "s-1", step: "coding", model: "m", latest: time.Now().Add(-49300 * time.Millisecond)}
	_, err = runner.runSession(context.Background(), task, "ns", s, time.Minute, func(int) {}, nil, nil)
	var pending *podPending
	if !errors.As(err, &pending) || pending.over < 49300*time.Millisecond {
		t.Fatalf("runSession = %v (%+v), want the window's end 49.3 s before", err, pending)
	}
	if got := err.Error(); got != "pod worker-s-1 was not started: the session's window ended 49s before" {
		t.Fatalf("the line = %q", got)
	}
	if n := len(kube.podOrder); n != 0 {
		t.Fatalf("%d pods created for a session whose window is over", n)
	}
}

// RunningTime sums the running time of the session_end lines from since
// on: a session before since, a step that is no session_end and a line
// that records none count for nothing; a session that never ran records 0.
func TestRunningTimeSumsTheSessionsSince(t *testing.T) {
	runner, _, _ := newTestRunner(t, supervisedTask("t2"), newFakeKube(), &fakeObjectStore{})
	since := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	ranBefore(t, runner, "t2", 10*time.Minute, since.Add(-time.Second))
	ranBefore(t, runner, "t2", 0, since)
	ranBefore(t, runner, "t2", 4*time.Minute, since.Add(30*time.Minute))
	ranBefore(t, runner, "t2", 90*time.Second, since.Add(time.Hour))
	if err := runner.timeline.Append(context.Background(), "t2", "session_start", map[string]any{ranKey: 60000}); err != nil {
		t.Fatal(err)
	}
	if err := runner.timeline.Append(context.Background(), "t2", EventSessionEnd, map[string]any{"outcome": "aborted"}); err != nil {
		t.Fatal(err)
	}
	if got, err := runner.RunningTime(context.Background(), "t2", since); err != nil || got != 5*time.Minute+30*time.Second {
		t.Fatalf("running time %v, %v; want 0 + 4m + 1m30s", got, err)
	}
}

// The step before a session waits for the room and holds it: while the card
// holds 4Gi of the node's 5Gi no other card's wait finds room, and the
// session's claim takes the held room, not a second one.
func TestTheRoomStepHoldsItsRoomForTheSessionActivity(t *testing.T) {
	kube := roomKube(5)
	runner, _ := roomRunner(t, kube)
	if _, err := execActivity(t, runner, ActivityAwaitRoom, "t2"); err != nil {
		t.Fatalf("AwaitRoom = %v", err)
	}
	other := runner.rooms.enter("other", "ns/worker-s-other", codingNeed)
	if release, why := runner.rooms.try(context.Background(), other, runner.Placer); release != nil || why != "no node has 4Gi of memory free" {
		t.Fatalf("another card = (%v, %q), want no room beside the held 4Gi", release != nil, why)
	}
	runner.rooms.leave(other)
	ctx := context.WithValue(context.Background(), roomWaitedKey{}, true)
	release, err := runner.takeRoom(ctx, supervisedTask("t2"), sessionSpec{id: "s-1", step: "coding"}, nil)
	if err != nil || release == nil {
		t.Fatalf("the session's claim = (%v, %v), want the held room", release != nil, err)
	}
	if runner.rooms.claim("t2") != nil {
		t.Fatal("the held room outlived its claim")
	}
	release()
	other = runner.rooms.enter("other", "ns/worker-s-other", codingNeed)
	if rel, why := runner.rooms.try(context.Background(), other, runner.Placer); rel == nil {
		t.Fatalf("another card after the release = %q, want room", why)
	}
}

// A card whose session activity finds no held room and no free room fails
// with errRoomLost and takes no place in the line, so the workflow waits
// again; a card with room takes it.
func TestASessionAfterTheRoomStepWithoutItsRoomFailsWithRoomLost(t *testing.T) {
	kube := roomKube(3)
	runner, _ := roomRunner(t, kube)
	ctx := context.WithValue(context.Background(), roomWaitedKey{}, true)
	_, err := runner.takeRoom(ctx, supervisedTask("t2"), sessionSpec{id: "s-1", step: "coding"}, nil)
	if !roomLost(err) {
		t.Fatalf("takeRoom = %v, want errRoomLost", err)
	}
	if n := len(runner.rooms.waiters); n != 0 {
		t.Fatalf("%d waiters left", n)
	}
	setNodeMem(kube, 5)
	release, err := runner.takeRoom(ctx, supervisedTask("t2"), sessionSpec{id: "s-1", step: "coding"}, nil)
	if err != nil || release == nil {
		t.Fatalf("takeRoom with room = (%v, %v), want the room", release != nil, err)
	}
}

// A held room no activity claimed is released after its hold: the card
// that waited does not keep a node's room for good.
func TestAHeldRoomNoActivityClaimsIsReleased(t *testing.T) {
	var q roomQueue
	released := make(chan struct{})
	q.hold("a", func() { close(released) }, 10*time.Millisecond)
	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Fatal("the room was not released after its hold")
	}
	if q.claim("a") != nil {
		t.Fatal("a released room was claimed")
	}
	freed := 0
	q.hold("b", func() { freed++ }, time.Hour)
	q.hold("b", func() { freed += 10 }, time.Hour)
	if freed != 1 {
		t.Fatalf("holding twice for one card released %d, want only the first (1)", freed)
	}
	q.claim("b")()
	if freed != 11 {
		t.Fatalf("freed = %d, want 11 after the claimed release", freed)
	}
}

// The wait for room records no timeline line: no session_start, no
// session_end and no no-push, so no flag reads the wait as the agent's.
func TestTheRoomStepWritesNoSessionLine(t *testing.T) {
	kube := roomKube(3)
	runner, store := roomRunner(t, kube)
	done := make(chan error, 1)
	go func() { _, err := execActivity(t, runner, ActivityAwaitRoom, "t2"); done <- err }()
	for deadline := time.Now().Add(5 * time.Second); store.last() != NodeWaitReason+"no node has 4Gi of memory free"; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("queue reason = %q", store.last())
		}
	}
	setNodeMem(kube, 5)
	if err := <-done; err != nil {
		t.Fatalf("AwaitRoom = %v", err)
	}
	if row, _, _ := store.Task(context.Background(), "t2"); row.Status != "running" || row.QueueReason != "" {
		t.Fatalf("card after the room = %s %q, want running with no reason", row.Status, row.QueueReason)
	}
	if tl := timelineOf(t, runner, "t2"); len(tl) != 0 {
		t.Fatalf("the wait wrote timeline lines, want none: %s", tl)
	}
}

// A card in the room step is queued and resumed, holds no work slot and
// stands first in the line of cards back from a wait: no pull starts its
// workflow again, a card filed later cannot take the slot it will need, and
// when room appears the card is running again with its slot, so the later
// card still waits for a slot.
func TestACardInTheRoomStepIsQueuedFirstAndKeepsItsSlot(t *testing.T) {
	ctx := context.Background()
	kube := roomKube(3)
	runner, store := roomRunner(t, kube)
	runner.cfg.Policy = func() policy.Version {
		return policy.Version{Tree: policy.Tree{Projects: map[string]policy.ProjectConfig{"p": {Repository: "sf/repo", WorkInProgress: 1}}}}
	}
	wf := &recordingWorkflows{}
	runner.cfg.Workflows = wf
	a := store.tasks["t2"]
	a.Kind, a.CreatedAt = "agent", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	store.tasks["t2"] = a
	store.tasks["later"] = Task{ID: "later", Repository: "sf/repo", Kind: "agent", Track: "direct", Status: "queued", IssueNumber: 8, CreatedAt: a.CreatedAt.Add(time.Hour)}
	done := make(chan error, 1)
	go func() { _, err := execActivity(t, runner, ActivityAwaitRoom, "t2"); done <- err }()
	want := NodeWaitReason + "no node has 4Gi of memory free"
	for deadline := time.Now().Add(5 * time.Second); store.last() != want; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("queue reason = %q", store.last())
		}
	}
	if row, _, _ := store.Task(ctx, "t2"); row.Status != "queued" || row.ResumedAt == nil || row.QueueReason != want {
		t.Fatalf("card in the step = %s %q resumed %v", row.Status, row.QueueReason, row.ResumedAt)
	}
	if n, _ := store.CountAdmitted(ctx, "sf/repo"); n != 0 {
		t.Fatalf("slots held while the card waits for a node = %d, want 0", n)
	}
	if ws, _ := store.ResumeWaiters(ctx, ""); len(ws) != 1 || ws[0].ID != "t2" {
		t.Fatalf("resumed waiters = %v, want t2 alone, at the front", ws)
	}
	pullQueued(ctx, store, wf, "sf/repo")
	if slices.Contains(wf.starts, "t2") {
		t.Fatalf("a pull started the workflow of the card in the room step again: %v", wf.starts)
	}
	why, ahead, err := slotWait(ctx, store, runner.cfg.Policy().Tree, nil, store.tasks["later"], false)
	if err != nil || ahead != 1 || !strings.Contains(why, "1 resumed first") {
		t.Fatalf("the later card = (%q, %d ahead, %v), want it behind the card in the room step", why, ahead, err)
	}
	setNodeMem(kube, 5)
	if err := <-done; err != nil {
		t.Fatalf("AwaitRoom = %v", err)
	}
	if row, _, _ := store.Task(ctx, "t2"); row.Status != "running" || row.ResumedAt != nil || row.QueueReason != "" {
		t.Fatalf("card after the room = %s %q resumed %v, want running", row.Status, row.QueueReason, row.ResumedAt)
	}
	if n, _ := store.CountAdmitted(ctx, "sf/repo"); n != 1 {
		t.Fatalf("slots held after the room = %d, want the card's one", n)
	}
	if why, _, _ := slotWait(ctx, store, runner.cfg.Policy().Tree, nil, store.tasks["later"], false); !strings.HasPrefix(why, WorkBoundReason+"1 of 1") {
		t.Fatalf("the later card = %q, want it held at the bound by the running card", why)
	}
}
