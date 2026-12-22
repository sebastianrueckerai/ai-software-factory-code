package messenger_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// wakeStarter records the wake turns the Waker starts.
type wakeStarter struct {
	mu    sync.Mutex
	calls []wakeCall
	err   error
	gone  map[int64]bool // conversations whose venue is gone: the wake refuses for good
}

type wakeCall struct {
	project, login string
	conversation   int64
	birth, text    string
	cases          []int64
}

func (f *wakeStarter) StartWake(ctx context.Context, project, login string, conversation int64, birth, text string, _ []string, cases ...int64) error {
	f.mu.Lock()
	f.calls = append(f.calls, wakeCall{project, login, conversation, birth, text, cases})
	gone := f.gone[conversation]
	err := f.err
	f.mu.Unlock()
	if gone {
		return fmt.Errorf("conversation %d is archived: %w", conversation, messenger.ErrWakeVenueGone)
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
	w       *messenger.Waker
	s       *messenger.Store
	starter *wakeStarter
	clock   *time.Time
}

// wakeProject is the one autonomous project wake-proj of sf/wake with the
// human sebastian.
func wakeProject() map[string]policy.ProjectConfig {
	return map[string]policy.ProjectConfig{
		"wake-proj": {Repository: "sf/wake", Autonomy: policy.AutonomyAutonomous, Notify: []string{"sebastian"}},
	}
}

// wakeNewRig opens the store and one Waker over projects (nil:
// wakeProject), then runs a first pass over no events, so every project's
// cursor is seeded before any event lands: no history wakes.
func wakeNewRig(t *testing.T, projects map[string]policy.ProjectConfig) *wakeRig {
	t.Helper()
	s := newStore(t)
	if projects == nil {
		projects = wakeProject()
	}
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	r := &wakeRig{s: s, starter: &wakeStarter{}, clock: &now}
	r.w = &messenger.Waker{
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
func wakeClimb(t *testing.T, s *messenger.Store, repository, task, problem string) int64 {
	t.Helper()
	id, _ := wakeClimbCase(t, s, repository, task, problem, casekinds.CaseOther)
	return id
}

// wakeClimbCase is wakeClimb of a case of kind; it returns the row's id and
// the case's id.
func wakeClimbCase(t *testing.T, s *messenger.Store, repository, task, problem string, kind casekinds.CaseKind) (int64, int64) {
	t.Helper()
	ctx := t.Context()
	c, _, err := s.OpenCase(ctx, cases.Case{TaskID: task, Repository: repository, Kind: kind, StateKey: problem, Problem: problem})
	if err != nil {
		t.Fatalf("open the case: %v", err)
	}
	due := time.Now().Add(time.Hour)
	if _, err := s.StartRungStep(ctx, cases.CaseStep{CaseID: c.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepInProgress, DueAt: &due}); err != nil {
		t.Fatalf("start rung 2's step: %v", err)
	}
	id, err := s.Record(ctx, kernel.Event{Repository: repository, TaskID: task, Kind: kernel.EventCaseClimbed, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
		Detail: map[string]any{"case_id": c.ID, "rung": 2, "kind": string(kind), "problem": problem}})
	if err != nil {
		t.Fatalf("record the climb: %v", err)
	}
	return id, c.ID
}

// wakeMove records a card's move, its status change, of task on repository
// through via to waiting-human, a move that wakes a watcher, and returns the
// row's id.
func wakeMove(t *testing.T, s *messenger.Store, repository, task, via string) int64 {
	t.Helper()
	return wakeMoveTo(t, s, repository, task, via, "waiting-human", "")
}

// wakeMoveTo records task's move to status at gate.
func wakeMoveTo(t *testing.T, s *messenger.Store, repository, task, via, status, gate string) int64 {
	t.Helper()
	id, err := s.Record(t.Context(), kernel.Event{Repository: repository, TaskID: task, Kind: kernel.EventTaskStatus, Via: via,
		Detail: map[string]any{"status": status, "gate": gate}})
	if err != nil {
		t.Fatalf("record the move: %v", err)
	}
	return id
}

// wakeCursorOf reads repository's wake cursor, 0 with none.
func wakeCursorOf(t *testing.T, s *messenger.Store, repository string) int64 {
	t.Helper()
	c, err := s.WakeCursor(t.Context(), repository)
	if err != nil {
		t.Fatalf("read the wake cursor: %v", err)
	}
	return c
}

// wakeKeys reads repository's mark keys, sorted. No exported method lists
// them, so it reads the table.
func wakeKeys(t *testing.T, s *messenger.Store, repository string) []string {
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

// wakeSetCursor sets repository's cursor back to id. SetWakeCursor only moves
// the cursor forward, so this writes the row.
func wakeSetCursor(t *testing.T, s *messenger.Store, repository string, id int64) {
	t.Helper()
	if _, err := s.DB().ExecContext(t.Context(), `UPDATE chat_wake_cursor SET event_id = $2 WHERE repository = $1`, repository, id); err != nil {
		t.Fatalf("set the cursor: %v", err)
	}
}

// newStore is a fresh database behind the messenger's store.
func newStore(t *testing.T) *messenger.Store {
	return &messenger.Store{PGStore: factorydtest.Store(t, "messenger")}
}
