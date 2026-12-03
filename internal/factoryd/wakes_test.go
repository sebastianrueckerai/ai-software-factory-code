package factoryd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// The Waker wakes the project agent's turn on the events the agent itself
// did not cause. These tests run on the store: the cursor, the marks and
// the timers are all rows.

// fakeWakeStarter records the wake turns the Waker starts.
type fakeWakeStarter struct {
	mu    sync.Mutex
	calls []wakeCall
	err   error
	gone  map[int64]bool // conversations whose venue is gone: the wake refuses for good
	// block holds the wakes of one project on release, a turn in flight
	// the Waker must not wait for
	block   string
	release chan struct{}
}

type wakeCall struct {
	project, login string
	conversation   int64
	birth, text    string
	cases          []int64
}

func (f *fakeWakeStarter) StartWake(ctx context.Context, project, login string, conversation int64, birth, text string, cases ...int64) error {
	f.mu.Lock()
	f.calls = append(f.calls, wakeCall{project, login, conversation, birth, text, cases})
	gone := f.gone[conversation]
	wait := f.block == project && f.release != nil
	err := f.err
	f.mu.Unlock()
	if wait {
		<-f.release
	}
	if gone {
		return fmt.Errorf("conversation %d is archived: %w", conversation, ErrWakeVenueGone)
	}
	return err
}

func (f *fakeWakeStarter) recorded() []wakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

// newWakeRig opens the store and one Waker over projects on a movable
// clock, then runs a first pass over no events, so every project's cursor
// is seeded before any event lands: no history wakes. A nil map is the one
// autonomous project wake-proj of sf/wake with member sebastian.
func newWakeRig(t *testing.T, projects map[string]policy.ProjectConfig) (*Waker, *PGStore, *fakeWakeStarter, *time.Time) {
	t.Helper()
	s, err := OpenStore(t.Context(), schematest.DSN(t, "waker"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.db.Close() })
	for _, table := range []string{"events", "tasks", "cases", "chat_messages", "chat_conversations", "chat_watches", "chat_timers",
		"chat_wake_cursor", "chat_wake_state", "chat_intake", "roadmap_pull"} {
		if _, err := s.db.ExecContext(t.Context(), `TRUNCATE `+table+` CASCADE`); err != nil {
			t.Fatalf("truncate %s: %v", table, err)
		}
	}
	if projects == nil {
		projects = map[string]policy.ProjectConfig{
			"wake-proj": {Repository: "sf/wake", Autonomy: policy.AutonomyAutonomous, Notify: []string{"sebastian"}},
		}
	}
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	clock := &now
	starter := &fakeWakeStarter{}
	w := &Waker{
		Store: s, Start: starter,
		Now:     func() time.Time { return *clock },
		Current: func() policy.Version { return policy.Version{Tree: policy.Tree{Projects: projects}} },
	}
	if err := drainPass(t, w); err != nil {
		t.Fatalf("the seeding pass: %v", err)
	}
	return w, s, starter, clock
}

// wakeClimb hands a case of task on repository with problem to rung 2 as
// startRung2 does: the case open, rung 2's step in progress on it, and the
// case_climbed row that names the case. It returns the row's id.
func wakeClimb(t *testing.T, s *PGStore, repository, task, problem string) int64 {
	t.Helper()
	ctx := t.Context()
	c, _, err := s.OpenCase(ctx, Case{TaskID: task, Repository: repository, Kind: CaseOther, StateKey: problem, Problem: problem})
	if err != nil {
		t.Fatalf("open the case: %v", err)
	}
	due := time.Now().Add(time.Hour)
	if _, err := s.StartRungStep(ctx, CaseStep{CaseID: c.ID, Rung: 2, Actor: ChatUser, Outcome: StepInProgress, DueAt: &due}); err != nil {
		t.Fatalf("start rung 2's step: %v", err)
	}
	id, err := s.Record(ctx, Event{Repository: repository, TaskID: task, Kind: EventCaseClimbed, Actor: FactoryDecider, Via: ViaFactoryd,
		Detail: map[string]any{"case_id": c.ID, "rung": 2, "kind": string(CaseOther), "problem": problem}})
	if err != nil {
		t.Fatalf("record the climb: %v", err)
	}
	return id
}

// wakeCursorOf reads repository's wake cursor, 0 with no row.
func wakeCursorOf(t *testing.T, s *PGStore, repository string) int64 {
	t.Helper()
	var c int64
	err := s.db.QueryRowContext(t.Context(), `SELECT event_id FROM chat_wake_cursor WHERE repository = $1`, repository).Scan(&c)
	if errors.Is(err, sql.ErrNoRows) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the wake cursor: %v", err)
	}
	return c
}

// wakeStateKeys reads repository's mark keys, sorted.
func wakeStateKeys(t *testing.T, s *PGStore, repository string) []string {
	t.Helper()
	rows, err := s.db.QueryContext(t.Context(), `SELECT key FROM chat_wake_state WHERE repository = $1 ORDER BY key`, repository)
	if err != nil {
		t.Fatalf("read the wake marks: %v", err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatalf("scan a wake mark: %v", err)
		}
		keys = append(keys, k)
	}
	return keys
}

// caseMarks counts the marks of cases among the keys.
func caseMarks(keys []string) int {
	return len(slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return !strings.HasPrefix(k, "case:") }))
}

// A case handed to rung 2 wakes one turn on the venue member's inbox, its
// birth kind case_climbed and the case named, and the cursor moves past the
// event.
func TestWakerWakesOnAClimbedCase(t *testing.T) {
	w, s, starter, _ := newWakeRig(t, nil)
	id := wakeClimb(t, s, "sf/wake", "t-1", "Raise the month cap?")
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	calls := starter.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	conv, err := s.EnsureInbox(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	c := calls[0]
	if c.project != "wake-proj" || c.login != "sebastian" || c.conversation != conv || c.birth != EventCaseClimbed ||
		!strings.Contains(c.text, "Raise the month cap?") || len(c.cases) != 1 {
		t.Fatalf("the wake = %+v, want wake-proj sebastian on %d about the one case", c, conv)
	}
	if got := wakeCursorOf(t, s, "sf/wake"); got < id {
		t.Fatalf("the cursor %d stayed behind the event %d", got, id)
	}
}

// judgesAtAutonomous is the escalation block under which the rungs judge at
// autonomous and above alone.
var judgesAtAutonomous = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}

// A climbed case wakes the agent at every level, where below autonomous
// rung 2's answer is a proposal: a manual and an assisted project whose
// rungs judge at autonomous and above are woken too.
func TestWakerWakesAClimbedCaseAtEveryLevel(t *testing.T) {
	w, s, starter, _ := newWakeRig(t, map[string]policy.ProjectConfig{
		"auto":     {Repository: "sf/auto", Autonomy: policy.AutonomyAutonomous, Notify: []string{"sebastian"}},
		"assisted": {Repository: "sf/assisted", Autonomy: policy.AutonomyAssisted, Notify: []string{"sebastian"}, Escalation: judgesAtAutonomous},
		"manual":   {Repository: "sf/manual", Autonomy: policy.AutonomyManual, Notify: []string{"sebastian"}, Escalation: judgesAtAutonomous},
	})
	for _, repo := range []string{"sf/auto", "sf/assisted", "sf/manual"} {
		wakeClimb(t, s, repo, "t-"+repo, "Merge the branch?")
	}
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	var projects []string
	for _, c := range starter.recorded() {
		if c.birth != EventCaseClimbed {
			t.Fatalf("a wake = %+v, want case_climbed", c)
		}
		projects = append(projects, c.project)
	}
	if slices.Sort(projects); !slices.Equal(projects, []string{"assisted", "auto", "manual"}) {
		t.Fatalf("woken projects %v, want all three", projects)
	}
}

// Several cases of one batch ride one wake whose text names them all, and
// every case carries its mark.
func TestWakerBatchesCases(t *testing.T) {
	w, s, starter, _ := newWakeRig(t, nil)
	wakeClimb(t, s, "sf/wake", "t-1", "Raise the month cap?")
	wakeClimb(t, s, "sf/wake", "t-2", "Fund the build?")
	wakeClimb(t, s, "sf/wake", "t-3", "Merge the branch?")
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	calls := starter.recorded()
	if len(calls) != 1 || len(calls[0].cases) != 3 {
		t.Fatalf("wakes %+v, want 1 naming three cases", calls)
	}
	text := calls[0].text
	for _, want := range []string{"Raise the month cap?", "Fund the build?", "Merge the branch?", "t-1", "t-2", "t-3"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the wake text %q misses %q", text, want)
		}
	}
	if keys := wakeStateKeys(t, s, "sf/wake"); caseMarks(keys) != 3 {
		t.Fatalf("the marks are %v, want one for each of the three cases", keys)
	}
}

// A reprocessed batch wakes once: the row read again, the cursor set back
// behind it, finds its mark standing. The same case handed to rung 2 again
// by a row of its own, as the retake pass hands a case it did not judge
// (judgeAgain), wakes a second time, and the first row read again still
// wakes nobody.
func TestWakerTheSameRowWakesOnceAndAClimbAgainWakes(t *testing.T) {
	w, s, starter, clock := newWakeRig(t, nil)
	first := wakeClimb(t, s, "sf/wake", "t-1", "Raise the month cap?")
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if _, err := s.db.ExecContext(t.Context(), `UPDATE chat_wake_cursor SET event_id = $2 WHERE repository = $1`, "sf/wake", first-1); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(11 * time.Second)
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls := starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	again := wakeClimb(t, s, "sf/wake", "t-1", "Raise the month cap?")
	if _, err := s.db.ExecContext(t.Context(), `UPDATE chat_wake_cursor SET event_id = $2 WHERE repository = $1`, "sf/wake", first-1); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(11 * time.Second)
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls := starter.recorded(); len(calls) != 2 || len(calls[1].cases) != 1 {
		t.Fatalf("%d wakes, want a second one on the case: %+v", len(calls), calls)
	}
	if got := wakeCursorOf(t, s, "sf/wake"); got < again {
		t.Fatalf("the cursor %d stayed behind the second climb %d", got, again)
	}
}

// wakeApproval records one approval row of task #issue on repository,
// detail its kind and what the kind carries, and returns the event's id.
func wakeApproval(t *testing.T, s *PGStore, repository, task string, issue int64, detail map[string]any) int64 {
	t.Helper()
	id, err := s.Record(t.Context(), Event{Repository: repository, TaskID: task, IssueNumber: issue,
		Kind: EventApprovalRequested, Via: ViaFactoryd, Detail: detail})
	if err != nil {
		t.Fatalf("record the approval: %v", err)
	}
	return id
}

// No approval row wakes: at full auto, where a merge's would be the
// agent's to decide, a merge's, a plan's, a criteria gap's and a criteria
// rerun's rows start no turn and leave no mark, for a merge's and a
// criteria request's case climbs to rung 2 on its own; a climbed case after
// them wakes alone, and its pass moves the cursor past them all.
func TestWakeApprovalRowsWakeNobody(t *testing.T) {
	w, s, starter, _ := newWakeRig(t, map[string]policy.ProjectConfig{
		"wake-proj": {Repository: "sf/wake", Autonomy: policy.AutonomyAutonomous, MergeRule: policy.MergeAuto,
			Notify: []string{"sebastian"}, Approvers: []string{"sebastian"}},
	})
	wakeApproval(t, s, "sf/wake", "t-merge", 40, map[string]any{"approval": int64(3), "kind": ApprovalMerge, "pr": int64(12), "class": "medium", "factory": false, "red_checks": false})
	for i, kind := range []string{ApprovalPlan, ApprovalCriteria, ApprovalCriteriaRerun} {
		wakeApproval(t, s, "sf/wake", "t-plan", 50, map[string]any{"approval": int64(i + 4), "kind": kind})
	}
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls := starter.recorded(); len(calls) != 0 {
		t.Fatalf("%d wakes, want 0: %+v", len(calls), calls)
	}
	if keys := wakeStateKeys(t, s, "sf/wake"); len(keys) != 0 {
		t.Fatalf("the marks are %v, want none", keys)
	}
	last := wakeClimb(t, s, "sf/wake", "t-1", "Use a replica?")
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	want := "Wake: 1 case waits for the factory agent: t-1.\nt-1: Use a replica?"
	if calls := starter.recorded(); len(calls) != 1 || calls[0].text != want {
		t.Fatalf("the wakes are %+v, want one with text %q", calls, want)
	}
	if got := wakeCursorOf(t, s, "sf/wake"); got < last {
		t.Fatalf("the cursor %d stayed behind the climb %d", got, last)
	}
}

// drainPass runs one pass and waits out the wake turns it started, so a
// test reads the store only after their bookkeeping landed.
func drainPass(t *testing.T, w *Waker) error {
	t.Helper()
	err := w.Pass(t.Context())
	w.Drain()
	return err
}

// A wake turn runs on its own goroutine: Pass returns while it runs,
// another project's timer fires in the same pass, the running wake's own
// timer row stands until its turn ends, and no second wake of that
// project starts beside it.
func TestWakerPassesWhileAWakeTurnRuns(t *testing.T) {
	w, s, starter, clock := newWakeRig(t, map[string]policy.ProjectConfig{
		"a-proj": {Repository: "sf/a", Autonomy: policy.AutonomyAutonomous, Notify: []string{"sebastian"}},
		"b-proj": {Repository: "sf/b", Autonomy: policy.AutonomyAutonomous, Notify: []string{"sebastian"}},
	})
	convA, err := s.NewConversation(t.Context(), "sf/a", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	convB, err := s.NewConversation(t.Context(), "sf/b", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	for _, t2 := range []struct {
		repo string
		conv int64
		note string
	}{
		{"sf/a", convA, "Check A."},
		{"sf/b", convB, "Check B."},
	} {
		if err := s.AddChatTimer(t.Context(), t2.repo, "sebastian", t2.conv, clock.Add(-time.Minute), t2.note, ""); err != nil {
			t.Fatal(err)
		}
	}
	starter.block, starter.release = "a-proj", make(chan struct{})
	pass := make(chan error, 1)
	go func() { pass <- w.Pass(t.Context()) }()
	select {
	case err := <-pass:
		if err != nil {
			t.Fatalf("Pass: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Pass waited for the wake turn to run")
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if calls := starter.recorded(); len(calls) == 2 {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("%d wakes, want both projects': %+v", len(calls), calls)
		}
	}
	if due, err := s.DueChatTimers(t.Context(), "sf/a", *clock); err != nil || len(due) != 1 {
		t.Fatalf("a's due timers = %v, %v, want its row while its wake runs", due, err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		due, err := s.DueChatTimers(t.Context(), "sf/b", *clock)
		if err != nil {
			t.Fatal(err)
		}
		if len(due) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("b's timer row outlived its wake turn")
		}
	}
	close(starter.release)
	w.Drain()
	if due, err := s.DueChatTimers(t.Context(), "sf/a", *clock); err != nil || len(due) != 0 {
		t.Fatalf("a's due timers = %v, %v, want none once its wake ran", due, err)
	}
}

// A second wake inside ten seconds of the last one does not start and the
// cursor waits; eleven seconds later it starts.
func TestWakerTurnRateCaps(t *testing.T) {
	w, s, starter, clock := newWakeRig(t, nil)
	wakeClimb(t, s, "sf/wake", "t-1", "Raise the month cap?")
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	capped := wakeCursorOf(t, s, "sf/wake")
	id := wakeClimb(t, s, "sf/wake", "t-2", "Fund the build?")
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls := starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes inside the turn mark, want 1: %+v", len(calls), calls)
	}
	if got := wakeCursorOf(t, s, "sf/wake"); got != capped {
		t.Fatalf("the cursor moved to %d while capped at %d", got, capped)
	}
	*clock = clock.Add(11 * time.Second)
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	calls := starter.recorded()
	if len(calls) != 2 || !strings.Contains(calls[1].text, "Fund the build?") {
		t.Fatalf("the second wake after the mark = %+v", calls)
	}
	if got := wakeCursorOf(t, s, "sf/wake"); got < id {
		t.Fatalf("the cursor %d stayed behind the event %d", got, id)
	}
}

// A wake the console refuses because the chat stands at its budget
// (ErrChatUnfunded) is held as a refused one, whatever woke it: no card is
// filed, the cooldown is marked, and the cause stays (the cursor behind
// the climb or the move, the timer's row), so once the chat is funded the
// pass after the cooldown wakes the same turn.
func TestWakerHoldsWhatAStoppedChatRefuses(t *testing.T) {
	for _, tc := range []struct {
		name, birth, text string
		cause             func(t *testing.T, s *PGStore, at time.Time) int64
	}{
		{"a climbed case", EventCaseClimbed, "Use a replica?", func(t *testing.T, s *PGStore, _ time.Time) int64 {
			return wakeClimb(t, s, "sf/wake", "t-1", "Use a replica?")
		}},
		{"a watched card", "wake_card", "The watched card t-1 moved", func(t *testing.T, s *PGStore, _ time.Time) int64 {
			conv, err := s.NewConversation(t.Context(), "sf/wake", "sebastian")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.AddChatWatch(t.Context(), "sf/wake", "sebastian", conv, "t-1"); err != nil {
				t.Fatal(err)
			}
			return wakeMove(t, s, "sf/wake", "t-1", ViaFactoryd)
		}},
		{"a timer", "wake_timer", "Timer: Check the build.", func(t *testing.T, s *PGStore, at time.Time) int64 {
			conv, err := s.NewConversation(t.Context(), "sf/wake", "sebastian")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.AddChatTimer(t.Context(), "sf/wake", "sebastian", conv, at.Add(-time.Minute), "Check the build.", ""); err != nil {
				t.Fatal(err)
			}
			return 0
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, s, starter, clock := newWakeRig(t, map[string]policy.ProjectConfig{
				"wake-proj": {Repository: "sf/wake", Autonomy: policy.AutonomyAutonomous, Notify: []string{"sebastian"}},
			})
			starter.err = fmt.Errorf("the chat of wake-proj stands at its budget of 15.00 EUR: %w", ErrChatUnfunded)
			id := tc.cause(t, s, *clock)
			due := func() int {
				timers, err := s.DueChatTimers(t.Context(), "sf/wake", *clock)
				if err != nil {
					t.Fatal(err)
				}
				return len(timers)
			}
			timers := due()
			for i := range 2 {
				if err := drainPass(t, w); err != nil {
					t.Fatalf("pass %d: %v", i+1, err)
				}
				var cards int
				if err := s.db.QueryRowContext(t.Context(), `SELECT count(*) FROM tasks`).Scan(&cards); err != nil {
					t.Fatal(err)
				}
				if calls := starter.recorded(); len(calls) != 1 || cards != 0 || due() != timers ||
					!slices.Contains(wakeStateKeys(t, s, "sf/wake"), "cooldown") || id > 0 && wakeCursorOf(t, s, "sf/wake") >= id {
					t.Fatalf("pass %d: wakes %+v, %d cards, %d due timers of %d, marks %v, cursor %d of the cause %d; want the one refused wake, "+
						"no card, the timer kept, the cooldown and the cursor behind", i+1, calls, cards, due(), timers,
						wakeStateKeys(t, s, "sf/wake"), wakeCursorOf(t, s, "sf/wake"), id)
				}
			}
			*clock = clock.Add(61 * time.Second)
			starter.err = nil
			if err := drainPass(t, w); err != nil {
				t.Fatal(err)
			}
			if calls := starter.recorded(); len(calls) != 2 || calls[1].birth != tc.birth || !strings.Contains(calls[1].text, tc.text) ||
				due() != 0 || wakeCursorOf(t, s, "sf/wake") < id {
				t.Fatalf("the funded chat's pass: wakes %+v, %d due timers, cursor %d; want the %s wake, no timer, the cursor past %d",
					calls, due(), wakeCursorOf(t, s, "sf/wake"), tc.birth, id)
			}
		})
	}
}

// No ask wakes the agent, the Waker reads none: a factory card's ask, a
// month cap's or a chat budget's, one the factory answered as it asked it,
// a plan's question, the planner's row or its face's, factoryd's own human
// card's held ask and its face, for each case climbs to rung 2 on its own
// case_climbed or reaches the human with no rung able to run. The cursor
// stays where the Waker's own rows leave it.
func TestWakerWakesOnNoAsk(t *testing.T) {
	w, s, starter, _ := newWakeRig(t, nil)
	before := wakeCursorOf(t, s, "sf/wake")
	for _, detail := range []map[string]any{
		{"ask": "3 rolls failed since the last one merged. Retry the roll?", "source": SourceRollFailed},
		{"ask": "The month cap is reached. Raise it?", "source": SourceMonthCap},
		{"ask": "The judgment budget of 50.00 EUR for 2026-11 is spent: raise it?", "source": SourceChatBudget},
		{"question": "Confirmation of the spec and the criteria of plan revision 6", "revision": 6, "index": 1, "kind": QuestionConfirmation,
			"settled": "the same plan as revision 5, confirmed there"},
		{"question": "Which database?", "revision": 6, "index": 2, "choices": []string{"Postgres", "SQLite"}},
		{"question": "Which queue?", "revision": 6, "index": 3, "case_id": 31, "case_kind": string(CasePlanQuestion), "comment": 501},
		{"ask": "3 rolls failed since the last one merged. Retry the roll?", "source": SourceRollFailed, "held": true},
		{"ask": "Use a replica?", "comment": 27247},
	} {
		if _, err := s.Record(t.Context(), Event{Repository: "sf/wake", TaskID: "t-ask", Kind: EventQuestionAsked, Via: ViaFactoryd, Detail: detail}); err != nil {
			t.Fatal(err)
		}
		if err := drainPass(t, w); err != nil {
			t.Fatalf("Pass: %v", err)
		}
		if calls := starter.recorded(); len(calls) != 0 || wakeCursorOf(t, s, "sf/wake") != before {
			t.Fatalf("%v: wakes %+v, cursor %d; want none and the cursor at %d", detail, calls, wakeCursorOf(t, s, "sf/wake"), before)
		}
	}
}

// A wake that fails leaves the cursor behind and cools the project down a
// minute; inside the cooldown no new start, after it the same cause
// starts.
func TestWakerFailedTurnRetriesColdly(t *testing.T) {
	w, s, starter, clock := newWakeRig(t, nil)
	starter.err = errors.New("the wake did not run")
	id := wakeClimb(t, s, "sf/wake", "t-1", "Raise the month cap?")
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls := starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d starts, want the one failed start", len(calls))
	}
	if got := wakeCursorOf(t, s, "sf/wake"); got >= id {
		t.Fatalf("the cursor moved to %d past the unhandled event %d", got, id)
	}
	if !slices.Contains(wakeStateKeys(t, s, "sf/wake"), "cooldown") {
		t.Fatalf("no cooldown mark among %v", wakeStateKeys(t, s, "sf/wake"))
	}
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls := starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d starts inside the cooldown, want 1", len(calls))
	}
	*clock = clock.Add(61 * time.Second)
	starter.err = nil
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	calls := starter.recorded()
	if len(calls) != 2 || !strings.Contains(calls[1].text, "Raise the month cap?") {
		t.Fatalf("the retry after the cooldown = %+v", calls)
	}
	if got := wakeCursorOf(t, s, "sf/wake"); got < id {
		t.Fatalf("the cursor %d stayed behind the event %d", got, id)
	}
}

// The wake text lists each case with its card ref and reads the problem
// its climb carries; no rule of the old prose follows it.
func TestWakeTextNamesCards(t *testing.T) {
	w, s, starter, _ := newWakeRig(t, nil)
	if err := s.CreateTask(t.Context(), Task{ID: "t-1", Kind: "agent", Status: "waiting-human",
		Repository: "sf/wake", IssueNumber: 40, Objective: "Use a replica?", Track: "direct"}); err != nil {
		t.Fatal(err)
	}
	wakeClimb(t, s, "sf/wake", "t-1", "Use a replica?")
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	calls := starter.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	text := calls[0].text
	for _, want := range []string{
		"Wake: 1 case waits for the factory agent: #40.",
		"#40: Use a replica?",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the wake text %q misses %q", text, want)
		}
	}
	for _, gone := range []string{"Settle what", "Read each card", "already answered", "a human"} {
		if strings.Contains(text, gone) {
			t.Fatalf("the wake text %q still holds %q", text, gone)
		}
	}
}

// A case whose statement offers extend ends with give_room, the chat's
// tool for room, beside answer for its other actions; a case that offers
// none, or names extend as not offered, ends with answer as before. The
// statement's lines are statementOf's: "- extend", "- extend, with money
// false: ..." and "- extend: not offered: ...".
func TestTheWakeNamesGiveRoomWhereTheCaseOffersRoom(t *testing.T) {
	w, s, starter, _ := newWakeRig(t, nil)
	statements := map[string]string{
		"Grant the cap?":    "Case: the session cap\n- extend\n- close",
		"Fund the build?":   "Case: the budget floor\n- extend, with money false: with money true, the project has 0.00 EUR left this month\n- close",
		"Merge the branch?": "Case: a question\n- extend: not offered: this card asked a question, not for room\n- close",
	}
	ids := map[string]int64{}
	for i, problem := range []string{"Grant the cap?", "Fund the build?", "Merge the branch?"} {
		wakeClimb(t, s, "sf/wake", fmt.Sprintf("t-%d", i+1), problem)
	}
	cs, err := s.cases(t.Context(), `SELECT `+caseColumns+` FROM cases ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[int64]string{}
	for _, c := range cs {
		ids[c.Problem], byID[c.ID] = c.ID, c.Problem
	}
	w.Statement = func(_ context.Context, id int64) (string, error) { return statements[byID[id]], nil }
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	calls := starter.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	room := "End case %d with give_room for more room, with answer and its case_id for its other actions, or with attach_analysis, its case_id and the recommended action."
	plain := "End case %d with answer and its case_id, or with attach_analysis, its case_id and the recommended action."
	for problem, end := range map[string]string{"Grant the cap?": room, "Fund the build?": room, "Merge the branch?": plain} {
		if want := fmt.Sprintf(end, ids[problem]); !strings.Contains(calls[0].text, want) {
			t.Errorf("the wake for %q lacks %q:\n%s", problem, want, calls[0].text)
		}
	}
}

// The wake line counts cases in the singular and the plural: one case
// waits, two cases wait, then the cards they wait on, which WakeCards reads
// back.
func TestWakeTextCountsCases(t *testing.T) {
	w, s, starter, clock := newWakeRig(t, nil)
	wakeClimb(t, s, "sf/wake", "t-1", "Raise the month cap?")
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	wakeClimb(t, s, "sf/wake", "t-2", "Fund the build?")
	wakeClimb(t, s, "sf/wake", "t-3", "Merge the branch?")
	*clock = clock.Add(11 * time.Second)
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	calls := starter.recorded()
	if len(calls) != 2 {
		t.Fatalf("%d wakes, want 2: %+v", len(calls), calls)
	}
	for i, want := range []string{
		"Wake: 1 case waits for the factory agent: t-1.",
		"Wake: 2 cases wait for the factory agent: t-2, t-3.",
	} {
		if !strings.HasPrefix(calls[i].text, want) {
			t.Fatalf("wake %d's text %q does not open %q", i, calls[i].text, want)
		}
	}
	// the inbox reads the cards a wake looked at from its first line alone
	for i, want := range [][]string{{"t-1"}, {"t-2", "t-3"}} {
		if got := WakeCards(t.Context(), s, "sf/wake", calls[i].text); !slices.Equal(got, want) {
			t.Errorf("wake %d names the cards %q, want %q", i, got, want)
		}
	}
}

// A wake names a card by its issue or its id, in its first line alone;
// a #n that is no card's issue of the repository, as a pull request's
// number in a timer's note, names none.
func TestWakeCardsAreTheStoresCards(t *testing.T) {
	s := &fakeStore{tasks: map[string]Task{
		"t-6": {ID: "t-6", Repository: "sf/wake", IssueNumber: 44, PRNumber: 46},
		"t-7": {ID: "t-7", Repository: "sf/other", IssueNumber: 47},
	}}
	if got := WakeCards(t.Context(), s, "sf/wake", "Wake: 2 cases wait for the factory agent: #44, t-6.\n#99: Which file?"); !slices.Equal(got, []string{"#44", "t-6"}) {
		t.Errorf("the cards of a wake by issue and id = %q, want #44 and t-6", got)
	}
	if got := WakeCards(t.Context(), s, "sf/wake", "Timer: pull request #46 of #44 and #47 wait on sebastian. Run the check it stood for."); !slices.Equal(got, []string{"#44"}) {
		t.Errorf("the cards of a timer that names a pull request = %q, want #44 alone", got)
	}
}

// The marks and the cursor are rows, so a restart changes nothing: what
// one Waker handled stays handled, and what it left blocked still starts.
func TestWakerMarksSurviveRestart(t *testing.T) {
	w1, s, starter1, clock := newWakeRig(t, nil)
	wakeClimb(t, s, "sf/wake", "t-1", "Raise the month cap?")
	if err := drainPass(t, w1); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	wakeClimb(t, s, "sf/wake", "t-2", "Fund the build?")
	if err := drainPass(t, w1); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls := starter1.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes, want the one before the restart", len(calls))
	}
	starter2 := &fakeWakeStarter{}
	w2 := &Waker{Store: s, Start: starter2,
		Now:     func() time.Time { return *clock },
		Current: w1.Current}
	*clock = clock.Add(11 * time.Second)
	if err := drainPass(t, w2); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	calls := starter2.recorded()
	if len(calls) != 1 || !strings.Contains(calls[0].text, "Fund the build?") ||
		strings.Contains(calls[0].text, "Raise the month cap?") {
		t.Fatalf("the restart's wake = %+v, want only the blocked case", calls)
	}
}

// A wake whose venue is gone is not a failure to retry: the watch row
// goes with the thread, the cursor moves past the move, and a later
// climbed case on the same project still wakes.
func TestVenueGoneDropsItsWatch(t *testing.T) {
	w, s, starter, _ := newWakeRig(t, nil)
	conv, err := s.NewConversation(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddChatWatch(t.Context(), "sf/wake", "sebastian", conv, "t-1"); err != nil {
		t.Fatal(err)
	}
	starter.gone = map[int64]bool{conv: true}
	wakeMove(t, s, "sf/wake", "t-1", "board")
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass returned %v, want nil", err)
	}
	if ws, err := s.ChatWatchesFor(t.Context(), "sf/wake", "t-1"); err != nil {
		t.Fatal(err)
	} else if len(ws) != 0 {
		t.Fatalf("the watch outlived its venue: %+v", ws)
	}
	wakeClimb(t, s, "sf/wake", "t-1", "Where does the cache live?")
	if err := drainPass(t, w); err != nil {
		t.Fatalf("second Pass returned %v, want nil", err)
	}
	calls := starter.recorded()
	if len(calls) != 2 || calls[1].birth != EventCaseClimbed {
		t.Fatalf("the wakes are %+v, want the refused card wake then case_climbed", calls)
	}
}

// A due timer on a gone venue drops its row instead of holding the
// cooldown: the sweep does not retry it.
func TestVenueGoneDropsItsTimer(t *testing.T) {
	w, s, starter, clock := newWakeRig(t, map[string]policy.ProjectConfig{
		"wake-proj": {Repository: "sf/wake", Autonomy: policy.AutonomyAssisted, Notify: []string{"sebastian"}},
	})
	conv, err := s.NewConversation(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddChatTimer(t.Context(), "sf/wake", "sebastian", conv, clock.Add(-time.Minute), "Check the mirror.", ""); err != nil {
		t.Fatal(err)
	}
	starter.gone = map[int64]bool{conv: true}
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass returned %v, want nil", err)
	}
	*clock = clock.Add(2 * time.Minute)
	if err := drainPass(t, w); err != nil {
		t.Fatalf("second Pass returned %v, want nil", err)
	}
	if calls := starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes, want 1 (the refused timer wake, never retried): %+v", len(calls), calls)
	}
}

// fakeRoadmapHead is the doc repository read the pull checks: the head
// of docs/roadmap.md, movable by a test, and how often it was read.
type fakeRoadmapHead struct {
	mu    sync.Mutex
	head  string
	reads int
}

func (f *fakeRoadmapHead) read(_ context.Context, _ string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.head, nil
}

func (f *fakeRoadmapHead) set(head string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.head = head
}

func (f *fakeRoadmapHead) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// refillRig is one Waker over an autonomous project with the pull
// threshold `below`, an empty queue and the roadmap head head-1: every
// condition of the pull holds, so a case breaks exactly one.
func refillRig(t *testing.T, below int) (*Waker, *PGStore, *fakeWakeStarter, *time.Time, *fakeRoadmapHead) {
	t.Helper()
	projects := map[string]policy.ProjectConfig{
		"wake-proj": {Repository: "sf/wake", Autonomy: policy.AutonomyAutonomous, Notify: []string{"sebastian"}, RefillBelow: below},
	}
	w, s, starter, clock := newWakeRig(t, projects)
	roadmap := &fakeRoadmapHead{head: "head-1"}
	w.RoadmapHead = roadmap.read
	w.Current = func() policy.Version {
		return policy.Version{Tree: policy.Tree{Projects: projects,
			Document: policy.Document{Chat: &policy.ChatConfig{DocRepo: "sf/docs"}}}}
	}
	return w, s, starter, clock, roadmap
}

// refillWaiting puts one waiting card on sf/wake.
func refillWaiting(t *testing.T, s *PGStore) {
	t.Helper()
	if err := s.InsertTask(t.Context(), Task{ID: "t-wait", Repository: "sf/wake", Kind: "agent", Track: "direct",
		Source: "webhook", Status: "queued", Objective: "b"}, ""); err != nil {
		t.Fatal(err)
	}
}

// The roadmap pull: an open intake, a queue below the threshold and a
// roadmap head the project never pulled wake one turn on the member's
// inbox, birth queue_refill, and the wake stamps the head it read, so a
// turn that files nothing never refires on the same roadmap and a changed
// roadmap pulls once more.
func TestWakerWakesOnTheRoadmapPull(t *testing.T) {
	w, s, starter, clock, roadmap := refillRig(t, 2)
	refillWaiting(t, s)
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	calls := starter.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	conv, err := s.EnsureInbox(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	want := "The queue of wake-proj is below 2: read docs/roadmap.md of the project's doc repository, " +
		"file every item whose Priority is filled and whose number no card cites, then end."
	c := calls[0]
	if c.project != "wake-proj" || c.login != "sebastian" || c.conversation != conv || c.birth != "queue_refill" || c.text != want {
		t.Fatalf("the wake = %+v, want wake-proj sebastian on %d, birth queue_refill, text\n%s", c, conv, want)
	}
	if head, ok, err := s.RoadmapPullStamp(t.Context(), "sf/wake"); err != nil || !ok || head != "head-1" {
		t.Fatalf("the stamp = %q, %v, %v; want head-1: the wake stamps the head it read", head, ok, err)
	}
	// the fake starter runs no turn, so nothing was filed: the stamped head
	// holds the pull past every gap and cooldown
	*clock = clock.Add(2 * time.Minute)
	if err := drainPass(t, w); err != nil {
		t.Fatalf("the second Pass: %v", err)
	}
	if calls := starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes after the first, want the stamp to hold the pull: %+v", len(calls), calls)
	}
	// a changed roadmap is a new pull, once the cooldown allows it
	roadmap.set("head-2")
	if err := drainPass(t, w); err != nil {
		t.Fatalf("the third Pass: %v", err)
	}
	calls = starter.recorded()
	if len(calls) != 2 || calls[1].birth != "queue_refill" {
		t.Fatalf("%d wakes after the head change, want a second queue_refill: %+v", len(calls), calls)
	}
	if head, ok, err := s.RoadmapPullStamp(t.Context(), "sf/wake"); err != nil || !ok || head != "head-2" {
		t.Fatalf("the stamp = %q, %v, %v; want head-2", head, ok, err)
	}
}

// The pull's refusals, one pin each: a closed intake stops the pull
// alone, the queue at the threshold holds it, the stamped head holds it,
// and a project with no threshold — or no document repository — never
// reads the roadmap at all.
func TestWakerRefillRefusals(t *testing.T) {
	cases := []struct {
		name      string
		prepare   func(t *testing.T) (*Waker, *PGStore, *fakeWakeStarter, *fakeRoadmapHead)
		wantStamp string // the head a refused pull leaves, "" for no stamp
	}{
		{"a closed intake stops the pull alone", func(t *testing.T) (*Waker, *PGStore, *fakeWakeStarter, *fakeRoadmapHead) {
			w, s, starter, _, roadmap := refillRig(t, 1)
			if err := s.SetChatIntake(t.Context(), "sf/wake", true, "sebastian", time.Now()); err != nil {
				t.Fatal(err)
			}
			return w, s, starter, roadmap
		}, ""},
		{"the queue at the threshold holds the pull", func(t *testing.T) (*Waker, *PGStore, *fakeWakeStarter, *fakeRoadmapHead) {
			w, s, starter, _, roadmap := refillRig(t, 1)
			refillWaiting(t, s)
			return w, s, starter, roadmap
		}, ""},
		{"the stamped head holds the pull", func(t *testing.T) (*Waker, *PGStore, *fakeWakeStarter, *fakeRoadmapHead) {
			w, s, starter, _, roadmap := refillRig(t, 1)
			if err := s.SetRoadmapPullStamp(t.Context(), "sf/wake", "head-1", time.Now()); err != nil {
				t.Fatal(err)
			}
			return w, s, starter, roadmap
		}, "head-1"},
		{"no threshold never reads the roadmap", func(t *testing.T) (*Waker, *PGStore, *fakeWakeStarter, *fakeRoadmapHead) {
			w, s, starter, _, roadmap := refillRig(t, 0)
			return w, s, starter, roadmap
		}, ""},
		{"no document repository never reads the roadmap", func(t *testing.T) (*Waker, *PGStore, *fakeWakeStarter, *fakeRoadmapHead) {
			w, s, starter, _, roadmap := refillRig(t, 1)
			w.Current = func() policy.Version {
				return policy.Version{Tree: policy.Tree{Projects: map[string]policy.ProjectConfig{
					"wake-proj": {Repository: "sf/wake", Autonomy: policy.AutonomyAutonomous, Notify: []string{"sebastian"}, RefillBelow: 1}}}}
			}
			return w, s, starter, roadmap
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, s, starter, roadmap := tc.prepare(t)
			if err := drainPass(t, w); err != nil {
				t.Fatalf("Pass: %v", err)
			}
			if calls := starter.recorded(); len(calls) != 0 {
				t.Fatalf("%d wakes, want none: %+v", len(calls), calls)
			}
			if head, ok, err := s.RoadmapPullStamp(t.Context(), "sf/wake"); err != nil || ok != (tc.wantStamp != "") || head != tc.wantStamp {
				t.Fatalf("the stamp = %q, %v, %v; want %q: a refused pull moves no stamp", head, ok, err, tc.wantStamp)
			}
			if strings.Contains(tc.name, "never reads") && roadmap.readCount() != 0 {
				t.Fatalf("the roadmap was read %d times, want none", roadmap.readCount())
			}
		})
	}
}

// A pull wake that fails to start moves no stamp: a lost turn loses
// nothing, and the next pass takes the pull again.
func TestWakerRefillAFailedStartMovesNoStamp(t *testing.T) {
	w, s, starter, clock, _ := refillRig(t, 1)
	starter.err = errors.New("the chat is unfunded")
	if err := drainPass(t, w); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if calls := starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wake starts, want the failed one: %+v", len(calls), calls)
	}
	if _, ok, err := s.RoadmapPullStamp(t.Context(), "sf/wake"); err != nil || ok {
		t.Fatalf("the stamp = %v, %v; a failed start moves no stamp", ok, err)
	}
	starter.err = nil
	*clock = clock.Add(61 * time.Second)
	if err := drainPass(t, w); err != nil {
		t.Fatalf("the retry Pass: %v", err)
	}
	if calls := starter.recorded(); len(calls) != 2 {
		t.Fatalf("%d wake starts, want the retry: %+v", len(calls), calls)
	}
	if head, ok, err := s.RoadmapPullStamp(t.Context(), "sf/wake"); err != nil || !ok || head != "head-1" {
		t.Fatalf("the stamp = %q, %v, %v; want head-1 after the retry", head, ok, err)
	}
}
