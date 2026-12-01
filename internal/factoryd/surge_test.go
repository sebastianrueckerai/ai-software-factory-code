package factoryd

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/workflow"
)

func surgeTree(bound int, surge *int) policy.Tree {
	return policy.Tree{Projects: map[string]policy.ProjectConfig{
		"demo": {Repository: "demo/app", WorkInProgress: bound, Surge: surge}}}
}

func surgeRunner(store *fakeStore, tree policy.Tree) *Runner {
	cfg := testRunnerConfig()
	cfg.Policy = func() policy.Version { return policy.Version{Tree: tree} }
	cfg.Workflows = &recordingWorkflows{}
	t0 := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	n := 0
	return &Runner{store: store, cfg: cfg, now: func() time.Time { n++; return t0.Add(time.Duration(n) * time.Second) }}
}

func parkedCard(id, status string) Task {
	return Task{ID: id, Repository: "demo/app", Kind: "agent", Track: "direct", Status: status}
}

// Bound 5 and surge 2, five cards running, eight parked cards answered in
// the order p1..p8: two start (live 5 -> 7), six wait queued; the room a
// finished card frees goes to the oldest answer first, whichever card asks
// first.
func TestAdmitResumeStartsTheSurgeAndQueuesTheRestInAnswerOrder(t *testing.T) {
	ctx := context.Background()
	two := 2
	store := newFakeStore()
	for i := 1; i <= 5; i++ {
		store.tasks[fmt.Sprintf("r%d", i)] = parkedCard(fmt.Sprintf("r%d", i), "running")
	}
	for i := 1; i <= 8; i++ {
		store.tasks[fmt.Sprintf("p%d", i)] = parkedCard(fmt.Sprintf("p%d", i), "waiting-human")
	}
	r := surgeRunner(store, surgeTree(5, &two))
	var started, queued []string
	for i := 1; i <= 8; i++ {
		id := fmt.Sprintf("p%d", i)
		s, err := r.AdmitResume(ctx, id, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		if s.Granted {
			started = append(started, id)
		} else {
			queued = append(queued, id)
			if s.Ahead != len(queued)-1 {
				t.Fatalf("%s waits with %d ahead, want %d", id, s.Ahead, len(queued)-1)
			}
		}
	}
	if fmt.Sprint(started) != "[p1 p2]" || fmt.Sprint(queued) != "[p3 p4 p5 p6 p7 p8]" {
		t.Fatalf("started %v, queued %v", started, queued)
	}
	if n, _ := store.CountAdmitted(ctx, "demo/app"); n != 7 {
		t.Fatalf("live = %d, want 7", n)
	}
	if p3, _, _ := store.Task(ctx, "p3"); p3.Status != "queued" || p3.ResumedAt == nil || p3.QueueReason != "resumed: work bound 7 of 7 live, 0 ahead" {
		t.Fatalf("p3 = %s, resumed %v, reason %q", p3.Status, p3.ResumedAt, p3.QueueReason)
	}
	// two running cards finish: live 5, room for two. p5 asks first and
	// waits behind p3 and p4; then p3 and p4 start, and p5 waits again.
	for _, id := range []string{"r1", "r2"} {
		d := store.tasks[id]
		d.Status = "done"
		store.tasks[id] = d
	}
	for _, c := range []struct {
		id      string
		granted bool
		ahead   int
	}{{"p5", false, 2}, {"p3", true, 0}, {"p4", true, 0}, {"p5", false, 0}} {
		s, err := r.AdmitResume(ctx, c.id, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		if s.Granted != c.granted || (!c.granted && s.Ahead != c.ahead) {
			t.Fatalf("%s: granted %v, ahead %d; want granted %v, ahead %d", c.id, s.Granted, s.Ahead, c.granted, c.ahead)
		}
	}
}

// A surge of 0 is a bound with no overshoot: a resumed card at the bound
// waits; a card holding a slot already (in review) passes at once.
func TestAdmitResumeSurgeZeroAllowsNoOvershoot(t *testing.T) {
	ctx := context.Background()
	zero := 0
	store := newFakeStore()
	store.tasks["r1"] = parkedCard("r1", "running")
	store.tasks["p1"] = parkedCard("p1", "waiting-deps")
	rev := parkedCard("rev", "in-review")
	rev.Gate = GateReview
	store.tasks["rev"] = rev
	r := surgeRunner(store, surgeTree(2, &zero))
	if s, _ := r.AdmitResume(ctx, "rev", time.Time{}); !s.Granted {
		t.Fatal("a card in review holds its slot: it passes")
	}
	if s, err := r.AdmitResume(ctx, "p1", time.Time{}); err != nil || s.Granted {
		t.Fatalf("p1 at the bound with no surge: granted %v, err %v", s.Granted, err)
	}
}

// A never-started card waits while a resumed card is ahead of it, though
// the bound has room; once the resumed card runs it starts.
func TestBoundedHoldsANeverStartedCardBehindAResumedOne(t *testing.T) {
	ctx := context.Background()
	store, rec, bounded := boundedFixture(t, 3,
		Task{ID: "t-run", Repository: "demo/app", Kind: "agent", Track: "direct", Status: "running"},
		Task{ID: "t-q", Repository: "demo/app", Kind: "agent", Track: "direct", Status: "queued", IssueNumber: 2})
	waiter := parkedCard("t-w", "queued")
	waiter.AdmittedAt, waiter.ResumedAt = &time.Time{}, &time.Time{}
	store.tasks["t-w"] = waiter
	if err := bounded.Start(ctx, "t-q"); err != nil {
		t.Fatal(err)
	}
	if len(rec.starts) != 0 {
		t.Fatalf("starts = %v, want none while a resumed card waits", rec.starts)
	}
	if q, _, _ := store.Task(ctx, "t-q"); q.QueueReason != "work bound 1 of 3, 1 resumed first" {
		t.Fatalf("reason = %q", q.QueueReason)
	}
	if err := store.MarkStarted(ctx, "t-w"); err != nil {
		t.Fatal(err)
	}
	if err := bounded.Start(ctx, "t-q"); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(rec.starts) != "[t-q]" {
		t.Fatalf("starts = %v, want t-q once the resumed card runs", rec.starts)
	}
}

// The pull wakes the resumed cards, oldest first, before it starts any
// never-started card; the wake reaches a card only while the live count is
// under the bound plus the surge.
func TestPullWakesResumedCardsFirstAndOnlyWithRoom(t *testing.T) {
	ctx := context.Background()
	two := 2
	store, rec, bounded := boundedFixture(t, 1,
		Task{ID: "t-run", Repository: "demo/app", Kind: "agent", Track: "direct", Status: "running"},
		Task{ID: "t-q", Repository: "demo/app", Kind: "agent", Track: "direct", Status: "queued", IssueNumber: 2})
	bounded.Policy = func() policy.Tree { return surgeTree(1, &two) }
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	for i, id := range []string{"t-w1", "t-w2"} {
		w := parkedCard(id, "queued")
		a := at.Add(time.Duration(i) * time.Minute)
		w.AdmittedAt, w.ResumedAt = &at, &a
		store.tasks[id] = w
	}
	for _, id := range []string{"t-run2", "t-run3"} {
		store.tasks[id] = parkedCard(id, "running")
	}
	pullQueued(ctx, store, bounded, "demo/app")
	if len(rec.signals) != 0 || len(rec.starts) != 0 {
		t.Fatalf("live 3 of limit 3: signals %v, starts %v, want none", rec.signals, rec.starts)
	}
	store.tasks["t-run3"] = parkedCard("t-run3", "done")
	pullQueued(ctx, store, bounded, "demo/app")
	if fmt.Sprint(rec.signals) != "[t-w1 t-w2]" || len(rec.starts) != 0 {
		t.Fatalf("signals %v, starts %v, want t-w1 t-w2 and no start", rec.signals, rec.starts)
	}
}

// The face counts the live cards, then the resumed cards by their time,
// then the never-started cards the bound refused, by filing: the board's
// order of admission. A card refused for a dependency is no one's ahead.
func TestSetSlotWaitsOrdersResumedBeforeFresh(t *testing.T) {
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	later := at.Add(time.Minute)
	task := func(id string, status string, issue int64, created time.Time, reason string, resumed *time.Time) BoardTask {
		return BoardTask{Task: Task{ID: id, Kind: "agent", Track: "direct", Status: status, IssueNumber: issue, CreatedAt: created,
			QueueReason: reason, ResumedAt: resumed}}
	}
	work := WorkBoundReason + "5 of 5"
	tasks := []BoardTask{
		task("run", "running", 1, at, "", nil),
		task("fresh2", "queued", 3, at.Add(2*time.Second), work, nil),
		task("fresh1", "queued", 2, at.Add(time.Second), work, nil),
		task("dep", "queued", 4, at, "waits on #9", nil),
		task("res2", "queued", 5, at, ResumedWaitReason+"5 of 7 live, 1 ahead", &later),
		task("res1", "queued", 6, at, ResumedWaitReason+"5 of 7 live, 0 ahead", &at),
	}
	tasks[4].AdmittedAt, tasks[5].AdmittedAt = &at, &at
	setSlotWaits(tasks)
	want := map[string]string{"run": "", "dep": "",
		"res1": "waits for its turn to start, 0 ahead (1 running)", "res2": "waits for its turn to start, 1 ahead (1 running)",
		"fresh1": "waits for its turn to start, 2 ahead (1 running)", "fresh2": "waits for its turn to start, 3 ahead (1 running)"}
	for _, b := range tasks {
		if b.SlotWait != want[b.ID] {
			t.Errorf("%s: %q, want %q", b.ID, b.SlotWait, want[b.ID])
		}
	}
}

// slotProbe answers AdmitResume with a refusal at the numbered asks and a
// grant at the others, noting the workflow time of each ask; wake sends
// slot_free at the given offset and notes when.
type slotProbe struct {
	h      *workflowHarness
	refuse map[int]bool
	at     []time.Time
	wokeAt time.Time
}

func newSlotProbe(h *workflowHarness, refuse ...int) *slotProbe {
	p := &slotProbe{h: h, refuse: map[int]bool{}}
	for _, n := range refuse {
		p.refuse[n] = true
	}
	h.env.OnActivity(ActivityAdmitResume, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID string, since time.Time) (ResumeSlot, error) {
		p.at = append(p.at, h.env.Now())
		return ResumeSlot{Granted: !p.refuse[len(p.at)], Ahead: 1}, nil
	})
	return p
}

func (p *slotProbe) wake(after time.Duration) {
	p.h.env.RegisterDelayedCallback(func() {
		p.wokeAt = p.h.env.Now()
		p.h.env.SignalWorkflow(SignalSlotFree, TaskSignal{})
	}, after)
}

// mustWaitFor fails unless ask n (1-based) came after the refusal of ask
// n-1 and exactly when the wake did: the card waited for slot_free.
func (p *slotProbe) mustWaitFor(t *testing.T, n int) {
	t.Helper()
	if len(p.at) < n || p.wokeAt.IsZero() {
		t.Fatalf("asks at %v, woken at %v: want ask %d after a wake", p.at, p.wokeAt, n)
	}
	if !p.at[n-2].Before(p.wokeAt) || !p.at[n-1].Equal(p.wokeAt) {
		t.Fatalf("ask %d at %v, ask %d at %v, wake at %v: want the refused ask before the wake and the next ask at it", n-1, p.at[n-2], n, p.at[n-1], p.wokeAt)
	}
}

// A card the surge bound holds back waits at its session start, asking
// again on each slot_free, and starts its session once AdmitResume grants:
// the session runs after the second ask, none before.
func TestWorkflowWaitsForASlotBeforeItsSession(t *testing.T) {
	h := newWorkflowHarness(t)
	p := newSlotProbe(h, 1)
	h.onSessions(pushed("s1", "c1"))
	h.onChecks(ChecksResult{State: ChecksSuccess})
	p.wake(time.Hour)
	h.signalAfter(3*time.Hour, SignalPRMerged, TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(t); final != "done" {
		t.Fatalf("final = %q, finals %v", final, h.finals)
	}
	if len(p.at) != 2 || len(h.sessions) != 1 {
		t.Fatalf("asks = %d, sessions = %d, want 2 asks and 1 session", len(p.at), len(h.sessions))
	}
	p.mustWaitFor(t, 2)
}

// An issue closed while the card waits for a slot ends it: no session ran.
func TestWorkflowEndsWhileWaitingForASlot(t *testing.T) {
	h := newWorkflowHarness(t)
	h.env.OnActivity(ActivityAdmitResume, mock.Anything, "t1", mock.Anything).Return(ResumeSlot{Ahead: 3}, nil)
	h.signalAfter(time.Hour, SignalIssueClosed, TaskSignal{Author: "sebastian"})
	if final := h.run(t); final != "closed" {
		t.Fatalf("final = %q, finals %v", final, h.finals)
	}
	if len(h.sessions) != 0 {
		t.Fatalf("sessions = %d, want none", len(h.sessions))
	}
}

// A card in review holds its slot through its checks: at bound 5 and surge 2, four running cards and three in
// their checks are seven live, and a resumed card waits.
func TestAdmitResumeCountsCardsInTheirChecks(t *testing.T) {
	ctx := context.Background()
	two := 2
	store := newFakeStore()
	for i := 1; i <= 4; i++ {
		store.tasks[fmt.Sprintf("r%d", i)] = parkedCard(fmt.Sprintf("r%d", i), "running")
	}
	for i := 1; i <= 3; i++ {
		c := parkedCard(fmt.Sprintf("c%d", i), "in-review")
		c.Gate = GateChecks
		store.tasks[c.ID] = c
	}
	store.tasks["p1"] = parkedCard("p1", "waiting-human")
	r := surgeRunner(store, surgeTree(5, &two))
	if s, err := r.AdmitResume(ctx, "p1", time.Time{}); err != nil || s.Granted {
		t.Fatalf("granted %v (err %v), want a wait at 7 live", s.Granted, err)
	}
	store.tasks["c3"] = parkedCard("c3", "done")
	if s, err := r.AdmitResume(ctx, "p1", time.Time{}); err != nil || !s.Granted {
		t.Fatalf("granted %v (err %v), want a start at 6 live", s.Granted, err)
	}
}

type countFails struct {
	*fakeStore
	err error
}

func (c countFails) CountAdmitted(context.Context, string) (int, error) { return 0, c.err }

// The error of AdmitResume's count reaches the workflow's reason scrubbed.
func TestAdmitResumeScrubsItsErrors(t *testing.T) {
	store := newFakeStore()
	store.tasks["p1"] = parkedCard("p1", "waiting-human")
	leak := fmt.Errorf("count: https://user:pass@host/x Authorization: Bearer abcdefghijklmnopqrstuvwx")
	r := surgeRunner(store, surgeTree(5, nil))
	r.store = countFails{store, leak}
	_, err := execActivity(t, r, ActivityAdmitResume, "p1", time.Time{})
	if err == nil || !strings.Contains(err.Error(), "count:") || strings.Contains(err.Error(), "pass@") || strings.Contains(err.Error(), "abcdefghijklmnop") {
		t.Fatalf("err = %v, want the count named and both secrets masked", err)
	}
}

// The heal pass restarts a resumed waiter whose workflow died, which a
// queued card otherwise never gets (the pull lists only never-started
// cards), and wakes it with slot_free.
func TestHealPassStartsAndWakesAResumedWaiter(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	w := Task{ID: "tw", Status: "queued", Kind: "agent", Track: "direct", Repository: "sf/ai-software-factory-code", IssueNumber: 30, AdmittedAt: &at, ResumedAt: &at}
	if err := store.CreateTask(ctx, w); err != nil {
		t.Fatal(err)
	}
	wf := &fakeWorkflows{}
	forgejo, _ := resyncForgejoStub(t, "sebastian")
	HealPass(ctx, store, wf, &Intake{Store: store, Forgejo: forgejo, Workflows: wf, BotUser: "factory-agent",
		Timeline: &Timeline{Objects: &fakeObjectStore{}}}, nil, noneCompleted, nil)
	if !slices.Equal(wf.started, []string{"tw"}) || len(wf.signals) != 1 || !strings.HasPrefix(wf.signals[0], "tw "+SignalSlotFree) {
		t.Fatalf("starts %v, signals %v; want tw started and woken with %s", wf.started, wf.signals, SignalSlotFree)
	}
}

// The heal pass restarts every held waiter whose run died, as any waiter,
// but wakes one only once its hold no longer stands: its release card ended
// done. A held card with no release card, or one whose release card still
// runs, gets no slot_free: a wake a minute would grow its run's history to
// Temporal's limit within days.
func TestHealPassWakesAHeldWaiterOnlyOnceItsReleaseCardEnded(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	at := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	for i, id := range []string{"t-rel", "t-open"} {
		status := map[string]string{"t-rel": "done", "t-open": "running"}[id]
		if err := store.CreateTask(ctx, Task{ID: id, Status: status, Kind: "agent", Track: "direct", Repository: "sf/ai-software-factory-code", IssueNumber: int64(i + 1)}); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range []struct{ id, release string }{{"tw-held", ""}, {"tw-held-open", "t-open"}, {"tw-released", "t-rel"}} {
		if err := store.CreateTask(ctx, Task{ID: c.id, Status: "queued", Kind: "agent", Track: "direct", Repository: "sf/ai-software-factory-code",
			IssueNumber: int64(30 + i), AdmittedAt: &at, ResumedAt: &at, Hold: &CardHold{Reason: "out of the way", Release: c.release, By: "sebastian", At: at}}); err != nil {
			t.Fatal(err)
		}
	}
	wf := &fakeWorkflows{}
	forgejo, _ := resyncForgejoStub(t, "sebastian")
	HealPass(ctx, store, wf, &Intake{Store: store, Forgejo: forgejo, Workflows: wf, BotUser: "factory-agent",
		Timeline: &Timeline{Objects: &fakeObjectStore{}}}, nil, noneCompleted, nil)
	started := slices.Sorted(slices.Values(wf.started))
	if want := []string{"t-open", "tw-held", "tw-held-open", "tw-released"}; !slices.Equal(started, want) {
		t.Fatalf("starts %v, want %v: every open card's run restarted", started, want)
	}
	var woken []string
	for _, s := range wf.signals {
		if f := strings.Fields(s); f[1] == SignalSlotFree {
			woken = append(woken, f[0])
		}
	}
	if !slices.Equal(woken, []string{"tw-released"}) {
		t.Fatalf("%s to %v, want tw-released alone", SignalSlotFree, woken)
	}
}

// The run the heal pass starts for a held card parked queued, whose run
// died, asks for its slot before any session: the hold parks the card again
// where it waits, no session starts, and no one is woken. The run waits
// until the issue's close ends it.
func TestARestartedRunOfAParkedHeldCardParksAgain(t *testing.T) {
	at := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	store := newFakeStore()
	held := heldCard("t1", "queued", at)
	held.AdmittedAt, held.ResumedAt, held.QueueSince, held.QueueReason = &at, &at, &at, "on hold: out of the way"
	store.tasks["t1"] = held
	r := surgeRunner(store, surgeTree(1, nil))
	h := newWorkflowHarness(t)
	var asks []ResumeSlot
	h.env.OnActivity(ActivityAdmitResume, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, since time.Time) (ResumeSlot, error) {
			s, err := r.AdmitResume(ctx, taskID, since)
			asks = append(asks, s)
			return s, err
		})
	h.onSessions(pushed("s1", "c1"))
	h.signalAfter(3*time.Hour, SignalIssueClosed, TaskSignal{Author: "sebastian"})
	if final := h.run(t); final != "closed" {
		t.Fatalf("final = %q, finals %v", final, h.finals)
	}
	if len(h.sessions) != 0 || !slices.Equal(asks, []ResumeSlot{{}}) {
		t.Fatalf("%d sessions, slot asks %+v; want none and one ask, not granted", len(h.sessions), asks)
	}
	if k := store.tasks["t1"]; k.Status != "queued" || !k.Held() || k.QueueReason != "on hold: out of the way" || !k.ResumedAt.Equal(at) {
		t.Fatalf("t1 = %s, hold %+v, reason %q, resumed %v; want parked queued under its hold since %v", k.Status, k.Hold, k.QueueReason, k.ResumedAt, at)
	}
	if rec := r.cfg.Workflows.(*recordingWorkflows); len(rec.starts) != 0 || len(rec.signals) != 0 {
		t.Fatalf("starts %v, signals %v; want none", rec.starts, rec.signals)
	}
}

// The planner's session after a plan answer starts through the surge
// bound: the card asks AdmitResume at each session start and the second
// session waits until the ask is granted. A run from before the change
// (the marker answers DefaultVersion) never asks.
func TestPlanLoopSessionsPassTheSurgeBound(t *testing.T) {
	for name, before := range map[string]bool{"current": false, "before the change": true} {
		t.Run(name, func(t *testing.T) {
			h := newPlanHarness(t, PlanResult{Revision: 1, SHA256: "sha-1"}, PlanResult{Revision: 2, SHA256: "sha-2"}, PlanResult{Revision: 3, SHA256: "sha-3"})
			h.open, h.file = []int{1, 0, 0}, map[int]bool{3: true}
			p := newSlotProbe(h.workflowHarness, 2)
			if before {
				h.env.OnGetVersion("surge-resume", workflow.DefaultVersion, versionSurgeResume).Return(workflow.DefaultVersion)
			}
			// the second ask is refused at two hours, with bob's answer;
			// carol answers at three
			p.wake(150 * time.Minute)
			h.signalAfter(time.Hour, SignalPlanAnswered, TaskSignal{Author: "alice", Revision: 1, Index: 1})
			h.signalAfter(2*time.Hour, SignalPlanAnswered, TaskSignal{Author: "bob", Revision: 1, Index: 2})
			h.signalAfter(3*time.Hour, SignalPlanAnswered, TaskSignal{Author: "carol", Revision: 1, Index: 2})
			h.signalAfter(4*time.Hour, SignalPlanAnswered, TaskSignal{Author: "dave", Revision: 2, Index: 1})
			if final := h.run(t); final != "done" {
				t.Fatalf("final = %q, finals %v", final, h.finals)
			}
			if want := map[bool]int{false: 4, true: 0}[before]; len(p.at) != want {
				t.Fatalf("asks = %d, want %d: one for each of three sessions and one refusal", len(p.at), want)
			}
			if !before {
				p.mustWaitFor(t, 3)
			}
			if len(h.plans) != 3 {
				t.Fatalf("planner sessions = %d, want 3", len(h.plans))
			}
		})
	}
}

// The queue keeps the order the waits ended in, not the order the cards
// reached AdmitResume: p2's answer came first though p1 asked first.
func TestAdmitResumeQueuesByWhenTheWaitEnded(t *testing.T) {
	ctx := context.Background()
	zero := 0
	store := newFakeStore()
	store.tasks["r1"] = parkedCard("r1", "running")
	store.tasks["p1"] = parkedCard("p1", "waiting-human")
	store.tasks["p2"] = parkedCard("p2", "waiting-human")
	r := surgeRunner(store, surgeTree(1, &zero))
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		id    string
		since time.Time
	}{{"p1", at.Add(time.Minute)}, {"p2", at}} {
		if _, err := r.AdmitResume(ctx, c.id, c.since); err != nil {
			t.Fatal(err)
		}
	}
	waiters, _ := store.ResumeWaiters(ctx, "demo/app")
	if len(waiters) != 2 || waiters[0].ID != "p2" || waiters[1].ID != "p1" {
		t.Fatalf("waiters = %+v, want p2 then p1", waiters)
	}
}

// A resumed waiter holds a slot-less queued row that admit never judges:
// a signal to it leaves its reason alone and reaches its workflow.
func TestBoundedPassesAResumedWaiterWithoutAnAdmissionStamp(t *testing.T) {
	ctx := context.Background()
	store, rec, bounded := boundedFixture(t, 3)
	at := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	w := parkedCard("t-w", "queued")
	w.IssueNumber, w.ResumedAt, w.QueueReason = 5, &at, ResumedWaitReason+"7 of 7 live, 0 ahead"
	store.tasks["t-w"] = w
	if err := bounded.Signal(ctx, "t-w", SignalHumanComment, TaskSignal{}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := store.Task(ctx, "t-w"); got.QueueReason != w.QueueReason || len(rec.signals) != 1 {
		t.Fatalf("reason %q, signals %v; want the reason kept and the signal delivered", got.QueueReason, rec.signals)
	}
}

// An outsider's answer is screened for 30 minutes before the session
// starts; the card queues by when its wait ended, not by when the
// screening did.
func TestAwaitSlotKeepsTheTimeTheAnswerArrived(t *testing.T) {
	g := newGateHarnessWith(t, stagesWorkflow(3, nil))
	g.state.Standing = harness.StandingOutside
	g.onScreen(ScreenResult{Verdict: ScreenClear})
	g.env.OnActivity(ActivityScreenAnswer, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything).After(30 * time.Minute).Return(
		func(ctx context.Context, taskID, text, question string, pin, comment int64) (ScreenResult, error) {
			return ScreenResult{Verdict: ScreenClear}, nil
		})
	g.onAnswers(clearAnswer, needsInfo("s1"), pushed("s2", "c2"))
	g.onChecks(ChecksResult{State: ChecksSuccess})
	var answeredAt time.Time
	var sinces []time.Time
	g.env.OnActivity(ActivityAdmitResume, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, since time.Time) (ResumeSlot, error) {
			sinces = append(sinces, since)
			return ResumeSlot{Granted: true}, nil
		})
	g.env.RegisterDelayedCallback(func() {
		answeredAt = g.env.Now()
		g.env.SignalWorkflow(SignalPosterComment, TaskSignal{Author: "visitor", Body: "Firefox 131", Comment: 700})
	}, time.Hour)
	g.signalAfter(3*time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
	g.run(t)
	if len(sinces) != 2 {
		t.Fatalf("AdmitResume asked %d times, want 2 (the first session, the resumed one)", len(sinces))
	}
	if d := sinces[1].Sub(answeredAt); d != answerQuiet {
		t.Fatalf("since = %v after the answer at %v, want the answer's quiet window %v, not the 30-minute screening's end", d, answeredAt, answerQuiet)
	}
}

// A card sent from its wait to the planner asks for its slot first: the
// ask that is refused holds the switch, and BecomePlan runs only after the
// ask that is granted.
func TestSwitchFromWaitWaitsForASlot(t *testing.T) {
	h, _ := toPlanHarness(t, becomeSwitched, timedSession{res: pushed("s1", "c1")})
	order := h.activityOrder()
	p := newSlotProbe(h.workflowHarness, 2)
	// the switch asks when the to_plan signal comes, at the hour
	p.wake(time.Hour + 10*time.Minute)
	h.toPlanAfter(time.Hour, toPlanTooBig)
	h.signalAfter(time.Hour+20*time.Minute, SignalPRClosed, TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(t); final != "done" {
		t.Fatalf("final = %q, finals %v", final, h.finals)
	}
	var asked []string
	for _, a := range *order {
		if a == ActivityAdmitResume || a == ActivityBecomePlan {
			asked = append(asked, a)
		}
	}
	if want := []string{ActivityAdmitResume, ActivityAdmitResume, ActivityAdmitResume, ActivityBecomePlan, ActivityAdmitResume}; !slices.Equal(asked, want) {
		t.Fatalf("order = %v, want the first session's ask, the switch's refused and granted asks, BecomePlan, then the planner's ask", asked)
	}
	p.mustWaitFor(t, 3)
}

// An answer at two hours is followed, with no session between, by a refused
// session funding that waits on a human until four hours: the card queues by
// the end of the last wait, the funding's answer, not the first.
func TestAwaitSlotKeepsTheLastWaitsEnd(t *testing.T) {
	h := newWorkflowHarness(t)
	h.refusedThenFunded(2)
	h.onSessions(needsInfo("s1"), pushed("s2", "c2"))
	h.onChecks(ChecksResult{State: ChecksSuccess})
	var sinces []time.Time
	h.env.OnActivity(ActivityAdmitResume, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, since time.Time) (ResumeSlot, error) {
			sinces = append(sinces, since)
			return ResumeSlot{Granted: true}, nil
		})
	start := h.env.Now()
	h.signalAfter(2*time.Hour, SignalPosterComment, TaskSignal{Author: "visitor", Body: "Firefox 131", Comment: 700})
	h.signalAfter(4*time.Hour, SignalHumanComment, TaskSignal{Author: "sebastian", Body: "funded", Comment: 800})
	h.signalAfter(6*time.Hour, SignalPRMerged, TaskSignal{PR: 9})
	h.run(t)
	if len(sinces) < 2 {
		t.Fatalf("asks = %d, want the first session's and the resumed one's", len(sinces))
	}
	if got := sinces[1].Sub(start); got != 4*time.Hour+answerQuiet {
		t.Fatalf("since = +%v, want the funding's answer at +4h and its quiet window %v", got, answerQuiet)
	}
}

// A run from before the change sends a card from its wait to the planner
// with no ask for a slot, which the marker at DefaultVersion keeps.
func TestSwitchFromWaitBeforeTheChangeAsksNothing(t *testing.T) {
	h, _ := toPlanHarness(t, becomeSwitched, timedSession{res: pushed("s1", "c1")})
	h.env.OnGetVersion("surge-resume", workflow.DefaultVersion, versionSurgeResume).Return(workflow.DefaultVersion)
	p := newSlotProbe(h.workflowHarness)
	h.toPlanAfter(time.Hour, toPlanTooBig)
	h.signalAfter(time.Hour+20*time.Minute, SignalPRClosed, TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(t); final != "done" {
		t.Fatalf("final = %q, finals %v", final, h.finals)
	}
	if len(p.at) != 0 {
		t.Fatalf("asks = %d, want none", len(p.at))
	}
}

func heldCard(id, status string, since time.Time) Task {
	t := parkedCard(id, status)
	t.Hold = &CardHold{Reason: "out of the way", By: "sebastian", At: since}
	return t
}

func TestTheBoardCountsNoHeldCardAhead(t *testing.T) {
	at := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	held := heldCard("held", "queued", at)
	held.ResumedAt = &at
	fresh := parkedCard("fresh", "queued")
	fresh.QueueReason = WorkBoundReason + "1 of 1"
	tasks := []BoardTask{{Task: parkedCard("run", "running")}, {Task: held}, {Task: fresh}}
	setSlotWaits(tasks)
	if tasks[1].SlotWait != "" {
		t.Errorf("the held card waits %q, want no slot wait", tasks[1].SlotWait)
	}
	if want := "waits for its turn to start, 0 ahead (1 running)"; tasks[2].SlotWait != want {
		t.Errorf("the fresh card waits %q, want %q", tasks[2].SlotWait, want)
	}
}

func TestReleasingAParkedHoldWakesTheCard(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	store := newFakeStore()
	held := heldCard("a", "queued", at)
	held.ResumedAt = &at
	store.tasks["a"] = held
	r := surgeRunner(store, surgeTree(1, nil))
	if ok, err := r.ReleaseCardHold(ctx, "a"); err != nil || !ok {
		t.Fatalf("ReleaseCardHold = %v, %v", ok, err)
	}
	if a, _, _ := store.Task(ctx, "a"); a.Hold != nil {
		t.Fatalf("the hold stands: %+v", a.Hold)
	}
	if got := r.cfg.Workflows.(*recordingWorkflows).signals; fmt.Sprint(got) != "[a]" {
		t.Fatalf("signals = %v, want one to a", got)
	}
}

// releasedInThePark is a store whose park finds no hold: a human released
// the card between AdmitResume's read of its hold and its park.
type releasedInThePark struct{ *fakeStore }

func (s releasedInThePark) SetResumeWait(ctx context.Context, id, reason string, now time.Time) (bool, error) {
	if _, err := s.EndCardHold(ctx, id, ""); err != nil {
		return false, err
	}
	return s.fakeStore.SetResumeWait(ctx, id, reason, now)
}

// A release between AdmitResume's read of the hold and its park leaves the
// running card nothing to park for: the park moves nothing, and the card,
// read again, passes today's admission and runs on in its slot. No card
// takes the slot and no wake goes out.
func TestAReleaseInsideTheParkLetsTheCardRunOn(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	store := newFakeStore()
	store.tasks["a"] = heldCard("a", "running", at)
	fresh := parkedCard("b", "queued")
	fresh.IssueNumber = 2
	store.tasks["b"] = fresh
	r := surgeRunner(store, surgeTree(1, nil))
	r.store = releasedInThePark{store}
	if s, err := r.AdmitResume(ctx, "a", at); err != nil || !s.Granted {
		t.Fatalf("AdmitResume = %+v, %v; want granted", s, err)
	}
	if a := store.tasks["a"]; a.Status != "running" || a.Hold != nil || a.ResumedAt != nil || a.QueueReason != "" {
		t.Fatalf("a = %s, hold %+v, resumed %v, reason %q; want running with no hold and no wait", a.Status, a.Hold, a.ResumedAt, a.QueueReason)
	}
	if rec := r.cfg.Workflows.(*recordingWorkflows); len(rec.starts) != 0 || len(rec.signals) != 0 {
		t.Fatalf("starts %v, signals %v; want none", rec.starts, rec.signals)
	}
}

// A held card back from a human, an image or the approval gate held no
// slot: it parks queued under its hold's line, and its issue's label
// turns to state/queued.
func TestAHeldCardBackFromAWaitParksWithItsLabel(t *testing.T) {
	at := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct{ status, gate string }{{"waiting-human", ""}, {"waiting-image", ""}, {"in-review", GateApproval}} {
		t.Run(c.status, func(t *testing.T) {
			ctx := context.Background()
			card := Task{ID: "t-c", Kind: "agent", Status: c.status, Gate: c.gate, Track: "direct", Process: "spec", Repository: "sf/repo", IssueNumber: 7,
				Hold: &CardHold{Reason: "out of the way", By: "sebastian", At: at}}
			fj := &prForgejo{labels: map[int64][]string{7: {"agent", "state/" + c.status}}}
			r, store, _ := newActivityRunner(t, card, fj)
			if s, err := r.AdmitResume(ctx, "t-c", at); err != nil || s.Granted {
				t.Fatalf("AdmitResume = %+v, %v; want not granted", s, err)
			}
			if k := store.tasks["t-c"]; k.Status != "queued" || k.QueueReason != "on hold: out of the way" || k.ResumedAt == nil || !k.ResumedAt.Equal(at) {
				t.Fatalf("t-c = %s, reason %q, resumed %v; want queued under its hold since %v", k.Status, k.QueueReason, k.ResumedAt, at)
			}
			if got := fj.labels[7]; !slices.Equal(got, []string{"agent", "state/queued"}) {
				t.Fatalf("labels = %v, want agent and state/queued", got)
			}
		})
	}
}

func TestARecheckOfAParkedHoldWakesNoOne(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	store := newFakeStore()
	held := heldCard("a", "queued", at)
	held.ResumedAt = &at
	held.AdmittedAt = &at
	store.tasks["a"] = held
	store.tasks["b"] = parkedCard("b", "queued")
	r := surgeRunner(store, surgeTree(1, nil))
	s, err := r.AdmitResume(ctx, "a", at)
	if err != nil || s.Granted {
		t.Fatalf("AdmitResume = %+v, %v; want not granted", s, err)
	}
	rec := r.cfg.Workflows.(*recordingWorkflows)
	if len(rec.signals) != 0 || len(rec.starts) != 0 {
		t.Fatalf("signals %v, starts %v; want none", rec.signals, rec.starts)
	}
	if a, _, _ := store.Task(ctx, "a"); a.QueueReason != "on hold: out of the way" {
		t.Fatalf("reason = %q", a.QueueReason)
	}
}
