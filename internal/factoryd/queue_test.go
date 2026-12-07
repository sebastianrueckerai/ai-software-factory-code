package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// queueEntry is one row of fakeStore's merge queues.
type queueEntry struct {
	project, task string
	at            time.Time
}

func (s *fakeStore) EnterQueue(ctx context.Context, project, taskID string) (QueueSpot, error) {
	i := slices.IndexFunc(s.queue, func(e queueEntry) bool { return e.task == taskID })
	spot := QueueSpot{New: i < 0}
	if i < 0 {
		s.queue = append(s.queue, queueEntry{project, taskID, time.Now()})
		i = len(s.queue) - 1
	}
	e := s.queue[i]
	spot.EnteredAt = e.at
	for _, o := range s.queue[:i] {
		if o.project == e.project {
			spot.Ahead++
		}
	}
	return spot, nil
}

func (s *fakeStore) QueueHead(ctx context.Context, project string) (string, bool, error) {
	for _, e := range s.queue {
		if e.project == project {
			return e.task, true, nil
		}
	}
	return "", false, nil
}

func (s *fakeStore) MergeQueuePlaces(ctx context.Context) (map[string]QueuePlace, error) {
	out := map[string]QueuePlace{}
	heads := map[string]string{}
	ahead := map[string]int{}
	for _, e := range s.queue {
		p, paused := s.pauses[e.project]
		isPause := paused && (e.task == p.FixTask || e.task == p.RevertTask)
		head, ok := heads[e.project]
		if !ok {
			head = e.task
			if paused {
				head = cmp.Or(p.FixTask, p.RevertTask)
				queued := func(id string) bool {
					return id != "" && slices.ContainsFunc(s.queue, func(q queueEntry) bool { return q.task == id })
				}
				if !queued(p.FixTask) && queued(p.RevertTask) {
					head = p.RevertTask
				}
			}
			heads[e.project] = head
			if paused {
				ahead[e.project] = 1
			}
		}
		n := ahead[e.project]
		if isPause {
			n = 0
		} else {
			ahead[e.project]++
		}
		out[e.task] = QueuePlace{Ahead: n, HeadTask: head, HeadIssue: s.tasks[head].IssueNumber}
	}
	return out, nil
}

func (s *fakeStore) LeaveQueue(ctx context.Context, taskID string) (string, bool, error) {
	i := slices.IndexFunc(s.queue, func(e queueEntry) bool { return e.task == taskID })
	if i < 0 {
		return "", false, nil
	}
	project := s.queue[i].project
	s.queue = slices.Delete(s.queue, i, i+1)
	return project, true, nil
}

func (s *fakeStore) WaitingQueueHeads(ctx context.Context) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, e := range s.queue {
		if !seen[e.project] && s.tasks[e.task].Gate == GateMergeQueue {
			out = append(out, e.task)
		}
		seen[e.project] = true
	}
	return out, nil
}

// queueHarness is a gate harness on a process with merge queue project:
// ahead answers EnterQueue by its call (from 1, on the workflow's clock),
// sync answers SyncWithMain; the calls are recorded.
type queueHarness struct {
	*gateHarness
	ahead func(call int) int
	sync  func(from string) SyncResult
	// headAnswers answers HeadChecks, the approval stage's read of the
	// staged head (nil: green)
	headAnswers func(sha string) ChecksResult
	enters      []time.Duration // when each EnterQueue ran, since the start
	syncs       []string        // SyncWithMain's from
	leaves      []string        // LeaveQueue's why
	checks      []string        // the heads WaitChecks ran on
	reruns      []string        // RerunChecks' heads
	// rerun answers RerunChecks; nil: an empty commit on the head
	rerun func(sha string) string
	// left runs at each LeaveQueue after its record, under mu, and its
	// error is LeaveQueue's
	left func(why string) error
}

func newQueueHarness(t *testing.T, queue string, checks func(sha string) ChecksResult, setup ...func(*gateHarness)) *queueHarness {
	q := &queueHarness{ahead: func(int) int { return 0 }, sync: func(from string) SyncResult { return SyncResult{From: from, To: from} }}
	q.gateHarness = newGateHarnessWith(t, TaskWorkflow{Config: func() WorkflowConfig { return testWorkflowConfig }}, setup...)
	// every head is the gated one or a clean sync of it, unless a test
	// says otherwise
	q.changeSet = func(string) (string, error) { return "the pull request's change set", nil }
	q.taskConfig = &TaskConfig{Process: "spec", Track: policy.TrackDirect, Class: policy.ClassCoder, Session: policy.SessionCode,
		Stages: testStages(), Queue: queue}
	env := q.env
	env.OnActivity(ActivityEnterQueue, mock.Anything, "t1").Return(func(ctx context.Context, taskID string) (int, error) {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.enters = append(q.enters, env.Now().Sub(q.started))
		return q.ahead(len(q.enters)), nil
	})
	env.OnActivity(ActivitySyncWithMain, mock.Anything, "t1", mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID string, pr int64, from string) (SyncResult, error) {
			q.mu.Lock()
			defer q.mu.Unlock()
			q.syncs = append(q.syncs, from)
			q.steps = append(q.steps, "sync "+from)
			return q.sync(from), nil
		})
	env.OnActivity(ActivityLeaveQueue, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID, why string) error {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.leaves = append(q.leaves, why)
		q.steps = append(q.steps, "leave")
		if q.left != nil {
			return q.left(why)
		}
		return nil
	})
	env.OnActivity(ActivityOpenPullRequest, mock.Anything, "t1", mock.Anything).Return(PullRequest{Number: 9, URL: "https://git.example/sf/r/pulls/9"}, nil)
	env.OnActivity(ActivityWaitChecks, mock.Anything, "t1", mock.Anything).After(q.checksDelay).Return(func(ctx context.Context, taskID, sha string) (ChecksResult, error) {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.checks = append(q.checks, sha)
		return checks(sha), nil
	})
	env.OnActivity(ActivityHeadChecks, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID, sha string) (ChecksResult, error) {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.headChecks = append(q.headChecks, sha)
		if q.headAnswers != nil {
			return q.headAnswers(sha), nil
		}
		return ChecksResult{State: ChecksSuccess}, nil
	})
	env.OnActivity(ActivityRerunChecks, mock.Anything, "t1", mock.Anything).Return(func(ctx context.Context, taskID, sha string) (string, error) {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.reruns = append(q.reruns, sha)
		if q.rerun != nil {
			return q.rerun(sha), nil
		}
		return sha + "-rerun", nil
	})
	env.OnActivity(ActivityWithdrawApproval, mock.Anything, "t1").Return(func(ctx context.Context, taskID string) error {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.steps = append(q.steps, "withdraw")
		return nil
	})
	return q
}

func green(string) ChecksResult { return ChecksResult{State: ChecksSuccess} }

// Two tasks of one project: the second waits behind the first in gate
// merge-queue (the card reads "merge queue, 1 ahead, for n min") and
// starts its turn at the first's queue_left, which signals queue_turn; a
// lost signal costs at most the 5-minute re-check.
func TestQueueOneAtATime(t *testing.T) {
	t.Run("store", func(t *testing.T) {
		ctx := context.Background()
		s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, sessions, intake_events, approval_requests CASCADE`); err != nil {
			t.Fatal(err)
		}
		for id, issue := range map[string]int64{"a1": 101, "a2": 102, "b1": 201, "c9": 109} {
			repo := "linkshort/linkshort"
			if id == "b1" {
				repo = "sf/other"
			}
			if err := s.CreateTask(ctx, Task{ID: id, Status: "in-review", Repository: repo, Track: "direct", IssueNumber: issue}); err != nil {
				t.Fatal(err)
			}
		}
		enter := func(project, id string, ahead int, fresh bool) {
			t.Helper()
			spot, err := s.EnterQueue(ctx, project, id)
			if err != nil || spot.Ahead != ahead || spot.New != fresh || spot.EnteredAt.IsZero() {
				t.Fatalf("EnterQueue(%s) = %+v, %v; want %d ahead, new %v", id, spot, err, ahead, fresh)
			}
		}
		enter("linkshort/linkshort", "a1", 0, true)
		enter("linkshort/linkshort", "a2", 1, true)
		enter("sf/other", "b1", 0, true)
		enter("linkshort/linkshort", "a1", 0, false)
		enter("linkshort/linkshort", "a2", 1, false)
		if err := s.SetGate(ctx, "a2", GateMergeQueue, time.Now()); err != nil {
			t.Fatal(err)
		}
		// one board per repository (roadmap 269); QueueAhead counts a
		// task's queue entries per project (o.project = me.project), so
		// merging the boards observes the same values one board over
		// every project's cards would: a2 stays behind a1, b1's own
		// queue stays empty ahead of it, and c9, never in the queue, holds
		// no place; MergeBehind names the issue of the card that holds the
		// turn, #101 for a2 and none at the front or outside the queue
		ahead, behind := map[string]int{}, map[string]int64{}
		for _, repo := range []string{"linkshort/linkshort", "sf/other"} {
			board, err := s.BoardTasks(ctx, repo)
			if err != nil {
				t.Fatal(err)
			}
			for _, b := range board {
				ahead[b.ID], behind[b.ID] = b.QueueAhead, b.MergeBehind
			}
		}
		if want := map[string]int{"a1": 0, "a2": 1, "b1": 0, "c9": -1}; fmt.Sprint(ahead) != fmt.Sprint(want) {
			t.Fatalf("board's queue ahead = %v, want %v", ahead, want)
		}
		if want := map[string]int64{"a1": 0, "a2": 101, "b1": 0, "c9": 0}; fmt.Sprint(behind) != fmt.Sprint(want) {
			t.Fatalf("board's merge behind = %v, want %v", behind, want)
		}
		if head, ok, err := s.QueueHead(ctx, "linkshort/linkshort"); head != "a1" || !ok || err != nil {
			t.Fatalf("QueueHead = %q %v %v", head, ok, err)
		}
		if heads, err := s.WaitingQueueHeads(ctx); len(heads) != 0 || err != nil {
			t.Fatalf("waiting heads before a1 leaves = %v %v: a1 holds its turn", heads, err)
		}
		if project, left, err := s.LeaveQueue(ctx, "a1"); project != "linkshort/linkshort" || !left || err != nil {
			t.Fatalf("LeaveQueue(a1) = %q %v %v", project, left, err)
		}
		if _, left, err := s.LeaveQueue(ctx, "a1"); left || err != nil {
			t.Fatalf("second LeaveQueue(a1) left %v %v", left, err)
		}
		if head, _, _ := s.QueueHead(ctx, "linkshort/linkshort"); head != "a2" {
			t.Fatalf("head after a1 left = %q", head)
		}
		if heads, err := s.WaitingQueueHeads(ctx); !slices.Equal(heads, []string{"a2"}) || err != nil {
			t.Fatalf("waiting heads = %v %v, want [a2]", heads, err)
		}
		enter("linkshort/linkshort", "a2", 0, false)
	})

	t.Run("activities", func(t *testing.T) {
		r, _, store := newTestRunner(t, Task{ID: "a1", Status: "in-review", Repository: "linkshort/linkshort", PRNumber: 9, Track: "direct"}, newFakeKube(), &fakeObjectStore{})
		store.CreateTask(context.Background(), Task{ID: "a2", Status: "in-review", Repository: "linkshort/linkshort", PRNumber: 10, Track: "direct"})
		ctx := context.Background()
		if ahead, err := r.EnterQueue(ctx, "a1"); ahead != 0 || err != nil {
			t.Fatalf("a1 ahead %d %v", ahead, err)
		}
		if ahead, err := r.EnterQueue(ctx, "a2"); ahead != 1 || err != nil {
			t.Fatalf("a2 ahead %d %v", ahead, err)
		}
		if a2 := store.tasks["a2"]; a2.Gate != GateMergeQueue || !a2.GateSince.Equal(store.queue[1].at) {
			t.Fatalf("a2's gate = %q since %v, want merge-queue since it entered %v", a2.Gate, a2.GateSince, store.queue[1].at)
		}
		if a1 := store.tasks["a1"]; a1.Gate == GateMergeQueue {
			t.Fatal("the head is in gate merge-queue")
		}
		// a re-check keeps the gate's start
		if _, err := r.EnterQueue(ctx, "a2"); err != nil || !store.tasks["a2"].GateSince.Equal(store.queue[1].at) {
			t.Fatalf("re-check moved the gate's start: %v", err)
		}
		if err := r.LeaveQueue(ctx, "a1", "pull request merged by factory-merge"); err != nil {
			t.Fatal(err)
		}
		wf := r.cfg.Workflows.(*fakeWorkflows)
		if want := []string{"a2 queue_turn  #0: "}; !slices.Equal(wf.signals, want) {
			t.Fatalf("signals = %q, want %q", wf.signals, want)
		}
		if ahead, err := r.EnterQueue(ctx, "a2"); ahead != 0 || err != nil {
			t.Fatalf("a2 after a1 left: ahead %d %v", ahead, err)
		}
		if a2 := store.tasks["a2"]; a2.Gate != "" {
			t.Fatalf("a2 at its turn is in gate %q, want none", a2.Gate)
		}
		steps := func(id string) []string {
			var out []string
			for _, l := range timelineLines(t, r, id) {
				if strings.HasPrefix(l["step"].(string), "queue_") {
					out = append(out, l["step"].(string))
				}
			}
			return out
		}
		if got := steps("a1"); !slices.Equal(got, []string{"queue_entered", "queue_turn", "queue_left"}) {
			t.Fatalf("a1's queue steps = %v", got)
		}
		if got := steps("a2"); !slices.Equal(got, []string{"queue_entered", "queue_turn"}) {
			t.Fatalf("a2's queue steps = %v", got)
		}
		// the turn ends the gate merge-queue of a task that waited
		for id, want := range map[string]any{"a1": nil, "a2": rfc3339(store.queue[0].at)} {
			lines := timelineLines(t, r, id)
			i := slices.IndexFunc(lines, func(l map[string]any) bool { return l["step"] == "queue_turn" })
			if lines[i]["started"] != want {
				t.Fatalf("%s's queue_turn started %v, want %v", id, lines[i]["started"], want)
			}
		}
	})

	t.Run("paused", func(t *testing.T) {
		r, _, store := newTestRunner(t, Task{ID: "a1", Status: "in-review", Repository: "linkshort/linkshort", PRNumber: 9, Track: "direct"}, newFakeKube(), &fakeObjectStore{})
		store.CreateTask(context.Background(), Task{ID: "fix", Status: "in-review", Repository: "linkshort/linkshort", PRNumber: 10, Track: "direct"})
		store.pauses = map[string]QueuePause{"linkshort/linkshort": {Project: "linkshort/linkshort", RunID: 5, SHA: "red1", FixTask: "fix"}}
		ctx := context.Background()
		// the queue's head waits behind the pause; the fix card takes the turn
		if ahead, err := r.EnterQueue(ctx, "a1"); ahead != 1 || err != nil || store.tasks["a1"].Gate != GateMergeQueue {
			t.Fatalf("a1 ahead %d %v, gate %q; want held by the pause", ahead, err, store.tasks["a1"].Gate)
		}
		if ahead, err := r.EnterQueue(ctx, "fix"); ahead != 0 || err != nil {
			t.Fatalf("the fix card ahead %d %v, want its turn past the pause", ahead, err)
		}
		var paused []map[string]any
		for _, l := range timelineLines(t, r, "a1") {
			if l["step"] == "queue_paused" {
				paused = append(paused, l)
			}
		}
		if len(paused) != 1 || paused[0]["sha"] != "red1" || paused[0]["fix"] != "fix" {
			t.Fatalf("queue_paused steps = %v, want one naming the red commit and the fix card", paused)
		}
		// a re-check records no second pause; the pause's end frees the head
		if _, err := r.EnterQueue(ctx, "a1"); err != nil || len(timelineLines(t, r, "a1")) != 2 {
			t.Fatalf("re-check: %v, timeline %v", err, timelineLines(t, r, "a1"))
		}
		delete(store.pauses, "linkshort/linkshort")
		if ahead, err := r.EnterQueue(ctx, "a1"); ahead != 0 || err != nil {
			t.Fatalf("a1 after the pause: ahead %d %v", ahead, err)
		}
	})

	t.Run("workflow", func(t *testing.T) {
		q := newQueueHarness(t, policy.QueueProject, green)
		q.beforeQueueWaits()
		turn := false
		q.ahead = func(int) int {
			if turn {
				return 0
			}
			return 1
		}
		q.onSessions(pushed("s1", "c1"))
		q.env.RegisterDelayedCallback(func() {
			turn = true
			q.env.SignalWorkflow(SignalQueueTurn, TaskSignal{})
		}, 3*time.Minute)
		q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		if final := q.run(t); final != "done" {
			t.Fatalf("final = %q", final)
		}
		if want := []time.Duration{0, 3 * time.Minute}; !slices.Equal(q.enters, want) {
			t.Fatalf("EnterQueue at %v, want %v: the second at the first's queue_left", q.enters, want)
		}
		if want := []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "merge", "leave"}; !slices.Equal(q.steps, want) {
			t.Fatalf("steps = %v, want %v", q.steps, want)
		}
		if q.requested[0].Sub(q.started) != 3*time.Minute {
			t.Fatalf("approval requested at %v, want at the turn", q.requested[0].Sub(q.started))
		}
	})

	t.Run("recheck", func(t *testing.T) {
		q := newQueueHarness(t, policy.QueueProject, green)
		q.beforeQueueWaits()
		q.ahead = func(call int) int { return max(0, 3-call) }
		q.onSessions(pushed("s1", "c1"))
		q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		if final := q.run(t); final != "done" {
			t.Fatalf("final = %q", final)
		}
		if want := []time.Duration{0, 5 * time.Minute, 10 * time.Minute}; !slices.Equal(q.enters, want) {
			t.Fatalf("EnterQueue at %v, want %v", q.enters, want)
		}
	})
}

// Under merge: {groups: one_at_a_time} a plan's card waits out of the
// queue while another plan is open on main. A card whose own plan is open,
// a direct card and every card under free are not held back.
func TestQueueAdmitsOnePlanAtATime(t *testing.T) {
	const repo = "linkshort/linkshort"
	ctx := context.Background()
	fixture := func(t *testing.T, groups string, more ...Task) (*Runner, *fakeStore) {
		t.Helper()
		merged := time.Now().Add(-time.Hour)
		card := func(id, parent, key string, pr int64) Task {
			c := Task{ID: id, Status: "in-review", Repository: repo, Track: policy.TrackDirect, Process: "maintenance", PRNumber: pr}
			if parent != "" {
				c.Source, c.Parent, c.PlanKey = SourcePlan, parent, key
			}
			return c
		}
		g1 := card("g1", "p-g", "a", 10)
		g1.Status, g1.MergeCommit, g1.FinishedAt = "merged", "m1", &merged
		r, _, store := newTestRunner(t, Task{ID: "p-g", Status: "done", Repository: repo, Track: policy.TrackPlan, Process: "maintenance", IssueNumber: 30},
			newFakeKube(), &fakeObjectStore{})
		for _, c := range append([]Task{
			{ID: "p-h", Status: "done", Repository: repo, Track: policy.TrackPlan, Process: "maintenance", IssueNumber: 31},
			g1, card("g2", "p-g", "b", 11), card("h1", "p-h", "a", 12), card("d1", "", "", 13),
		}, more...) {
			if err := store.CreateTask(ctx, c); err != nil {
				t.Fatal(err)
			}
		}
		if groups != "" {
			v := r.cfg.Policy()
			v.Processes = maps.Clone(v.Processes)
			p := v.Processes["maintenance"]
			p.Merge = policy.Merge{Queue: policy.QueueProject, Groups: groups}
			v.Processes["maintenance"] = p
			r.cfg.Policy = func() policy.Version { return v }
		}
		return r, store
	}
	enter := func(t *testing.T, r *Runner, id string, want int) {
		t.Helper()
		if ahead, err := r.EnterQueue(ctx, id); ahead != want || err != nil {
			t.Fatalf("EnterQueue(%s) = %d %v, want %d", id, ahead, err, want)
		}
	}
	queued := func(store *fakeStore, id string) bool {
		return slices.ContainsFunc(store.queue, func(e queueEntry) bool { return e.task == id })
	}
	steps := func(t *testing.T, r *Runner, id, step string) []map[string]any {
		t.Helper()
		var out []map[string]any
		for _, l := range timelineLines(t, r, id) {
			if l["step"] == step {
				out = append(out, l)
			}
		}
		return out
	}

	r, store := fixture(t, policy.GroupsOneAtATime)
	enter(t, r, "h1", 1)
	if queued(store, "h1") || store.tasks["h1"].Gate != GateMergeQueue {
		t.Fatalf("h1 queued %v in gate %q, want held out of the queue in gate merge-queue", queued(store, "h1"), store.tasks["h1"].Gate)
	}
	wait := steps(t, r, "h1", "queue_group_wait")
	if len(wait) != 1 || wait[0]["project"] != repo || wait[0]["plan"] != "p-g" || wait[0]["issue"] != float64(30) {
		t.Fatalf("queue_group_wait steps = %v, want one naming plan p-g, issue 30", wait)
	}
	enter(t, r, "h1", 1)
	if n := len(steps(t, r, "h1", "queue_group_wait")); n != 1 {
		t.Fatalf("%d queue_group_wait steps after a re-check, want 1", n)
	}
	enter(t, r, "g2", 0)
	enter(t, r, "d1", 1)
	// once the plan closed, h1 queues behind g2 and d1, its wait unbroken
	held := *store.tasks["h1"].GateSince
	store.closed["p-g"] = time.Now()
	enter(t, r, "h1", 2)
	if h1 := store.tasks["h1"]; h1.Gate != GateMergeQueue || !h1.GateSince.Equal(held) {
		t.Fatalf("h1 in gate %q since %v, want merge-queue since it was held back at %v", h1.Gate, h1.GateSince, held)
	}

	// h1 is admitted at its turn, or behind d1 in gate merge-queue; held
	// back either way, it leaves the queue and records one
	// queue_group_wait for the hold
	for _, ahead := range []int{0, 1} {
		t.Run(fmt.Sprintf("admitted %d ahead then held back", ahead), func(t *testing.T) {
			r, store := fixture(t, policy.GroupsOneAtATime)
			merged := store.tasks["g1"]
			g1 := merged
			g1.Status, g1.MergeCommit, g1.FinishedAt = "in-review", "", nil
			store.tasks["g1"] = g1
			if ahead > 0 {
				enter(t, r, "d1", 0)
			}
			enter(t, r, "h1", ahead)
			if !queued(store, "h1") {
				t.Fatal("h1 is not in the queue while no plan is open")
			}
			store.tasks["g1"] = merged
			enter(t, r, "h1", 1)
			left := steps(t, r, "h1", "queue_left")
			if queued(store, "h1") || len(left) != 1 || left[0]["why"] != "waits for plan #30 to close on main: merge.groups is one_at_a_time" {
				t.Fatalf("h1 queued %v, queue_left steps %v; want it left for plan #30", queued(store, "h1"), left)
			}
			enter(t, r, "h1", 1)
			if wait := steps(t, r, "h1", "queue_group_wait"); len(wait) != 1 || wait[0]["plan"] != "p-g" || wait[0]["issue"] != float64(30) {
				t.Fatalf("queue_group_wait steps = %v, want one naming plan p-g, issue 30", wait)
			}
		})
	}

	t.Run("closed", func(t *testing.T) {
		r, store := fixture(t, policy.GroupsOneAtATime)
		store.closed["p-g"] = time.Now()
		enter(t, r, "h1", 0)
	})

	t.Run("two open", func(t *testing.T) {
		merged := time.Now().Add(-30 * time.Minute)
		r, store := fixture(t, policy.GroupsOneAtATime, Task{ID: "h0", Status: "merged", Repository: repo, Track: policy.TrackDirect,
			Process: "maintenance", Source: SourcePlan, Parent: "p-h", PlanKey: "b", MergeCommit: "m2", FinishedAt: &merged})
		enter(t, r, "h1", 0)
		enter(t, r, "g2", 1)
		for _, id := range []string{"h1", "g2"} {
			if !queued(store, id) || len(steps(t, r, id, "queue_group_wait")) != 0 {
				t.Fatalf("%s queued %v with a queue_group_wait step: its own plan is open, so it is never held back", id, queued(store, id))
			}
		}
	})

	// the successor that carries a plan card's key is that plan's card:
	// it waits for another plan's open group, and its merge opens its own
	t.Run("a plan card's successor waits", func(t *testing.T) {
		r, store := fixture(t, policy.GroupsOneAtATime, Task{ID: "hs", Status: "in-review", Repository: repo, Track: policy.TrackDirect,
			Process: "maintenance", Source: SourceSuccessor, Parent: "p-h", PlanKey: "c", PRNumber: 14})
		enter(t, r, "hs", 1)
		if wait := steps(t, r, "hs", "queue_group_wait"); queued(store, "hs") || len(wait) != 1 || wait[0]["plan"] != "p-g" {
			t.Fatalf("hs queued %v, queue_group_wait steps %v; want it held for plan p-g", queued(store, "hs"), wait)
		}
	})
	t.Run("a successor's merge opens its plan's group", func(t *testing.T) {
		r, store := fixture(t, policy.GroupsOneAtATime)
		g1 := store.tasks["g1"]
		g1.Source = SourceSuccessor
		store.tasks["g1"] = g1
		enter(t, r, "h1", 1)
		if wait := steps(t, r, "h1", "queue_group_wait"); queued(store, "h1") || len(wait) != 1 || wait[0]["plan"] != "p-g" {
			t.Fatalf("h1 queued %v, queue_group_wait steps %v; want it held for plan p-g", queued(store, "h1"), wait)
		}
	})

	t.Run("free", func(t *testing.T) {
		r, _ := fixture(t, "")
		enter(t, r, "h1", 0)
	})

	t.Run("woken when the plan closes", func(t *testing.T) {
		r, store := fixture(t, policy.GroupsOneAtATime, Task{ID: "o1", Status: "in-review", Repository: "sf/other", Track: policy.TrackDirect,
			Process: "maintenance", Gate: GateMergeQueue})
		enter(t, r, "h1", 1)
		fj := &planForgejo{issues: map[int64]*planIssue{30: {state: "open"}}}
		r.forgejo = &Forgejo{BaseURL: fj.srv(t).URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
		r.closePlan(ctx, store.tasks["p-g"], Repo{Owner: "linkshort", Name: "linkshort"}, 0, "")
		if wf := r.cfg.Workflows.(*fakeWorkflows); !slices.Equal(wf.signals, []string{"h1 queue_turn  #0: "}) {
			t.Fatalf("signals = %q, want queue_turn for h1 alone", wf.signals)
		}
	})
}

// timelineLines are the timeline records of task id.
func timelineLines(t *testing.T, r *Runner, id string) []map[string]any {
	t.Helper()
	b, err := r.timeline.Objects.Get(context.Background(), "sessions/"+id+"/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

// At its turn main is merged into the head: the checks run again on the
// head the sync made, and the approval and the merge are pinned to it;
// policy, review and audit are not run again. Red checks there go back
// to the agent with the prefix, never re-run as a head the agent left,
// and the task leaves the queue; its next head queues again.
// The cheap turn (roadmap 222, item 4): a sync that moves the head
// without a file in common with main's new commits runs no second checks
// stage. The approval comes at once on the synced head, and the merge
// reads the checks' green on the head they ran on.
func TestSyncSkipsTheRecheckWithoutAFileInCommon(t *testing.T) {
	q := newQueueHarness(t, policy.QueueProject, green)
	q.beforeQueueWaits()
	q.sync = func(from string) SyncResult { return SyncResult{From: from, To: "m1", Main: "main1", Base: "b0"} }
	q.onSessions(pushed("s1", "c1"))
	q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
	if final := q.run(t); final != "done" {
		t.Fatalf("final = %q", final)
	}
	if !slices.Equal(q.checks, []string{"c1"}) {
		t.Fatalf("checks ran on %v, want c1 alone", q.checks)
	}
	if want := []string{"policy", "repro c1", "review c1", "sync c1", "criteria m1", "approval m1", "merge", "leave"}; !slices.Equal(q.steps, want) {
		t.Fatalf("steps = %v, want %v", q.steps, want)
	}
	if !slices.Equal(q.merges, []string{"9 m1 sebastian"}) || !slices.Equal(q.checkedHeads, []string{"c1"}) || !q.approvals[0].Gates.ChecksPassed {
		t.Fatalf("merges = %v, checked heads %v, checks passed %v; want the synced head merged on c1's green", q.merges, q.checkedHeads, q.approvals[0].Gates.ChecksPassed)
	}
}

func TestSyncRerunsChecksOnNewHead(t *testing.T) {
	t.Run("green", func(t *testing.T) {
		q := newQueueHarness(t, policy.QueueProject, green)
		q.beforeQueueWaits()
		q.sync = func(from string) SyncResult {
			return SyncResult{From: from, To: "m1", Main: "main1", Overlap: []string{"a.go"}}
		}
		q.onSessions(pushed("s1", "c1"))
		q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		if final := q.run(t); final != "done" {
			t.Fatalf("final = %q", final)
		}
		if !slices.Equal(q.checks, []string{"c1", "m1"}) {
			t.Fatalf("checks ran on %v, want [c1 m1]", q.checks)
		}
		if want := []string{"policy", "repro c1", "review c1", "sync c1", "criteria m1", "approval m1", "merge", "leave"}; !slices.Equal(q.steps, want) {
			t.Fatalf("steps = %v, want %v", q.steps, want)
		}
		if !slices.Equal(q.merges, []string{"9 m1 sebastian"}) || !q.approvals[0].Gates.ChecksPassed {
			t.Fatalf("merges = %v, checks passed %v", q.merges, q.approvals[0].Gates.ChecksPassed)
		}
	})

	t.Run("red", func(t *testing.T) {
		q := newQueueHarness(t, policy.QueueProject, func(sha string) ChecksResult {
			if sha == "m1" {
				return ChecksResult{State: ChecksFailure, Findings: []string{"TestX failed on m1"}}
			}
			return ChecksResult{State: ChecksSuccess}
		})
		q.beforeQueueWaits()
		q.sync = func(from string) SyncResult {
			if from == "c1" {
				return SyncResult{From: from, To: "m1", Main: "main1", Overlap: []string{"a.go"}}
			}
			return SyncResult{From: from, To: from}
		}
		q.onSessions(pushed("s1", "c1"), pushed("s2", "c2"))
		q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		if final := q.run(t); final != "done" {
			t.Fatalf("final = %q", final)
		}
		if len(q.reruns) != 0 {
			t.Fatalf("RerunChecks ran on %v: the synced head is factoryd's own", q.reruns)
		}
		if want := []string{"after main was merged in: TestX failed on m1"}; len(q.sessions) != 2 || !slices.Equal(q.sessions[1].Findings, want) {
			t.Fatalf("sessions %d, second's findings %q, want %q", len(q.sessions), q.sessions[1].Findings, want)
		}
		if len(q.leaves) != 2 || q.leaves[0] != "checks findings went back to the agent" {
			t.Fatalf("leaves = %q", q.leaves)
		}
		if want := []string{"policy", "repro c1", "review c1", "sync c1", "leave", "policy", "repro c2", "review c2", "sync c2", "criteria c2", "approval c2", "merge", "leave"}; !slices.Equal(q.steps, want) {
			t.Fatalf("steps = %v, want %v", q.steps, want)
		}
	})

	// the agent leaves the synced head as it is: its red checks go back
	// again, not re-run as a head the agent could not act on
	t.Run("red, untouched", func(t *testing.T) {
		q := newQueueHarness(t, policy.QueueProject, func(sha string) ChecksResult {
			if sha == "m1" {
				return ChecksResult{State: ChecksFailure, Findings: []string{"TestX failed on m1"}}
			}
			return ChecksResult{State: ChecksSuccess}
		})
		q.sync = func(from string) SyncResult {
			if from == "c1" {
				return SyncResult{From: from, To: "m1", Main: "main1", Overlap: []string{"a.go"}}
			}
			return SyncResult{From: from, To: from}
		}
		q.onSessions(pushed("s1", "c1"), pushed("s2", "m1"), pushed("s3", "c3"))
		q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		if final := q.run(t); final != "done" {
			t.Fatalf("final = %q", final)
		}
		if len(q.reruns) != 0 || !slices.Equal(q.checks, []string{"c1", "m1", "m1", "c3"}) {
			t.Fatalf("reruns %v, checks on %v: want no re-run of the synced head", q.reruns, q.checks)
		}
		if want := []string{"after main was merged in: TestX failed on m1"}; len(q.sessions) != 3 || !slices.Equal(q.sessions[2].Findings, want) {
			t.Fatalf("sessions %d, third's findings %q, want %q", len(q.sessions), q.sessions[2].Findings, want)
		}
	})
}

// The card leaves the queue when its approval waits for a human, so the
// cards behind it take their turns, and the approval takes a turn again
// before the merge: EnterQueue and SyncWithMain after the approval, the
// merge last. A main that did not move merges on the approval. A main
// whose new commits share no file with the pull request merges the synced
// head on the approval, the checks of the approved head holding for it,
// and a re-run press after that merge's refusal runs the checks on the
// synced head. A main that changed a file of the pull request runs the
// checks on the new head and asks again, out of the queue, and the second
// approval's turn merges. A failed merge keeps its entry through its
// retry. A refused merge and exhausted retries wait for a new approval out
// of the queue. A conflict, a change request or a close inside the turn
// ends it and leaves. A run from before holds its entry through the wait.
func TestApprovalLeavesAndReentersTheQueue(t *testing.T) {
	const conflict = "the branch conflicts with its base: status 409"
	failed := MergeResult{Failed: "forgejo is down"}
	factoryCard := func(g *gateHarness) {
		g.state = RunState{Status: "queued", FactoryPR: true, Source: SourceTemplateUpdate, PR: PullRequest{Number: 9}, Head: "c1"}
	}
	approved := func(at ...time.Duration) func(q *queueHarness) {
		return func(q *queueHarness) {
			for _, d := range at {
				q.signalAfter(d, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
			}
		}
	}
	for name, tc := range map[string]struct {
		before   bool
		setup    []func(*gateHarness)
		pushes   []SessionResult // nil: one session pushing c1
		ahead    func(call int) int
		second   SyncResult    // the turn after the first approval, from c1
		merge    []MergeResult // nil: merged
		signals  func(q *queueHarness)
		final    string // "": done
		steps    []string
		checks   []string
		merges   []string
		checked  []string
		requests []string        // the heads each approval request named
		enters   []time.Duration // when EnterQueue ran after the first
		leaves   []string
		reruns   []string
	}{
		"main still": {second: SyncResult{From: "c1", To: "c1"}, signals: approved(time.Hour),
			steps:  []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1", "merge", "leave"},
			checks: []string{"c1"}, merges: []string{"9 c1 sebastian"}, checked: []string{""}, requests: []string{"c1"},
			enters: []time.Duration{time.Hour}},
		"main moved, no file in common": {second: SyncResult{From: "c1", To: "m2", Main: "main2", Base: "main1"}, signals: approved(time.Hour),
			steps:  []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1", "merge", "leave"},
			checks: []string{"c1"}, merges: []string{"9 m2 sebastian"}, checked: []string{"c1"}, requests: []string{"c1"},
			enters: []time.Duration{time.Hour}},
		"main moved, no file in common, then a re-run press": {setup: []func(*gateHarness){factoryCard},
			second: SyncResult{From: "c1", To: "m2", Main: "main2", Base: "main1"}, merge: []MergeResult{{Refusal: "the approvals are not enough"}, {Merged: true}},
			signals: func(q *queueHarness) {
				approved(time.Hour, 3*time.Hour)(q)
				q.signalAfter(2*time.Hour, SignalRerunChecks, TaskSignal{Author: "anna", PR: 9})
			},
			merges: []string{"9 m2 sebastian", "9 m2-rerun sebastian"}, checked: []string{"c1", ""}, requests: []string{"c1", "m2-rerun"},
			enters: []time.Duration{time.Hour, 3 * time.Hour}, reruns: []string{"m2"}},
		"main moved, a file in common": {second: SyncResult{From: "c1", To: "m2", Main: "main2", Base: "main1", Overlap: []string{"a.go"}},
			signals: approved(time.Hour, 2*time.Hour),
			steps: []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1",
				"approval m2", "leave", "sync m2", "merge", "leave"},
			checks: []string{"c1", "m2"}, merges: []string{"9 m2 sebastian"}, checked: []string{""}, requests: []string{"c1", "m2"},
			enters: []time.Duration{time.Hour, 2 * time.Hour}},
		"a refused merge": {second: SyncResult{From: "c1", To: "c1"}, merge: []MergeResult{{Refusal: "the approvals are not enough"}, {Merged: true}},
			signals: approved(time.Hour, 2*time.Hour),
			steps: []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1", "merge",
				"leave", "sync c1", "merge", "leave"},
			checks: []string{"c1"}, merges: []string{"9 c1 sebastian", "9 c1 sebastian"}, checked: []string{"", ""}, requests: []string{"c1"},
			enters: []time.Duration{time.Hour, 2 * time.Hour}},
		"a failed merge retried": {second: SyncResult{From: "c1", To: "c1"}, merge: []MergeResult{failed, {Merged: true}},
			signals: approved(time.Hour),
			steps:   []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1", "merge", "merge", "leave"},
			checks:  []string{"c1"}, merges: []string{"9 c1 sebastian", "9 c1 sebastian"}, checked: []string{"", ""}, requests: []string{"c1"},
			enters: []time.Duration{time.Hour}},
		"merge retries exhausted": {second: SyncResult{From: "c1", To: "c1"},
			merge: []MergeResult{failed, failed, failed, failed, failed, failed, failed, {Merged: true}}, signals: approved(time.Hour, 3*time.Hour),
			steps: []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1",
				"merge", "merge", "merge", "merge", "merge", "merge", "merge", "leave", "sync c1", "merge", "leave"},
			checks: []string{"c1"}, merges: slices.Repeat([]string{"9 c1 sebastian"}, 8), checked: slices.Repeat([]string{""}, 8),
			requests: []string{"c1"}, enters: []time.Duration{time.Hour, 3 * time.Hour}},
		"a conflict in the approval's turn": {pushes: []SessionResult{pushed("s1", "c1"), pushed("s2", "c2")},
			second: SyncResult{From: "c1", Main: "main2", Conflict: conflict}, signals: approved(time.Hour, 2*time.Hour),
			steps: []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1", "leave",
				"policy", "repro c2", "review c2", "sync c2", "criteria c2", "approval c2", "leave", "sync c2", "merge", "leave"},
			checks: []string{"c1", "c2"}, merges: []string{"9 c2 sebastian"}, checked: []string{""}, requests: []string{"c1", "c2"},
			enters: []time.Duration{time.Hour, time.Hour, 2 * time.Hour},
			leaves: []string{approvalWaitLeft, conflictVerdict(conflict).reason, approvalWaitLeft, "pull request merged by factory-merge after sebastian's approval"}},
		"a change request behind others": {pushes: []SessionResult{pushed("s1", "c1"), pushed("s2", "c2")},
			ahead: func(call int) int { return map[int]int{2: 1}[call] }, second: SyncResult{From: "c2", To: "c2"},
			signals: func(q *queueHarness) {
				approved(time.Hour, 2*time.Hour)(q)
				q.signalAfter(time.Hour+time.Minute, SignalChangesRequested, TaskSignal{Author: "sebastian", PR: 9, Body: "rename it"})
			},
			steps: []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "leave",
				"policy", "repro c2", "review c2", "sync c2", "criteria c2", "approval c2", "leave", "sync c2", "merge", "leave"},
			checks: []string{"c1", "c2"}, merges: []string{"9 c2 sebastian"}, checked: []string{""}, requests: []string{"c1", "c2"},
			enters: []time.Duration{time.Hour, time.Hour + time.Minute, 2 * time.Hour},
			leaves: []string{approvalWaitLeft, "changes requested", approvalWaitLeft, "pull request merged by factory-merge after sebastian's approval"}},
		"a close behind others": {ahead: func(call int) int { return map[int]int{2: 1}[call] }, second: SyncResult{From: "c1", To: "c1"},
			signals: func(q *queueHarness) {
				approved(time.Hour)(q)
				q.signalAfter(time.Hour+time.Minute, SignalIssueClosed, TaskSignal{Author: "sebastian"})
			},
			final:  "closed",
			steps:  []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "leave"},
			checks: []string{"c1"}, requests: []string{"c1"}, enters: []time.Duration{time.Hour},
			leaves: []string{approvalWaitLeft, ReasonIssueClosed + " without merge"}},
		"a run from before": {before: true, second: SyncResult{From: "c1", To: "m2", Main: "main2", Base: "main1"}, signals: approved(time.Hour),
			steps:  []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "merge", "leave"},
			checks: []string{"c1"}, merges: []string{"9 c1 sebastian"}, checked: []string{""}, requests: []string{"c1"}},
	} {
		t.Run(name, func(t *testing.T) {
			q := newQueueHarness(t, policy.QueueProject, green, tc.setup...)
			if tc.before {
				q.beforeQueueWaits()
			}
			if tc.ahead != nil {
				q.ahead = tc.ahead
			}
			if tc.merge != nil {
				q.merge = tc.merge
			}
			q.sync = func(from string) SyncResult {
				if len(q.syncs) == 2 {
					return tc.second
				}
				return SyncResult{From: from, To: from}
			}
			q.env.OnActivity(ActivityPullRequestMerged, mock.Anything, "t1", mock.Anything).Return(false, nil)
			if tc.pushes == nil {
				tc.pushes = []SessionResult{pushed("s1", "c1")}
			}
			q.onSessions(tc.pushes...)
			tc.signals(q)
			if final := q.run(t); final != cmp.Or(tc.final, "done") {
				t.Fatalf("final = %q (%v), want %q", final, q.finals, cmp.Or(tc.final, "done"))
			}
			if tc.steps != nil && !slices.Equal(q.steps, tc.steps) {
				t.Fatalf("steps = %v, want %v", q.steps, tc.steps)
			}
			if tc.checks != nil && !slices.Equal(q.checks, tc.checks) {
				t.Fatalf("checks on %v, want %v", q.checks, tc.checks)
			}
			if !slices.Equal(q.merges, tc.merges) || !slices.Equal(q.checkedHeads, tc.checked) || !slices.Equal(q.reruns, tc.reruns) {
				t.Fatalf("merges %v, checked heads %v, re-runs %v; want %v, %v, %v", q.merges, q.checkedHeads, q.reruns, tc.merges, tc.checked, tc.reruns)
			}
			var requests []string
			for _, a := range q.approvals {
				requests = append(requests, a.Commit)
			}
			if !slices.Equal(requests, tc.requests) {
				t.Fatalf("approval requests on %v, want %v", requests, tc.requests)
			}
			// the first turn before the request, then the later ones
			if len(q.enters) != len(tc.enters)+1 || q.enters[0] >= time.Hour || !slices.Equal(q.enters[1:], tc.enters) {
				t.Fatalf("EnterQueue ran at %v, want once before the request, then at %v", q.enters, tc.enters)
			}
			if tc.leaves != nil && !slices.Equal(q.leaves, tc.leaves) {
				t.Fatalf("leaves = %q, want %q", q.leaves, tc.leaves)
			}
			if !tc.before && q.leaves[0] != approvalWaitLeft {
				t.Fatalf("the first leave's why = %q, want %q", q.leaves[0], approvalWaitLeft)
			}
			if want := map[bool]int{false: 0, true: 1}[name == "merge retries exhausted"]; q.exhausted != want {
				t.Fatalf("retries exhausted %d times, want %d", q.exhausted, want)
			}
		})
	}
}

// Two cards of one project, mostly on the merge rule auto: A (t1) holds
// the turn, B waits behind it. A stop that asks a human during A's turn, of the
// checks the turn's sync needed, of the criteria gate or of the merge,
// takes A out of the queue once the human is asked, so B gets queue_turn
// and merges hold after it, and wakes A when A waits behind it. On the
// answer the stopped gate runs again out of the queue. Checks stopped in
// the turn take a new turn before the approval; a merge takes the turn
// again first: no Merge of A runs before its EnterQueue answers 0 again,
// and the turn's sync decides the head the merge and its note name, a move
// with a file in common running the checks on it first. An auto merge
// refused after the turn asks a human on the head the turn merged on. A
// stop rung 0 answers at once, or whose answer came while A waited on
// another case, asks no human, and A keeps its turn. A leave that failed
// is tried again at the next wait for a human. A run from before holds its
// turn through the wait, a stopped merge runs again in place, and B merges
// after A.
func TestHumanWaitLeavesTheQueue(t *testing.T) {
	const merged = "pull request merged by factory-merge on the merge rule auto"
	tripped := []string{"policy", "repro c1", "review c1", "enter 0", "sync c1", "criteria c1", "leave", "B turn", "B merged",
		"criteria c1", "enter 0", "sync c1", "merge", "leave"}
	for name, tc := range map[string]struct {
		before    bool
		human     bool          // the merge rule asks a human, not auto
		trip      string        // the activity whose run stops for a human, 20 minutes long
		run       int           // which of its runs stops; 0: the first
		tripAt    time.Duration // when it stops; 0: at 5 min
		rungZero  bool          // rung 0 answers the stop with a re-verify
		failLeave bool          // A's first LeaveQueue fails for good
		setup     func(g *gateHarness)
		script    func(q *queueHarness) // more signals and trips
		answer    time.Duration         // when the human answers
		hold      time.Duration         // how long B holds its turn before it merges
		syncs     map[int]SyncResult
		merge     []MergeResult // nil: merged
		approve   time.Duration // when a human approves; 0: never
		steps     []string
		checks    []string
		merges    []string
		checked   []string
		leaves    []string
		requests  []string // the heads each approval request named
		notes     []string // the auto merge's notes
	}{
		"criteria trip": {trip: ActivityGateCriteria, answer: 2 * time.Hour, hold: 10 * time.Minute, steps: tripped,
			checks: []string{"c1"}, merges: []string{"9 c1 " + AutoApprover}, checked: []string{""}, leaves: []string{humanWaitLeft, merged},
			notes: []string{"9 c1"}},
		"merge trip": {trip: ActivityMerge, answer: time.Hour, hold: 57 * time.Minute,
			steps: []string{"policy", "repro c1", "review c1", "enter 0", "sync c1", "criteria c1", "merge", "leave", "B turn",
				"enter 1", "B merged", "enter 0", "sync c1", "merge", "leave"},
			checks: []string{"c1"}, merges: []string{"9 c1 " + AutoApprover, "9 c1 " + AutoApprover}, checked: []string{"", ""},
			leaves: []string{humanWaitLeft, merged}, notes: []string{"9 c1"}},
		"synced after the answer": {trip: ActivityGateCriteria, answer: 2 * time.Hour, hold: 10 * time.Minute,
			syncs: map[int]SyncResult{2: {From: "c1", To: "c2", Overlap: []string{"a.go"}}}, steps: tripped,
			checks: []string{"c1", "c2"}, merges: []string{"9 c2 " + AutoApprover}, checked: []string{""}, leaves: []string{humanWaitLeft, merged},
			notes: []string{"9 c2"}},
		"cheap turn after the answer": {trip: ActivityGateCriteria, answer: 2 * time.Hour, hold: 10 * time.Minute,
			syncs: map[int]SyncResult{2: {From: "c1", To: "c2"}}, steps: tripped,
			checks: []string{"c1"}, merges: []string{"9 c2 " + AutoApprover}, checked: []string{"c1"}, leaves: []string{humanWaitLeft, merged},
			notes: []string{"9 c2"}},
		// the refused auto merge of c2 asks for an approval of c2, whose
		// wait leaves the turn; the approval takes it again
		"cheap turn, auto merge refused": {trip: ActivityGateCriteria, answer: 2 * time.Hour, hold: 10 * time.Minute,
			syncs: map[int]SyncResult{2: {From: "c1", To: "c2"}}, merge: []MergeResult{{Refusal: "the approvals are not enough"}, {Merged: true}},
			approve: 3 * time.Hour,
			steps: []string{"policy", "repro c1", "review c1", "enter 0", "sync c1", "criteria c1", "leave", "B turn", "B merged",
				"criteria c1", "enter 0", "sync c1", "merge", "approval c2", "leave", "enter 0", "sync c2", "merge", "leave"},
			checks: []string{"c1"}, merges: []string{"9 c2 " + AutoApprover, "9 c2 sebastian"}, checked: []string{"c1", "c1"},
			leaves:   []string{humanWaitLeft, approvalWaitLeft, "pull request merged by factory-merge after sebastian's approval"},
			requests: []string{"c2"}, notes: []string{"9 c2"}},
		// the criteria gate's wait left the turn, so the approval wait
		// leaves nothing
		"criteria trip, a human's approval": {human: true, trip: ActivityGateCriteria, answer: 2 * time.Hour, hold: 10 * time.Minute,
			approve: 3 * time.Hour,
			steps: []string{"policy", "repro c1", "review c1", "enter 0", "sync c1", "criteria c1", "leave", "B turn", "B merged",
				"criteria c1", "approval c1", "enter 0", "sync c1", "merge", "leave"},
			checks: []string{"c1"}, merges: []string{"9 c1 sebastian"}, checked: []string{""},
			leaves: []string{humanWaitLeft, "pull request merged by factory-merge after sebastian's approval"}, requests: []string{"c1"}},
		// the criteria stop's leave fails, so B waits on behind A; the
		// approval wait leaves, and B merges before the approval's turn
		"a failed leave is tried again": {human: true, failLeave: true, trip: ActivityGateCriteria, answer: 2 * time.Hour,
			hold: 10 * time.Minute, approve: 3 * time.Hour,
			steps: []string{"policy", "repro c1", "review c1", "enter 0", "sync c1", "criteria c1", "leave",
				"criteria c1", "approval c1", "leave", "B turn", "B merged", "enter 0", "sync c1", "merge", "leave"},
			checks: []string{"c1"}, merges: []string{"9 c1 sebastian"}, checked: []string{""},
			leaves:   []string{humanWaitLeft, approvalWaitLeft, "pull request merged by factory-merge after sebastian's approval"},
			requests: []string{"c1"}},
		// the merge's stop opens case 702, whose answer came at 30 min
		// while A waited on the criteria stop's case 701: the merge takes
		// it at once and runs again at the turn A holds
		"an answer kept for the merge's stop": {trip: ActivityGateCriteria, answer: 2 * time.Hour, hold: 10 * time.Minute,
			setup: func(g *gateHarness) { g.mergeDelay = 20 * time.Minute },
			script: func(q *queueHarness) {
				q.signalAfter(30*time.Minute, SignalCaseResolved, caseResolved(702, Resolution{Action: ActReverify}, 610))
				q.runTripAfter(2*time.Hour+25*time.Minute, ActivityMerge, 1, 2)
			},
			steps: []string{"policy", "repro c1", "review c1", "enter 0", "sync c1", "criteria c1", "leave", "B turn", "B merged",
				"criteria c1", "enter 0", "sync c1", "merge", "merge", "leave"},
			checks: []string{"c1"}, merges: []string{"9 c1 " + AutoApprover, "9 c1 " + AutoApprover}, checked: []string{"", ""},
			leaves: []string{humanWaitLeft, merged}, notes: []string{"9 c1"}},
		// c1's checks end at 20 min, the turn's sync moves it to m1, and
		// m1's checks stop at 25 min
		"checks trip in the turn": {trip: ActivityWaitChecks, run: 2, tripAt: 25 * time.Minute, answer: 2 * time.Hour, hold: 10 * time.Minute,
			syncs: map[int]SyncResult{1: {From: "c1", To: "m1", Overlap: []string{"a.go"}}},
			steps: []string{"policy", "repro c1", "review c1", "enter 0", "sync c1", "leave", "B turn", "B merged",
				"enter 0", "sync m1", "criteria m1", "merge", "leave"},
			checks: []string{"c1", "m1", "m1"}, merges: []string{"9 m1 " + AutoApprover}, checked: []string{""}, leaves: []string{humanWaitLeft, merged},
			notes: []string{"9 m1"}},
		"rung 0 answers the stop": {trip: ActivityGateCriteria, rungZero: true,
			steps:  []string{"policy", "repro c1", "review c1", "enter 0", "sync c1", "criteria c1", "criteria c1", "merge", "leave", "B turn", "B merged"},
			checks: []string{"c1"}, merges: []string{"9 c1 " + AutoApprover}, checked: []string{""}, leaves: []string{merged}, notes: []string{"9 c1"}},
		"before": {before: true, trip: ActivityGateCriteria, answer: 2 * time.Hour,
			steps:  []string{"policy", "repro c1", "review c1", "enter 0", "sync c1", "criteria c1", "criteria c1", "merge", "leave", "B turn", "B merged"},
			checks: []string{"c1"}, merges: []string{"9 c1 " + AutoApprover}, checked: []string{""}, leaves: []string{merged}, notes: []string{"9 c1"}},
		"merge trip, before": {before: true, trip: ActivityMerge, answer: time.Hour,
			steps:  []string{"policy", "repro c1", "review c1", "enter 0", "sync c1", "criteria c1", "merge", "merge", "leave", "B turn", "B merged"},
			checks: []string{"c1"}, merges: []string{"9 c1 " + AutoApprover, "9 c1 " + AutoApprover}, checked: []string{"", ""},
			leaves: []string{merged}, notes: []string{"9 c1"}},
	} {
		t.Run(name, func(t *testing.T) {
			q := newQueueHarness(t, policy.QueueProject, green, func(g *gateHarness) {
				if !tc.human {
					autoGates(g)
				}
				switch tc.trip {
				case ActivityGateCriteria:
					g.criteriaDelay = 20 * time.Minute
				case ActivityMerge:
					g.mergeDelay = 20 * time.Minute
				case ActivityWaitChecks:
					g.checksDelay = 20 * time.Minute
				}
				if tc.merge != nil {
					g.merge = tc.merge
				}
				if tc.rungZero {
					g.rungZero = func(n int, _ TripInput) *Resolution {
						return &Resolution{Action: ActReverify}
					}
				}
				if tc.setup != nil {
					tc.setup(g)
				}
			})
			if tc.before {
				q.env.OnGetVersion("human-wait-queue", workflow.DefaultVersion, versionHumanWaitQueue).Return(workflow.DefaultVersion)
			}
			// the project's queue, in order: A enters first, B right
			// behind it
			var queue []string
			bTurn := false
			q.ahead = func(int) int {
				if !slices.Contains(queue, "A") {
					queue = append(queue, "A")
				}
				if !slices.Contains(queue, "B") && !bTurn {
					queue = append(queue, "B")
				}
				ahead := slices.Index(queue, "A")
				q.steps = append(q.steps, fmt.Sprintf("enter %d", ahead))
				return ahead
			}
			bMerges := func() {
				queue = slices.DeleteFunc(queue, func(c string) bool { return c == "B" })
				q.steps = append(q.steps, "B merged")
				if len(queue) > 0 {
					q.env.SignalWorkflow(SignalQueueTurn, TaskSignal{})
				}
			}
			failed := false
			q.left = func(string) error {
				if tc.failLeave && !failed {
					failed = true
					return terminalError("the store is down")
				}
				queue = slices.DeleteFunc(queue, func(c string) bool { return c == "A" })
				if bTurn || len(queue) == 0 {
					return nil
				}
				bTurn = true
				q.steps = append(q.steps, "B turn")
				if tc.hold == 0 {
					bMerges()
					return nil
				}
				q.env.RegisterDelayedCallback(func() {
					q.mu.Lock()
					defer q.mu.Unlock()
					bMerges()
				}, tc.hold)
				return nil
			}
			q.sync = func(from string) SyncResult {
				if s, ok := tc.syncs[len(q.syncs)]; ok {
					return s
				}
				return SyncResult{From: from, To: from}
			}
			q.onSessions(pushed("s1", "c1"))
			q.onGateSupervisor(GateDecision{Action: ActionEscalate, Diagnosis: "the gate ran past its bound", Recommendation: "run it again"})
			q.runTripAfter(cmp.Or(tc.tripAt, 5*time.Minute), tc.trip, max(tc.run, 1), 1)
			switch {
			case tc.rungZero:
			case tc.trip == ActivityMerge:
				q.signalAfter(tc.answer, SignalHumanComment, TaskSignal{Author: "sebastian", Body: "restarted", Comment: 700})
			default:
				q.signalAfter(tc.answer, SignalCaseResolved, caseResolved(701, Resolution{Action: ActReverify}, 650))
			}
			if tc.approve != 0 {
				q.signalAfter(tc.approve, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
			}
			if tc.script != nil {
				tc.script(q)
			}
			if final := q.run(t); final != "done" {
				t.Fatalf("final = %q (%v)", final, q.finals)
			}
			if !slices.Equal(q.steps, tc.steps) {
				t.Fatalf("steps = %v, want %v", q.steps, tc.steps)
			}
			if !slices.Equal(q.leaves, tc.leaves) || !slices.Equal(q.checks, tc.checks) {
				t.Fatalf("leaves %q, checks on %v; want %q, %v", q.leaves, q.checks, tc.leaves, tc.checks)
			}
			if !slices.Equal(q.merges, tc.merges) || !slices.Equal(q.checkedHeads, tc.checked) {
				t.Fatalf("merges %v, checked heads %v; want %v, %v", q.merges, q.checkedHeads, tc.merges, tc.checked)
			}
			var requests []string
			for _, a := range q.approvals {
				requests = append(requests, a.Commit)
			}
			if !slices.Equal(requests, tc.requests) || !slices.Equal(q.autoNotes, tc.notes) {
				t.Fatalf("approval requests on %v, auto merge notes %v; want %v, %v", requests, q.autoNotes, tc.requests, tc.notes)
			}
		})
	}
}

// A head the merge queue takes that no gate judged, whoever moved it,
// merges after its checks alone only with the gated change set: the sync
// before the request, the approval's turn, the re-stage's turn, and the
// head a re-run of the checks finds. Any other head leaves the queue and
// goes through every gate before a human is asked or anything merges, and
// the merge names the head the gates judged. a2 is an agent's push that
// the sync or the re-run folds in; m1 is a clean merge of main, and also
// the merge of a main that changed a file of the pull request, whose
// change set differs.
func TestQueueJudgesAHeadThatChangesWhatTheGatesDidNot(t *testing.T) {
	factoryCard := func(g *gateHarness) {
		g.state = RunState{Status: "queued", FactoryPR: true, Source: SourceTemplateUpdate, PR: PullRequest{Number: 9}, Head: "c1"}
	}
	again := []string{"policy", "repro a2", "review a2", "sync a2", "criteria a2", "approval a2", "leave", "sync a2", "merge", "leave", "leave"}
	for name, tc := range map[string]struct {
		setup    []func(*gateHarness)
		sets     map[string]string
		syncs    map[int]SyncResult // SyncWithMain's answer by call, from 1; any other moves nothing
		checks   func(call int, sha string) ChecksResult
		rerun    map[string]string // RerunChecks' answer by head; any other: an empty commit
		merge    []MergeResult
		rerunAt  time.Duration // a re-run press, 0 for none
		steps    []string
		merges   []string
		requests []string
	}{
		"the sync before the request folds in a push": {sets: map[string]string{"c1": "s1", "a2": "s2"},
			syncs:  map[int]SyncResult{1: {From: "c1", To: "a2", Main: "main1", Base: "b0"}},
			steps:  slices.Concat([]string{"policy", "repro c1", "review c1", "sync c1", "leave"}, again),
			merges: []string{"9 a2 sebastian"}, requests: []string{"a2"}},
		"the sync before the request merges a main that changed a file of the pull request": {sets: map[string]string{"c1": "s1", "m1": "s2"},
			syncs: map[int]SyncResult{1: {From: "c1", To: "m1", Main: "main1", Base: "b0", Overlap: []string{"a.go"}}},
			steps: []string{"policy", "repro c1", "review c1", "sync c1", "leave", "policy", "repro m1", "review m1", "sync m1", "criteria m1",
				"approval m1", "leave", "sync m1", "merge", "leave", "leave"},
			merges: []string{"9 m1 sebastian"}, requests: []string{"m1"}},
		"the sync before the request merges main cleanly": {sets: map[string]string{"c1": "s1", "m1": "s1"},
			syncs:  map[int]SyncResult{1: {From: "c1", To: "m1", Main: "main1", Base: "b0"}},
			steps:  []string{"policy", "repro c1", "review c1", "sync c1", "criteria m1", "approval m1", "leave", "sync m1", "merge", "leave"},
			merges: []string{"9 m1 sebastian"}, requests: []string{"m1"}},
		"the approval's turn folds in a push": {sets: map[string]string{"c1": "s1", "a2": "s2"},
			syncs:  map[int]SyncResult{2: {From: "c1", To: "a2", Main: "main1", Base: "b0"}},
			steps:  slices.Concat([]string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1", "leave"}, again),
			merges: []string{"9 a2 sebastian"}, requests: []string{"c1", "a2"}},
		"the approval's turn merges main cleanly": {sets: map[string]string{"c1": "s1", "m1": "s1"},
			syncs:  map[int]SyncResult{2: {From: "c1", To: "m1", Main: "main1", Base: "b0"}},
			steps:  []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1", "merge", "leave"},
			merges: []string{"9 m1 sebastian"}, requests: []string{"c1"}},
		"the re-stage's turn folds in a push": {sets: map[string]string{"c1": "s1", "a2": "s2"},
			syncs: map[int]SyncResult{3: {From: "c1", To: "a2", Main: "main1", Base: "b0"}},
			merge: []MergeResult{{RedHead: true, Refusal: "the checks are red on c1"}, {Merged: true}},
			steps: slices.Concat([]string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1", "merge",
				"withdraw", "sync c1", "leave"}, again),
			merges: []string{"9 c1 sebastian", "9 a2 sebastian"}, requests: []string{"c1", "a2"}},
		"the re-stage's re-run finds a push": {sets: map[string]string{"c1": "s1", "a2": "s2"},
			checks: func(call int, sha string) ChecksResult {
				if sha == "c1" && call > 1 {
					return ChecksResult{State: ChecksFailure, Findings: []string{"TestX failed"}}
				}
				return ChecksResult{State: ChecksSuccess}
			},
			rerun: map[string]string{"c1": "a2"},
			merge: []MergeResult{{RedHead: true, Refusal: "the checks are red on c1"}, {Merged: true}},
			steps: slices.Concat([]string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1", "merge",
				"withdraw", "sync c1", "leave"}, again),
			merges: []string{"9 c1 sebastian", "9 a2 sebastian"}, requests: []string{"c1", "a2"}},
		"a re-run press finds a push": {setup: []func(*gateHarness){factoryCard}, sets: map[string]string{"c1": "s1", "a2": "s2"},
			rerun:   map[string]string{"c1": "a2"},
			merge:   []MergeResult{{Refusal: "the approvals are not enough"}, {Merged: true}},
			rerunAt: 2 * time.Hour,
			// the refused merge waits out of the queue, then the press's head
			// leaves it again
			steps: slices.Concat([]string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1", "merge",
				"leave", "leave"}, again),
			merges: []string{"9 c1 sebastian", "9 a2 sebastian"}, requests: []string{"c1", "a2"}},
	} {
		t.Run(name, func(t *testing.T) {
			calls := map[string]int{}
			checks := func(sha string) ChecksResult {
				calls[sha]++
				if tc.checks != nil {
					return tc.checks(calls[sha], sha)
				}
				return ChecksResult{State: ChecksSuccess}
			}
			q := newQueueHarness(t, policy.QueueProject, checks, tc.setup...)
			q.changeSets(tc.sets)
			q.sync = func(from string) SyncResult {
				if s, ok := tc.syncs[len(q.syncs)]; ok {
					return s
				}
				return SyncResult{From: from, To: from}
			}
			q.rerun = func(sha string) string { return cmp.Or(tc.rerun[sha], sha+"-rerun") }
			if tc.merge != nil {
				q.merge = tc.merge
			}
			q.env.OnActivity(ActivityPullRequestMerged, mock.Anything, "t1", mock.Anything).Return(false, nil)
			q.onSessions(pushed("s1", "c1"))
			for _, at := range []time.Duration{time.Hour, 4 * time.Hour} {
				q.signalAfter(at, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
			}
			if tc.rerunAt > 0 {
				q.signalAfter(tc.rerunAt, SignalRerunChecks, TaskSignal{Author: "anna", PR: 9})
			}
			if final := q.run(t); final != "done" {
				t.Fatalf("final = %q (%v)", final, q.finals)
			}
			if !slices.Equal(q.steps, tc.steps) {
				t.Fatalf("steps = %v\nwant    %v", q.steps, tc.steps)
			}
			var requests []string
			for _, a := range q.approvals {
				requests = append(requests, a.Commit)
			}
			if !slices.Equal(q.merges, tc.merges) || !slices.Equal(requests, tc.requests) {
				t.Fatalf("merges %v, requests %v; want %v, %v", q.merges, requests, tc.merges, tc.requests)
			}
			if regated := slices.Contains(q.steps, "review a2") || slices.Contains(q.steps, "review m1"); regated != slices.Contains(q.leaves, changedHead) {
				t.Fatalf("leaves = %q: a head judged again leaves the queue first, %q", q.leaves, changedHead)
			}
		})
	}
}

// A queued card on the merge rule auto whose merge gate's update from main
// moves the head five times, each with its change set unchanged, merges
// the fifth with no stop: a kept head runs no gate again and is no held
// head. When the moves are pushes that change the change set, each starts
// the gates again and counts, so the card stops for a human at the fourth,
// after maxHeadHolds (3) restarts and reviews of c1, a1, a2 and a3.
func TestQueueCountsOnlyTheRestartsOfTheGates(t *testing.T) {
	moved := MergeResult{MovedHead: true, Refusal: "a head that moved after its gates"}
	for name, tc := range map[string]struct {
		heads   []string
		sets    func(head string) string
		merges  []string
		reviews []string
		stop    string
	}{
		"clean syncs from main": {heads: []string{"m1", "m2", "m3", "m4", "m5"},
			sets: func(string) string { return "the pull request's change set" },
			merges: []string{"9 c1 " + AutoApprover, "9 m1 " + AutoApprover, "9 m2 " + AutoApprover, "9 m3 " + AutoApprover,
				"9 m4 " + AutoApprover, "9 m5 " + AutoApprover},
			reviews: []string{"review c1"}},
		"pushes that change the change set": {heads: []string{"a1", "a2", "a3", "a4"},
			sets:    func(head string) string { return "the change set of " + head },
			merges:  []string{"9 c1 " + AutoApprover, "9 a1 " + AutoApprover, "9 a2 " + AutoApprover, "9 a3 " + AutoApprover},
			reviews: []string{"review c1", "review a1", "review a2", "review a3"},
			stop: "the pull request's head moved past its gates 3 times (a1, a2, a3): by a push to the branch, or by the merge queue's merge of a main " +
				"that changed the pull request's files. Answer to judge a4, or close the card."},
	} {
		t.Run(name, func(t *testing.T) {
			q := newQueueHarness(t, policy.QueueProject, green, autoGates)
			q.state.Source = SourcePlan
			q.criteria = []CriteriaResult{{Stand: &CriteriaStand{IDs: []string{"size_bound"}}}}
			q.repro = []ReproResult{{}}
			q.changeSet = func(head string) (string, error) { return tc.sets(head), nil }
			q.branchHeads = tc.heads
			q.merge = []MergeResult{moved, moved, moved, moved, moved, {Merged: true}}
			q.env.OnActivity(ActivityPullRequestMerged, mock.Anything, "t1", mock.Anything).Return(false, nil)
			q.onSessions(pushed("s1", "c1"))
			q.signalAfter(10*time.Hour, SignalPRClosed, TaskSignal{Author: "sebastian", PR: 9})
			q.run(t)
			var reviews []string
			for _, s := range q.steps {
				if strings.HasPrefix(s, "review ") {
					reviews = append(reviews, s)
				}
			}
			if !slices.Equal(q.merges, tc.merges) || !slices.Equal(reviews, tc.reviews) {
				t.Fatalf("merges %q, reviews %v; want %q, %v", q.merges, reviews, tc.merges, tc.reviews)
			}
			if stops := slices.DeleteFunc(slices.Clone(q.escalated), func(e string) bool { return !strings.HasPrefix(e, heldStop) }); tc.stop == "" && len(stops) != 0 ||
				tc.stop != "" && !slices.Equal(stops, []string{tc.stop}) {
				t.Fatalf("stops %q, want %q", stops, tc.stop)
			}
			if tc.stop == "" && (len(q.finals) == 0 || q.finals[len(q.finals)-1][0] != "done") {
				t.Fatalf("finals %v, want done", q.finals)
			}
		})
	}
}

// The queue's sync only re-runs the checks on the head it made; the
// approval stage reads that new head itself before its request,
// so the request a human sees names a head whose
// combined status was green at its creation. A pending read is not red:
// the approval waits the conclusion out and
// asks on the green one, without a pass through the agent.
func TestQueueSyncedHeadIsReadBeforeTheRequest(t *testing.T) {
	q := newQueueHarness(t, policy.QueueProject, green)
	q.beforeQueueWaits()
	q.sync = func(from string) SyncResult {
		if from == "c1" {
			return SyncResult{From: from, To: "m1", Main: "main1", Overlap: []string{"a.go"}}
		}
		return SyncResult{From: from, To: from}
	}
	q.headAnswers = func(sha string) ChecksResult {
		if sha == "m1" {
			return ChecksResult{State: ChecksPending, Findings: []string{`check "test" is still pending on m1 (running)`}}
		}
		return ChecksResult{State: ChecksSuccess}
	}
	q.onSessions(pushed("s1", "c1"))
	q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
	if final := q.run(t); final != "done" {
		t.Fatalf("final = %q", final)
	}
	if !slices.Equal(q.headChecks, []string{"m1"}) {
		t.Fatalf("the approval read %v, want the synced head m1", q.headChecks)
	}
	if !slices.Equal(q.checks, []string{"c1", "m1", "m1"}) {
		t.Fatalf("checks ran on %v, want c1, the sync's m1 and the approval's wait of it", q.checks)
	}
	if len(q.approvals) != 1 || q.approvals[0].Commit != "m1" || q.approvals[0].RedChecks || !q.approvals[0].Gates.ChecksPassed {
		t.Fatalf("approvals = %+v, want one request on m1, green, no red checks", q.approvals)
	}
	if want := []string{"policy", "repro c1", "review c1", "sync c1", "criteria m1", "approval m1", "merge", "leave"}; !slices.Equal(q.steps, want) {
		t.Fatalf("steps = %v, want %v", q.steps, want)
	}
	if !slices.Equal(q.merges, []string{"9 m1 sebastian"}) {
		t.Fatalf("merges = %v", q.merges)
	}
}

// A main that conflicts with the head (409 on the update) is backlog 70's
// conflict: the agent gets the "merge main" finding and the task leaves
// the queue.
func TestSyncConflictGoesToAgent(t *testing.T) {
	q := newQueueHarness(t, policy.QueueProject, green)
	q.beforeQueueWaits()
	q.sync = func(from string) SyncResult {
		if from == "c1" {
			return SyncResult{From: from, Main: "main1", Conflict: "the branch conflicts with its base: status 409"}
		}
		return SyncResult{From: from, To: from}
	}
	q.onSessions(pushed("s1", "c1"), pushed("s2", "c2"))
	q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
	if final := q.run(t); final != "done" {
		t.Fatalf("final = %q", final)
	}
	want := conflictVerdict("the branch conflicts with its base: status 409")
	if len(q.sessions) != 2 || !slices.Equal(q.sessions[1].Findings, want.findings) {
		t.Fatalf("second session's findings = %q, want %q", q.sessions[1].Findings, want.findings)
	}
	if len(q.leaves) != 2 || q.leaves[0] != want.reason {
		t.Fatalf("leaves = %q, want the first %q", q.leaves, want.reason)
	}
	if !slices.Equal(q.checks, []string{"c1", "c2"}) || !slices.Equal(q.merges, []string{"9 c2 sebastian"}) {
		t.Fatalf("checks %v, merges %v", q.checks, q.merges)
	}
}

// checksOnRead answers WaitChecks by head and read: answers[sha]'s nth on
// the head's nth read, the last repeating; a head it does not name is
// green.
func checksOnRead(answers map[string][]ChecksResult) func(string) ChecksResult {
	reads := map[string]int{}
	return func(sha string) ChecksResult {
		a, ok := answers[sha]
		if !ok {
			return ChecksResult{State: ChecksSuccess}
		}
		reads[sha]++
		return a[min(reads[sha], len(a))-1]
	}
}

// redTest is the test check red on sha, its log's tail named.
func redTest(sha string) ChecksResult {
	return ChecksResult{State: ChecksFailure, Findings: []string{
		`check "pr / check": failure — 1 test failed (https://git.example/sf/r/actions/runs/96)` + "\n--- FAIL: TestRace on " + sha}}
}

var redAtMerge = MergeResult{Refusal: "the checks are red on c1: the merge waits for a green head", RedHead: true}

// A queue head red at its merge takes its turn again (roadmap 202), its
// approval request withdrawn first: a transient failure runs its checks
// once more on an empty commit and the rule auto merges the green re-run
// without a card; a red main pauses the queue (one ahead), and the turn
// after it merges main's fix in, whose green head goes to a new card. No
// session runs.
func TestQueueRedHeadIsReStaged(t *testing.T) {
	t.Run("a transient failure", func(t *testing.T) {
		q := newQueueHarness(t, policy.QueueProject, checksOnRead(map[string][]ChecksResult{
			"c1": {{State: ChecksSuccess}, redTest("c1")}}), autoGates)
		q.merge = []MergeResult{redAtMerge, {Merged: true}}
		q.onSessions(pushed("s1", "c1"))
		q.signalAfter(10*time.Hour, SignalPRClosed, TaskSignal{Author: "sebastian", PR: 9})
		if final := q.run(t); final != "done" {
			t.Fatalf("final = %q (%v)", final, q.finals)
		}
		if !slices.Equal(q.reruns, []string{"c1"}) || !slices.Equal(q.checks, []string{"c1", "c1", "c1-rerun"}) {
			t.Fatalf("reruns %v, checks on %v; want c1 run again once, its own red read first", q.reruns, q.checks)
		}
		if want := []string{"9 c1 " + AutoApprover, "9 c1-rerun " + AutoApprover}; !slices.Equal(q.merges, want) {
			t.Fatalf("merges = %v, want %v", q.merges, want)
		}
		if want := []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "merge", "withdraw", "sync c1", "criteria c1-rerun", "merge", "leave"}; !slices.Equal(q.steps, want) {
			t.Fatalf("steps = %v, want %v", q.steps, want)
		}
		if len(q.approvals) != 0 || len(q.sessions) != 1 || !slices.Equal(q.checkedHeads, []string{"", ""}) {
			t.Fatalf("approvals %+v, %d sessions, checked heads %v; want no card, no session, each head's own checks", q.approvals, len(q.sessions), q.checkedHeads)
		}
	})

	// the approval waits out of the queue: its turn merges main in, which
	// shares no file with the pull request, and the merge of the synced
	// head reads red; the re-stage starts from that head, on which main has
	// not moved since, and the green head asks again
	t.Run("a fixed main, the approval out of the queue", func(t *testing.T) {
		q := newQueueHarness(t, policy.QueueProject, green)
		q.ahead = func(call int) int { return map[int]int{2: 1}[call] }
		q.sync = func(from string) SyncResult {
			if len(q.syncs) == 1 {
				return SyncResult{From: from, To: from, Main: "main1"}
			}
			return SyncResult{From: from, To: "m1", Main: "main2", Base: "main1"}
		}
		q.merge = []MergeResult{redAtMerge, {Merged: true}}
		q.onSessions(pushed("s1", "c1"))
		q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		q.signalAfter(2*time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		if final := q.run(t); final != "done" {
			t.Fatalf("final = %q (%v)", final, q.finals)
		}
		if want := []time.Duration{0, time.Hour, time.Hour + queueRecheck, time.Hour + queueRecheck, 2 * time.Hour}; !slices.Equal(q.enters, want) {
			t.Fatalf("EnterQueue ran at %v, want %v", q.enters, want)
		}
		if want := []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1", "merge",
			"withdraw", "sync m1", "criteria m1", "approval m1", "leave", "sync m1", "merge", "leave"}; !slices.Equal(q.steps, want) {
			t.Fatalf("steps = %v, want %v", q.steps, want)
		}
		if len(q.reruns) != 0 || !slices.Equal(q.checks, []string{"c1", "m1"}) || !slices.Equal(q.headChecks, []string{"c1", "m1"}) {
			t.Fatalf("reruns %v, checks on %v, head reads %v; want the synced head's own checks, no re-run", q.reruns, q.checks, q.headChecks)
		}
		if !slices.Equal(q.merges, []string{"9 m1 sebastian", "9 m1 sebastian"}) || !slices.Equal(q.checkedHeads, []string{"c1", ""}) || len(q.sessions) != 1 {
			t.Fatalf("merges %v on checked heads %v, %d sessions", q.merges, q.checkedHeads, len(q.sessions))
		}
	})

	// main moves under each approval without a file in common: each turn
	// merges the synced head on the approval and its checked head's green,
	// each red merge re-stages from the head it merged, and the head whose
	// own checks ran green holds for the next synced one
	t.Run("main moves under each approval", func(t *testing.T) {
		q := newQueueHarness(t, policy.QueueProject, green)
		q.sync = func(from string) SyncResult {
			to := map[int]string{1: from, 2: "m1", 3: "m1", 4: "m2"}[len(q.syncs)]
			if to == "" {
				to = "m2"
			}
			if to == from {
				return SyncResult{From: from, To: to}
			}
			return SyncResult{From: from, To: to, Main: "main-" + to, Base: "main-" + from}
		}
		q.merge = []MergeResult{redAtMerge, redAtMerge, {Merged: true}}
		q.onSessions(pushed("s1", "c1"))
		for _, at := range []time.Duration{time.Hour, 2 * time.Hour, 3 * time.Hour} {
			q.signalAfter(at, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		}
		if final := q.run(t); final != "done" {
			t.Fatalf("final = %q (%v)", final, q.finals)
		}
		if want := []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1", "merge",
			"withdraw", "sync m1", "criteria m1", "approval m1", "leave", "sync m1", "merge",
			"withdraw", "sync m2", "criteria m2", "approval m2", "leave", "sync m2", "merge", "leave"}; !slices.Equal(q.steps, want) {
			t.Fatalf("steps = %v, want %v", q.steps, want)
		}
		if want := []string{"9 m1 sebastian", "9 m2 sebastian", "9 m2 sebastian"}; !slices.Equal(q.merges, want) || !slices.Equal(q.checkedHeads, []string{"c1", "m1", ""}) {
			t.Fatalf("merges %v on checked heads %v; want %v on c1, m1 and m2's own", q.merges, q.checkedHeads, want)
		}
		if want := []string{"c1", "m1", "m2"}; len(q.reruns) != 0 || !slices.Equal(q.checks, want) || !slices.Equal(q.headChecks, want) {
			t.Fatalf("reruns %v, checks on %v, head reads %v; want %v, no re-run", q.reruns, q.checks, q.headChecks, want)
		}
		if want := []time.Duration{0, time.Hour, time.Hour, 2 * time.Hour, 2 * time.Hour, 3 * time.Hour}; !slices.Equal(q.enters, want) {
			t.Fatalf("EnterQueue ran at %v, want %v", q.enters, want)
		}
	})

	t.Run("a fixed main", func(t *testing.T) {
		q := newQueueHarness(t, policy.QueueProject, green)
		q.beforeQueueWaits()
		q.ahead = func(call int) int { return map[int]int{2: 1}[call] }
		q.sync = func(from string) SyncResult {
			if len(q.syncs) == 1 {
				return SyncResult{From: from, To: from, Main: "main1"}
			}
			return SyncResult{From: from, To: "m1", Main: "main2", Base: "main1"}
		}
		q.merge = []MergeResult{redAtMerge, {Merged: true}}
		q.onSessions(pushed("s1", "c1"))
		q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		q.signalAfter(2*time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		if final := q.run(t); final != "done" {
			t.Fatalf("final = %q (%v)", final, q.finals)
		}
		if len(q.enters) != 3 || q.enters[2]-q.enters[1] != queueRecheck {
			t.Fatalf("EnterQueue ran at %v, want the paused turn asked again after %s", q.enters, queueRecheck)
		}
		if len(q.reruns) != 0 || !slices.Equal(q.checks, []string{"c1", "m1"}) {
			t.Fatalf("reruns %v, checks on %v; want main's merge checked, no re-run", q.reruns, q.checks)
		}
		if want := []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "merge", "withdraw", "sync c1", "criteria m1", "approval m1", "merge", "leave"}; !slices.Equal(q.steps, want) {
			t.Fatalf("steps = %v, want %v", q.steps, want)
		}
		if !slices.Equal(q.merges, []string{"9 c1 sebastian", "9 m1 sebastian"}) || !slices.Equal(q.approvals[1].WhyHuman, q.approvals[0].WhyHuman) || len(q.sessions) != 1 {
			t.Fatalf("merges %v, cards %+v, %d sessions", q.merges, q.approvals, len(q.sessions))
		}
	})
}

// A head still red after its third re-run leaves the queue, so the cards
// behind it merge, and waits outside it for a human: the escalation names
// the check with its log's tail, and no session runs. A reply puts it
// back at the queue's end as a new entry (one ahead now), where its own
// checks, green by then, go to a new card; a change request instead
// sends the agent, whose fix enters the queue anew.
func TestQueueRedHeadLeavesTheQueueAfterThreeReruns(t *testing.T) {
	const tail = `check "pr / check": failure — 1 test failed (https://git.example/sf/r/actions/runs/96)` + "\n--- FAIL: TestRace on c1-rerun-rerun-rerun"
	const left = "the checks are still red after the merge queue's turns: main moved on 0 of 4 turns, and the red checks ran again on 3, so the pull request left the queue until a human answers"
	const asked = left + "\n\n" + tail
	harness := func(t *testing.T, last []ChecksResult) *queueHarness {
		q := newQueueHarness(t, policy.QueueProject, checksOnRead(map[string][]ChecksResult{
			"c1":                   {{State: ChecksSuccess}, redTest("c1")},
			"c1-rerun":             {redTest("c1-rerun")},
			"c1-rerun-rerun":       {redTest("c1-rerun-rerun")},
			"c1-rerun-rerun-rerun": last,
		}))
		q.beforeQueueWaits()
		q.merge = []MergeResult{redAtMerge, {Merged: true}}
		q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		return q
	}
	reran := func(t *testing.T, q *queueHarness) {
		t.Helper()
		if want := []string{"c1", "c1-rerun", "c1-rerun-rerun"}; !slices.Equal(q.reruns, want) {
			t.Fatalf("reruns = %v, want %v", q.reruns, want)
		}
		if !slices.Equal(q.escalated, []string{asked}) || q.leaves[0] != left {
			t.Fatalf("escalated %q, leaves %q; want the red check's tail asked outside the queue", q.escalated, q.leaves)
		}
		if in := q.trips[0]; in.Kind != CaseGateStop || !reflect.DeepEqual(in.Extra, map[string]any{"left_queue": true}) {
			t.Fatalf("the trip names %s %v, want a gate stop that left the queue", in.Kind, in.Extra)
		}
	}

	t.Run("an answer", func(t *testing.T) {
		q := harness(t, []ChecksResult{redTest("c1-rerun-rerun-rerun"), redTest("c1-rerun-rerun-rerun"), {State: ChecksSuccess}})
		q.ahead = func(call int) int { return map[int]int{6: 1}[call] }
		q.onSessions(pushed("s1", "c1"))
		q.signalAfter(3*time.Hour, SignalHumanComment, TaskSignal{Author: "sebastian", Body: "the runner is back", Comment: 700})
		q.signalAfter(5*time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		if final := q.run(t); final != "done" {
			t.Fatalf("final = %q (%v)", final, q.finals)
		}
		reran(t, q)
		// the answer resumes the card once its burst is over (answerQuiet)
		if len(q.enters) != 7 || q.enters[5] != 3*time.Hour+answerQuiet || q.enters[6] != 3*time.Hour+answerQuiet+queueRecheck {
			t.Fatalf("EnterQueue ran at %v, want the answer's re-entry at 3h plus its quiet window, behind one entry", q.enters)
		}
		if !slices.Contains(q.states, "in-review") || len(q.sessions) != 1 {
			t.Fatalf("states %v, %d sessions; want in review after the answer, no session", q.states, len(q.sessions))
		}
		if len(q.approvals) != 2 || q.approvals[1].Commit != "c1-rerun-rerun-rerun" || !slices.Equal(q.merges, []string{"9 c1 sebastian", "9 c1-rerun-rerun-rerun sebastian"}) {
			t.Fatalf("approvals %+v, merges %v", q.approvals, q.merges)
		}
	})

	t.Run("a change request", func(t *testing.T) {
		q := harness(t, []ChecksResult{redTest("c1-rerun-rerun-rerun")})
		q.onSessions(pushed("s1", "c1"), pushed("s2", "c2"))
		q.signalAfter(3*time.Hour, SignalChangesRequested, TaskSignal{Author: "sebastian", PR: 9, Body: "TestRace is real: fix it"})
		q.signalAfter(5*time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		if final := q.run(t); final != "done" {
			t.Fatalf("final = %q (%v)", final, q.finals)
		}
		reran(t, q)
		if len(q.sessions) != 2 || !slices.Equal(q.sessions[1].Findings, []string{"reviewer sebastian requested changes: TestRace is real: fix it"}) {
			t.Fatalf("%d sessions, second's findings %v", len(q.sessions), q.sessions)
		}
		if len(q.enters) != 6 || q.enters[5] != 3*time.Hour || !slices.Equal(q.merges, []string{"9 c1 sebastian", "9 c2 sebastian"}) {
			t.Fatalf("EnterQueue ran at %v, merges %v; want c2 entering anew after the change request", q.enters, q.merges)
		}
	})
}

// A head whose checks read green on every turn while its merge reads red
// takes the same path as a red one: within the bound each turn merges
// again, a re-run on its unmoved main, and after the third the head leaves
// the queue on the escalation, which names the merge's refusal; it does
// not hold the turn.
func TestQueueRedMergeOnGreenChecksLeavesTheQueue(t *testing.T) {
	q := newQueueHarness(t, policy.QueueProject, green, autoGates)
	q.merge = []MergeResult{redAtMerge}
	q.env.OnActivity(ActivityPullRequestMerged, mock.Anything, "t1", mock.Anything).Return(false, nil)
	q.onSessions(pushed("s1", "c1"))
	q.signalAfter(10*time.Hour, SignalPRClosed, TaskSignal{Author: "sebastian", PR: 9})
	if final := q.run(t); final != "failed" {
		t.Fatalf("final = %q (%v)", final, q.finals)
	}
	if want := slices.Repeat([]string{"9 c1 " + AutoApprover}, 4); !slices.Equal(q.merges, want) || len(q.reruns) != 0 {
		t.Fatalf("merges %v, reruns %v; want the first merge and one per turn, no re-run of green checks", q.merges, q.reruns)
	}
	const left = "the checks are still red after the merge queue's turns: main moved on 0 of 4 turns, and the red checks ran again on 3, so the pull request left the queue until a human answers"
	want := left + "\n\n" + "the checks are red on c1: the merge waits for a green head"
	if !slices.Equal(q.escalated, []string{want}) || !slices.Equal(q.leaves, []string{left, "pull request closed without merge"}) {
		t.Fatalf("escalated %q, leaves %q; want the refusal asked outside the queue", q.escalated, q.leaves)
	}
	if len(q.approvals) != 0 || len(q.sessions) != 1 {
		t.Fatalf("approvals %+v, %d sessions; want no card holding the turn, no session", q.approvals, len(q.sessions))
	}
}

// Roadmap 202: a head red at its merge whose sync moves it on every turn,
// main moving each time, its checks red on each new head, counts every
// turn: after maxTurns it leaves the queue on the escalation, whose first
// line says main moved on all six turns and the checks never ran again,
// and the last head's red check follows. Main moves on eight turns here.
func TestQueueHeadLeavesTheQueueWhileMainKeepsMoving(t *testing.T) {
	red := func(sha string) string { return queuePrefix + redTest(sha).Findings[0] }
	for _, tc := range []struct {
		name   string
		syncs  []string
		checks []string
		left   string // the escalation's first line
		last   string // the head whose red check it names
	}{
		{"current", []string{"c1", "c1", "m1", "m2", "m3", "m4", "m5"},
			[]string{"c1", "m1", "m2", "m3", "m4", "m5", "m6"},
			leftQueue + ": main moved on 6 of 6 turns, and the red checks ran again on 0, so the pull request left the queue until a human answers", "m6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := newQueueHarness(t, policy.QueueProject, func(sha string) ChecksResult {
				if sha == "c1" {
					return ChecksResult{State: ChecksSuccess}
				}
				return redTest(sha)
			}, autoGates)
			// the first sync is the turn before the red merge
			q.sync = func(from string) SyncResult {
				if n := len(q.syncs); n > 1 && n <= 9 {
					return SyncResult{From: from, To: fmt.Sprintf("m%d", n-1)}
				}
				return SyncResult{From: from, To: from}
			}
			q.merge = []MergeResult{redAtMerge}
			q.env.OnActivity(ActivityPullRequestMerged, mock.Anything, "t1", mock.Anything).Return(false, nil)
			q.onSessions(pushed("s1", "c1"))
			q.signalAfter(10*time.Hour, SignalPRClosed, TaskSignal{Author: "sebastian", PR: 9})
			if final := q.run(t); final != "failed" {
				t.Fatalf("final = %q (%v)", final, q.finals)
			}
			if !slices.Equal(q.syncs, tc.syncs) || !slices.Equal(q.checks, tc.checks) {
				t.Fatalf("syncs from %v, checks on %v; want syncs from %v, checks on %v", q.syncs, q.checks, tc.syncs, tc.checks)
			}
			if want := tc.left + "\n\n" + red(tc.last); !slices.Equal(q.escalated, []string{want}) || !slices.Equal(q.leaves, []string{tc.left, "pull request closed without merge"}) {
				t.Fatalf("escalated %q, leaves %q; want %q asked outside the queue", q.escalated, q.leaves, want)
			}
			if !slices.Equal(q.merges, []string{"9 c1 " + AutoApprover}) || len(q.reruns) != 0 || len(q.sessions) != 1 {
				t.Fatalf("merges %v, reruns %v, %d sessions; want the one red merge, no re-run, no session", q.merges, q.reruns, len(q.sessions))
			}
		})
	}
}

// A head red at its merge gets its three re-runs whatever main did: main
// moves on turns 1 to 3, each new head red, then holds still, and turns 4
// to 6 run the red checks again, still red; the head leaves at the top of
// the seventh, its escalation counting both.
func TestQueueRedHeadGetsItsRerunsWhileMainMoves(t *testing.T) {
	left := func(turns, reruns int) string {
		return fmt.Sprintf("%s: main moved on 3 of %d turns, and the red checks ran again on %d, so the pull request left the queue until a human answers", leftQueue, turns, reruns)
	}
	for _, tc := range []struct {
		name      string
		syncs     []string
		checks    []string
		reruns    []string
		escalated string
	}{
		{"current", []string{"c1", "c1", "m1", "m2", "m3", "m3-rerun", "m3-rerun-rerun"},
			[]string{"c1", "m1", "m2", "m3", "m3", "m3-rerun", "m3-rerun", "m3-rerun-rerun", "m3-rerun-rerun", "m3-rerun-rerun-rerun"},
			[]string{"m3", "m3-rerun", "m3-rerun-rerun"}, left(6, 3) + "\n\n" + redTest("m3-rerun-rerun-rerun").Findings[0]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := newQueueHarness(t, policy.QueueProject, func(sha string) ChecksResult {
				if sha == "c1" {
					return ChecksResult{State: ChecksSuccess}
				}
				return redTest(sha)
			}, autoGates)
			// the first sync is the turn before the red merge
			q.sync = func(from string) SyncResult {
				if n := len(q.syncs); n > 1 && n <= 4 {
					return SyncResult{From: from, To: fmt.Sprintf("m%d", n-1)}
				}
				return SyncResult{From: from, To: from}
			}
			q.merge = []MergeResult{redAtMerge}
			q.env.OnActivity(ActivityPullRequestMerged, mock.Anything, "t1", mock.Anything).Return(false, nil)
			q.onSessions(pushed("s1", "c1"))
			q.signalAfter(10*time.Hour, SignalPRClosed, TaskSignal{Author: "sebastian", PR: 9})
			if final := q.run(t); final != "failed" {
				t.Fatalf("final = %q (%v)", final, q.finals)
			}
			if !slices.Equal(q.syncs, tc.syncs) || !slices.Equal(q.checks, tc.checks) || !slices.Equal(q.reruns, tc.reruns) {
				t.Fatalf("syncs from %v, checks on %v, re-runs of %v; want %v, %v, %v", q.syncs, q.checks, q.reruns, tc.syncs, tc.checks, tc.reruns)
			}
			if !slices.Equal(q.escalated, []string{tc.escalated}) || len(q.leaves) == 0 || q.leaves[0] != EscalationQuestion(tc.escalated) {
				t.Fatalf("escalated %q, leaves %q; want %q asked outside the queue", q.escalated, q.leaves, tc.escalated)
			}
			if !slices.Equal(q.merges, []string{"9 c1 " + AutoApprover}) || len(q.sessions) != 1 {
				t.Fatalf("merges %v, %d sessions; want the one red merge, no session", q.merges, len(q.sessions))
			}
		})
	}
}

// The escalation of a head that left the queue says what a reply does,
// and the red check's job, which the fence renders as text, follows it as
// a link on the public Forgejo host; a foreign link in the log's tail
// stays defanged and unlisted.
func TestQueueLeftEscalationLinksTheJob(t *testing.T) {
	task := Task{ID: "t1", Kind: "agent", Status: "waiting-human", Objective: "Links", Repository: "sf/r", SHA: "abc123", IssueNumber: 5, PRNumber: 9, Track: "direct"}
	runner, hub, _ := newTestRunner(t, task, newFakeKube(), &fakeObjectStore{})
	runner.forgejo.PublicURL = "https://git.example"
	red := checksResult(CombinedStatus{State: "failure", Statuses: []CommitStatus{
		{Context: "pr / check", State: "failure", Description: "1 test failed", TargetURL: "/sf/r/actions/runs/96/jobs/0"}}},
		runner.forgejo.PublicURL, func(string) (string, error) { return "--- FAIL: TestRace, see https://evil.test/x", nil })
	if _, err := runner.PgFaceStop(context.Background(), "t1", Stop{Reason: leftQueue + "\n\n" + red.Findings[0], Kind: CaseGateStop, Facts: map[string]any{"left_queue": true}}, nil); err != nil {
		t.Fatal(err)
	}
	if len(hub.comments) != 1 {
		t.Fatalf("comments %q", hub.comments)
	}
	_, after, ok := strings.Cut(hub.comments[0], "hxxps://evil[.]test/x\n```")
	want := "\n\nLinks:\n- https://git.example/sf/r/actions/runs/96/jobs/0\n\n" +
		"Reply on this issue to put the pull request back at the end of the merge queue, request changes on it to send the task back to the agent, or close the issue to end the task."
	if !ok || after != want {
		t.Fatalf("comment %q, want the fence followed by %q", hub.comments[0], want)
	}
}

// A check red at the merge that passes on its re-run, the same tree, is
// flaky: a checks_flaky step names it, no session hears of it, and the
// new card says no more than the first.
func TestQueueFlakyCheckIsAStepNotAFinding(t *testing.T) {
	q := newQueueHarness(t, policy.QueueProject, checksOnRead(map[string][]ChecksResult{
		"c1": {{State: ChecksSuccess}, redTest("c1")}}))
	q.merge = []MergeResult{redAtMerge, {Merged: true}}
	q.onSessions(pushed("s1", "c1"))
	q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
	q.signalAfter(2*time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
	if final := q.run(t); final != "done" {
		t.Fatalf("final = %q (%v)", final, q.finals)
	}
	var flaky []map[string]any
	for _, r := range q.recorded {
		switch r.step {
		case "checks_flaky":
			flaky = append(flaky, r.detail)
		case "stage_findings":
			t.Fatalf("findings recorded: %v", r.detail)
		}
	}
	want := map[string]any{"commit": "c1", "head": "c1-rerun",
		"checks": []string{`check "pr / check": failure — 1 test failed (https://git.example/sf/r/actions/runs/96)`}}
	if len(flaky) != 1 || fmt.Sprint(flaky[0]) != fmt.Sprint(want) {
		t.Fatalf("checks_flaky steps = %v, want %v", flaky, want)
	}
	if len(q.sessions) != 1 || len(q.approvals) != 2 || q.approvals[1].Commit != "c1-rerun" || !slices.Equal(q.approvals[1].WhyHuman, q.approvals[0].WhyHuman) {
		t.Fatalf("%d sessions, approvals %+v; want no session and c1-rerun's card as c1's", len(q.sessions), q.approvals)
	}
	if !slices.Equal(q.merges, []string{"9 c1 sebastian", "9 c1-rerun sebastian"}) {
		t.Fatalf("merges = %v", q.merges)
	}
}

// The re-stage withdraws the request the red merge left open: the
// console's approve then finds none pending and says so, instead of an
// approval the workflow would drop.
func TestWithdrawApprovalClosesTheRequest(t *testing.T) {
	r, store, _ := newGateRunner(t, gateTask, &gateForgejo{})
	ctx := context.Background()
	store.OpenApproval(ctx, ApprovalRequest{Kind: ApprovalMerge, TaskID: "t1", PRNumber: 9})
	if _, err := execActivity(t, r, ActivityWithdrawApproval, "t1"); err != nil {
		t.Fatal(err)
	}
	a := store.approvals[0]
	if a.Status != "denied" || a.DecidedBy != FactoryDecider || a.DecisionNote != "withdrawn: the checks were red at the merge; the merge queue runs them again, and a green head gets a new request" {
		t.Fatalf("approval = %+v, want withdrawn by factoryd", a)
	}
	wf := &fakeWorkflows{}
	if err := ApproveMerge(ctx, store, testPolicyAt, wf, "t1", 9, "sebastian"); err == nil || len(wf.signals) != 0 {
		t.Fatalf("ApproveMerge = %v, signals %q; want the request not open, no signal", err, wf.signals)
	}
}

// After a cheap turn the approval stage reads the green of the head the
// checks ran on, not the synced head whose checks have only started: the
// synced head merges on that green, and no session hears of its pending
// checks.
func TestCheapTurnReadsTheCheckedHead(t *testing.T) {
	q := newQueueHarness(t, policy.QueueProject, green)
	q.sync = func(from string) SyncResult {
		if from == "c1" {
			return SyncResult{From: from, To: "m1", Main: "main1", Base: "b0"}
		}
		return SyncResult{From: from, To: from}
	}
	reads := 0
	q.headAnswers = func(sha string) ChecksResult {
		if sha == "m1" {
			if reads++; reads == 1 {
				return ChecksResult{State: ChecksFailure, Findings: []string{`check "test" is still pending on m1 (running)`}}
			}
		}
		return ChecksResult{State: ChecksSuccess}
	}
	q.onSessions(pushed("s1", "c1"), pushed("s2", "c2"))
	q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
	if final := q.run(t); final != "done" {
		t.Fatalf("final = %q", final)
	}
	if !slices.Equal(q.headChecks, []string{"c1"}) || len(q.sessions) != 1 {
		t.Fatalf("the approval read %v, %d sessions; want c1's green read, no session", q.headChecks, len(q.sessions))
	}
	if !slices.Equal(q.merges, []string{"9 m1 sebastian"}) || !slices.Equal(q.checkedHeads, []string{"c1"}) {
		t.Fatalf("merges %v on checked heads %v; want m1 merged on c1's green", q.merges, q.checkedHeads)
	}
}

// A pass ends with no checked head: after a cheap turn's card went back
// to the agent, the next pass reads and merges on its own head's checks.
func TestCheckedHeadEndsWithItsPass(t *testing.T) {
	q := newQueueHarness(t, policy.QueueProject, green)
	q.sync = func(from string) SyncResult {
		if from == "c1" {
			return SyncResult{From: from, To: "m1", Main: "main1", Base: "b0"}
		}
		return SyncResult{From: from, To: from}
	}
	q.onSessions(pushed("s1", "c1"), pushed("s2", "c2"))
	q.signalAfter(time.Hour, SignalChangesRequested, TaskSignal{Author: "sebastian", PR: 9, Body: "rename it"})
	q.signalAfter(2*time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
	if final := q.run(t); final != "done" {
		t.Fatalf("final = %q", final)
	}
	if !slices.Equal(q.headChecks, []string{"c1", "c2"}) {
		t.Fatalf("the approvals read %v, want c1 for the cheap turn and c2 for the next pass", q.headChecks)
	}
	if !slices.Equal(q.merges, []string{"9 c2 sebastian"}) || !slices.Equal(q.checkedHeads, []string{""}) {
		t.Fatalf("merges %v on checked heads %v; want c2 merged on its own checks", q.merges, q.checkedHeads)
	}
}

// Every way out of the turn leaves the queue: the merge, a return to the
// agent, a failure, a close while waiting; Finish leaves it too and wakes
// the new head. A card whose approval waits out of the queue leaves it
// before each wait too, and a run from before only on its way out.
func TestQueueReleasedOnEveryExit(t *testing.T) {
	const merged, waits = "pull request merged by factory-merge after sebastian's approval", approvalWaitLeft
	for _, c := range []struct {
		name   string
		before bool
		ahead  func(int) int
		signal func(q *queueHarness)
		final  string
		leaves []string
	}{
		{"merge", false, nil, func(q *queueHarness) {
			q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		}, "done", []string{waits, merged}},
		{"back to the agent", false, nil, func(q *queueHarness) {
			q.signalAfter(time.Hour, SignalChangesRequested, TaskSignal{Author: "sebastian", PR: 9, Body: "rename it"})
			q.signalAfter(2*time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		}, "done", []string{waits, "changes requested", waits, merged}},
		{"failure", false, nil, func(q *queueHarness) {
			q.signalAfter(time.Hour, SignalPRClosed, TaskSignal{Author: "sebastian", PR: 9})
		}, "failed", []string{waits, "pull request closed without merge"}},
		{"close while waiting", false, func(int) int { return 2 }, func(q *queueHarness) {
			q.signalAfter(time.Minute, SignalIssueClosed, TaskSignal{Author: "sebastian"})
		}, "closed", []string{ReasonIssueClosed + " without merge"}},
		{"merge, a run from before", true, nil, func(q *queueHarness) {
			q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		}, "done", []string{merged}},
		{"back to the agent, a run from before", true, nil, func(q *queueHarness) {
			q.signalAfter(time.Hour, SignalChangesRequested, TaskSignal{Author: "sebastian", PR: 9, Body: "rename it"})
			q.signalAfter(2*time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		}, "done", []string{"changes requested", merged}},
		{"failure, a run from before", true, nil, func(q *queueHarness) {
			q.signalAfter(time.Hour, SignalPRClosed, TaskSignal{Author: "sebastian", PR: 9})
		}, "failed", []string{"pull request closed without merge"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			q := newQueueHarness(t, policy.QueueProject, green)
			if c.before {
				q.beforeQueueWaits()
			}
			if c.ahead != nil {
				q.ahead = c.ahead
			}
			q.env.OnActivity(ActivityPullRequestMerged, mock.Anything, "t1", mock.Anything).Return(false, nil)
			q.onSessions(pushed("s1", "c1"), pushed("s2", "c2"))
			c.signal(q)
			if final := q.run(t); final != c.final {
				t.Fatalf("final = %q (%v), want %q", final, q.finals, c.final)
			}
			if !slices.Equal(q.leaves, c.leaves) {
				t.Fatalf("leaves = %q, want %q", q.leaves, c.leaves)
			}
		})
	}

	t.Run("finish", func(t *testing.T) {
		r, _, store := newTestRunner(t, Task{ID: "a1", Status: "in-review", Repository: "linkshort/linkshort", PRNumber: 9, Track: "direct"}, newFakeKube(), &fakeObjectStore{})
		store.CreateTask(context.Background(), Task{ID: "a2", Status: "in-review", Repository: "linkshort/linkshort", PRNumber: 10, Track: "direct"})
		ctx := context.Background()
		for _, id := range []string{"a1", "a2"} {
			if _, err := r.EnterQueue(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.Finish(ctx, "a1", "done", "pull request merged"); err != nil {
			t.Fatal(err)
		}
		if len(store.queue) != 1 || store.queue[0].task != "a2" {
			t.Fatalf("queue after a1's Finish = %+v", store.queue)
		}
		if wf := r.cfg.Workflows.(*fakeWorkflows); !slices.Contains(wf.signals, "a2 queue_turn  #0: ") {
			t.Fatalf("signals = %q: the new head is not woken", wf.signals)
		}
	})
}

// With merge queue none the approval stage is today's: no queue activity
// runs, and the steps are the ones before the queue existed.
func TestQueueNoneUnchanged(t *testing.T) {
	q := newQueueHarness(t, policy.QueueNone, green)
	q.onSessions(pushed("s1", "c1"))
	q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
	if final := q.run(t); final != "done" {
		t.Fatalf("final = %q", final)
	}
	if len(q.enters)+len(q.syncs)+len(q.leaves) != 0 {
		t.Fatalf("queue activities ran: enters %v, syncs %v, leaves %v", q.enters, q.syncs, q.leaves)
	}
	if want := []string{"policy", "repro c1", "review c1", "criteria c1", "approval c1", "merge"}; !slices.Equal(q.steps, want) {
		t.Fatalf("steps = %v, want %v", q.steps, want)
	}
}

// The heal pass signals queue_turn to every queue's head still waiting in
// gate merge-queue (a lost signal), never to a head at its turn or to an
// entry behind a head.
func TestHealSignalsQueueHead(t *testing.T) {
	in, store, _ := newTestIntake(t)
	in.Projects = codeRepoOnly{}
	ctx := context.Background()
	for _, tk := range []Task{
		{ID: "a1", Status: "in-review", Kind: "agent", Repository: "linkshort/linkshort", Gate: GateMergeQueue, Track: "direct"},
		{ID: "a2", Status: "in-review", Kind: "agent", Repository: "linkshort/linkshort", Gate: GateMergeQueue, Track: "direct"},
		{ID: "b1", Status: "in-review", Kind: "agent", Repository: "sf/other", Gate: GateApproval, Track: "direct"},
		{ID: "b2", Status: "in-review", Kind: "agent", Repository: "sf/other", Gate: GateMergeQueue, Track: "direct"},
	} {
		store.CreateTask(ctx, tk)
		store.SetGate(ctx, tk.ID, tk.Gate, time.Now())
		store.EnterQueue(ctx, tk.Repository, tk.ID)
	}
	HealPass(ctx, store, in.Workflows, in, &Completion{Store: store}, noneCompleted, nil)
	var turns []string
	for _, s := range workflowsOf(in).signals {
		if strings.Contains(s, " "+SignalQueueTurn+" ") {
			turns = append(turns, s)
		}
	}
	if want := []string{"a1 queue_turn  #0: "}; !slices.Equal(turns, want) {
		t.Fatalf("queue_turn signals = %q, want %q", turns, want)
	}
}

// A group pause holds every card but its revert card, and names the plan.
func TestEnterQueueUnderAGroupPause(t *testing.T) {
	r, _, store := newTestRunner(t, Task{ID: "a1", Status: "in-review", Repository: "linkshort/linkshort", PRNumber: 9, Track: "direct"}, newFakeKube(), &fakeObjectStore{})
	store.CreateTask(context.Background(), Task{ID: "t-rv", Status: "in-review", Repository: "linkshort/linkshort", PRNumber: 10, Track: "direct"})
	store.pauses = map[string]QueuePause{"linkshort/linkshort": {Project: "linkshort/linkshort", Plan: "p", Reverts: []string{"c1"}, RevertTask: "t-rv"}}
	ctx := context.Background()
	if ahead, err := r.EnterQueue(ctx, "a1"); ahead != 1 || err != nil {
		t.Fatalf("a1 ahead %d %v, want held by the group pause", ahead, err)
	}
	var paused []map[string]any
	for _, l := range timelineLines(t, r, "a1") {
		if l["step"] == "queue_paused" {
			paused = append(paused, l)
		}
	}
	if len(paused) != 1 || paused[0]["plan"] != "p" {
		t.Fatalf("queue_paused steps = %v, want one naming plan p", paused)
	}
	if ahead, err := r.EnterQueue(ctx, "t-rv"); ahead != 0 || err != nil {
		t.Fatalf("the revert card ahead %d %v, want its turn", ahead, err)
	}
}

// A writer's change request while the card waits its turn in the merge
// queue is the human's answer at the session cap as at the approval: the
// third and last session pushed c3, sebastian asks for a change with #9
// one behind, the fourth session runs with it, and that session is his
// draw against the pool.
func TestQueueChangeRequestAtTheCapDrawsThePool(t *testing.T) {
	q := newQueueHarness(t, policy.QueueProject, green)
	q.state = RunState{Status: "running", Usage: TaskUsage{Attempts: 2}}
	asked := false
	q.ahead = func(int) int {
		if asked {
			return 0
		}
		return 1
	}
	var grants []string
	q.env.OnActivity(ActivityRecordGrant, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID, by string, d policy.Draw, key string) error {
			grants = append(grants, fmt.Sprintf("%s %+v %s", by, d, key))
			return nil
		})
	q.env.OnActivity(ActivityPullRequestMerged, mock.Anything, "t1", mock.Anything).Return(false, nil)
	q.onSessions(pushed("s3", "c3"), pushed("s4", "c4"))
	q.env.RegisterDelayedCallback(func() {
		asked = true
		q.env.SignalWorkflow(SignalChangesRequested, TaskSignal{Author: "sebastian", PR: 9, Body: "rename it"})
	}, 62*time.Minute) // between two of the queue's 5-minute re-checks
	q.signalAfter(3*time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})

	if final := q.run(t); final != "done" {
		t.Fatalf("final = %q (%v), want done", final, q.finals)
	}
	if len(q.sessions) != 2 || q.sessions[1].Attempt != 4 || slices.Contains(q.steps, "approval c3") {
		t.Fatalf("sessions = %+v, steps %q; want the fourth after the change request in the queue, c3 never at its approval", q.sessions, q.steps)
	}
	if want := []string{fmt.Sprintf("sebastian %+v %s", policy.Draw{Sessions: 1}, "card_extended default-test-run-id 1 0s")}; !slices.Equal(grants, want) {
		t.Fatalf("grants drawn = %q, want %q", grants, want)
	}
}

// A review that fails for good still rides the run's own ask, and a
// queue-waits run records the did-not-run row beside it: a pre-gate run
// records none, so its history stands.
func TestAReviewThatFailsForGoodRecordsItsNotRunRow(t *testing.T) {
	run := func(pre bool) *queueHarness {
		q := newQueueHarness(t, policy.QueueProject, green, func(g *gateHarness) {
			g.reviewErr = terminalError("litellm down")
			if pre {
				g.beforeQueueWaits()
			}
		})
		q.onSessions(pushed("s1", "c1"))
		q.signalAfter(time.Hour, SignalApproved, TaskSignal{Author: "sebastian", PR: 9})
		return q
	}
	gated := run(false)
	if final := gated.run(t); final != "done" {
		t.Fatalf("final = %q (%v), want done", final, gated.finals)
	}
	if want := []string{"review c1 1 litellm down"}; !slices.Equal(gated.notRun, want) {
		t.Fatalf("did-not-run rows = %q, want %q", gated.notRun, want)
	}
	if want := []string{"policy", "repro c1", "review c1", "sync c1", "criteria c1", "approval c1", "leave", "sync c1", "merge", "leave"}; !slices.Equal(gated.steps, want) {
		t.Fatalf("steps = %q, want the run's own ask beside the row", gated.steps)
	}
	if note := gated.approvals[0].Review.Note; !strings.Contains(note, "litellm down") {
		t.Fatalf("the approval's review note = %q, want the failure", note)
	}
	pre := run(true)
	if final := pre.run(t); final != "done" {
		t.Fatalf("a pre-gate run: final = %q (%v), want done", final, pre.finals)
	}
	if len(pre.notRun) != 0 {
		t.Fatalf("a pre-gate run recorded did-not-run rows %q, want none", pre.notRun)
	}
}

// syncOverlap names the pull request's files, a rename's old name too,
// that a commit between base and main touched: one commit asked for per
// name, no compare and no file list of main's commits.
func TestSyncOverlapAsksPerFileWhichMainTouched(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/api/v1/repos/sf/code/pulls/7/files":
			if q.Get("page") != "1" {
				io.WriteString(w, `[]`)
				return
			}
			io.WriteString(w, `[{"filename":"a.go"},{"filename":"new.go","previous_filename":"old.go"},{"filename":"c.go"}]`)
		case "/api/v1/repos/sf/code/commits":
			asked = append(asked, q.Get("path"))
			if q.Get("sha") != "main1" || q.Get("not") != "base1" || q.Get("limit") != "1" {
				t.Errorf("read %s", r.URL)
			}
			if p := q.Get("path"); p == "a.go" || p == "old.go" {
				io.WriteString(w, `[{"sha":"x"}]`)
				return
			}
			// Forgejo 17.0.1 answers a path no commit of the range touched with a 404
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"FileCommitsCount","errors":[]}`)
		default:
			t.Errorf("read %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	r := &Runner{forgejo: &Forgejo{BaseURL: srv.URL}}
	got, err := r.syncOverlap(context.Background(), Repo{Owner: "sf", Name: "code"}, 7, "base1", "main1")
	if err != nil || !slices.Equal(got, []string{"a.go", "old.go"}) {
		t.Fatalf("overlap %v, %v; want a.go and the rename's old name", got, err)
	}
	if !slices.Equal(asked, []string{"a.go", "new.go", "old.go", "c.go"}) {
		t.Fatalf("asked %v, want one read per name", asked)
	}
}

// syncOverlap asks main about at most maxOverlapNames names: at the bound
// each is read, one past it none is and every name counts as overlapping.
func TestSyncOverlapBoundsItsReads(t *testing.T) {
	for name, tc := range map[string]struct {
		n, reads, overlap int
	}{
		"at the bound": {maxOverlapNames, maxOverlapNames, 0},
		"one past it":  {maxOverlapNames + 1, 0, maxOverlapNames + 1},
	} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/repos/sf/code/pulls/7/files":
					var files []map[string]string
					p, _ := strconv.Atoi(r.URL.Query().Get("page"))
					for i := (p-1)*50 + 1; i <= min(p*50, tc.n); i++ {
						files = append(files, map[string]string{"filename": fmt.Sprintf("f%d.go", i)})
					}
					json.NewEncoder(w).Encode(files)
				case "/api/v1/repos/sf/code/commits":
					reads++
					io.WriteString(w, `[]`)
				default:
					t.Errorf("read %s", r.URL)
				}
			}))
			defer srv.Close()
			r := &Runner{forgejo: &Forgejo{BaseURL: srv.URL}}
			got, err := r.syncOverlap(context.Background(), Repo{Owner: "sf", Name: "code"}, 7, "b", "m")
			if err != nil || len(got) != tc.overlap || reads != tc.reads {
				t.Fatalf("overlap %d, %d reads, %v; want %d and %d", len(got), reads, err, tc.overlap, tc.reads)
			}
		})
	}
}

// A 404 with any other message than FileCommitsCount (an unknown ref or
// repository) fails the sync: a wrong base never reads as no overlap.
func TestSyncOverlapFailsOnAnotherNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/repos/sf/code/pulls/7/files" {
			if r.URL.Query().Get("page") == "1" {
				io.WriteString(w, `[{"filename":"a.go"}]`)
			} else {
				io.WriteString(w, `[]`)
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"message":"GetCommit","errors":[]}`)
	}))
	defer srv.Close()
	r := &Runner{forgejo: &Forgejo{BaseURL: srv.URL}}
	if got, err := r.syncOverlap(context.Background(), Repo{Owner: "sf", Name: "code"}, 7, "b", "m"); err == nil {
		t.Fatalf("overlap %v with no error, want the 404 to fail the sync", got)
	}
}

func TestPGStoreMergeQueuePlaces(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, merge_queue CASCADE`); err != nil {
		t.Fatal(err)
	}
	for id, n := range map[string]int64{"a1": 1949, "a2": 1984, "a3": 2098, "b1": 77, "p1": 10, "p2": 11, "fix": 12,
		"w1": 20, "w2": 21, "fixo": 22, "x1": 30, "r1": 40, "r2": 41, "rev": 42, "fixr": 43} {
		repo := "sf/code"
		switch id {
		case "b1":
			repo = "sf/other"
		case "p1", "p2", "fix":
			repo = "sf/paused"
		case "w1", "w2", "fixo":
			repo = "sf/nofix"
		case "x1":
			repo = "sf/bare"
		case "r1", "r2", "rev", "fixr":
			repo = "sf/rev"
		}
		if err := s.CreateTask(ctx, Task{ID: id, Status: "in-review", Repository: repo, Track: "direct", IssueNumber: n}); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []struct{ project, id, at string }{{"sf/code", "a3", "2026-11-16T12:02:00Z"}, {"sf/code", "a1", "2026-11-16T09:00:00Z"},
		{"sf/other", "b1", "2026-11-16T10:00:00Z"}, {"sf/code", "a2", "2026-11-16T09:46:00Z"},
		{"sf/paused", "p1", "2026-11-16T08:00:00Z"}, {"sf/paused", "p2", "2026-11-16T08:30:00Z"}, {"sf/paused", "fix", "2026-11-16T09:00:00Z"},
		{"sf/nofix", "w1", "2026-11-16T08:00:00Z"}, {"sf/nofix", "w2", "2026-11-16T08:30:00Z"}, {"sf/bare", "x1", "2026-11-16T08:00:00Z"},
		{"sf/rev", "r1", "2026-11-16T08:00:00Z"}, {"sf/rev", "r2", "2026-11-16T08:30:00Z"}, {"sf/rev", "rev", "2026-11-16T09:00:00Z"}} {
		if _, err := s.db.ExecContext(ctx, `INSERT INTO merge_queue (project, task_id, entered_at) VALUES ($1, $2, $3)`, q.project, q.id, q.at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO queue_pauses (project, run_id, sha, since, fix_task) VALUES ('sf/paused', 5, 'red1', now(), 'fix'), ('sf/nofix', 5, 'red1', now(), 'fixo'), ('sf/bare', 5, 'red1', now(), '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO queue_pauses (project, run_id, sha, since, fix_task, revert_task) VALUES ('sf/rev', 5, 'red1', now(), 'fixr', 'rev')`); err != nil {
		t.Fatal(err)
	}
	got, err := s.MergeQueuePlaces(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]QueuePlace{
		"a1": {0, "a1", 1949}, "a2": {1, "a1", 1949}, "a3": {2, "a1", 1949}, "b1": {0, "b1", 77},
		"fix": {0, "fix", 12}, "p1": {1, "fix", 12}, "p2": {2, "fix", 12},
		"w1": {1, "fixo", 22}, "w2": {2, "fixo", 22}, "x1": {1, "", 0},
		"r1": {1, "rev", 42}, "r2": {2, "rev", 42}, "rev": {0, "rev", 42}}
	if !maps.Equal(got, want) {
		t.Fatalf("MergeQueuePlaces = %v, want %v", got, want)
	}
}
