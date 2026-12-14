package messenger_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// wakeStarter records the wake turns the Waker starts.
type wakeStarter struct {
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
	cards          []string
}

func (f *wakeStarter) StartWake(ctx context.Context, project, login string, conversation int64, birth, text string, cards []string, cases ...int64) error {
	f.mu.Lock()
	f.calls = append(f.calls, wakeCall{project, login, conversation, birth, text, cases, cards})
	gone := f.gone[conversation]
	wait := f.block == project && f.release != nil
	err := f.err
	f.mu.Unlock()
	if wait {
		<-f.release
	}
	if gone {
		return fmt.Errorf("conversation %d is archived: %w", conversation, factoryd.ErrWakeVenueGone)
	}
	return err
}

func (f *wakeStarter) recorded() []wakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func (f *wakeStarter) setErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// wakeRig is one Waker over a store on a movable clock.
type wakeRig struct {
	w       *factoryd.Waker
	s       *factoryd.PGStore
	starter *wakeStarter
	clock   *time.Time
}

// wakeTables are the tables a rig empties before a test.
const wakeTables = "events, tasks, cases, chat_messages, chat_conversations, chat_watches, chat_timers, chat_wake_cursor, chat_wake_state, chat_intake, roadmap_pull"

// wakeProject is the one autonomous project wake-proj of sf/wake with the
// human sebastian.
func wakeProject() map[string]policy.ProjectConfig {
	return map[string]policy.ProjectConfig{
		"wake-proj": {Repository: "sf/wake", Autonomy: policy.AutonomyAutonomous, Notify: []string{"sebastian"}},
	}
}

// wakeStore opens the store database name emptied.
func wakeStore(t *testing.T, name string) *factoryd.PGStore {
	t.Helper()
	return pgStore(t, name, `TRUNCATE `+wakeTables+` CASCADE`)
}

// wakeNewRig opens the store database name and one Waker over projects (nil:
// wakeProject), then runs a first pass over no events, so every project's
// cursor is seeded before any event lands: no history wakes.
func wakeNewRig(t *testing.T, name string, projects map[string]policy.ProjectConfig) *wakeRig {
	t.Helper()
	s := wakeStore(t, name)
	if projects == nil {
		projects = wakeProject()
	}
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	r := &wakeRig{s: s, starter: &wakeStarter{}, clock: &now}
	r.w = &factoryd.Waker{
		Store: s, Start: r.starter,
		Now:     func() time.Time { return *r.clock },
		Current: func() policy.Version { return policy.Version{Tree: policy.Tree{Projects: projects}} },
	}
	r.drain(t)
	return r
}

// drain runs one pass and waits out the wake turns it started, so a test
// reads the store only after their bookkeeping landed.
func (r *wakeRig) drain(t *testing.T) {
	t.Helper()
	if err := r.w.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	r.w.Drain()
}

// advance moves the clock by d.
func (r *wakeRig) advance(d time.Duration) { *r.clock = r.clock.Add(d) }

// wakeClimb hands a case of task on repository with problem to rung 2 as the
// ladder does: the case open, rung 2's step in progress on it, and the
// case_climbed row that names the case. It returns the row's id.
func wakeClimb(t *testing.T, s *factoryd.PGStore, repository, task, problem string) int64 {
	t.Helper()
	id, _ := wakeClimbCase(t, s, repository, task, problem, factoryd.CaseOther)
	return id
}

// wakeClimbCase is wakeClimb of a case of kind; it returns the row's id and
// the case's id.
func wakeClimbCase(t *testing.T, s *factoryd.PGStore, repository, task, problem string, kind factoryd.CaseKind) (int64, int64) {
	t.Helper()
	ctx := t.Context()
	c, _, err := s.OpenCase(ctx, factoryd.Case{TaskID: task, Repository: repository, Kind: kind, StateKey: problem, Problem: problem})
	if err != nil {
		t.Fatalf("open the case: %v", err)
	}
	due := time.Now().Add(time.Hour)
	if _, err := s.StartRungStep(ctx, factoryd.CaseStep{CaseID: c.ID, Rung: 2, Actor: factoryd.ChatUser, Outcome: factoryd.StepInProgress, DueAt: &due}); err != nil {
		t.Fatalf("start rung 2's step: %v", err)
	}
	id, err := s.Record(ctx, kernel.Event{Repository: repository, TaskID: task, Kind: factoryd.EventCaseClimbed, Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd,
		Detail: map[string]any{"case_id": c.ID, "rung": 2, "kind": string(kind), "problem": problem}})
	if err != nil {
		t.Fatalf("record the climb: %v", err)
	}
	return id, c.ID
}

// wakeMove records a card's move, its status change, of task on repository
// through via, and returns the row's id.
func wakeMove(t *testing.T, s *factoryd.PGStore, repository, task, via string) int64 {
	t.Helper()
	id, err := s.Record(t.Context(), kernel.Event{Repository: repository, TaskID: task, Kind: factoryd.EventTaskStatus, Via: via})
	if err != nil {
		t.Fatalf("record the move: %v", err)
	}
	return id
}

// wakeCursorOf reads repository's wake cursor, 0 with none.
func wakeCursorOf(t *testing.T, s *factoryd.PGStore, repository string) int64 {
	t.Helper()
	c, err := s.WakeCursor(t.Context(), repository)
	if err != nil {
		t.Fatalf("read the wake cursor: %v", err)
	}
	return c
}

// wakeKeys reads repository's mark keys, sorted. No exported method lists
// them, so it reads the table.
func wakeKeys(t *testing.T, s *factoryd.PGStore, repository string) []string {
	t.Helper()
	rows, err := s.DB().QueryContext(t.Context(), `SELECT key FROM chat_wake_state WHERE repository = $1 ORDER BY key`, repository)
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

// wakeCaseMarks counts the marks of cases among keys.
func wakeCaseMarks(keys []string) int {
	return len(slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return !strings.HasPrefix(k, "case:") }))
}

// wakeSetCursor sets repository's cursor back to id. SetWakeCursor only moves
// the cursor forward, so this writes the row.
func wakeSetCursor(t *testing.T, s *factoryd.PGStore, repository string, id int64) {
	t.Helper()
	if _, err := s.DB().ExecContext(t.Context(), `UPDATE chat_wake_cursor SET event_id = $2 WHERE repository = $1`, repository, id); err != nil {
		t.Fatalf("set the cursor: %v", err)
	}
}

// wakeEventually polls cond for up to 15 s.
func wakeEventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never happened: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
