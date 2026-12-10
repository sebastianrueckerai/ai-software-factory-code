package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// freezeStore is the fakeStore with the freeze watcher's reads: the
// gateway's class_frozen and class_resumed rows and the cursor table.
type freezeStore struct {
	*fakeStore
	rows         []FreezeEvent
	storedCursor int64
	// failFace fails a face's write
	failFace bool
	// failFrozen is how many reads of a class's frozen cards still fail
	failFrozen int
	// failStandingAt and failHeldAt fail the read of the standing freezes
	// and of the held resumes once, when the stored cursor has reached
	// that row; 0 fails none
	failStandingAt, failHeldAt int64
	// woken are the class_resumed rows whose wake is recorded
	woken map[int64]bool
	// fault counts the store's writes and fails one; nil counts none
	fault *freezeFault
}

// freezeFault numbers the store's writes and Forgejo's calls of a run and
// fails the one numbered at, once: the fault dimension of the state table.
type freezeFault struct {
	mu    sync.Mutex
	at    int
	ops   []string
	fired bool
	// after fails a Forgejo call that changes something after its effect:
	// Forgejo took the call and its answer is lost. owed is that failure,
	// due when the call ends.
	after, owed bool
	// paused counts nothing: a webhook's own writes and calls
	paused bool
}

// fail counts op and reports whether it is the one to fail.
func (f *freezeFault) fail(op string) bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.paused {
		return false
	}
	f.ops = append(f.ops, op)
	if len(f.ops) == f.at {
		f.fired = true
		return true
	}
	return false
}

// write counts one store write, a whole method as a transaction is, and
// fails it before it changes anything when it is the fault's.
func (s *freezeStore) write(op string) error {
	if s.fault.fail(op) {
		return errors.New("the store is away")
	}
	return nil
}

func (s *freezeStore) SetObjective(ctx context.Context, id, objective string) error {
	if s.failFace {
		return errors.New("the store is away")
	}
	if err := s.write("SetObjective"); err != nil {
		return err
	}
	return s.fakeStore.SetObjective(ctx, id, objective)
}

func (s *freezeStore) EndFreezeCard(ctx context.Context, t Task, face, comment string, said Moments) (bool, error) {
	if err := s.write("EndFreezeCard"); err != nil {
		return false, err
	}
	return s.fakeStore.EndFreezeCard(ctx, t, face, comment, said)
}

func (s *freezeStore) ReopenFreezeCard(ctx context.Context, t Task, face, comment string, ask HumanAsk) (string, error) {
	if err := s.write("ReopenFreezeCard"); err != nil {
		return "", err
	}
	return s.fakeStore.ReopenFreezeCard(ctx, t, face, comment, ask)
}

func (s *freezeStore) FaceFreezeCard(ctx context.Context, taskID, face, info string, said Moments) error {
	if s.failFace {
		return errors.New("the store is away")
	}
	if err := s.write("FaceFreezeCard"); err != nil {
		return err
	}
	return s.fakeStore.FaceFreezeCard(ctx, taskID, face, info, said)
}

func (s *freezeStore) AskFreezeCard(ctx context.Context, t Task, face string, ask HumanAsk) error {
	if err := s.write("AskFreezeCard"); err != nil {
		return err
	}
	return s.fakeStore.AskFreezeCard(ctx, t, face, ask)
}

func (s *freezeStore) SettleFreezeReopen(ctx context.Context, taskID string, issue int64) error {
	if err := s.write("SettleFreezeReopen"); err != nil {
		return err
	}
	return s.fakeStore.SettleFreezeReopen(ctx, taskID, issue)
}

func (s *freezeStore) TransitionTask(ctx context.Context, id string, from []string, to string) error {
	if err := s.write("TransitionTask to " + to); err != nil {
		return err
	}
	return s.fakeStore.TransitionTask(ctx, id, from, to)
}

func (s *freezeStore) InsertIntakeEvent(ctx context.Context, e IntakeEvent) (int64, error) {
	if err := s.write("InsertIntakeEvent " + e.Kind); err != nil {
		return 0, err
	}
	return s.fakeStore.InsertIntakeEvent(ctx, e)
}

func (s *freezeStore) ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error {
	if err := s.write("ConfirmFactoryClose"); err != nil {
		return err
	}
	return s.fakeStore.ConfirmFactoryClose(ctx, taskID, issue)
}

func (s *freezeStore) CreateTask(ctx context.Context, t Task) error {
	if err := s.write("CreateTask"); err != nil {
		return err
	}
	return s.fakeStore.CreateTask(ctx, t)
}

func (s *freezeStore) FreezeEvents(ctx context.Context) ([]FreezeEvent, int64, error) {
	var out []FreezeEvent
	newest := s.storedCursor
	for _, ev := range s.rows {
		if ev.ID > s.storedCursor {
			out = append(out, ev)
			newest = max(newest, ev.ID)
		}
	}
	return out, newest, nil
}

func (s *freezeStore) StandingFreezes(ctx context.Context) ([]FreezeEvent, error) {
	if s.failStandingAt > 0 && s.storedCursor >= s.failStandingAt {
		s.failStandingAt = 0
		return nil, errors.New("the store is away")
	}
	armed := map[string][]FreezeEvent{}
	for _, ev := range s.rows {
		switch {
		case ev.ID > s.storedCursor:
		case ev.Kind == "class_resumed":
			delete(armed, ev.Class)
		case ev.Kind == "class_frozen":
			armed[ev.Class] = append(armed[ev.Class], ev)
		}
	}
	var out []FreezeEvent
	for _, arms := range armed {
		newest := slices.MaxFunc(arms, func(a, b FreezeEvent) int { return cmp.Compare(a.ID, b.ID) })
		newest.TaskID = ""
		seen := map[string]bool{}
		for _, arm := range arms {
			if !seen[arm.Repository] {
				seen[arm.Repository] = true
				ev := newest
				ev.Repository = arm.Repository
				out = append(out, ev)
			}
		}
	}
	slices.SortFunc(out, func(a, b FreezeEvent) int {
		return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Repository, b.Repository))
	})
	return out, nil
}

// HeldResumes lists the class_resumed rows that are the newest row of
// their class at the cursor and whose wake is not recorded, as the store's
// read does.
func (s *freezeStore) HeldResumes(ctx context.Context) ([]FreezeEvent, error) {
	if s.failHeldAt > 0 && s.storedCursor >= s.failHeldAt {
		s.failHeldAt = 0
		return nil, errors.New("the store is away")
	}
	newest := map[string]FreezeEvent{}
	for _, ev := range s.rows {
		if ev.ID <= s.storedCursor && ev.ID > newest[ev.Class].ID {
			newest[ev.Class] = ev
		}
	}
	var out []FreezeEvent
	for _, ev := range newest {
		if ev.Kind == "class_resumed" && !s.woken[ev.ID] {
			out = append(out, ev)
		}
	}
	slices.SortFunc(out, func(a, b FreezeEvent) int { return cmp.Compare(a.ID, b.ID) })
	return out, nil
}

func (s *freezeStore) RecordFreezeWake(ctx context.Context, resumed FreezeEvent) error {
	if err := s.write("RecordFreezeWake"); err != nil {
		return err
	}
	if s.woken == nil {
		s.woken = map[int64]bool{}
	}
	s.woken[resumed.ID] = true
	return nil
}

func (s *freezeStore) SetFreezeCursor(ctx context.Context, cursor int64) error {
	if err := s.write("SetFreezeCursor"); err != nil {
		return err
	}
	s.storedCursor = cursor
	return nil
}

// ListTasksByStatus refuses: the freeze watcher reads its cards by their
// source (FreezeCards), never by a scan of every card in a status.
func (s *freezeStore) ListTasksByStatus(context.Context, string) ([]Task, error) {
	return nil, errors.New("the freeze watcher scanned every card in a status: it reads its cards by their source, FreezeCards")
}

// ListFrozenCards lists the fake's running and queued cards whose classes
// hold class, in every repository, in id order, as the store's read does.
func (s *freezeStore) ListFrozenCards(ctx context.Context, class string) ([]Task, error) {
	if s.failFrozen > 0 {
		s.failFrozen--
		return nil, errors.New("the store is away")
	}
	var out []Task
	for _, id := range slices.Sorted(maps.Keys(s.tasks)) {
		if t := s.tasks[id]; slices.Contains(t.RequiredCapabilities, class) && slices.Contains([]string{"running", "queued"}, t.Status) {
			out = append(out, t)
		}
	}
	return out, nil
}

// freezeWatcher is a watcher with a fixed clock over store, under a policy
// whose big and small classes name the zai provider and whose plain class
// names none.
func freezeWatcher(store *freezeStore, forgejo *Forgejo, now *time.Time) *FreezeCard {
	doc := policy.Document{Waits: policy.Waits{ProviderLimit: 24 * time.Hour},
		Classes:        map[string]policy.Class{"big": {Provider: "zai"}, "small": {Provider: "zai"}, "plain": {}},
		ProviderLimits: map[string]policy.ProviderLimit{"zai": {TZ: "Asia/Singapore"}}}
	store.fakeStore.now = func() time.Time { return *now }
	store.fakeStore.chainNow = store.fakeStore.now
	return &FreezeCard{Store: store, Forgejo: forgejo, Now: func() time.Time { return *now },
		Current: func() policy.Version { return policy.Version{Tree: policy.Tree{Document: doc}} }}
}

// One hold on the big class with nine frozen cards files one freeze card at once. It names the words, the
// countdown and the count, holds no slot and asks nothing. A re-arm updates it, a self-resume closes it
// after five minutes, and past waits.provider_limit only the freeze card asks.
func TestFreezeCardOnePerClass(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	repo := Repo{Owner: "sf", Name: "acme"}
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	const words = "free quota exhausted, resets 2026-11-22 01:04:50"
	// nine cards of the big class, all waiting on the freeze
	for i := 0; i < 9; i++ {
		if err := store.CreateTask(ctx, Task{ID: string(rune('a' + i)), Kind: "agent", Track: policy.TrackDirect, Status: "running",
			Repository: repo.String(), RequiredCapabilities: []string{"big"}}); err != nil {
			t.Fatal(err)
		}
	}
	// the hold arms at 12:00, the reset five hours out: the card files at once
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: repo.String(), At: base, Kind: "class_frozen",
		Class: "big", Reset: base.Add(4*time.Hour + 59*time.Minute).Format(time.RFC3339), Words: words})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fj.issues) != 1 || len(store.tasks) != 10 {
		t.Fatalf("issues %d, tasks %d, want 1 and 10", len(fj.issues), len(store.tasks))
	}
	var card Task
	for _, c := range store.tasks {
		if c.Source == SourceFreezeCard {
			card = c
		}
	}
	if card.ID == "" || card.Kind != "human" || card.Status != "waiting-human" || card.AdmittedAt != nil {
		t.Fatalf("freeze card = %+v, want a waiting human card that holds no slot", card)
	}
	for _, want := range []string{"Model calls of the big class froze at the provider's limit", "Class: big", words, "in 4h 59m", "9 cards of the class wait"} {
		if !strings.Contains(fj.issues[0], want) {
			t.Errorf("the card's face lacks %q:\n%s", want, fj.issues[0])
		}
	}
	if got := fj.labels[card.IssueNumber]; !slices.Equal(got, []string{"human", "state/waiting-human"}) {
		t.Errorf("labels = %v", got)
	}
	// the card asks once, with its filing, and the work cards ask nothing
	if asks := freezeAsks(t, store); asks[card.ID] != 1 || len(asks) != 1 {
		t.Fatalf("the asks = %v, want the freeze card's one", asks)
	}
	// a re-arm with a later reset updates the same card, no second card
	now = base.Add(time.Hour)
	store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: repo.String(), At: now, Kind: "class_frozen",
		Class: "big", Reset: now.Add(8*time.Hour + 59*time.Minute).Format(time.RFC3339), Words: words})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fj.issues) != 1 {
		t.Fatalf("the re-arm filed a second card: %d issues", len(fj.issues))
	}
	if updated, _, _ := store.Task(ctx, card.ID); !strings.Contains(updated.Objective, "in 8h 59m") {
		t.Errorf("the re-arm left the face stale:\n%s", updated.Objective)
	}
	// a self-resume: the held time on the face, then five minutes, then the
	// card closes on its own
	now = base.Add(90 * time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 3, Repository: repo.String(), At: now, Kind: "class_resumed",
		Class: "big", Reset: now.Format(time.RFC3339)})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	resumed, _, _ := store.Task(ctx, card.ID)
	if resumed.Status != "waiting-human" || !strings.Contains(resumed.Objective, "the freeze held 1h 30m") {
		t.Fatalf("after the resume the card =\n%s", resumed.Objective)
	}
	now = now.Add(4 * time.Minute)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if t2, _, _ := store.Task(ctx, card.ID); t2.Status != "waiting-human" {
		t.Fatalf("the card closed %s early", now)
	}
	now = now.Add(2 * time.Minute)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if t2, _, _ := store.Task(ctx, card.ID); t2.Status != "done" {
		t.Fatalf("the card stands %s, want closed five minutes after the resume", now)
	}
	if !slices.Contains(fj.closed, card.IssueNumber) {
		t.Errorf("issue #%d stands open", card.IssueNumber)
	}
	// a freeze held past waits.provider_limit: the freeze card alone speaks,
	// once, and no work card asks
	now = base.Add(2 * time.Hour)
	store.rows = append(store.rows, FreezeEvent{ID: 4, Repository: repo.String(), At: now, Kind: "class_frozen",
		Class: "big", Reset: now.Add(30 * time.Hour).Format(time.RFC3339), Words: words})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fj.issues) != 2 {
		t.Fatalf("issues %d, want the new hold's card", len(fj.issues))
	}
	now = now.Add(25 * time.Hour)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	asks := 0
	for _, c := range fj.comments {
		if !strings.Contains(c, "The provider's limit has held the ") {
			continue
		}
		asks++
		for _, want := range []string{"Add a second model the class can fall back on", "switch the class's model", "keep waiting"} {
			if !strings.Contains(c, want) {
				t.Errorf("the ask lacks %q: %s", want, c)
			}
		}
	}
	if asks != 1 {
		t.Fatalf("the freeze card asked %d times, want once", asks)
	}
	spoken, _, _ := store.Task(ctx, card2ID(store, repo))
	if !strings.Contains(spoken.Objective, "Add a second model") {
		t.Errorf("the ask is not on the card's face:\n%s", spoken.Objective)
	}
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	freezeAsks(t, store)
}

// The retry press closes the class's own card at once, with no five-minute grace. After it, a first
// success keeps the card closed and a first dated refusal re-arms the same card with no ask.
func TestFreezeCardCloseOnRetry(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	repo := Repo{Owner: "sf", Name: "acme"}
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	const words = "free quota exhausted, resets 2026-11-22 01:04:50"
	// the big hold arms: the card files
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: repo.String(), At: base, Kind: "class_frozen",
		Class: "big", Reset: base.Add(4*time.Hour + 59*time.Minute).Format(time.RFC3339), Words: words})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	// a neighbouring class's card stands open beside it: the big press
	// leaves it, the whole-line Class match telling the classes apart
	neighbour := Task{ID: "nb", Kind: "human", Status: "waiting-human", RiskClass: "standard", Repository: repo.String(),
		Source: SourceFreezeCard, Author: "factory-agent",
		Objective: "Model calls of the bigv2 class froze at the provider's limit\n\nClass: bigv2\n\nbody"}
	if err := store.CreateTask(ctx, neighbour); err != nil {
		t.Fatal(err)
	}
	var card Task
	for _, c := range store.tasks {
		if c.Source == SourceFreezeCard && objectiveHasClassLine(c.Objective, "big") {
			card = c
		}
	}
	if card.ID == "" || card.ID == neighbour.ID {
		t.Fatal("the big class's freeze card did not file")
	}
	// the retry press: the card closes at once, no five-minute wait, and
	// only the big class's card closes
	if err := w.CloseOnRetry(ctx, repo.String(), "big", "sebastian"); err != nil {
		t.Fatal(err)
	}
	closed, _, _ := store.Task(ctx, card.ID)
	if closed.Status != "done" {
		t.Fatalf("after the press the card stands %s, want done at once", closed.Status)
	}
	if !slices.Contains(fj.closed, card.IssueNumber) {
		t.Errorf("issue #%d stands open after the press", card.IssueNumber)
	}
	if nb, _, _ := store.Task(ctx, neighbour.ID); nb.Status != "waiting-human" {
		t.Errorf("the press closed bigv2's card too: %s", nb.Status)
	}
	// a second press is quiet: no open card stands
	if err := w.CloseOnRetry(ctx, repo.String(), "big", "sebastian"); err != nil {
		t.Fatalf("the second press: %v", err)
	}
	if n := len(fj.closed); n != 1 {
		t.Errorf("%d issues closed, want the one", n)
	}
	// a first success after the press: the card stays closed on
	// class_resumed, no second card
	now = base.Add(time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: repo.String(), TaskID: card.ID, At: now, Kind: "class_resumed",
		Class: "big", Reset: now.Format(time.RFC3339)})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if kept, _, _ := store.Task(ctx, card.ID); kept.Status != "done" {
		t.Fatalf("the success reopened the card: %s", kept.Status)
	}
	if len(fj.issues) != 1 {
		t.Fatalf("issues %d, want the one card", len(fj.issues))
	}
	// a first dated refusal after the press: the hold re-arms and the same
	// card updates — no second card, no ask
	now = base.Add(2 * time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 3, Repository: repo.String(), At: now, Kind: "class_frozen",
		Class: "big", Reset: now.Add(8*time.Hour + 59*time.Minute).Format(time.RFC3339), Words: words})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fj.issues) != 1 {
		t.Fatalf("the refusal filed a second card: %d issues", len(fj.issues))
	}
	rearmed, _, _ := store.Task(ctx, card.ID)
	if rearmed.Status != "waiting-human" || !strings.Contains(rearmed.Objective, "in 8h 59m") {
		t.Fatalf("the re-arm left the card =\n%s", rearmed.Objective)
	}
	if !slices.ContainsFunc(fj.comments, func(c string) bool { return strings.Contains(c, "holds the class again after the retry") }) {
		t.Errorf("the re-arm said nothing: comments %q", fj.comments)
	}
	// the reopened card stands in Needs you again, so it asks again
	if asks := freezeAsks(t, store); asks[card.ID] != 2 {
		t.Fatalf("the asks = %v, want the reopened card's second", asks)
	}
	// the withdrawn ask keeps what it knew: only the new ask holds the new reset
	var infos []string
	for _, e := range store.events {
		if e.TaskID == card.ID && e.Kind == EventQuestionAsked {
			infos = append(infos, e.Detail["info"].(string))
		}
	}
	if !strings.Contains(infos[0], "in 4h 59m") || strings.Contains(infos[0], "in 8h 59m") || !strings.Contains(infos[1], "in 8h 59m") {
		t.Fatalf("the first ask knows:\n%s\nand the second:\n%s\nwant the first reset in the first and the new one in the second alone", infos[0], infos[1])
	}
	// and the re-armed card still closes five minutes after a resume
	now = base.Add(3 * time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 4, Repository: repo.String(), At: now, Kind: "class_resumed",
		Class: "big", Reset: now.Format(time.RFC3339)})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(freezeResumeHold)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if done, _, _ := store.Task(ctx, card.ID); done.Status != "done" {
		t.Fatalf("the re-armed card stands %s after its hold, want closed", done.Status)
	}
}

// A restart between the retry press and the probe's answer loses nothing. A fresh watcher adopts the done
// card as closed, so a success keeps it done and a dated refusal re-arms it. A card that ended on a
// self-resume still gets a new card for a new hold.
func TestFreezeCardCloseSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	repo := Repo{Owner: "sf", Name: "acme"}
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	const words = "free quota exhausted, resets 2026-11-22 01:04:50"
	// the hold arms: the card files
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: repo.String(), At: base, Kind: "class_frozen",
		Class: "big", Reset: base.Add(4*time.Hour + 59*time.Minute).Format(time.RFC3339), Words: words})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	var card Task
	for _, c := range store.tasks {
		if c.Source == SourceFreezeCard && objectiveHasClassLine(c.Objective, "big") {
			card = c
		}
	}
	if card.ID == "" {
		t.Fatal("the big class's freeze card did not file")
	}
	// the retry press closes it at once, then factoryd restarts: a fresh
	// watcher over the same store, no memory of the press
	if err := w.CloseOnRetry(ctx, repo.String(), "big", "sebastian"); err != nil {
		t.Fatal(err)
	}
	if closed, _, _ := store.Task(ctx, card.ID); closed.Status != "done" {
		t.Fatalf("after the press the card stands %s, want done", closed.Status)
	}
	w2 := freezeWatcher(store, forgejo, &now)
	// a first success after the restart: the card keeps closed
	now = base.Add(time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: repo.String(), TaskID: card.ID, At: now, Kind: "class_resumed",
		Class: "big", Reset: now.Format(time.RFC3339)})
	if err := w2.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if kept, _, _ := store.Task(ctx, card.ID); kept.Status != "done" {
		t.Fatalf("the success after the restart reopened the card: %s", kept.Status)
	}
	// a first dated refusal after the restart: the same card re-arms —
	// no second card, no ask
	now = base.Add(2 * time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 3, Repository: repo.String(), At: now, Kind: "class_frozen",
		Class: "big", Reset: now.Add(8*time.Hour + 59*time.Minute).Format(time.RFC3339), Words: words})
	if err := w2.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fj.issues) != 1 {
		t.Fatalf("the refusal after the restart filed a second card: %d issues", len(fj.issues))
	}
	rearmed, _, _ := store.Task(ctx, card.ID)
	if rearmed.Status != "waiting-human" || !strings.Contains(rearmed.Objective, "in 8h 59m") {
		t.Fatalf("the re-arm after the restart left the card %s:\n%s", rearmed.Status, rearmed.Objective)
	}
	if len(fj.closed) != 2 {
		t.Errorf("%d issue patches, want the press's close and the re-arm's reopen", len(fj.closed))
	}
	if !slices.ContainsFunc(fj.comments, func(c string) bool { return strings.Contains(c, "holds the class again after the retry") }) {
		t.Errorf("the re-arm after the restart said nothing: comments %q", fj.comments)
	}
	if asks := freezeAsks(t, store); asks[card.ID] != 2 {
		t.Fatalf("the asks = %v, want the reopened card's second", asks)
	}
	// a self-closed card ended its episode: after another restart a new
	// hold files its own card, the done one is not adopted
	now = base.Add(3 * time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 4, Repository: repo.String(), At: now, Kind: "class_resumed",
		Class: "big", Reset: now.Format(time.RFC3339)})
	if err := w2.Check(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(freezeResumeHold)
	if err := w2.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if done, _, _ := store.Task(ctx, card.ID); done.Status != "done" {
		t.Fatalf("the re-armed card stands %s after its hold, want closed", done.Status)
	}
	w3 := freezeWatcher(store, forgejo, &now)
	now = now.Add(time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 5, Repository: repo.String(), At: now, Kind: "class_frozen",
		Class: "big", Reset: now.Add(2 * time.Hour).Format(time.RFC3339), Words: words})
	if err := w3.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fj.issues) != 2 {
		t.Fatalf("the new hold after a self-close reused the done card: %d issues", len(fj.issues))
	}
	fresh, _, _ := store.Task(ctx, card.ID)
	if fresh.Status != "done" || !strings.Contains(fresh.Objective, freezeResumedSentence) {
		t.Fatalf("the self-closed card was reopened: %s\n%s", fresh.Status, fresh.Objective)
	}
}

// card2ID is the second freeze card's id, the one the new hold filed.
func card2ID(store *freezeStore, repo Repo) string {
	for _, t := range store.tasks {
		if t.Source == SourceFreezeCard && t.Repository == repo.String() && t.Status == "waiting-human" {
			return t.ID
		}
	}
	return ""
}

// findCard matches the whole Class line: a class_frozen for big-pro
// leaves big's card alone and updates big-pro's own, even across a
// restart whose watcher adopts the open cards afresh.
func TestFreezeCardClassMatchIsWholeLine(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	repo := Repo{Owner: "sf", Name: "acme"}
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	// big's hold arms and files its card
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: repo.String(), At: base, Kind: "class_frozen",
		Class: "big", Reset: base.Add(4 * time.Hour).Format(time.RFC3339), Words: "big frozen"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fj.issues) != 1 {
		t.Fatalf("issues %d, want one", len(fj.issues))
	}
	// the row's stamp the later watchers read frozenAt from
	big, _, _ := store.Task(ctx, cardOfClass(store, repo, "big"))
	big.CreatedAt = base
	store.tasks[big.ID] = big
	// big-pro's hold arms: a fresh watcher adopts the open cards afresh,
	// and big's card must not be mistaken for big-pro's
	now = base.Add(time.Minute)
	w2 := freezeWatcher(store, forgejo, &now)
	store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: repo.String(), At: now, Kind: "class_frozen",
		Class: "big-pro", Reset: now.Add(4 * time.Hour).Format(time.RFC3339), Words: "big-pro frozen"})
	if err := w2.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fj.issues) != 2 {
		t.Fatalf("issues %d, want big-pro's own card beside big's", len(fj.issues))
	}
	big, _, _ = store.Task(ctx, cardOfClass(store, repo, "big"))
	bigPro, _, _ := store.Task(ctx, cardOfClass(store, repo, "big-pro"))
	if !strings.Contains(big.Objective, "Class: big\n") || strings.Contains(big.Objective, "big-pro") {
		t.Fatalf("big's card was touched by big-pro's hold:\n%s", big.Objective)
	}
	if !strings.Contains(bigPro.Objective, "Class: big-pro\n") {
		t.Fatalf("big-pro's card lacks its class:\n%s", bigPro.Objective)
	}
	// big-pro's hold re-arms with a later reset: its own card updates, big's stays stale
	now = base.Add(2 * time.Minute)
	w3 := freezeWatcher(store, forgejo, &now)
	store.rows = append(store.rows, FreezeEvent{ID: 3, Repository: repo.String(), At: now, Kind: "class_frozen",
		Class: "big-pro", Reset: now.Add(8*time.Hour + 59*time.Minute).Format(time.RFC3339), Words: "big-pro frozen"})
	if err := w3.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fj.issues) != 2 {
		t.Fatalf("issues %d, want no third card", len(fj.issues))
	}
	if updated, _, _ := store.Task(ctx, bigPro.ID); !strings.Contains(updated.Objective, "in 8h 59m") {
		t.Errorf("big-pro's face stayed stale:\n%s", updated.Objective)
	}
	if again, _, _ := store.Task(ctx, big.ID); strings.Contains(again.Objective, "in 8h 59m") || again.Objective != big.Objective {
		t.Errorf("big's card changed under big-pro's re-arm:\n%s", again.Objective)
	}
}

// cardOfClass is the open freeze card a class's hold filed.
func cardOfClass(store *freezeStore, repo Repo, class string) string {
	marker := "Class: " + class + "\n"
	for _, t := range store.tasks {
		if t.Source == SourceFreezeCard && t.Repository == repo.String() && strings.Contains(t.Objective, marker) {
			return t.ID
		}
	}
	return ""
}

// A restart between the persisted resume cursor and the five-minute
// close: a fresh watcher over the same store reads the close stamp off
// the resumed card's face and closes the card at its five-minute mark.
func TestFreezeCardRestartAfterResumeClosesIt(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	repo := Repo{Owner: "sf", Name: "acme"}
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: repo.String(), At: base, Kind: "class_frozen",
		Class: "big", Reset: base.Add(4 * time.Hour).Format(time.RFC3339), Words: "big frozen"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	card, _, _ := store.Task(ctx, cardOfClass(store, repo, "big"))
	// the row's stamp the restarted watcher reads frozenAt from
	card.CreatedAt = base
	store.tasks[card.ID] = card
	// the class resumes on its own: the face names the close stamp
	now = base.Add(90 * time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: repo.String(), At: now, Kind: "class_resumed",
		Class: "big", Reset: now.Format(time.RFC3339)})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	resumed, _, _ := store.Task(ctx, card.ID)
	if !strings.Contains(resumed.Objective, "The card closes itself at "+stamp(now.Add(freezeResumeHold))) {
		t.Fatalf("the resumed face lacks its close stamp:\n%s", resumed.Objective)
	}
	// the restart: a fresh watcher, six minutes after the resume
	now = now.Add(6 * time.Minute)
	w2 := freezeWatcher(store, forgejo, &now)
	if err := w2.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if t2, _, _ := store.Task(ctx, card.ID); t2.Status != "done" {
		t.Fatalf("the card stands %s after the restart, want closed at its five-minute mark", t2.Status)
	}
	if !slices.Contains(fj.closed, card.IssueNumber) {
		t.Errorf("issue #%d stands open", card.IssueNumber)
	}
}

// A restart mid-freeze: a fresh watcher over the same store re-seeds the
// class from the card's row and face, so past waits.provider_limit the
// one-time ask fires exactly once.
func TestFreezeCardRestartMidFreezeSpeaksOnce(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	repo := Repo{Owner: "sf", Name: "acme"}
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: repo.String(), At: base, Kind: "class_frozen",
		Class: "big", Reset: base.Add(30 * time.Hour).Format(time.RFC3339), Words: "big frozen"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	card, _, _ := store.Task(ctx, cardOfClass(store, repo, "big"))
	// the row's stamp the restart reads frozenAt from
	card.CreatedAt = base
	store.tasks[card.ID] = card
	// the restart: a fresh watcher a day later, no events behind the cursor
	now = base.Add(25 * time.Hour)
	w2 := freezeWatcher(store, forgejo, &now)
	if err := w2.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := w2.Check(ctx); err != nil {
		t.Fatal(err)
	}
	asks := 0
	for _, c := range fj.comments {
		if strings.Contains(c, "The provider's limit has held the ") {
			asks++
		}
	}
	if asks != 1 {
		t.Fatalf("the freeze card asked %d times after the restart, want once", asks)
	}
	spoken, _, _ := store.Task(ctx, card.ID)
	if !strings.Contains(spoken.Objective, "Add a second model") {
		t.Errorf("the ask is not on the card's face:\n%s", spoken.Objective)
	}
	freezeAsks(t, store)
}

// A restart mid-freeze adopts the reset on the card's face. The same reset again neither rewrites the
// face nor comments a re-arm, the provider's words naming other resets do not confuse the read, and a
// new reset still re-arms the card.
func TestFreezeCardRestartKeepsTheResetOnItsFace(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	const words = "quota exhausted. The class resets at 2026-11-21T12:30:00Z (in 0h 30m).\nThe class resets at 2026-11-21T13:00:00Z (in 1h 00m)."
	arm := func(reset time.Time) {
		store.rows = append(store.rows, FreezeEvent{ID: int64(len(store.rows) + 1), Repository: "sf/acme", At: now, Kind: "class_frozen",
			Class: "big", Reset: reset.Format(time.RFC3339), Words: words})
	}
	arm(base.Add(5 * time.Hour))
	if err := freezeWatcher(store, forgejo, &now).Check(ctx); err != nil {
		t.Fatal(err)
	}
	card, _, _ := store.Task(ctx, cardOfClass(store, Repo{Owner: "sf", Name: "acme"}, "big"))
	// the row's stamp the restart reads frozenAt from
	card.CreatedAt = base
	store.tasks[card.ID] = card
	now = base.Add(10 * time.Minute)
	w := freezeWatcher(store, forgejo, &now)
	arm(base.Add(5 * time.Hour))
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := store.Task(ctx, card.ID); got.Objective != card.Objective || len(fj.comments) != 0 {
		t.Fatalf("the same reset after the restart rewrote the face or commented: comments %q, face:\n%s", fj.comments, got.Objective)
	}
	arm(base.Add(6 * time.Hour))
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := store.Task(ctx, card.ID); !strings.Contains(got.Objective, "in 5h 50m") || len(fj.comments) != 1 ||
		!strings.Contains(fj.comments[0], "The provider's limit holds the class longer: at 2026-11-21T12:10:00Z it named the reset 2026-11-21T18:00:00Z") {
		t.Fatalf("the new reset after the restart: comments %q, face:\n%s", fj.comments, got.Objective)
	}
}

// An arm for a repository the watcher holds without its card adopts the open card and the reset on its
// face from the store. An arm that repeats that reset re-arms nothing and adds no comment.
func TestFreezeCardArmAdoptsTheResetOfTheOpenCard(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	reset := base.Add(5 * time.Hour).Format(time.RFC3339)
	arm := func() {
		store.rows = append(store.rows, FreezeEvent{ID: int64(len(store.rows) + 1), Repository: "sf/acme", At: now, Kind: "class_frozen",
			Class: "big", Reset: reset, Words: "free quota exhausted"})
	}
	arm()
	if err := freezeWatcher(store, forgejo, &now).Check(ctx); err != nil {
		t.Fatal(err)
	}
	card, _, _ := store.Task(ctx, cardOfClass(store, Repo{Owner: "sf", Name: "acme"}, "big"))
	card.CreatedAt = base
	store.tasks[card.ID] = card
	now = base.Add(10 * time.Minute)
	w := freezeWatcher(store, forgejo, &now)
	w.classes = map[string]*freezeClass{"sf/acme/big": {repo: "sf/acme", class: "big"}}
	arm()
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := store.Task(ctx, card.ID); got.Objective != card.Objective || len(fj.comments) != 0 || w.classes["sf/acme/big"].taskID != card.ID {
		t.Fatalf("the adopting arm: memory %+v, comments %q, face:\n%s", w.classes["sf/acme/big"], fj.comments, got.Objective)
	}
}

// The gateway writes one class_resumed for a lapsed hold, on one repository. It resumes the open card of
// every repository that holds the class: each face shows the held time, then each closes after five minutes.
func TestFreezeCardSelfResumeClosesEveryRepositorysCard(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	const words = "free quota exhausted, resets 2026-11-22 01:04:50"
	for i, repo := range []string{"sf/acme", "sf/other"} {
		store.rows = append(store.rows, FreezeEvent{ID: int64(i + 1), Repository: repo, At: base, Kind: "class_frozen",
			Class: "big", Reset: base.Add(time.Duration(5+i) * time.Hour).Format(time.RFC3339), Words: words})
	}
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	cards := map[string]Task{}
	for _, c := range store.tasks {
		if c.Source == SourceFreezeCard {
			cards[c.Repository] = c
		}
	}
	if len(cards) != 2 || len(fj.issues) != 2 {
		t.Fatalf("freeze cards = %+v over %d issues, want one in each repository", cards, len(fj.issues))
	}
	now = base.Add(90 * time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 3, Repository: "sf/acme", At: now, Kind: "class_resumed",
		Class: "big", Reset: base.Add(6 * time.Hour).Format(time.RFC3339)})
	stand := func(want string) {
		t.Helper()
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
		for repo, c := range cards {
			got, _, _ := store.Task(ctx, c.ID)
			if got.Status != want || !strings.Contains(got.Objective, "the freeze held 1h 30m") {
				t.Fatalf("at %s %s's card stands %s, want %s on the resumed face:\n%s", now, repo, got.Status, want, got.Objective)
			}
		}
	}
	stand("waiting-human")
	now = now.Add(4 * time.Minute)
	stand("waiting-human")
	now = now.Add(2 * time.Minute)
	stand("done")
	for repo, c := range cards {
		if !slices.Contains(fj.closed, c.IssueNumber) {
			t.Errorf("%s's issue #%d stands open", repo, c.IssueNumber)
		}
	}
}

// twoRepoCards files the big class's open card in sf/acme and in sf/other
// at base: two arms, the second with the later reset base+6h, which every
// open card of the class takes.
func twoRepoCards(t *testing.T, store *freezeStore, w *FreezeCard, base time.Time) map[string]Task {
	t.Helper()
	for i, repo := range []string{"sf/acme", "sf/other"} {
		store.rows = append(store.rows, FreezeEvent{ID: int64(i + 1), Repository: repo, At: base, Kind: "class_frozen",
			Class: "big", Reset: base.Add(time.Duration(5+i) * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	}
	if err := w.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	cards := map[string]Task{}
	for _, c := range store.tasks {
		if c.Source == SourceFreezeCard {
			cards[c.Repository] = c
		}
	}
	if len(cards) != 2 {
		t.Fatalf("freeze cards = %+v, want one in each repository", cards)
	}
	return cards
}

// A dated refusal inside the five-minute close of a resumed class re-arms the cards of every repository.
// Each face holds the new reset again and neither card closes, not even after a watcher restart.
func TestFreezeCardReArmCancelsEveryRepositorysPendingClose(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	cards := twoRepoCards(t, store, w, base)
	now = base.Add(90 * time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 3, Repository: "sf/acme", At: now, Kind: "class_resumed", Class: "big"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	now = base.Add(92 * time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 4, Repository: "sf/acme", At: now, Kind: "class_frozen",
		Class: "big", Reset: base.Add(10 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	stand := func(w *FreezeCard) {
		t.Helper()
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
		for repo, c := range cards {
			got, _, _ := store.Task(ctx, c.ID)
			if got.Status != "waiting-human" || !strings.Contains(got.Objective, "in 8h 28m") || strings.Contains(got.Objective, "closes itself at") {
				t.Fatalf("at %s %s's card stands %s, want waiting on the re-armed face:\n%s", now, repo, got.Status, got.Objective)
			}
		}
	}
	stand(w)
	now = base.Add(97 * time.Minute)
	stand(w)
	now = base.Add(100 * time.Minute)
	stand(freezeWatcher(store, forgejo, &now))
	if len(fj.closed) != 0 {
		t.Fatalf("closed issues %v, want none while the class is frozen", fj.closed)
	}
}

// failOnce fails the first face write of card id, as a store outage does.
type failOnce struct {
	*freezeStore
	id     string
	failed bool
}

func (s *failOnce) FaceFreezeCard(ctx context.Context, id, face, info string, said Moments) error {
	if id == s.id && !s.failed {
		s.failed = true
		return errors.New("the store is down")
	}
	return s.freezeStore.FaceFreezeCard(ctx, id, face, info, said)
}

// When a face write fails once, the watcher reads the class_resumed row again. Both cards then hold the
// same resume, closing five minutes after the row's own time, and both close then.
func TestFreezeCardResumeStampsEveryCardFromTheRow(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	cards := twoRepoCards(t, store, w, base)
	f := &failOnce{freezeStore: store, id: cards["sf/other"].ID}
	w.Store = f
	store.rows = append(store.rows, FreezeEvent{ID: 3, Repository: "sf/acme", At: base.Add(90 * time.Minute), Kind: "class_resumed", Class: "big"})
	now = base.Add(91 * time.Minute)
	if err := w.Check(ctx); err == nil || !f.failed {
		t.Fatalf("Check = %v, want sf/other's failed write", err)
	}
	now = base.Add(93 * time.Minute)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	want := "the freeze held 1h 30m. The card closes itself at " + stamp(base.Add(95*time.Minute))
	for repo, c := range cards {
		if got, _, _ := store.Task(ctx, c.ID); !strings.Contains(got.Objective, want) {
			t.Fatalf("%s's face, want %q:\n%s", repo, want, got.Objective)
		}
	}
	now = base.Add(95 * time.Minute)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	for repo, c := range cards {
		if got, _, _ := store.Task(ctx, c.ID); got.Status != "done" || !slices.Contains(fj.closed, c.IssueNumber) {
			t.Fatalf("%s's card stands %s at 13:35, want closed", repo, got.Status)
		}
	}
}

// An arm whose reset the card already holds re-arms the card whenever it is not open on that freeze: after
// a press it reopens it and says so, inside a resume's five minutes it cancels the close unsaid. On an
// open frozen card it is a true duplicate and writes nothing.
func TestFreezeCardSameResetArm(t *testing.T) {
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	reset := base.Add(5 * time.Hour).Format(time.RFC3339)
	for name, between := range map[string]func(ctx context.Context, store *freezeStore, w *FreezeCard, now *time.Time) error{
		"after the press": func(ctx context.Context, store *freezeStore, w *FreezeCard, now *time.Time) error {
			if err := w.CloseOnRetry(ctx, "sf/acme", "big", "sebastian"); err != nil {
				return err
			}
			// the gateway writes the press's row on the pressed card
			store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: "sf/acme", TaskID: cardOfClass(store, Repo{Owner: "sf", Name: "acme"}, "big"), At: *now, Kind: "class_resumed", Class: "big", Reset: reset})
			return w.Check(ctx)
		},
		"inside a resume's close": func(ctx context.Context, store *freezeStore, w *FreezeCard, now *time.Time) error {
			store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: "sf/acme", At: *now, Kind: "class_resumed", Class: "big", Reset: reset})
			return w.Check(ctx)
		},
		"a duplicate": nil,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := &freezeStore{fakeStore: newFakeStore()}
			forgejo, fj := newAlertForgejo(t)
			now := base
			w := freezeWatcher(store, forgejo, &now)
			arm := func(id int64) {
				store.rows = append(store.rows, FreezeEvent{ID: id, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big", Reset: reset, Words: "free quota exhausted"})
				if err := w.Check(ctx); err != nil {
					t.Fatal(err)
				}
			}
			arm(1)
			if len(store.tasks) != 1 {
				t.Fatalf("tasks = %+v, want the one freeze card", store.tasks)
			}
			var card Task
			for _, c := range store.tasks {
				card = c
			}
			now = base.Add(time.Hour)
			if between != nil {
				if err := between(ctx, store, w, &now); err != nil {
					t.Fatal(err)
				}
			}
			before, _, _ := store.Task(ctx, card.ID)
			comments := len(fj.comments)
			now = base.Add(time.Hour + 2*time.Minute)
			arm(3)
			got, _, _ := store.Task(ctx, card.ID)
			if between == nil {
				if got.Objective != before.Objective || len(fj.comments) != comments || len(fj.issues) != 1 {
					t.Fatalf("the duplicate wrote: face changed %t, comments %d -> %d, issues %d", got.Objective != before.Objective, comments, len(fj.comments), len(fj.issues))
				}
				return
			}
			said := comments + 1
			if name == "inside a resume's close" {
				said = comments
			}
			if got.Status != "waiting-human" || !strings.Contains(got.Objective, "in 3h 58m") || strings.Contains(got.Objective, "closes itself at") ||
				len(fj.comments) != said || len(fj.issues) != 1 {
				t.Fatalf("the card stands %s after the same-reset arm over %d issues, comments %d -> %d:\n%s", got.Status, len(fj.issues), comments, len(fj.comments), got.Objective)
			}
			now = base.Add(time.Hour + 6*time.Minute)
			if err := w.Check(ctx); err != nil {
				t.Fatal(err)
			}
			if still, _, _ := store.Task(ctx, card.ID); still.Status != "waiting-human" {
				t.Fatalf("the card stands %s six minutes on, want it holding the freeze", still.Status)
			}
		})
	}
}

// freezeAsks counts the ask rows of each freeze card, and fails on an ask
// of any other card: the work cards ask nothing.
func freezeAsks(t *testing.T, store *freezeStore) map[string]int {
	t.Helper()
	asks := map[string]int{}
	for _, e := range store.events {
		if e.Kind != EventQuestionAsked {
			continue
		}
		if e.Detail["source"] != SourceFreezeCard || !slices.Equal(e.Detail["choices"].([]string), []string{"Retry now", "Noted", "Not now"}) {
			t.Fatalf("a question was asked that is no freeze card's: %+v", e)
		}
		asks[e.TaskID]++
	}
	return asks
}

// mainsFreezeFace is the face of a freeze card as the factoryd before the
// card asked wrote it, words the provider's, count the cards it counted,
// since the start of its freeze.
func mainsFreezeFace(words, count, since string) string {
	return "The provider limit freezes the big class\n\n" +
		"Class: big\n\n" +
		"The provider limit freezes the class: every call of the class is answered with the named refusal until the reset.\n\n" +
		"The provider said:\n\n```\n" + words + "\n```\n\n" +
		"The class resets at 2026-11-21T17:00:00Z (in 6h 00m). " + count + " cards of the class wait.\nThe freeze started at " + since + ".\n\n" +
		"This card holds no work slot and asks nothing. It updates on a re-arm, and closes itself five minutes after the class resumes."
}

// A freeze card filed by an older factoryd that asks nothing is adopted with a rewritten face and asks
// once. The next watcher after a restart finds the case and asks no second time.
func TestFreezeCardAdoptedWithNoCaseAsks(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	store.tasks["t-old-freeze"] = Task{ID: "t-old-freeze", Repository: "sf/acme", IssueNumber: 41, Kind: "human", Status: "waiting-human",
		Source: SourceFreezeCard, Objective: mainsFreezeFace("quota exhausted", "3", "2026-11-21T11:00:00Z"), CreatedAt: now.Add(-2 * time.Hour)}
	for _, id := range []string{"w1", "w2"} {
		store.tasks[id] = Task{ID: id, Kind: "agent", Status: "running", Repository: "sf/acme", RequiredCapabilities: []string{"big"}}
	}
	for range 2 {
		if err := freezeWatcher(store, forgejo, &now).Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	open, _ := store.OpenCasesOf(ctx, "t-old-freeze")
	if len(open) != 1 {
		t.Fatalf("the adopted card holds %d live cases, want 1: %+v", len(open), open)
	}
	var asked []Event
	for _, e := range store.events {
		if e.TaskID == "t-old-freeze" && e.Kind == EventQuestionAsked {
			asked = append(asked, e)
		}
	}
	const face = "Class: big\n\n" +
		"The provider's limit freezes the model class: the provider refuses every model call of the class until the limit resets.\n\n" +
		"The provider said:\n\n```\nquota exhausted\n```\n\n" +
		"The class resets at 2026-11-21T17:00:00Z (in 5h 00m). 2 cards of the class wait.\nThe freeze started at 2026-11-21T11:00:00Z.\n\n" +
		"This card is a notice: it does no work and takes no place among the running cards. It updates when the provider names a new reset, and closes itself five minutes after the class resumes."
	if len(asked) != 1 || asked[0].Detail["info"] != face ||
		asked[0].Detail["ask"] != "Model calls of the big class froze at the provider's limit" {
		t.Fatalf("the asks: %+v; want one with the face\n%s", asked, face)
	}
	if got := store.tasks["t-old-freeze"].Objective; got != "Model calls of the big class froze at the provider's limit\n\n"+face {
		t.Errorf("the adopted card's face:\n%s", got)
	}
	if len(fj.comments) != 0 {
		t.Errorf("the adoption commented: %q", fj.comments)
	}
}

// A human answer ends the card's case and records the close, and the row waits for the close's webhook.
// A pass that finds a waiting card with no live case and a close in flight asks no second time.
func TestFreezeCardCloseInFlightAsksNoMore(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, _ := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: base, Kind: "class_frozen", Class: "big",
		Reset: base.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	card := freezeCardOn(t, store, 1)
	open, err := store.OpenCasesOf(ctx, card.ID)
	if err != nil || len(open) != 1 {
		t.Fatalf("the filed card's live cases = %+v, %v; want one", open, err)
	}
	now = base.Add(time.Minute)
	if err := store.WithdrawCase(ctx, open[0].ID, "answered"); err != nil {
		t.Fatal(err)
	}
	if id, err := store.InsertIntakeEvent(ctx, IntakeEvent{TaskID: card.ID, Kind: IntakeFactoryClosed, Author: FactoryDecider, CommentID: 1, Body: "sebastian closed this card."}); err != nil || id == 0 {
		t.Fatalf("the close's record = %d, %v", id, err)
	}
	now = base.Add(2 * time.Minute)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if asks := freezeAsks(t, store)[card.ID]; asks != 1 {
		t.Fatalf("the card asked %d times, want 1: a card whose close is in flight asks no more", asks)
	}
}

// A card whose case ended while its row still waits held its ask, so the next pass and a restarted
// watcher ask no second time. Only a card that never held an ask is made to ask.
func TestFreezeCardWhoseCaseEndedAsksNoMore(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, _ := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: base, Kind: "class_frozen", Class: "big",
		Reset: base.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	if err := freezeWatcher(store, forgejo, &now).Check(ctx); err != nil {
		t.Fatal(err)
	}
	card := freezeCardOn(t, store, 1)
	open, err := store.OpenCasesOf(ctx, card.ID)
	if err != nil || len(open) != 1 {
		t.Fatalf("the filed card's live cases = %+v, %v; want one", open, err)
	}
	if err := store.WithdrawCase(ctx, open[0].ID, "answered"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		now = now.Add(time.Minute)
		if err := freezeWatcher(store, forgejo, &now).Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if asks := freezeAsks(t, store)[card.ID]; asks != 1 {
		t.Fatalf("the card asked %d times, want 1: its case ended, and a restart asks it no second time", asks)
	}
}

// An older factoryd's card that spoke its one-time sentence keeps one such
// sentence on the face the adoption writes, and speaks no second time.
func TestFreezeCardAdoptedAfterItSpokeStaysQuiet(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	now := time.Date(2026, 11, 22, 13, 0, 0, 0, time.UTC)
	store.tasks["t-old-freeze"] = Task{ID: "t-old-freeze", Repository: "sf/acme", IssueNumber: 41, Kind: "human", Status: "waiting-human",
		Source: SourceFreezeCard, CreatedAt: now.Add(-25 * time.Hour),
		Objective: strings.Replace(mainsFreezeFace("quota exhausted", "3", "2026-11-21T12:00:00Z"), "2026-11-21T17:00:00Z", "2026-11-22T17:00:00Z", 1) +
			"\n\nThe freeze of the big class has held since 2026-11-21T12:00:00Z, past waits.provider_limit (24h0m0s). " +
			"Add a fallback for the class, switch the class's model in policy, or keep waiting. The work cards ask nothing."}
	for range 2 {
		if err := freezeWatcher(store, forgejo, &now).Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got := store.tasks["t-old-freeze"].Objective
	if !strings.HasSuffix(got, "\n\nThe provider's limit has held the big class since 2026-11-21T12:00:00Z, for more than 24 hours. "+
		"Add a second model the class can fall back on, switch the class's model in policy, or keep waiting. The work cards ask nothing.") ||
		strings.Count(got, "Add a second model") != 1 || strings.Contains(got, "Add a fallback") || strings.Contains(got, "waits.provider_limit") {
		t.Errorf("the adopted card's face:\n%s", got)
	}
	if len(fj.comments) != 0 {
		t.Errorf("the adopted card spoke again: %q", fj.comments)
	}
}

// A watcher that starts after the card spoke reads that off the face: each
// restart leaves the one comment and the one paragraph.
func TestFreezeCardRestartAfterItSpokeStaysQuiet(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	repo := Repo{Owner: "sf", Name: "acme"}
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: repo.String(), At: base, Kind: "class_frozen",
		Class: "big", Reset: base.Add(30 * time.Hour).Format(time.RFC3339), Words: "big frozen"})
	if err := freezeWatcher(store, forgejo, &now).Check(ctx); err != nil {
		t.Fatal(err)
	}
	card, _, _ := store.Task(ctx, cardOfClass(store, repo, "big"))
	card.CreatedAt = base
	store.tasks[card.ID] = card
	now = base.Add(25 * time.Hour)
	for range 3 {
		if err := freezeWatcher(store, forgejo, &now).Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	const said = "The provider's limit has held the big class since 2026-11-21T12:00:00Z, for more than 24 hours."
	comments := 0
	for _, c := range fj.comments {
		comments += strings.Count(c, said)
	}
	spoken, _, _ := store.Task(ctx, card.ID)
	if comments != 1 || strings.Count(spoken.Objective, said) != 1 {
		t.Fatalf("after two restarts: %d comments, want 1, and the face:\n%s", comments, spoken.Objective)
	}
}

// What the freeze card's ask knows is the card's face at each rewrite: the
// re-arm's reset, the one-time sentence and the resume. The re-arm's
// comment names the reset as the face does.
func TestFreezeCardAskKnowsTheFaceAsItStands(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	repo := Repo{Owner: "sf", Name: "acme"}
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	info := func() string {
		t.Helper()
		var got string
		for _, e := range store.events {
			if e.Kind == EventQuestionAsked {
				got, _ = e.Detail["info"].(string)
			}
		}
		return got
	}
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: repo.String(), At: base, Kind: "class_frozen",
		Class: "big", Reset: "2026-11-21T17:00:00Z", Words: "big frozen"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if got := info(); !strings.Contains(got, "The class resets at 2026-11-21T17:00:00Z (in 5h 00m).") {
		t.Fatalf("the filed ask knows:\n%s", got)
	}
	store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: repo.String(), At: base, Kind: "class_frozen",
		Class: "big", Reset: "2026-11-23T05:00:00+08:00", Words: "big frozen"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if got := info(); !strings.Contains(got, "The class resets at 2026-11-22T21:00:00Z (in 33h 00m).") || strings.Contains(got, "17:00") {
		t.Fatalf("after the re-arm the ask knows:\n%s", got)
	}
	if len(fj.comments) != 1 || fj.comments[0] != "#1 The provider's limit holds the class longer: at 2026-11-21T12:00:00Z it named the reset 2026-11-22T21:00:00Z. 0 cards of the class wait." {
		t.Fatalf("the re-arm's comment: %q", fj.comments)
	}
	now = base.Add(25 * time.Hour)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	card, _, _ := store.Task(ctx, cardOfClass(store, repo, "big"))
	if got := info(); !strings.HasSuffix(got, "The provider's limit has held the big class since 2026-11-21T12:00:00Z, for more than 24 hours. "+
		"Add a second model the class can fall back on, switch the class's model in policy, or keep waiting. The work cards ask nothing.") ||
		card.Objective != "Model calls of the big class froze at the provider's limit\n\n"+got {
		t.Fatalf("after the card spoke the ask knows:\n%s\nand the face:\n%s", got, card.Objective)
	}
	store.rows = append(store.rows, FreezeEvent{ID: 3, Repository: repo.String(), At: now, Kind: "class_resumed", Class: "big"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if got := info(); got != "Class: big\n\nThe model class resumed on its own at 2026-11-22T13:00:00Z: the freeze held 25h 00m. The card closes itself at 2026-11-22T13:05:00Z.\n\n"+
		"The freeze started at 2026-11-21T12:00:00Z.\nThe reset the provider named was 2026-11-23T05:00:00+08:00." {
		t.Fatalf("after the resume the ask knows:\n%s", got)
	}
}

// freezeCardOn is the freeze card of issue number in the store.
func freezeCardOn(t *testing.T, store *freezeStore, number int64) Task {
	t.Helper()
	for _, c := range store.tasks {
		if c.Source == SourceFreezeCard && c.IssueNumber == number {
			return c
		}
	}
	t.Fatalf("no freeze card on issue #%d", number)
	return Task{}
}

// commentsSaying counts the comments of fj that are exactly said.
func commentsSaying(fj *alertForgejo, said string) int {
	n := 0
	for _, c := range fj.comments {
		if c == said {
			n++
		}
	}
	return n
}

// A dated refusal past the reset on a pressed card's face starts a new episode. It files a new card and
// leaves the pressed one done and unsaid, in the same watcher and in a fresh one after a restart.
func TestFreezeCardPressEpisodeEndsAtItsReset(t *testing.T) {
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	for name, restart := range map[string]bool{"in the watcher that pressed": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := &freezeStore{fakeStore: newFakeStore()}
			forgejo, fj := newAlertForgejo(t)
			now := base
			w := freezeWatcher(store, forgejo, &now)
			store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: base, Kind: "class_frozen", Class: "big",
				Reset: base.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
			if err := w.Check(ctx); err != nil {
				t.Fatal(err)
			}
			now = base.Add(time.Hour)
			if err := w.CloseOnRetry(ctx, "sf/acme", "big", "sebastian"); err != nil {
				t.Fatal(err)
			}
			pressed := freezeCardOn(t, store, 1)
			if pressed.Status != "done" || !strings.Contains(pressed.Objective, "The class resets at 2026-11-21T17:00:00Z (the reset the provider named)") {
				t.Fatalf("the pressed card stands %s:\n%s", pressed.Status, pressed.Objective)
			}
			if restart {
				w = freezeWatcher(store, forgejo, &now)
			}
			comments := len(fj.comments)
			now = base.Add(72 * time.Hour)
			store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
				Reset: now.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
			if err := w.Check(ctx); err != nil {
				t.Fatal(err)
			}
			if old := freezeCardOn(t, store, 1); old.Status != "done" || old.Objective != pressed.Objective || len(fj.comments) != comments || len(fj.issues) != 2 {
				t.Fatalf("the freeze three days on left the pressed card %s over %d issues, comments %q:\n%s", old.Status, len(fj.issues), fj.comments[comments:], old.Objective)
			}
			if fresh := freezeCardOn(t, store, 2); fresh.Status != "waiting-human" || !strings.Contains(fresh.Objective, "in 5h 00m") {
				t.Fatalf("the new episode's card stands %s:\n%s", fresh.Status, fresh.Objective)
			}
		})
	}
}

// A dated refusal inside the reset of cards the press closed reopens the cards of every repository
// with the re-arm's word and the new reset, and files none. This holds after a restart too.
func TestFreezeCardArmReopensEveryPressClosedCard(t *testing.T) {
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	for name, restart := range map[string]bool{"in the watcher that pressed": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := &freezeStore{fakeStore: newFakeStore()}
			forgejo, fj := newAlertForgejo(t)
			now := base
			w := freezeWatcher(store, forgejo, &now)
			for i, repo := range []string{"sf/acme", "sf/other"} {
				store.rows = append(store.rows, FreezeEvent{ID: int64(i + 1), Repository: repo, At: base, Kind: "class_frozen", Class: "big",
					Reset: base.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
			}
			if err := w.Check(ctx); err != nil {
				t.Fatal(err)
			}
			if len(fj.issues) != 2 || !slices.Equal(fj.repos, []string{"sf/acme", "sf/other"}) {
				t.Fatalf("issues %q in %q, want one card in each repository", fj.issues, fj.repos)
			}
			now = base.Add(30 * time.Minute)
			for _, repo := range []string{"sf/acme", "sf/other"} {
				if err := w.CloseOnRetry(ctx, repo, "big", "sebastian"); err != nil {
					t.Fatal(err)
				}
			}
			if restart {
				w = freezeWatcher(store, forgejo, &now)
			}
			now = base.Add(time.Hour)
			store.rows = append(store.rows, FreezeEvent{ID: 3, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
				Reset: base.Add(6 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
			if err := w.Check(ctx); err != nil {
				t.Fatal(err)
			}
			for _, n := range []int64{1, 2} {
				c := freezeCardOn(t, store, n)
				said := fmt.Sprintf("#%d The provider's limit holds the class again after the retry: at 2026-11-21T13:00:00Z it named the reset 2026-11-21T18:00:00Z. 0 cards of the class wait.", n)
				if c.Status != "waiting-human" || !strings.Contains(c.Objective, "in 5h 00m") || commentsSaying(fj, said) != 1 {
					t.Fatalf("#%d stands %s after sf/acme's re-arm, comments %q:\n%s", n, c.Status, fj.comments, c.Objective)
				}
			}
			if len(fj.issues) != 2 {
				t.Fatalf("the re-arm filed a card: %d issues", len(fj.issues))
			}
		})
	}
}

// Each close of a card that closes, reopens and closes again is its own and says so. The issue carries
// the press's close twice, and the close after a self-resume says the freeze ended.
func TestFreezeCardEveryCloseSaysItsOwn(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	row := func(id int64, kind string, at time.Duration) {
		t.Helper()
		now = base.Add(at)
		store.rows = append(store.rows, FreezeEvent{ID: id, Repository: "sf/acme", At: now, Kind: kind, Class: "big",
			Reset: base.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	press := func(at time.Duration) {
		t.Helper()
		now = base.Add(at)
		if err := w.CloseOnRetry(ctx, "sf/acme", "big", "sebastian"); err != nil {
			t.Fatal(err)
		}
	}
	row(1, "class_frozen", 0)
	press(10 * time.Minute)
	row(2, "class_frozen", 20*time.Minute)
	press(30 * time.Minute)
	pressSaid := "#1 sebastian's retry press cleared the big class's freeze: the freeze card closes at once."
	if n := commentsSaying(fj, pressSaid); n != 2 || freezeCardOn(t, store, 1).Status != "done" {
		t.Fatalf("after the second press the card stands %s with %d press closes: %q", freezeCardOn(t, store, 1).Status, n, fj.comments)
	}
	row(3, "class_frozen", 40*time.Minute)
	row(4, "class_resumed", 50*time.Minute)
	now = base.Add(56 * time.Minute)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	endSaid := "#1 The freeze of the big class ended: the freeze held 0h 10m, and the card closes."
	c := freezeCardOn(t, store, 1)
	if c.Status != "done" || commentsSaying(fj, endSaid) != 1 || len(fj.issues) != 1 {
		t.Fatalf("the self-resume's close left the card %s over %d issues, comments %q", c.Status, len(fj.issues), fj.comments)
	}
	// the card asks each time it comes to stand at the human: at its
	// filing and at its two reopens
	if asks := freezeAsks(t, store)[c.ID]; asks != 3 {
		t.Fatalf("the card asked %d times, want 3", asks)
	}
}

// After a long freeze's card has asked once, the gateway's recheck lapse and its probe bring the frozen
// face back with the ask on it. Nothing is said, neither a re-arm nor a second ask.
func TestFreezeCardRecheckLapseStaysQuiet(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	reset := base.Add(30 * time.Hour).Format(time.RFC3339)
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: base, Kind: "class_frozen", Class: "big", Reset: reset, Words: "free quota exhausted"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	now = base.Add(25 * time.Hour)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fj.comments) != 1 || !strings.Contains(fj.comments[0], "has held the big class since 2026-11-21T12:00:00Z, for more than 24 hours.") {
		t.Fatalf("comments %q, want the one ask", fj.comments)
	}
	store.rows = append(store.rows,
		FreezeEvent{ID: 2, Repository: "sf/acme", At: now, Kind: "class_resumed", Class: "big", Reset: reset, Words: "free quota exhausted"},
		FreezeEvent{ID: 3, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big", Reset: reset, Words: "free quota exhausted"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(6 * time.Minute)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	c := freezeCardOn(t, store, 1)
	if c.Status != "waiting-human" || !strings.Contains(c.Objective, "in 5h 00m") || !strings.Contains(c.Objective, "Add a second model") ||
		strings.Contains(c.Objective, freezeResumedSentence) || len(fj.comments) != 1 {
		t.Fatalf("after the lapse the card stands %s, comments %q:\n%s", c.Status, fj.comments, c.Objective)
	}
}

// When the store refuses the press's one write, the card stays open on its frozen face and no issue
// call is made. The press's class_resumed then starts the five-minute close, and the card and issue close.
func TestFreezeCardPressCloseFailureClosesLater(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	reset := base.Add(5 * time.Hour).Format(time.RFC3339)
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: base, Kind: "class_frozen", Class: "big", Reset: reset, Words: "free quota exhausted"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	now = base.Add(10 * time.Minute)
	store.fault = &freezeFault{at: 1}
	if err := w.CloseOnRetry(ctx, "sf/acme", "big", "sebastian"); err == nil {
		t.Fatal("the press whose write the store refused answered no error")
	}
	if c := freezeCardOn(t, store, 1); c.Status != "waiting-human" || !strings.Contains(c.Objective, "The class resets at "+reset+" (in 5h 00m)") ||
		len(fj.closed) != 0 || len(fj.comments) != 0 {
		t.Fatalf("after the refused write the card stands %s, closed issues %v, comments %q:\n%s", c.Status, fj.closed, fj.comments, c.Objective)
	}
	store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: "sf/acme", At: now, Kind: "class_resumed", Class: "big", Reset: reset, Words: "free quota exhausted"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	now = base.Add(16 * time.Minute)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if c := freezeCardOn(t, store, 1); c.Status != "done" || !slices.Contains(fj.closed, int64(1)) {
		t.Fatalf("five minutes after the resume the card stands %s, closed issues %v", c.Status, fj.closed)
	}
}

// When a press closes a card after the watcher wrote the resumed face, the press keeps the reset the
// watcher held. After a restart a dated refusal before that reset reopens the same card, with no second card.
func TestFreezeCardPressAfterAResumeKeepsItsEpisode(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	reset := base.Add(5 * time.Hour).Format(time.RFC3339)
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: base, Kind: "class_frozen", Class: "big", Reset: reset, Words: "free quota exhausted"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	now = base.Add(10 * time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: "sf/acme", At: now, Kind: "class_resumed", Class: "big", Reset: reset, Words: "free quota exhausted"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := w.CloseOnRetry(ctx, "sf/acme", "big", "sebastian"); err != nil {
		t.Fatal(err)
	}
	want := freezePressedBody("big", "sebastian", now, reset, new(Moments))
	// the press at 12:10 and the reset at 17:00, as the face names them
	said := Moments{{At: base.Add(10 * time.Minute), Layout: LayoutRFC3339}, {At: base.Add(5 * time.Hour), Layout: LayoutRFC3339}}
	if c := freezeCardOn(t, store, 1); c.Status != "done" || c.Objective != want || !reflect.DeepEqual(c.Moments, said) {
		t.Fatalf("the pressed card stands %s:\n%s\n%+v\nwant the press's face and its two instants:\n%s", c.Status, c.Objective, c.Moments, want)
	}
	if !strings.Contains(want, "closed this card at 2026-11-21T12:10:00Z: sebastian") || !strings.Contains(want, "resets at 2026-11-21T17:00:00Z (the reset") {
		t.Fatalf("the press's face %q, want its stamps in UTC", want)
	}
	w = freezeWatcher(store, forgejo, &now)
	now = base.Add(12 * time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 3, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
		Reset: base.Add(6 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if c := freezeCardOn(t, store, 1); c.Status != "waiting-human" || len(fj.issues) != 1 {
		t.Fatalf("the refusal after the restart left the card %s over %d issues", c.Status, len(fj.issues))
	}
}

// When a close's webhook moves the card to done before the watcher does, the press still keeps its
// card closed in memory. A same-reset refusal reopens it and a self-resume closes it with no error and wakes the frozen card.
func TestFreezeCardCloseOutrunByItsWebhook(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	store.webhookOnClose = true
	var woke []string
	w.Signal = func(_ context.Context, id string) error { woke = append(woke, id); return nil }
	if err := store.CreateTask(ctx, Task{ID: "t1", Kind: "agent", Track: policy.TrackDirect, Status: "running", Repository: "sf/acme",
		RequiredCapabilities: []string{"big"}}); err != nil {
		t.Fatal(err)
	}
	reset := base.Add(5 * time.Hour).Format(time.RFC3339)
	row := func(id int64, kind string, at time.Duration) {
		t.Helper()
		now = base.Add(at)
		store.rows = append(store.rows, FreezeEvent{ID: id, Repository: "sf/acme", At: now, Kind: kind, Class: "big", Reset: reset, Words: "free quota exhausted"})
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	row(1, "class_frozen", 0)
	now = base.Add(10 * time.Minute)
	if err := w.CloseOnRetry(ctx, "sf/acme", "big", "sebastian"); err != nil {
		t.Fatalf("the press the webhook outran = %v, want it done", err)
	}
	if c := freezeCardOn(t, store, 1); c.Status != "done" || !strings.Contains(c.Objective, freezePressedSentence) {
		t.Fatalf("the pressed card stands %s:\n%s", c.Status, c.Objective)
	}
	row(2, "class_frozen", 20*time.Minute)
	if c := freezeCardOn(t, store, 1); c.Status != "waiting-human" || commentsSaying(fj, "#1 The provider's limit holds the class again after the retry: at 2026-11-21T12:20:00Z it named the reset "+reset+". 1 card of the class waits.") != 1 {
		t.Fatalf("the refusal inside the reset left the card %s, comments %q", c.Status, fj.comments)
	}
	row(3, "class_resumed", 30*time.Minute)
	now = base.Add(36 * time.Minute)
	if err := w.Check(ctx); err != nil {
		t.Fatalf("the self-resume's close the webhook outran = %v, want it done", err)
	}
	if c := freezeCardOn(t, store, 1); c.Status != "done" || !slices.Equal(woke, []string{"t1"}) {
		t.Fatalf("after the resume held the card stands %s and the switch woke %q, want done and t1 woken", c.Status, woke)
	}
}

// A resume that holds five minutes means the lapse's probe was served. The card closes and the running
// frozen cards of every repository wake once. A class_frozen inside the five minutes wakes nothing.
func TestFreezeCardResumeThatHoldsWakesTheFrozenCards(t *testing.T) {
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	reset := base.Add(5 * time.Hour).Format(time.RFC3339)
	for name, again := range map[string]string{"a resume that holds": "", "a same-reset arm inside the window": reset,
		"a new-reset arm inside the window": base.Add(6 * time.Hour).Format(time.RFC3339)} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := &freezeStore{fakeStore: newFakeStore()}
			forgejo, _ := newAlertForgejo(t)
			now := base.Add(-time.Hour)
			w := freezeWatcher(store, forgejo, &now)
			var woke []string
			w.Signal = func(_ context.Context, id string) error { woke = append(woke, id); return nil }
			for _, c := range []Task{{ID: "t1", Status: "running", Repository: "sf/acme"}, {ID: "t2", Status: "running", Repository: "sf/acme"},
				{ID: "t3", Status: "queued", Repository: "sf/acme"}, {ID: "t4", Status: "running", Repository: "sf/other"}} {
				c.Kind, c.Track, c.RequiredCapabilities = "agent", policy.TrackDirect, []string{"big"}
				if err := store.CreateTask(ctx, c); err != nil {
					t.Fatal(err)
				}
			}
			store.rows = append(store.rows,
				FreezeEvent{ID: 1, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big", Reset: reset, Words: "free quota exhausted"},
				FreezeEvent{ID: 2, Repository: "sf/acme", At: base, Kind: "class_resumed", Class: "big", Reset: reset, Words: "free quota exhausted"})
			// each row lands on the pass at its own time: the resume's at
			// 12:00, the arm's at 12:02, three minutes into the close
			for _, at := range []time.Duration{0, 2 * time.Minute, 5 * time.Minute, 6 * time.Minute} {
				now = base.Add(at)
				if at == 2*time.Minute && again != "" {
					store.rows = append(store.rows, FreezeEvent{ID: 3, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
						Reset: again, Words: "free quota exhausted"})
				}
				if err := w.Check(ctx); err != nil {
					t.Fatal(err)
				}
				if c := freezeCardOn(t, store, 1); at == 0 && !strings.Contains(c.Objective, freezeResumedSentence) {
					t.Fatalf("the resume's pass left the face:\n%s", c.Objective)
				}
			}
			want := []string(nil)
			if again == "" {
				want = []string{"t1", "t2", "t4"}
			}
			if slices.Sort(woke); !slices.Equal(woke, want) {
				t.Fatalf("woke %q, want %q", woke, want)
			}
		})
	}
}

// When Forgejo fails the issue's reopen after a dated refusal, the card opens in the store and the
// reopen stays owed. The next pass reopens the issue with one re-arm comment and asks no further time.
func TestFreezeCardFailedReopenTriesAgain(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: base, Kind: "class_frozen", Class: "big",
		Reset: base.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	now = base.Add(10 * time.Minute)
	if err := w.CloseOnRetry(ctx, "sf/acme", "big", "sebastian"); err != nil {
		t.Fatal(err)
	}
	now = base.Add(20 * time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
		Reset: base.Add(6 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	fj.failClose = 1
	if err := w.Check(ctx); err != nil || store.storedCursor != 2 {
		t.Fatalf("the pass whose reopen Forgejo failed = %v at cursor %d, want it to end past the row", err, store.storedCursor)
	}
	said := "#1 The provider's limit holds the class again after the retry: at 2026-11-21T12:20:00Z it named the reset 2026-11-21T18:00:00Z. 0 cards of the class wait."
	owed, err := store.OwedFreezeReopens(ctx)
	if c := freezeCardOn(t, store, 1); err != nil || c.Status != "waiting-human" || len(owed) != 1 || owed[0].CommentID != 1 || fj.states[1] != "closed" || commentsSaying(fj, said) != 0 {
		t.Fatalf("after the failed reopen the card stands %s, its issue %s, owed %+v, %v; want it waiting, the issue closed and its reopen owed", c.Status, fj.states[1], owed, err)
	}
	now = base.Add(21 * time.Minute)
	if err := w.Check(ctx); err != nil {
		t.Fatalf("the next pass = %v, want the reopen done", err)
	}
	owed, err = store.OwedFreezeReopens(ctx)
	c := freezeCardOn(t, store, 1)
	if err != nil || c.Status != "waiting-human" || len(owed) != 0 || fj.states[1] != "open" || commentsSaying(fj, said) != 1 {
		t.Fatalf("the next pass left the card %s, its issue %s, owed %+v, comments %q", c.Status, fj.states[1], owed, fj.comments)
	}
	// the filing asked, and the reopen asks once, however often it is tried
	if asks := freezeAsks(t, store)[c.ID]; asks != 2 {
		t.Fatalf("the card asked %d times, want 2: at its filing and at its one reopen", asks)
	}
}

// Hand-derived from a long freeze that re-arms: the card asked once at
// 24 hours; a re-arm at 26 hours to a later reset keeps the episode, so
// the card keeps its ask on its face and asks no second time.
func TestFreezeCardAsksOnceAcrossReArms(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: base, Kind: "class_frozen", Class: "big",
		Reset: base.Add(30 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	for i, at := range []time.Duration{0, 25 * time.Hour, 26 * time.Hour, 27 * time.Hour} {
		now = base.Add(at)
		if i == 2 {
			store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
				Reset: base.Add(40 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
		}
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	asks := 0
	for _, c := range fj.comments {
		if strings.Contains(c, freezeSpokeLead) {
			asks++
		}
	}
	if c := freezeCardOn(t, store, 1); asks != 1 || !strings.Contains(c.Objective, "in 14h 00m") || !strings.Contains(c.Objective, "Add a second model") {
		t.Fatalf("the card asked %d times, comments %q:\n%s", asks, fj.comments, c.Objective)
	}
}

// A 404 on the reopen of a deleted issue stops nothing. The pass ends with no error, the card is given
// up with the refusal on its face and row, and a replacement files in the same pass, before the other class.
func TestFreezeCardRefusedReopenStopsNothing(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	w.Timeline = &Timeline{Objects: &fakeObjectStore{}, Events: store.fakeStore, Store: store.fakeStore}
	arm := func(id int64, class string, reset time.Duration) FreezeEvent {
		return FreezeEvent{ID: id, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: class, Reset: base.Add(reset).Format(time.RFC3339), Words: "free quota exhausted"}
	}
	store.rows = append(store.rows, arm(1, "big", 5*time.Hour))
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	now = base.Add(10 * time.Minute)
	if err := w.CloseOnRetry(ctx, "sf/acme", "big", "sebastian"); err != nil {
		t.Fatal(err)
	}
	fj.deleted = map[int64]bool{1: true}
	now = base.Add(20 * time.Minute)
	store.rows = append(store.rows, arm(2, "big", 5*time.Hour), arm(3, "small", 5*time.Hour))
	if err := w.Check(ctx); err != nil {
		t.Fatalf("the pass with the refused reopen = %v, want it to end", err)
	}
	given, replacement := freezeCardOn(t, store, 1), freezeCardOn(t, store, 2)
	if store.storedCursor != 3 || given.Status != "done" ||
		!strings.Contains(given.Objective, "Forgejo refused this card's issue #1 for good") || strings.Contains(given.Objective, freezePressedSentence) {
		t.Fatalf("after the pass: cursor %d, #1 %s:\n%s", store.storedCursor, given.Status, given.Objective)
	}
	if replacement.Status != "waiting-human" || !objectiveHasClassLine(replacement.Objective, "big") || !strings.Contains(replacement.Objective, "in 4h 40m") ||
		freezeCardOn(t, store, 3).Status != "waiting-human" || !objectiveHasClassLine(freezeCardOn(t, store, 3).Objective, "small") {
		t.Fatalf("after the pass: big's replacement #2 %s:\n%s", replacement.Status, replacement.Objective)
	}
	if !slices.ContainsFunc(store.events, func(e Event) bool {
		return e.Kind == EventFreezeIssueRefused && e.TaskID == given.ID && e.Detail["class"] == "big" && e.Detail["issue"] == int64(1)
	}) {
		t.Fatalf("events %+v, want the refusal recorded on #1", store.events)
	}
	now = base.Add(30 * time.Minute)
	store.rows = append(store.rows, arm(4, "big", 6*time.Hour))
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if c := freezeCardOn(t, store, 2); len(fj.issues) != 3 || c.Status != "waiting-human" || !strings.Contains(c.Objective, "in 5h 30m") {
		t.Fatalf("big's next arm left %d issues, #2 %s:\n%s", len(fj.issues), c.Status, c.Objective)
	}
}

// Neither a 404 on a close nor a 404 on the 24-hour ask stops the pass. Both cards end done, a resumed
// class's card has no successor, and a still frozen class's replacement files at once and makes the ask that was due, once.
func TestFreezeCardRefusedIssueEndsTheCard(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	w.Timeline = &Timeline{Objects: &fakeObjectStore{}, Events: store.fakeStore, Store: store.fakeStore}
	store.rows = append(store.rows,
		FreezeEvent{ID: 1, Repository: "sf/acme", At: base, Kind: "class_frozen", Class: "big", Reset: base.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"},
		FreezeEvent{ID: 2, Repository: "sf/acme", At: base, Kind: "class_frozen", Class: "small", Reset: base.Add(30 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	fj.deleted = map[int64]bool{1: true, 2: true}
	now = base.Add(time.Hour)
	store.rows = append(store.rows, FreezeEvent{ID: 3, Repository: "sf/acme", At: now, Kind: "class_resumed", Class: "big", Reset: base.Add(5 * time.Hour).Format(time.RFC3339)})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	now = base.Add(25 * time.Hour)
	for range 2 {
		if err := w.Check(ctx); err != nil {
			t.Fatalf("the pass whose close and ask Forgejo refused = %v, want it to end", err)
		}
	}
	for n, refused := range map[int64]bool{1: false, 2: true} {
		c := freezeCardOn(t, store, n)
		if c.Status != "done" || strings.Contains(c.Objective, "Forgejo refused this card's issue #"+fmt.Sprint(n)+" for good") != refused ||
			slices.ContainsFunc(store.events, func(e Event) bool { return e.Kind == EventFreezeIssueRefused && e.TaskID == c.ID }) != refused ||
			strings.Contains(c.Objective, freezeResumedSentence) == refused {
			t.Fatalf("#%d stands %s, want it done and the refusal on it %v; events %+v:\n%s", n, c.Status, refused, store.events, c.Objective)
		}
	}
	asks := 0
	for _, c := range fj.comments {
		if strings.HasPrefix(c, "#3 The provider's limit has held the small class since 2026-11-21T12:00:00Z, for more than 24 hours.") {
			asks++
		}
	}
	if c := freezeCardOn(t, store, 3); len(fj.issues) != 3 || c.Status != "waiting-human" || !objectiveHasClassLine(c.Objective, "small") ||
		!strings.Contains(c.Objective, "free quota exhausted") || !strings.Contains(c.Objective, "The class resets at 2026-11-22T18:00:00Z (in 5h 00m)") ||
		!strings.Contains(c.Objective, "Add a second model") || asks != 1 {
		t.Fatalf("small's replacement on %d issues stands %s, asked %d times:\n%s", len(fj.issues), c.Status, asks, c.Objective)
	}
}

// A 403 on the reopen is tried again. The card waits under its holding face with the reopen owed and no
// refusal recorded, other classes still file, and each later pass reopens the issue once Forgejo takes
// the bot, with one re-arm comment and no new card. A class that resumes first puts the card on its resumed face.
func TestFreezeCardForbiddenReopenIsTriedAgain(t *testing.T) {
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	for name, resumes := range map[string]bool{"the credential is fixed": false, "the class resumes before the fix": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := &freezeStore{fakeStore: newFakeStore()}
			forgejo, fj := newAlertForgejo(t)
			now := base
			w := freezeWatcher(store, forgejo, &now)
			w.Timeline = &Timeline{Objects: &fakeObjectStore{}, Events: store.fakeStore, Store: store.fakeStore}
			arm := func(id int64, class string) FreezeEvent {
				return FreezeEvent{ID: id, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: class, Reset: base.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"}
			}
			pass := func(at time.Duration, rows ...FreezeEvent) {
				t.Helper()
				now = base.Add(at)
				for _, r := range rows {
					r.At = now
					store.rows = append(store.rows, r)
				}
				if err := w.Check(ctx); err != nil {
					t.Fatalf("the pass at %s = %v, want it to end", now.Format("15:04"), err)
				}
			}
			pass(0, arm(1, "big"))
			now = base.Add(10 * time.Minute)
			if err := w.CloseOnRetry(ctx, "sf/acme", "big", "sebastian"); err != nil {
				t.Fatal(err)
			}
			fj.forbidden = map[int64]bool{1: true}
			for _, at := range []time.Duration{20 * time.Minute, 25 * time.Minute} {
				if at == 20*time.Minute {
					pass(at, arm(2, "big"), arm(3, "small"))
				} else {
					pass(at)
				}
				kept := freezeCardOn(t, store, 1)
				owed, err := store.OwedFreezeReopens(ctx)
				if err != nil || store.storedCursor != 3 || kept.Status != "waiting-human" || strings.Contains(kept.Objective, freezePressedSentence) || len(fj.issues) != 2 ||
					len(owed) != 1 || owed[0].TaskID != kept.ID || fj.states[1] != "closed" ||
					freezeCardOn(t, store, 2).Status != "waiting-human" || slices.ContainsFunc(store.events, func(e Event) bool { return e.Kind == EventFreezeIssueRefused }) {
					t.Fatalf("at %s: cursor %d, %d issues, owed %+v, %v, issue #1 %s, #1 %s:\n%s", now.Format("15:04"), store.storedCursor, len(fj.issues), owed, err, fj.states[1], kept.Status, kept.Objective)
				}
			}
			if resumes {
				pass(26*time.Minute, FreezeEvent{ID: 4, Repository: "sf/acme", Kind: "class_resumed", Class: "big", Reset: base.Add(5 * time.Hour).Format(time.RFC3339)})
			}
			fj.forbidden = nil
			pass(30 * time.Minute)
			said := commentsSaying(fj, "#1 The provider's limit holds the class again after the retry: at 2026-11-21T12:20:00Z it named the reset 2026-11-21T17:00:00Z. 0 cards of the class wait.")
			owed, err := store.OwedFreezeReopens(ctx)
			if c := freezeCardOn(t, store, 1); err != nil || c.Status != "waiting-human" || strings.Contains(c.Objective, freezeResumedSentence) != resumes ||
				said != 1 || len(owed) != 0 || fj.states[1] != "open" || len(fj.issues) != 2 {
				t.Fatalf("after the fix #1 stands %s, its issue %s, with %d re-arm comments over %d issues, owed %+v, %v; want it waiting, on the resumed face %v, its issue open with one comment:\n%s",
					c.Status, fj.states[1], said, len(fj.issues), owed, err, resumes, c.Objective)
			}
		})
	}
}

// A 404 on a filing ends the pass with no card and logs what happened and what a human fixes. The next
// arm files once Forgejo takes it. A 403 keeps the arm, so the pass after the fix files the card.
func TestFreezeCardFilingRefusal(t *testing.T) {
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			ctx := context.Background()
			store := &freezeStore{fakeStore: newFakeStore()}
			forgejo, fj := newAlertForgejo(t)
			now := base
			w := freezeWatcher(store, forgejo, &now)
			var said bytes.Buffer
			log.SetOutput(&said)
			fj.fileStatus = status
			store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
				Reset: base.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
			err := w.Check(ctx)
			log.SetOutput(os.Stderr) // under the log's lock: no write reaches said past here
			if err != nil || len(fj.issues) != 0 {
				t.Fatalf("the refused filing's pass = %v over %d issues, want it to end with none", err, len(fj.issues))
			}
			fj.fileStatus = 0
			now = base.Add(time.Minute)
			if err := w.Check(ctx); err != nil {
				t.Fatal(err)
			}
			if status == http.StatusForbidden {
				if len(fj.issues) != 1 {
					t.Fatalf("after the fix %d issues, want the kept arm's card", len(fj.issues))
				}
				return
			}
			if text := said.String(); len(fj.issues) != 0 || strings.Contains(text, "#0") ||
				!strings.Contains(text, "Forgejo refuses for good to file the big class's freeze card on sf/acme") ||
				!strings.Contains(text, "a human restores the repository or the bot's access to it, and the class's next arm files the card") {
				t.Fatalf("after the 404: %d issues, log:\n%s", len(fj.issues), text)
			}
			store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
				Reset: base.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
			if err := w.Check(ctx); err != nil || len(fj.issues) != 1 {
				t.Fatalf("the next arm = %v over %d issues, want the card filed", err, len(fj.issues))
			}
		})
	}
}

// Each freeze card is counted once in factory.task.outcome, however its end comes: the press, a
// self-resume close, a human's close or a webhook. Reopening a card does not count its later end again.
func TestFreezeCardCountsItsEndOnce(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, _ := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	m, reader := testMetrics(t)
	w.Metrics = m
	in := &Intake{Store: store.fakeStore, Forgejo: forgejo, Workflows: &fakeWorkflows{}, BotUser: "factory-agent", Metrics: m}
	reset := base.Add(5 * time.Hour).Format(time.RFC3339)
	row := func(kind, class string, at time.Duration) {
		t.Helper()
		now = base.Add(at)
		store.rows = append(store.rows, FreezeEvent{ID: int64(len(store.rows) + 1), Repository: "sf/acme", At: now, Kind: kind, Class: class, Reset: reset, Words: "free quota exhausted"})
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	counted := func() float64 {
		n := 0.0
		for _, c := range sums(t, reader, "factory.task.outcome") {
			n += c
		}
		return n
	}
	row("class_frozen", "big", 0)
	row("class_frozen", "small", 0)
	row("class_frozen", "plain", 0)
	for _, class := range []string{"big", "small"} {
		if err := w.CloseOnRetry(ctx, "sf/acme", class, "sebastian"); err != nil {
			t.Fatal(err)
		}
	}
	if got := counted(); got != 2 {
		t.Fatalf("after the presses the watcher counted %v ends, want 2: each press moved its row", got)
	}
	row("class_frozen", "big", 10*time.Minute)
	row("class_frozen", "small", 10*time.Minute)
	row("class_resumed", "big", 20*time.Minute)
	now = base.Add(26 * time.Minute)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if c1, c2 := freezeCardOn(t, store, 1), freezeCardOn(t, store, 2); c1.Status != "done" || c2.Status != "waiting-human" || counted() != 2 {
		t.Fatalf("#1 %s, #2 %s, %v ends counted; want #1 done, #2 open again and the two presses", c1.Status, c2.Status, counted())
	}
	for _, end := range []struct {
		issue int64
		want  float64
	}{{2, 2}, {3, 3}} {
		if err := in.finishHumanTask(ctx, freezeCardOn(t, store, end.issue), "done", "", "sebastian", nil); err != nil {
			t.Fatal(err)
		}
		if c := freezeCardOn(t, store, end.issue); c.Status != "done" || counted() != end.want {
			t.Fatalf("#%d %s after the webhook's end, %v ends counted, want done and %v", end.issue, c.Status, counted(), end.want)
		}
	}
	if got := counted(); got != 3 {
		t.Fatalf("%v ends counted over three cards, want 3: big's press, small's press and plain's close", got)
	}
}

// freezeSpoke counts the sentence a freeze card says once on the face of
// the freeze card on issue number and in that issue's comments.
func freezeSpoke(t *testing.T, store *freezeStore, fj *alertForgejo, number int64) (face, comments int) {
	t.Helper()
	for _, c := range fj.comments {
		if strings.HasPrefix(c, fmt.Sprintf("#%d "+freezeSpokeLead, number)) {
			comments++
		}
	}
	return strings.Count(freezeCardOn(t, store, number).Objective, freezeSpokeLead), comments
}

// A filing that a 401 refused is kept and survives a restart. A watcher built anew files the card on
// its first pass once, with no new row, and files nothing for a freeze whose reset passed.
func TestFreezeCardKeptArmSurvivesARestart(t *testing.T) {
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	for name, restart := range map[string]time.Duration{"the reset is ahead": 10 * time.Minute, "the reset passed": 6 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := &freezeStore{fakeStore: newFakeStore()}
			forgejo, fj := newAlertForgejo(t)
			now := base
			w := freezeWatcher(store, forgejo, &now)
			fj.fileStatus = http.StatusUnauthorized
			store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
				Reset: base.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
			if err := w.Check(ctx); err != nil || len(fj.issues) != 0 || store.storedCursor != 1 {
				t.Fatalf("the refused filing's pass = %v over %d issues at cursor %d, want it to end with none at 1", err, len(fj.issues), store.storedCursor)
			}
			fj.fileStatus = 0
			want := 1
			if restart > 5*time.Hour {
				want = 0
			}
			for i, at := range []time.Duration{restart, restart + time.Minute, restart + 2*time.Minute} {
				now = base.Add(at)
				if i != 1 {
					w = freezeWatcher(store, forgejo, &now)
				}
				if err := w.Check(ctx); err != nil || len(fj.issues) != want {
					t.Fatalf("the pass at %s = %v over %d issues, want %d", now.Format("15:04"), err, len(fj.issues), want)
				}
			}
			if want == 1 {
				if c := freezeCardOn(t, store, 1); c.Status != "waiting-human" || !objectiveHasClassLine(c.Objective, "big") ||
					!strings.Contains(c.Objective, "free quota exhausted") || !strings.Contains(c.Objective, "The class resets at 2026-11-21T17:00:00Z (in 4h 50m)") {
					t.Fatalf("the kept arm's card stands %s:\n%s", c.Status, c.Objective)
				}
			}
		})
	}
}

// A reopen that a 401 refused stays owed across a restart. A watcher built anew opens the issue on its
// first pass with one re-arm comment and no second card, and the pass after adds nothing.
func TestFreezeCardKeptReopenSurvivesARestart(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	arm := func(id int64) {
		t.Helper()
		store.rows = append(store.rows, FreezeEvent{ID: id, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
			Reset: base.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	arm(1)
	now = base.Add(10 * time.Minute)
	if err := w.CloseOnRetry(ctx, "sf/acme", "big", "sebastian"); err != nil {
		t.Fatal(err)
	}
	fj.refuse = map[int64]int{1: http.StatusUnauthorized}
	now = base.Add(20 * time.Minute)
	arm(2)
	owed, err := store.OwedFreezeReopens(ctx)
	if c := freezeCardOn(t, store, 1); err != nil || c.Status != "waiting-human" || store.storedCursor != 2 || len(owed) != 1 || fj.states[1] != "closed" {
		t.Fatalf("after the refused reopen #1 stands %s at cursor %d, its issue %s, owed %+v, %v; want it waiting at 2, the issue closed and its reopen owed", c.Status, store.storedCursor, fj.states[1], owed, err)
	}
	fj.refuse = nil
	w = freezeWatcher(store, forgejo, &now)
	for _, at := range []time.Duration{30 * time.Minute, 31 * time.Minute} {
		now = base.Add(at)
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
		said := commentsSaying(fj, "#1 The provider's limit holds the class again after the retry: at 2026-11-21T12:20:00Z it named the reset 2026-11-21T17:00:00Z. 0 cards of the class wait.")
		owed, err := store.OwedFreezeReopens(ctx)
		if c := freezeCardOn(t, store, 1); err != nil || c.Status != "waiting-human" || said != 1 || len(fj.issues) != 1 || len(owed) != 0 || fj.states[1] != "open" {
			t.Fatalf("at %s #1 stands %s, its issue %s, with %d re-arm comments over %d issues, owed %+v, %v; want it open again with one over one", now.Format("15:04"), c.Status, fj.states[1], said, len(fj.issues), owed, err)
		}
	}
}

// An ask that Forgejo refuses is kept, with no ask on the face or the issue. When Forgejo takes the bot,
// with or without a restart, the ask stands once on the face and once on the issue and no pass adds more.
func TestFreezeCardKeptAskIsMadeOnce(t *testing.T) {
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	for name, restart := range map[string]bool{"the same watcher": false, "a restarted watcher": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := &freezeStore{fakeStore: newFakeStore()}
			forgejo, fj := newAlertForgejo(t)
			now := base
			w := freezeWatcher(store, forgejo, &now)
			store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "small",
				Reset: base.Add(30 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
			if err := w.Check(ctx); err != nil {
				t.Fatal(err)
			}
			fj.refuse = map[int64]int{1: http.StatusUnauthorized}
			pass := func(at time.Duration, wantFace, wantComments int) {
				t.Helper()
				now = base.Add(at)
				if err := w.Check(ctx); err != nil {
					t.Fatalf("the pass at %s = %v, want it to end", now.Format("15:04"), err)
				}
				if face, comments := freezeSpoke(t, store, fj, 1); face != wantFace || comments != wantComments || len(fj.issues) != 1 {
					t.Fatalf("at %s the ask stands %d times on the face and %d on the issue over %d issues, want %d and %d on the one card:\n%s",
						now.Format("15:04"), face, comments, len(fj.issues), wantFace, wantComments, freezeCardOn(t, store, 1).Objective)
				}
			}
			for _, at := range []time.Duration{25 * time.Hour, 25*time.Hour + time.Minute, 25*time.Hour + 2*time.Minute} {
				pass(at, 0, 0)
			}
			fj.refuse = nil
			if restart {
				w = freezeWatcher(store, forgejo, &now)
			}
			pass(25*time.Hour+3*time.Minute, 1, 1)
			pass(25*time.Hour+4*time.Minute, 1, 1)
			w = freezeWatcher(store, forgejo, &now)
			pass(25*time.Hour+5*time.Minute, 1, 1)
		})
	}
}

// A replacement whose filing fails is dropped on a 404, on a 403 once the class resumes and on a 500
// once the reset passes. A new freeze then files on its own clock. A 500 that ends files the replacement
// on the episode's clock and makes the ask that was due, once.
func TestFreezeCardFailedReplacement(t *testing.T) {
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	for name, status := range map[string]int{"a 404": http.StatusNotFound, "a 403 and a resume": http.StatusForbidden,
		"a 500 past the reset": http.StatusInternalServerError, "a 500 that ends": http.StatusInternalServerError} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := &freezeStore{fakeStore: newFakeStore()}
			forgejo, fj := newAlertForgejo(t)
			now := base
			w := freezeWatcher(store, forgejo, &now)
			row := func(kind string, reset time.Duration) {
				store.rows = append(store.rows, FreezeEvent{ID: int64(len(store.rows) + 1), Repository: "sf/acme", At: now, Kind: kind, Class: "small",
					Reset: base.Add(reset).Format(time.RFC3339), Words: "free quota exhausted"})
			}
			pass := func(at time.Duration) {
				t.Helper()
				now = base.Add(at)
				if err := w.Check(ctx); err != nil {
					t.Fatalf("the pass at %s = %v, want it to end", now.Format("2006-01-02 15:04"), err)
				}
			}
			row("class_frozen", 30*time.Hour)
			pass(0)
			fj.deleted = map[int64]bool{1: true}
			fj.fileStatus = status
			pass(25 * time.Hour)
			pass(25*time.Hour + time.Minute)
			if c := freezeCardOn(t, store, 1); c.Status != "done" || len(fj.issues) != 1 {
				t.Fatalf("after the failed replacement #1 stands %s over %d issues, want it given up and no other", c.Status, len(fj.issues))
			}
			if name == "a 500 that ends" {
				fj.fileStatus = 0
				pass(25*time.Hour + 2*time.Minute)
				pass(25*time.Hour + 3*time.Minute)
				if face, comments := freezeSpoke(t, store, fj, 2); face != 1 || comments != 1 || len(fj.issues) != 2 {
					t.Fatalf("the replacement over %d issues asks %d times on its face and %d on its issue, want #2 with the ask that was due, once", len(fj.issues), face, comments)
				}
				return
			}
			if status == http.StatusForbidden {
				now = base.Add(26 * time.Hour)
				row("class_resumed", 30*time.Hour)
			}
			pass(26 * time.Hour)
			pass(31 * time.Hour)
			fj.fileStatus = 0
			pass(31*time.Hour + time.Minute)
			if len(fj.issues) != 1 {
				t.Fatalf("%d issues once Forgejo files again, want no card for the freeze that ended", len(fj.issues))
			}
			now = base.Add(72 * time.Hour)
			row("class_frozen", 100*time.Hour)
			pass(72 * time.Hour)
			pass(72*time.Hour + time.Minute)
			if face, comments := freezeSpoke(t, store, fj, 2); face != 0 || comments != 0 {
				t.Fatalf("the new freeze's card asks at once, %d times on its face and %d on its issue:\n%s", face, comments, freezeCardOn(t, store, 2).Objective)
			}
			pass(96*time.Hour + time.Minute)
			if face, comments := freezeSpoke(t, store, fj, 2); face != 1 || comments != 1 {
				t.Fatalf("24 hours into the new freeze its card asks %d times on its face and %d on its issue, want once", face, comments)
			}
		})
	}
}

// A close that Forgejo refuses ends the card in the store and wakes the running cards once. The close
// stays owed past the outage, and the next successful pass posts its one comment, closes the issue and confirms the record.
func TestFreezeCardRefusedCloseEndsTheCardAndWakesOnce(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base.Add(-time.Hour)
	w := freezeWatcher(store, forgejo, &now)
	var woke []string
	w.Signal = func(_ context.Context, id string) error { woke = append(woke, id); return nil }
	for _, c := range []Task{{ID: "t1", Status: "running", Repository: "sf/acme"}, {ID: "t2", Status: "running", Repository: "sf/other"}} {
		c.Kind, c.Track, c.RequiredCapabilities = "agent", policy.TrackDirect, []string{"big"}
		if err := store.CreateTask(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	reset := base.Add(5 * time.Hour).Format(time.RFC3339)
	store.rows = append(store.rows,
		FreezeEvent{ID: 1, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big", Reset: reset, Words: "free quota exhausted"},
		FreezeEvent{ID: 2, Repository: "sf/acme", At: base, Kind: "class_resumed", Class: "big", Reset: reset, Words: "free quota exhausted"})
	fj.refuseAll = map[int64]int{1: http.StatusUnauthorized}
	for _, step := range []struct {
		at     time.Duration
		woken  int
		status string
	}{{0, 0, "waiting-human"}, {5 * time.Minute, 2, "done"}, {6 * time.Minute, 2, "done"}, {7 * time.Minute, 2, "done"}} {
		now = base.Add(step.at)
		if err := w.Check(ctx); err != nil {
			t.Fatalf("the pass at %s = %v, want it to end", now.Format("15:04"), err)
		}
		if c := freezeCardOn(t, store, 1); len(woke) != step.woken || c.Status != step.status {
			t.Fatalf("at %s: woke %q, #1 %s; want %d wakes and %s", now.Format("15:04"), woke, c.Status, step.woken, step.status)
		}
	}
	if slices.Sort(woke); !slices.Equal(woke, []string{"t1", "t2"}) {
		t.Fatalf("woke %q, want each running card once", woke)
	}
	said := "#1 The freeze of the big class ended: the freeze held 1h 00m, and the card closes."
	if half := freezeUnconfirmed(t, store); len(half) != 1 || fj.states[1] == "closed" || commentsSaying(fj, said) != 0 {
		t.Fatalf("while Forgejo refuses: unconfirmed closes %+v, issue #1 %q, comments %q; want the one close unconfirmed and the issue open", half, fj.states[1], fj.comments)
	}
	in := &Intake{Store: store.fakeStore, Forgejo: forgejo, Workflows: &fakeWorkflows{}, BotUser: "factory-agent"}
	for _, step := range []struct {
		at     time.Duration
		closed bool
	}{{8 * time.Minute, false}, {10 * time.Minute, true}} {
		now = base.Add(step.at)
		if step.closed {
			fj.refuseAll = nil
		}
		if err := w.Check(ctx); err != nil {
			t.Fatalf("the pass at %s = %v, want it to end", now.Format("15:04"), err)
		}
		if err := in.HealFactoryCloses(ctx); err != nil {
			t.Fatal(err)
		}
		half, err := store.UnconfirmedFactoryCloses(ctx, 0, 10)
		half = slices.DeleteFunc(half, func(e IntakeEvent) bool { return e.CommentID != 1 })
		if got := freezeUnconfirmed(t, store); err != nil || len(half) != 0 || (len(got) == 0) != step.closed || (fj.states[1] == "closed") != step.closed ||
			(commentsSaying(fj, said) == 1) != step.closed || len(woke) != 2 {
			t.Fatalf("at %s: the watcher's unconfirmed closes %+v, the heal's %+v, %v, issue #1 %q, comments %q, woke %q; want the close finished %v",
				now.Format("15:04"), got, half, err, fj.states[1], fj.comments, woke, step.closed)
		}
	}
}

// freezeUnconfirmed lists the closes of freeze cards that are recorded
// and not confirmed, of any age.
func freezeUnconfirmed(t *testing.T, store *freezeStore) []IntakeEvent {
	t.Helper()
	half, err := store.UnconfirmedFreezeCloses(context.Background(), -time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return half
}

// The heal pass leaves a freeze card's recorded close to the watcher. The watcher finishes that close in
// its own pass, where no reopen runs beside it.
func TestHealLeavesAFreezeCardsCloseToTheWatcher(t *testing.T) {
	ctx := context.Background()
	store := newFakeStore()
	forgejo, fj := newAlertForgejo(t)
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	card := Task{ID: "fz", Kind: "human", Status: "done", Repository: "sf/acme", Source: SourceFreezeCard, IssueNumber: 1}
	store.tasks[card.ID] = card
	if id, err := store.InsertIntakeEvent(ctx, IntakeEvent{TaskID: card.ID, Kind: IntakeFactoryClosed, Author: FactoryDecider, CommentID: 1, Body: "factoryd: closed"}); err != nil || id == 0 {
		t.Fatalf("the close's record = %d, %v", id, err)
	}
	now = now.Add(3 * time.Minute)
	in := &Intake{Store: store, Forgejo: forgejo, Workflows: &fakeWorkflows{}, BotUser: "factory-agent"}
	if err := in.HealFactoryCloses(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fj.closed) != 0 || len(fj.comments) != 0 || store.confirmedCloses[[2]any{"fz", int64(1)}] {
		t.Fatalf("the heal pass closed %v with the comments %q, confirmed %v; want it to leave the freeze card's close", fj.closed, fj.comments, store.confirmedCloses)
	}
}

// When the store fails the read of the frozen cards at a close, no card wakes in that pass. A watcher
// built anew wakes the running card once on the next pass and no later pass wakes it again.
func TestFreezeCardWakeSurvivesAFailedRead(t *testing.T) {
	h := newFreezeTable(t)
	h.at(-time.Hour)
	h.row("class_frozen", 5)
	h.pass()
	h.at(0)
	h.row("class_resumed", 5)
	h.pass()
	h.at(5 * time.Minute)
	h.store.failFrozen = 1
	if err := h.w.Check(context.Background()); err != nil {
		t.Logf("the pass whose read failed: %v", err)
	}
	if c := freezeCardOn(t, h.store, 1); c.Status != "done" || len(h.wakes) != 0 {
		t.Fatalf("at 12:05 #1 stands %s with the wakes %q, want it done and none woken yet", c.Status, h.wakes)
	}
	h.restart()
	for _, at := range []time.Duration{6 * time.Minute, 7 * time.Minute} {
		h.at(at)
		h.pass()
		if !slices.Equal(h.wakes, []string{"work-big"}) {
			t.Fatalf("at %s the wakes are %q, want the running card once", h.now.Format("15:04"), h.wakes)
		}
	}
}

// A close by a human whose note quotes the press is still the human's close, because the record's first
// line tells whose it is. A dated refusal of the same reset and a restart leave the card done, with no comment and no second card.
func TestFreezeCardHumanCloseQuotingThePressStaysClosed(t *testing.T) {
	p := newFreezeProbe(t)
	note := "sebastian closed this card.\n\n```\nsebastian's retry press cleared the big class's freeze\n```"
	p.close(40*time.Minute, note, true)
	face := freezeCardOn(t, p.store, 1).Objective
	p.pass(50*time.Minute, true)
	p.restart()
	p.pass(51*time.Minute, false)
	rearmed := slices.ContainsFunc(p.fj.comments, func(c string) bool { return strings.Contains(c, "holds the class again after the retry") })
	if c := freezeCardOn(t, p.store, 1); c.Status != "done" || c.Objective != face || len(p.fj.issues) != 1 || rearmed {
		t.Fatalf("#1 stands %s over %d issues with the comments %q, want it done as the human closed it:\n%s", c.Status, len(p.fj.issues), p.fj.comments, c.Objective)
	}
}

// The line a refused filing logs names the status and what follows. A 401 and a 403 name the bot's
// credential or rights, a 400 and a 423 say Forgejo will not take the request, and a 422 says it cannot process the filing.
func TestFreezeCardRefusalNamesItsStatus(t *testing.T) {
	const credential, restores = "a human fixes the bot's credential or its rights", "a human restores the repository or the bot's access to it"
	for status, want := range map[int]string{
		http.StatusUnauthorized:        credential + ", and each pass tries the card again",
		http.StatusForbidden:           credential + ", and each pass tries the card again",
		http.StatusBadRequest:          "Forgejo will not take the request with status 400: a human reads its answer above and restores what it names, and each pass tries the card again",
		http.StatusLocked:              "Forgejo will not take the request with status 423: a human reads its answer above and restores what it names, and each pass tries the card again",
		http.StatusUnprocessableEntity: "Forgejo cannot process the filing as factoryd sends it, which the answer above explains, and the class's next arm tries it again",
	} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			store := &freezeStore{fakeStore: newFakeStore()}
			forgejo, fj := newAlertForgejo(t)
			now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
			w := freezeWatcher(store, forgejo, &now)
			var said bytes.Buffer
			log.SetOutput(&said)
			fj.fileStatus = status
			store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
				Reset: now.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
			err := w.Check(context.Background())
			log.SetOutput(os.Stderr) // under the log's lock: no write reaches said past here
			text := said.String()
			if err != nil || !strings.Contains(text, want) || !strings.Contains(text, fmt.Sprintf("status %d", status)) ||
				(!strings.Contains(want, credential) && strings.Contains(text, credential)) || strings.Contains(text, restores) {
				t.Fatalf("the pass = %v, want a line saying %q, log:\n%s", err, want, text)
			}
		})
	}
}

// A card that holds two freezes asks for its own freeze. After a press and a dated refusal, the new
// freeze is too young to ask. A day later the card asks for the second freeze alone, once, naming its start.
func TestFreezeCardReopenedCardAsksForItsOwnFreeze(t *testing.T) {
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	for name, restart := range map[string]bool{"the same watcher": false, "a restarted watcher": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := &freezeStore{fakeStore: newFakeStore()}
			forgejo, fj := newAlertForgejo(t)
			now := base
			w := freezeWatcher(store, forgejo, &now)
			pass := func(at time.Duration, arm bool, wantFace, wantComments int) {
				t.Helper()
				now = base.Add(at)
				if arm {
					store.rows = append(store.rows, FreezeEvent{ID: int64(len(store.rows) + 1), Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
						Reset: base.Add(120 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
				}
				if err := w.Check(ctx); err != nil {
					t.Fatal(err)
				}
				if face, comments := freezeSpoke(t, store, fj, 1); face != wantFace || comments != wantComments || len(fj.issues) != 1 {
					t.Fatalf("at %s the ask stands %d times on the face and %d on the issue over %d issues, want %d and %d on the one card:\n%s",
						now.Format("2006-01-02 15:04"), face, comments, len(fj.issues), wantFace, wantComments, freezeCardOn(t, store, 1).Objective)
				}
			}
			pass(0, true, 0, 0)
			pass(25*time.Hour, false, 1, 1)
			now = base.Add(26 * time.Hour)
			if err := w.CloseOnRetry(ctx, "sf/acme", "big", "sebastian"); err != nil {
				t.Fatal(err)
			}
			pass(26*time.Hour+2*time.Minute, true, 0, 1)
			if restart {
				w = freezeWatcher(store, forgejo, &now)
			}
			pass(27*time.Hour, false, 0, 1)
			pass(51*time.Hour, false, 1, 2)
			pass(51*time.Hour+time.Minute, false, 1, 2)
			for _, since := range []string{"2026-11-21T12:00:00Z", "2026-11-22T14:02:00Z"} {
				if n := commentsSaying(fj, "#1 The provider's limit has held the big class since "+since+
					", for more than 24 hours. Add a second model the class can fall back on, switch the class's model in policy, or keep waiting. The work cards ask nothing."); n != 1 {
					t.Fatalf("%d asks name the freeze since %s, want one: %q", n, since, fj.comments)
				}
			}
			if face := freezeCardOn(t, store, 1).Objective; !strings.Contains(face, "The freeze started at 2026-11-22T14:02:00Z.") || !strings.Contains(face, "has held the big class since 2026-11-22T14:02:00Z,") {
				t.Fatalf("the face names another freeze than the one since 14:02:\n%s", face)
			}
		})
	}
}

// A replacement that waits on a restart keeps the clock of the given-up card. A watcher built anew files
// it once Forgejo takes the bot and makes the ask that was due, naming the freeze's start, once.
func TestFreezeCardReplacementKeepsItsClockOverARestart(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "small",
		Reset: base.Add(30 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	fj.deleted, fj.fileStatus = map[int64]bool{1: true}, http.StatusUnauthorized
	now = base.Add(25 * time.Hour)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if c := freezeCardOn(t, store, 1); c.Status != "done" || len(fj.issues) != 1 ||
		!strings.Contains(c.Objective, "The class resets at 2026-11-22T18:00:00Z (the reset the provider named).\nThe freeze started at 2026-11-21T12:00:00Z.") {
		t.Fatalf("the given-up #1 stands %s over %d issues:\n%s", c.Status, len(fj.issues), c.Objective)
	}
	fj.fileStatus = 0
	w = freezeWatcher(store, forgejo, &now)
	for _, at := range []time.Duration{25*time.Hour + 10*time.Minute, 25*time.Hour + 11*time.Minute} {
		now = base.Add(at)
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	face, comments := freezeSpoke(t, store, fj, 2)
	if c := freezeCardOn(t, store, 2); len(fj.issues) != 2 || face != 1 || comments != 1 || !strings.Contains(c.Objective, "has held the small class since 2026-11-21T12:00:00Z,") {
		t.Fatalf("the replacement over %d issues asks %d times on its face and %d on its issue, want #2 with the ask since 12:00, once:\n%s", len(fj.issues), face, comments, c.Objective)
	}
}

// A freeze card a human closed by hand stays closed over a restart. Watchers built anew file nothing for
// that reset, and a dated refusal naming a new reset files a new card.
func TestFreezeCardClosedByAHumanStaysClosedOverARestart(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	arm := func(reset time.Duration) {
		store.rows = append(store.rows, FreezeEvent{ID: int64(len(store.rows) + 1), Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
			Reset: base.Add(reset).Format(time.RFC3339), Words: "free quota exhausted"})
	}
	arm(5 * time.Hour)
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.TransitionTask(ctx, freezeCardOn(t, store, 1).ID, []string{"waiting-human"}, "done"); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Duration{time.Hour, 2 * time.Hour} {
		now = base.Add(at)
		w = freezeWatcher(store, forgejo, &now)
		if err := w.Check(ctx); err != nil || len(fj.issues) != 1 {
			t.Fatalf("the restarted pass at %s = %v over %d issues, want the closed card left alone", now.Format("15:04"), err, len(fj.issues))
		}
	}
	now = base.Add(6 * time.Hour)
	arm(11 * time.Hour)
	if err := w.Check(ctx); err != nil || len(fj.issues) != 2 || freezeCardOn(t, store, 2).Status != "waiting-human" {
		t.Fatalf("the new freeze's pass = %v over %d issues, want #2 filed", err, len(fj.issues))
	}
}

// A Forgejo that fails one class's filing stops no other class. The failed class files its card on a
// later pass with no new row, once Forgejo answers, while the other class's card resumes and closes.
func TestFreezeCardFailedFilingStopsNoOtherClass(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	reset := base.Add(5 * time.Hour).Format(time.RFC3339)
	pass := func(at time.Duration, rows ...FreezeEvent) {
		t.Helper()
		now = base.Add(at)
		for _, r := range rows {
			r.ID, r.Repository, r.At, r.Reset, r.Words = int64(len(store.rows)+1), "sf/acme", now, reset, "free quota exhausted"
			store.rows = append(store.rows, r)
		}
		if err := w.Check(ctx); err != nil || store.storedCursor != int64(len(store.rows)) {
			t.Fatalf("the pass at %s = %v at cursor %d, want it to end past row %d", now.Format("15:04"), err, store.storedCursor, len(store.rows))
		}
	}
	pass(0, FreezeEvent{Kind: "class_frozen", Class: "big"})
	fj.fileStatus = http.StatusInternalServerError
	pass(time.Minute, FreezeEvent{Kind: "class_frozen", Class: "small"})
	pass(5*time.Minute, FreezeEvent{Kind: "class_resumed", Class: "big"})
	if c := freezeCardOn(t, store, 1); !strings.Contains(c.Objective, freezeResumedSentence) {
		t.Fatalf("big's resume stayed unread behind small's failed filing:\n%s", c.Objective)
	}
	pass(10 * time.Minute)
	if c := freezeCardOn(t, store, 1); c.Status != "done" || len(fj.issues) != 1 {
		t.Fatalf("at 12:10 #1 stands %s over %d issues, want it closed and small's filing still kept", c.Status, len(fj.issues))
	}
	fj.fileStatus = 0
	pass(11 * time.Minute)
	if c := freezeCardOn(t, store, 2); c.Status != "waiting-human" || !objectiveHasClassLine(c.Objective, "small") || len(fj.issues) != 2 {
		t.Fatalf("once Forgejo answers, #2 stands %s over %d issues, want small's card", c.Status, len(fj.issues))
	}
}

// The record of a close that a reopen takes off its issue stays confirmed, as the store's does. No heal
// pass then reads it as a close left half done.
func TestFreezeCardForgottenCloseStaysConfirmed(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, _ := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	for i, at := range []time.Duration{0, 20 * time.Minute} {
		now = base.Add(at)
		store.rows = append(store.rows, FreezeEvent{ID: int64(i + 1), Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
			Reset: base.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			now = base.Add(10 * time.Minute)
			if err := w.CloseOnRetry(ctx, "sf/acme", "big", "sebastian"); err != nil {
				t.Fatal(err)
			}
		}
	}
	open, err := store.UnconfirmedFactoryCloses(ctx, 0, 10)
	if c := freezeCardOn(t, store, 1); err != nil || c.Status != "waiting-human" || len(open) != 0 {
		t.Fatalf("after the reopen #1 stands %s with the unconfirmed closes %+v, %v; want it open and none", c.Status, open, err)
	}
}

// freezeTable is one class under a watcher that can be built anew over
// the same store: the rig TestFreezeCardStateTable walks. One running work
// card of the big class waits in sf/acme, the card a resume that held
// wakes.
type freezeTable struct {
	t       *testing.T
	store   *freezeStore
	forgejo *Forgejo
	fj      *alertForgejo
	now     time.Time
	w       *FreezeCard
	in      *Intake
	metrics *telemetry.Metrics
	reader  *sdkmetric.ManualReader
	wakes   []string

	// A fault run: fault fails one write or call, a pass's or a press's
	// error is then the fault's and not the test's. restartOnFault builds
	// the watcher anew right after the pass or the press the fault fired
	// in. A failed press is made again, at once or, with pressLater,
	// after the next pass.
	fault                      *freezeFault
	restartOnFault, pressLater bool
	restarted, pressOwed       bool
	pressFailed                bool
}

func newFreezeTable(t *testing.T) *freezeTable {
	t.Helper()
	forgejo, fj := newAlertForgejo(t)
	fj.listOpen = true
	h := &freezeTable{t: t, store: &freezeStore{fakeStore: newFakeStore()}, forgejo: forgejo, fj: fj, now: freezeTableBase}
	h.metrics, h.reader = testMetrics(t)
	h.in = &Intake{Store: h.store, Forgejo: forgejo, Workflows: &fakeWorkflows{}, BotUser: "factory-agent", Metrics: h.metrics}
	h.store.tasks["work-big"] = Task{ID: "work-big", Kind: "agent", Status: "running", Repository: "sf/acme", RequiredCapabilities: []string{"big"}}
	h.restart()
	return h
}

var freezeTableBase = time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)

func (h *freezeTable) at(d time.Duration) { h.now = freezeTableBase.Add(d) }

func (h *freezeTable) restart() {
	h.w = freezeWatcher(h.store, h.forgejo, &h.now)
	h.w.Metrics = h.metrics
	h.w.Signal = func(_ context.Context, id string) error {
		h.wakes = append(h.wakes, id)
		return nil
	}
}

// row writes the gateway's row of kind for the big class, its reset days
// after 12:00, at the rig's time.
func (h *freezeTable) row(kind string, days int) { h.rowIn("sf/acme", kind, days) }

func (h *freezeTable) rowIn(repo, kind string, days int) { h.rowOn("", repo, kind, days) }

// rowOn writes the row on task's account, as the gateway names the task
// whose call or press made it.
func (h *freezeTable) rowOn(task, repo, kind string, days int) {
	h.store.rows = append(h.store.rows, FreezeEvent{ID: int64(len(h.store.rows) + 1), Repository: repo, TaskID: task, At: h.now, Kind: kind, Class: "big",
		Reset: freezeTableBase.Add(time.Duration(days) * 24 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
}

// arm starts the fault run that fails the write or call numbered failAt;
// 0 fails none and counts them.
func (h *freezeTable) arm(failAt int, after bool) {
	h.fault = &freezeFault{at: failAt, after: after}
	h.store.fault = h.fault
	h.fj.mu.Lock()
	h.fj.fault = func(r *http.Request) bool {
		_, call, _ := strings.Cut(r.URL.Path, "/issues")
		hit := h.fault.fail(strings.ReplaceAll(r.Method+" issues"+call, "/", " "))
		if hit && h.fault.after {
			h.fault.owed = true
			return false
		}
		return hit
	}
	h.fj.faultAfter = func(*http.Request) bool {
		owed := h.fault.owed
		h.fault.owed = false
		return owed
	}
	h.fj.mu.Unlock()
}

// afterFault builds the watcher anew once, right after the pass or the
// press the fault fired in, on a run that restarts.
func (h *freezeTable) afterFault() {
	if h.restartOnFault && !h.restarted && h.fault != nil && h.fault.fired {
		h.restarted = true
		h.restart()
	}
}

func (h *freezeTable) pass() {
	h.t.Helper()
	if err := h.w.Check(context.Background()); err != nil && (h.fault == nil || h.fault.at == 0) {
		h.t.Fatalf("the pass at %s = %v, want it to end", h.now.Format("2006-01-02 15:04"), err)
	}
	h.afterFault()
	if h.pressOwed {
		h.pressOwed = false
		if h.clear() {
			h.closeOnRetry()
		}
	}
}

// press is the retry press as RetryFreeze makes it: only on a card that
// holds, the gateway clears the hold and writes the class_resumed row
// (clear), then the card closes (closePressed). A press that fails is made
// again, as a human presses again, when the card still takes one: the
// gateway writes that press's row too.
func (h *freezeTable) press() {
	h.t.Helper()
	if h.clear() {
		h.closePressed()
	}
}

// clear is the first half of a press: on a card that holds, the gateway
// clears the hold and writes the class_resumed row on the pressed card.
// It answers whether a card took the press.
func (h *freezeTable) clear() bool {
	h.t.Helper()
	open, err := h.store.FreezeCards(context.Background(), "waiting-human")
	if err != nil {
		h.t.Fatal(err)
	}
	i := slices.IndexFunc(open, FreezeCardHolds)
	if i < 0 {
		return false
	}
	h.rowOn(open[i].ID, "sf/acme", "class_resumed", 5)
	return true
}

// closePressed is the second half of a press, after the gateway cleared
// the hold: the card closes.
func (h *freezeTable) closePressed() {
	h.t.Helper()
	if h.closeOnRetry() {
		return
	}
	h.pressFailed = true
	h.afterFault()
	if h.pressLater {
		h.pressOwed = true
		return
	}
	if h.clear() {
		h.closeOnRetry()
	}
}

// holds reports whether a freeze card stands that takes the press.
func (h *freezeTable) holds() bool {
	h.t.Helper()
	open, err := h.store.FreezeCards(context.Background(), "waiting-human")
	if err != nil {
		h.t.Fatal(err)
	}
	return slices.ContainsFunc(open, FreezeCardHolds)
}

// closeOnRetry is the press's close of the card, on a card that holds:
// false when it failed on a fault run.
func (h *freezeTable) closeOnRetry() bool {
	h.t.Helper()
	if !h.holds() {
		return true
	}
	err := h.w.CloseOnRetry(context.Background(), "sf/acme", "big", "sebastian")
	if err != nil && (h.fault == nil || h.fault.at == 0) {
		h.t.Fatal(err)
	}
	return err == nil
}

// heal is the heal pass's finish of the closes factoryd recorded and did
// not confirm for two minutes (HealFactoryCloses).
func (h *freezeTable) heal() {
	h.t.Helper()
	if err := h.in.HealFactoryCloses(context.Background()); err != nil && (h.fault == nil || h.fault.at == 0) {
		h.t.Fatalf("the heal of the unconfirmed closes = %v", err)
	}
}

// settle runs passes, each with the heal's, until two in a row change
// nothing a human or a later freeze can see.
func (h *freezeTable) settle() {
	h.t.Helper()
	prev, same := "", 0
	for range 10 {
		h.pass()
		h.heal()
		if got := h.end(); got == prev {
			same++
		} else {
			prev, same = got, 0
		}
		if same == 2 {
			return
		}
	}
	h.t.Fatalf("ten passes did not settle the cards, which stand:\n%s", prev)
}

// humanClose is a human's close of the open card on issue number through
// the console: recorded as factoryd's in the human's words. With webhook
// the webhook of that close then ends the card; without, it never lands,
// as Forgejo sends none for an issue that was closed already. A close
// that fails on a fault run answers its error to the human, who closes
// again at once or, with pressLater, leaves it at that.
func (h *freezeTable) humanClose(number int64, webhook bool) {
	h.t.Helper()
	ctx := context.Background()
	c := freezeCardOn(h.t, h.store, number)
	if c.Status != "waiting-human" {
		return
	}
	err := closeIssueAsFactory(ctx, h.store, h.forgejo, c, "sebastian closed this card.")
	if err != nil {
		if h.fault == nil || h.fault.at == 0 {
			h.t.Fatal(err)
		}
		h.pressFailed = true
		if !h.pressLater {
			if err = closeIssueAsFactory(ctx, h.store, h.forgejo, c, "sebastian closed this card."); err != nil {
				h.t.Fatal(err)
			}
		}
	}
	// Forgejo sends the webhook when the close changed the issue's state
	if !webhook || h.fj.states[number] != "closed" {
		return
	}
	h.pauseFault(true)
	defer h.pauseFault(false)
	if _, err := h.in.issueClosed(ctx, c, "factory-agent"); err != nil {
		h.t.Fatal(err)
	}
}

// pauseFault stops and starts the fault's count: the webhook's own writes
// are not the watcher's.
func (h *freezeTable) pauseFault(paused bool) {
	if h.fault == nil {
		return
	}
	h.fault.mu.Lock()
	h.fault.paused = paused
	h.fault.mu.Unlock()
}

var freezeCountdownText = regexp.MustCompile(`\(in \d+h \d\dm\)`)

// end describes everything a human or a later freeze can see: each freeze
// card's row and face, its close records and owed reopens, each issue open
// or closed, every comment, the ends counted and the wakes sent. A face's
// countdown is the minute of its write and is left out. An issue is named
// by its repository and its place there, as the fake numbers across
// repositories.
func (h *freezeTable) end() string {
	h.t.Helper()
	ctx := context.Background()
	h.fj.mu.Lock()
	defer h.fj.mu.Unlock()
	name, per := map[int64]string{}, map[string]int{}
	var issues, cards, comments []string
	for i, repo := range h.fj.repos {
		per[repo]++
		n := int64(i + 1)
		name[n] = fmt.Sprintf("%s#%d", repo, per[repo])
		issues = append(issues, fmt.Sprintf("issue %s: %s\n", name[n], cmp.Or(h.fj.states[n], "open")))
	}
	for _, c := range h.store.tasks {
		if c.Source != SourceFreezeCard {
			continue
		}
		d := fmt.Sprintf("card %s: %s\n%s\n", name[c.IssueNumber], c.Status, freezeCountdownText.ReplaceAllString(c.Objective, "(in …)"))
		events, err := h.store.IntakeEvents(ctx, c.ID)
		if err != nil {
			h.t.Fatal(err)
		}
		for _, e := range events {
			d += fmt.Sprintf("  %s on %d, confirmed %v: %s\n", e.Kind, e.CommentID, h.store.confirmedCloses[closeKey(e)], e.Body)
		}
		cards = append(cards, d)
	}
	for _, c := range h.fj.comments {
		var n int64
		fmt.Sscanf(c, "#%d ", &n) // #nosec G104 -- test stub
		comments = append(comments, "comment "+name[n]+strings.TrimPrefix(c, fmt.Sprintf("#%d", n))+"\n")
	}
	slices.Sort(issues)
	slices.Sort(cards)
	slices.Sort(comments)
	return fmt.Sprintf("%s%s%sends counted: %v\nwakes: %v\n", strings.Join(issues, ""), strings.Join(cards, ""), strings.Join(comments, ""),
		h.ends(), slices.Sorted(slices.Values(h.wakes)))
}

// ends is how many freeze cards' ends the run counted.
func (h *freezeTable) ends() float64 {
	h.t.Helper()
	n := 0.0
	for _, c := range sums(h.t, h.reader, "factory.task.outcome") {
		n += c
	}
	return n
}

// reached is the short form of end a named exception asserts: the cards,
// the open issues, and how many comments, ends and wakes.
func (h *freezeTable) reached() string {
	h.t.Helper()
	var open []string
	for i := range h.fj.issues {
		if h.fj.states[int64(i+1)] != "closed" {
			open = append(open, fmt.Sprintf("#%d", i+1))
		}
	}
	return fmt.Sprintf("%s | open %s | %d comments, %v ends, %d wakes", h.cards(), strings.Join(open, " "), len(h.fj.comments), h.ends(), len(h.wakes))
}

// freezeFaultLater are the settles of a run after the one a minute past
// its event: 3 minutes on, when the watcher finishes a close it left
// unconfirmed for two minutes; 6 more, past the five-minute hold of a
// resume the event brought, when the card closes itself and the frozen
// cards wake; and 3 more, for a close of that pass left unconfirmed.
var freezeFaultLater = []time.Duration{3 * time.Minute, 6 * time.Minute, 3 * time.Minute}

// freezeFaultException is a fault the cards cannot converge from to the
// end of the run without it: why, in one line, and what the run reaches
// (reached).
type freezeFaultException struct{ why, reaches string }

// freezeFaults is the fault dimension of scenario: build makes the state
// and event applies what happens to it. It runs once without a fault and
// counts the store's writes and Forgejo's calls, then once for each with
// that one failing once, without a restart and with one right after the
// pass or the press it failed in. A Forgejo call that changes something
// fails in two ways: before its effect, and after it, the answer lost.
// A a press that failed is made again, at
// once and later: a press after the next pass, a human's console close
// not at all. Each run settles a minute after the
// event, where check reads the run without a fault, and then three times
// more to 13 minutes after it (freezeFaultLater). Every run must end
// there as the run without a fault does, but those except names, by "<the failed write or
// call>[/restart][/made again later]", which must reach what
// they name. A wake is made until its record is written, so the run that
// fails that record wakes the same cards once more and is no exception.
// It answers the run without a fault, settled.
func freezeFaults(t *testing.T, build, event, check func(h *freezeTable), except map[string]freezeFaultException) *freezeTable {
	t.Helper()
	run := func(t *testing.T, failAt int, after, restart, pressLater bool) *freezeTable {
		t.Helper()
		h := newFreezeTable(t)
		build(h)
		h.restartOnFault, h.pressLater = restart, pressLater
		h.arm(failAt, after)
		event(h)
		h.now = h.now.Add(time.Minute)
		h.settle()
		if failAt == 0 && check != nil {
			check(h)
		}
		for _, later := range freezeFaultLater {
			h.now = h.now.Add(later)
			h.settle()
		}
		return h
	}
	base := run(t, 0, false, false, false)
	if t.Failed() {
		return base
	}
	want, seen := base.end(), map[string]int{}
	used := map[string]bool{}
	for i, op := range base.fault.ops {
		seen[op]++
		if seen[op] > 1 {
			op = fmt.Sprintf("%s (%d)", op, seen[op])
		}
		for _, mode := range []struct{ after, restart bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
			// only a Forgejo call that changes something has an effect to
			// keep while its answer is lost
			if mode.after && !slices.ContainsFunc([]string{"POST ", "PATCH ", "PUT "}, func(m string) bool { return strings.HasPrefix(op, m) }) {
				continue
			}
			after, restart := mode.after, mode.restart
			for _, pressLater := range []bool{false, true} {
				name := op
				if after {
					name += "/after its effect"
				}
				if restart {
					name += "/restart"
				}
				if pressLater {
					name += "/made again later"
				}
				var h *freezeTable
				t.Run("fault "+name, func(t *testing.T) {
					h = run(t, i+1, after, restart, pressLater)
					if e, named := except[name]; named {
						used[name] = true
						if got := h.reached(); got != e.reaches {
							t.Fatalf("the cards reach %q, want %q (%s)", got, e.reaches, e.why)
						}
						if h.end() == want {
							t.Fatalf("the cards reach the end of the run without a fault, so this is no exception (%s)", e.why)
						}
						return
					}
					if strings.HasPrefix(op, "RecordFreezeWake") {
						// the wake is made until it is recorded: once more
						if again := len(h.wakes) - len(base.wakes); again < 1 || again > len(base.wakes) {
							t.Fatalf("the wake's record failed once and %d cards woke, want the %d of the run without a fault and one wake more of each", len(h.wakes), len(base.wakes))
						}
						h.wakes = slices.Clone(base.wakes)
					}
					if got := h.end(); got != want {
						t.Fatalf("%s failed once and the cards settle at:\n%s\nwant the end of the run without a fault:\n%s", op, got, want)
					}
				})
				if h == nil || !h.pressFailed {
					break // no press failed: pressing again later is no other run
				}
			}
		}
	}
	for name := range except {
		if !used[name] {
			t.Errorf("the exception %q names no fault of this run", name)
		}
	}
	return base
}

// cards describes every freeze card by its issue: its row, its face, the
// reset on its face (R1 five days after 12:00, R2 six) and its ask.
func (h *freezeTable) cards() string {
	h.t.Helper()
	all := map[int64]string{}
	for _, c := range h.store.tasks {
		if c.Source != SourceFreezeCard {
			continue
		}
		face := "frozen"
		for kind, tell := range map[string]string{"resumed": freezeResumedSentence, "pressed": freezePressedSentence, "refused": freezeRefusedSentence} {
			if strings.Contains(c.Objective, tell) {
				face = kind
			}
		}
		d := fmt.Sprintf("#%d %s %s", c.IssueNumber, strings.TrimSuffix(c.Status, "-human"), face)
		switch freezeFaceReset(c.Objective) {
		case freezeTableBase.Add(120 * time.Hour).Format(time.RFC3339):
			d += " R1"
		case freezeTableBase.Add(144 * time.Hour).Format(time.RFC3339):
			d += " R2"
		}
		if strings.Contains(c.Objective, freezeSpokeLead) {
			d += " asked"
		}
		if events, err := h.store.IntakeEvents(context.Background(), c.ID); err != nil {
			h.t.Fatal(err)
		} else if c.Status == "waiting-human" && botCloseRecorded(events, c) {
			d += " +close record"
		}
		all[c.IssueNumber] = d
	}
	var out []string
	for _, n := range slices.Sorted(maps.Keys(all)) {
		out = append(out, all[n])
	}
	return strings.Join(out, "; ")
}

// The state table of one class in one repository: every card state under every event, each also with
// the watcher built anew between them. Each cell names the cards the store holds and the comments
// posted, runs its fault dimension, and a further pass changes nothing.
func TestFreezeCardStateTable(t *testing.T) {
	type cell struct {
		cards    string
		comments int
	}
	ctx := context.Background()
	const frozen1, resumed1, pressed1, closed1, refused1, human1 = "#1 waiting frozen R1", "#1 waiting resumed R1", "#1 done pressed R1", "#1 done resumed R1", "#1 done refused", "#1 done frozen R1"
	states := []struct {
		name  string
		build func(h *freezeTable)
		start string
		cells map[string]cell
	}{
		{"none", func(h *freezeTable) {}, "", map[string]cell{
			"class_frozen same reset": {frozen1, 0}, "class_frozen new reset": {"#1 waiting frozen R2", 0}, "class_resumed": {"", 0}, "press": {"", 0},
			"tick past 5 minutes": {"", 0}, "tick past the limit": {"", 0}, "restart": {"", 0}, "refusal": {"", 0}}},
		{"open frozen", func(h *freezeTable) {
			h.row("class_frozen", 5)
			h.pass()
		}, frozen1, map[string]cell{
			"class_frozen same reset": {frozen1, 0}, "class_frozen new reset": {"#1 waiting frozen R2", 1}, "class_resumed": {resumed1, 0}, "press": {pressed1, 1},
			"tick past 5 minutes": {frozen1, 0}, "tick past the limit": {frozen1 + " asked", 1}, "restart": {frozen1, 0},
			"refusal": {"#1 done refused R1; #2 waiting frozen R1 asked", 1}}},
		{"open resumed", func(h *freezeTable) {
			h.row("class_frozen", 5)
			h.pass()
			h.at(118 * time.Minute)
			h.row("class_resumed", 5)
			h.pass()
		}, resumed1, map[string]cell{
			"class_frozen same reset": {frozen1, 0}, "class_frozen new reset": {"#1 waiting frozen R2", 1}, "class_resumed": {resumed1, 0}, "press": {resumed1, 0},
			"tick past 5 minutes": {closed1, 1}, "tick past the limit": {closed1, 1}, "restart": {resumed1, 0},
			// the card's close is the store's one write; Forgejo, its issue
			// gone, takes neither the comment nor the close
			"refusal": {closed1, 0}}},
		{"done by press", func(h *freezeTable) {
			h.row("class_frozen", 5)
			h.pass()
			h.at(118 * time.Minute)
			h.press()
			h.pass()
		}, pressed1, map[string]cell{
			"class_frozen same reset": {frozen1, 1}, "class_frozen new reset": {"#1 waiting frozen R2", 1}, "class_resumed": {pressed1, 0}, "press": {pressed1, 0},
			"tick past 5 minutes": {pressed1, 0}, "tick past the limit": {pressed1, 0}, "restart": {pressed1, 0}, "refusal": {pressed1, 0}}},
		{"done by self-resume close", func(h *freezeTable) {
			h.row("class_frozen", 5)
			h.pass()
			h.at(time.Hour)
			h.row("class_resumed", 5)
			h.pass()
			h.at(66 * time.Minute)
			h.pass()
		}, closed1, map[string]cell{
			"class_frozen same reset": {closed1 + "; #2 waiting frozen R1", 0}, "class_frozen new reset": {closed1 + "; #2 waiting frozen R2", 0}, "class_resumed": {closed1, 0},
			"press": {closed1, 0}, "tick past 5 minutes": {closed1, 0}, "tick past the limit": {closed1, 0}, "restart": {closed1, 0}, "refusal": {closed1, 0}}},
		{"done by give-up", func(h *freezeTable) {
			h.row("class_frozen", 5)
			h.pass()
			// a re-arm meets the deleted issue and no replacement can be
			// filed; then the class resumes
			h.fj.deleted, h.fj.fileStatus = map[int64]bool{1: true}, http.StatusNotFound
			h.at(time.Hour)
			h.row("class_frozen", 6)
			h.pass()
			h.at(66 * time.Minute)
			h.row("class_resumed", 6)
			h.pass()
			// the resume holds: the frozen card wakes at 13:11
			h.at(72 * time.Minute)
			h.pass()
			h.fj.fileStatus = 0
		}, refused1, map[string]cell{
			"class_frozen same reset": {refused1 + "; #2 waiting frozen R1", 0}, "class_frozen new reset": {refused1 + "; #2 waiting frozen R2", 0}, "class_resumed": {refused1, 0},
			"press": {refused1, 0}, "tick past 5 minutes": {refused1, 0}, "tick past the limit": {refused1, 0}, "restart": {refused1, 0}, "refusal": {refused1, 0}}},
		{"done by a human", func(h *freezeTable) {
			h.row("class_frozen", 5)
			h.pass()
			h.at(118 * time.Minute)
			// the console's close: recorded as factoryd's, in the human's words
			c := freezeCardOn(h.t, h.store, 1)
			if err := closeIssueAsFactory(ctx, h.store, h.forgejo, c, "sebastian closed this card."); err != nil {
				h.t.Fatal(err)
			}
			if err := h.store.TransitionTask(ctx, c.ID, []string{"waiting-human"}, "done"); err != nil {
				h.t.Fatal(err)
			}
		}, human1, map[string]cell{
			"class_frozen same reset": {human1, 0}, "class_frozen new reset": {human1 + "; #2 waiting frozen R2", 0}, "class_resumed": {human1, 0}, "press": {human1, 0},
			"tick past 5 minutes": {human1, 0}, "tick past the limit": {human1, 0}, "restart": {human1, 0}, "refusal": {human1, 0}}},
		{"pending filing", func(h *freezeTable) {
			h.fj.fileStatus = http.StatusUnauthorized
			h.row("class_frozen", 5)
			h.pass()
		}, "", map[string]cell{
			"class_frozen same reset": {frozen1, 0}, "class_frozen new reset": {"#1 waiting frozen R2", 0}, "class_resumed": {"", 0}, "press": {frozen1, 0},
			"tick past 5 minutes": {frozen1, 0}, "tick past the limit": {frozen1 + " asked", 1}, "restart": {frozen1, 0}, "refusal": {"", 0}}},
		{"open frozen, a human's close in flight", func(h *freezeTable) {
			h.row("class_frozen", 5)
			h.pass()
			h.at(118 * time.Minute)
			// the console's close is recorded and the issue closed; the
			// webhook that ends the card has not landed
			if err := closeIssueAsFactory(ctx, h.store, h.forgejo, freezeCardOn(h.t, h.store, 1), "sebastian closed this card."); err != nil {
				h.t.Fatal(err)
			}
		}, frozen1 + " +close record", map[string]cell{
			// the human's close wins: the first pass ends the row, as the
			// card a human closed, whatever the event brings
			"class_frozen same reset": {human1, 0}, "class_frozen new reset": {human1 + "; #2 waiting frozen R2", 0}, "class_resumed": {human1, 0}, "press": {human1, 0},
			"tick past 5 minutes": {human1, 0}, "tick past the limit": {human1, 0}, "restart": {human1, 0}, "refusal": {human1, 0}}},
	}
	events := []struct {
		name  string
		apply func(h *freezeTable)
	}{
		{"class_frozen same reset", func(h *freezeTable) { h.row("class_frozen", 5); h.pass() }},
		{"class_frozen new reset", func(h *freezeTable) { h.row("class_frozen", 6); h.pass() }},
		{"class_resumed", func(h *freezeTable) { h.row("class_resumed", 5); h.pass() }},
		{"press", func(h *freezeTable) { h.press(); h.pass() }},
		{"tick past 5 minutes", func(h *freezeTable) { h.at(125 * time.Minute); h.pass() }},
		{"tick past the limit", func(h *freezeTable) { h.at(25 * time.Hour); h.pass() }},
		{"restart", func(h *freezeTable) { h.restart(); h.pass() }},
		{"refusal", func(h *freezeTable) {
			h.fj.deleted = map[int64]bool{}
			for n := range h.fj.issues {
				h.fj.deleted[int64(n+1)] = true
			}
			if h.fj.fileStatus != 0 {
				h.fj.fileStatus = http.StatusNotFound
			}
			h.at(25 * time.Hour)
			h.pass()
		}},
	}
	for _, state := range states {
		for _, event := range events {
			for _, restarted := range []bool{false, true} {
				name := state.name + "/" + event.name
				if restarted {
					name += "/after a restart"
				}
				t.Run(name, func(t *testing.T) {
					said := 0
					freezeFaults(t, func(h *freezeTable) {
						state.build(h)
						if got := h.cards(); got != state.start {
							h.t.Fatalf("the state stands %q, want %q", got, state.start)
						}
						if restarted {
							h.restart()
						}
						said = len(h.fj.comments)
						h.at(2 * time.Hour)
					}, func(h *freezeTable) {
						event.apply(h)
						if h.fj.fileStatus == http.StatusUnauthorized {
							h.fj.fileStatus = 0
						}
					}, func(h *freezeTable) {
						want := state.cells[event.name]
						if got := h.cards(); got != want.cards || len(h.fj.comments)-said != want.comments {
							h.t.Fatalf("%q with %d comments %q, want %q with %d", got, len(h.fj.comments)-said, h.fj.comments[said:], want.cards, want.comments)
						}
					}, freezeTableExceptions[name])
				})
			}
		}
	}
}

// freezeTableExceptions names, by cell, the faults of the state table that
// cannot converge to the end of the run without them.
var freezeTableExceptions = func() map[string]map[string]freezeFaultException {
	// the press's one write failed and changed nothing; the pass before the
	// second press read the gateway's class_resumed, so the card took the
	// resumed face, which takes no press: it closes itself at 14:05, with
	// the self-resume's comment and not the press's
	lost := freezeFaultException{"the press's write failed and a pass read the class_resumed before the second press: the card closes itself five minutes after the resume",
		"#1 done resumed R1 | open  | 1 comments, 1 ends, 1 wakes"}
	cell := map[string]freezeFaultException{"EndFreezeCard/made again later": lost, "EndFreezeCard/restart/made again later": lost}
	// the pass that read the resume made the kept filing once more, which
	// Forgejo refused, and failed its cursor's write; the next pass read
	// the resume again and made the filing again, which Forgejo then took
	again := freezeFaultException{"the cursor's write failed, so the next pass read the resume again and made the filing again, which Forgejo now took: a card shows the freeze that ended",
		"#1 done resumed R1 | open  | 1 comments, 1 ends, 1 wakes"}
	filed := map[string]freezeFaultException{"SetFreezeCursor": again, "SetFreezeCursor/restart": again}
	return map[string]map[string]freezeFaultException{"open frozen/press": cell, "open frozen/press/after a restart": cell,
		"pending filing/class_resumed": filed, "pending filing/class_resumed/after a restart": filed}
}()

// A card a human closed keeps its face and gets no comment when a dated refusal names a new reset. The
// new freeze files its own card, and only that card asks, 24 hours into its own freeze.
func TestFreezeCardClosedByAHumanUnderTheWatcher(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	pass := func(at, reset time.Duration) {
		t.Helper()
		now = base.Add(at)
		if reset != 0 {
			store.rows = append(store.rows, FreezeEvent{ID: int64(len(store.rows) + 1), Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
				Reset: base.Add(reset).Format(time.RFC3339), Words: "free quota exhausted"})
		}
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	pass(0, 29*time.Hour)
	face := freezeCardOn(t, store, 1).Objective
	if err := store.TransitionTask(ctx, freezeCardOn(t, store, 1).ID, []string{"waiting-human"}, "done"); err != nil {
		t.Fatal(err)
	}
	pass(time.Hour, 48*time.Hour)
	pass(25*time.Hour, 0)
	pass(25*time.Hour+time.Minute, 0)
	asks1, said1 := freezeSpoke(t, store, fj, 1)
	asks2, said2 := freezeSpoke(t, store, fj, 2)
	if c := freezeCardOn(t, store, 1); c.Status != "done" || c.Objective != face || asks1+said1 != 0 || len(fj.issues) != 2 || asks2 != 1 || said2 != 1 || len(fj.comments) != 1 {
		t.Fatalf("#1 stands %s over %d issues with the comments %q, #2 asks %d times; want #1 as the human left it and one ask on #2:\n%s", c.Status, len(fj.issues), fj.comments, said2, c.Objective)
	}
}

// The clock of a given-up card ends with its freeze. When the class resumes and a later refusal names
// the same reset, the new freeze files a card on its own clock and asks nothing at once.
func TestFreezeCardGivenUpClockEndsWithItsFreeze(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	pass := func(at time.Duration, kind string) {
		t.Helper()
		now = base.Add(at)
		if kind != "" {
			store.rows = append(store.rows, FreezeEvent{ID: int64(len(store.rows) + 1), Repository: "sf/acme", At: now, Kind: kind, Class: "small",
				Reset: base.Add(30 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
		}
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	pass(0, "class_frozen")
	fj.deleted = map[int64]bool{1: true}
	pass(25*time.Hour, "")
	pass(25*time.Hour+time.Minute, "")
	if face, said := freezeSpoke(t, store, fj, 2); face != 1 || said != 1 || !strings.Contains(freezeCardOn(t, store, 1).Objective, "The freeze started at 2026-11-21T12:00:00Z.") {
		t.Fatalf("the replacement asks %d times on its face and %d on its issue, #1:\n%s", face, said, freezeCardOn(t, store, 1).Objective)
	}
	pass(26*time.Hour, "class_resumed")
	pass(26*time.Hour+5*time.Minute, "")
	if c1, c2 := freezeCardOn(t, store, 1), freezeCardOn(t, store, 2); c2.Status != "done" || strings.Contains(c1.Objective, "The class resets at") || strings.Contains(c1.Objective, freezeStarted) ||
		!strings.Contains(c1.Objective, freezeRefusedSentence) {
		t.Fatalf("after the resume #2 stands %s and #1 keeps a clock:\n%s", c2.Status, c1.Objective)
	}
	pass(27*time.Hour, "class_frozen")
	pass(27*time.Hour+time.Minute, "")
	if face, said := freezeSpoke(t, store, fj, 3); face != 0 || said != 0 || !strings.Contains(freezeCardOn(t, store, 3).Objective, "The freeze started at 2026-11-22T15:00:00Z.") {
		t.Fatalf("the new freeze's #3 asks %d times on its face and %d on its issue, want its own clock:\n%s", face, said, freezeCardOn(t, store, 3).Objective)
	}
}

// A filing that Forgejo takes late keeps the arm's own time. The card names the freeze since the arm and
// makes the ask that was due on the same pass, once.
func TestFreezeCardKeptFilingKeepsTheArmsClock(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	fj.fileStatus = http.StatusUnauthorized
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: now, Kind: "class_frozen", Class: "big",
		Reset: base.Add(120 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	for _, at := range []time.Duration{0, 25 * time.Hour, 25*time.Hour + time.Minute} {
		now = base.Add(at)
		if at == 25*time.Hour {
			fj.fileStatus = 0
		}
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	face, said := freezeSpoke(t, store, fj, 1)
	if c := freezeCardOn(t, store, 1); face != 1 || said != 1 || !strings.Contains(c.Objective, "The freeze started at 2026-11-21T12:00:00Z.") {
		t.Fatalf("the card filed a day late asks %d times on its face and %d on its issue, want the freeze since 12:00 and one ask:\n%s", face, said, c.Objective)
	}
}

// freezeProbe is a watcher on a clock over one store, the big class armed
// at 12:00 to a reset five hours out and its card #1 filed: the start of
// the probes below.
type freezeProbe struct {
	t       *testing.T
	store   *freezeStore
	forgejo *Forgejo
	fj      *alertForgejo
	base    time.Time
	now     time.Time
	w       *FreezeCard
}

func newFreezeProbe(t *testing.T) *freezeProbe {
	t.Helper()
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	p := &freezeProbe{t: t, store: &freezeStore{fakeStore: newFakeStore()}, forgejo: forgejo, fj: fj, base: base, now: base}
	p.restart()
	p.pass(0, true)
	return p
}

func (p *freezeProbe) restart() { p.w = freezeWatcher(p.store, p.forgejo, &p.now) }

// pass runs the watcher's pass at at past 12:00, after a new class_frozen
// row of the same reset when arm is set.
func (p *freezeProbe) pass(at time.Duration, arm bool) {
	p.t.Helper()
	p.now = p.base.Add(at)
	if arm {
		p.store.rows = append(p.store.rows, FreezeEvent{ID: int64(len(p.store.rows) + 1), Repository: "sf/acme", At: p.now, Kind: "class_frozen", Class: "big",
			Reset: p.base.Add(5 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	}
	if err := p.w.Check(context.Background()); err != nil {
		p.t.Fatal(err)
	}
}

// close closes #1's issue as factoryd's recorded close at at, in said, and
// ends the card when the webhook of that close lands.
func (p *freezeProbe) close(at time.Duration, said string, webhook bool) {
	p.t.Helper()
	p.now = p.base.Add(at)
	card := freezeCardOn(p.t, p.store, 1)
	if err := closeIssueAsFactory(context.Background(), p.store, p.forgejo, card, said); err != nil {
		p.t.Fatal(err)
	}
	if webhook {
		if err := p.store.TransitionTask(context.Background(), card.ID, []string{"waiting-human"}, "done"); err != nil {
			p.t.Fatal(err)
		}
	}
}

// A press whose close the webhook ended does not arm again. A watcher built anew reads the press's row
// as no freeze and leaves the card done with no re-arm comment.
func TestFreezeCardPressAnsweredByItsRow(t *testing.T) {
	p := newFreezeProbe(t)
	p.store.rows = append(p.store.rows, FreezeEvent{ID: 2, Repository: "sf/acme", TaskID: freezeCardOn(t, p.store, 1).ID, At: p.base.Add(10 * time.Minute), Kind: "class_resumed", Class: "big"})
	p.close(10*time.Minute, "sebastian's retry press cleared the big class's freeze: the freeze card closes at once.", true)
	said := len(p.fj.comments)
	p.restart()
	p.pass(11*time.Minute, false)
	p.pass(12*time.Minute, false)
	if c := freezeCardOn(t, p.store, 1); c.Status != "done" || len(p.fj.comments) != said || len(p.fj.issues) != 1 {
		t.Fatalf("#1 stands %s over %d issues with the comments %q, want it done as the press left it", c.Status, len(p.fj.issues), p.fj.comments[said:])
	}
}

// A human's close in flight keeps its record on the issue across a restart. The webhook's close then
// counts as the recorded one, and later passes leave the card as the human closed it.
func TestFreezeCardHumanCloseInFlightKeepsItsRecord(t *testing.T) {
	ctx := context.Background()
	p := newFreezeProbe(t)
	p.close(10*time.Minute, "sebastian closed this card.", false)
	p.restart()
	p.pass(11*time.Minute, false)
	card := freezeCardOn(t, p.store, 1)
	counts, err := closeCounts(ctx, p.store, "factory-agent", nil, card, "factory-agent")
	if err != nil || !counts || card.Status != "waiting-human" {
		t.Fatalf("the webhook's close of #1, which stands %s, counts: %t, %v; want the console's record still on the issue", card.Status, counts, err)
	}
	if err := p.store.TransitionTask(ctx, card.ID, []string{"waiting-human"}, "done"); err != nil {
		t.Fatal(err)
	}
	said := len(p.fj.comments)
	p.pass(12*time.Minute, false)
	p.restart()
	p.pass(13*time.Minute, false)
	if c := freezeCardOn(t, p.store, 1); c.Status != "done" || c.Objective != card.Objective || len(p.fj.comments) != said || len(p.fj.issues) != 1 {
		t.Fatalf("#1 stands %s over %d issues with the comments %q, want it as the human closed it:\n%s", c.Status, len(p.fj.issues), p.fj.comments[said:], c.Objective)
	}
}

// pressedCard builds the big class's card #1, frozen at 12:00 to the
// reset five days out and closed by the retry press at 13:58.
func pressedCard(h *freezeTable) {
	h.row("class_frozen", 5)
	h.pass()
	h.at(118 * time.Minute)
	h.press()
	h.pass()
	h.at(2 * time.Hour)
}

// frozenCard builds the big class's card #1, frozen at 12:00 to the reset
// five days out, and stops the clock at 14:00.
func frozenCard(h *freezeTable) {
	h.row("class_frozen", 5)
	h.pass()
	h.at(2 * time.Hour)
}

// freezeScenario walks the faults of a named scenario (freezeFaults) and
// holds the run without a fault to want, what it reaches 13 minutes after
// its event (reached).
func freezeScenario(t *testing.T, build, event func(h *freezeTable), want string, except map[string]freezeFaultException) {
	t.Helper()
	if got := freezeFaults(t, build, event, nil, except).reached(); got != want {
		t.Fatalf("the cards reach %q, want %q", got, want)
	}
}

// lostPress is the one fault a press does not converge from: its write
// failed and changed nothing, and the pass before the second press read
// the gateway's class_resumed, so the card took the resumed face, which
// takes no press. reaches is where that run ends.
func lostPress(reaches string) map[string]freezeFaultException {
	lost := freezeFaultException{"the press's write failed and a pass read the class_resumed before the second press: no press closes the card", reaches}
	return map[string]freezeFaultException{"EndFreezeCard/made again later": lost, "EndFreezeCard/restart/made again later": lost}
}

// lostClose is the one fault a human's console close does not converge
// from: the close failed before its record, on the read of the issue's
// dependencies or on the record's write, and the human did not close
// again, so nothing says that a human closed the card. reaches is where
// that run ends.
func lostClose(reaches string) map[string]freezeFaultException {
	lost := freezeFaultException{"the human's close failed before its record and the human did not close again: the card goes on as if no one closed it", reaches}
	out := map[string]freezeFaultException{}
	for _, op := range []string{"GET issues 1 dependencies", "InsertIntakeEvent factory_closed"} {
		out[op+"/made again later"], out[op+"/restart/made again later"] = lost, lost
	}
	return out
}

// A dated refusal and the class's resume read in one pass reopen the card with the re-arm's comment and
// put it on its resumed face. It closes itself later, its end counted once and the frozen card woken once.
// Every write and call failing once, with a restart too, ends the same.
func TestFreezeCardFaultsOfAReopenTheResumeFollows(t *testing.T) {
	freezeScenario(t, pressedCard, func(h *freezeTable) {
		h.row("class_frozen", 5)
		h.row("class_resumed", 5)
		h.pass()
	}, "#1 done resumed R1 | open  | 3 comments, 1 ends, 1 wakes", nil)
}

// A freeze that arms and resumes in one pass with no card files a card on its resumed face. It closes
// itself with one comment and wakes the frozen card once. A failed filing is made once more and
// adopts the issue of a filing that Forgejo made and answered with an error.
func TestFreezeCardFaultsOfAFilingTheResumeFollows(t *testing.T) {
	freezeScenario(t, func(h *freezeTable) { h.at(2 * time.Hour) }, func(h *freezeTable) {
		h.row("class_frozen", 5)
		h.row("class_resumed", 5)
		h.pass()
	}, "#1 done resumed R1 | open  | 1 comments, 1 ends, 1 wakes", nil)
}

// A human's close after a press and a re-arm in one second ends the card done under its holding face,
// with the press's, the re-arm's and the human's comments. No later pass opens it again, whichever write of the reopen failed once.
func TestFreezeCardFaultsOfAReopenAHumanThenCloses(t *testing.T) {
	freezeScenario(t, func(h *freezeTable) {
		frozenCard(h)
		h.press()
	}, func(h *freezeTable) {
		h.row("class_frozen", 5)
		h.pass()
		h.pass()
		h.humanClose(1, true)
	}, "#1 done frozen R1 | open  | 3 comments, 1 ends, 0 wakes", lostClose("#1 waiting frozen R1 | open #1 | 2 comments, 1 ends, 0 wakes"))
}

// A human's close of a card whose reopen is owed wins. The next pass ends the row, settles the owed
// reopen with no call and posts no re-arm comment, and the card's end is counted once, by the press.
func TestFreezeCardFaultsOfAHumanCloseWhileTheReopenIsOwed(t *testing.T) {
	freezeScenario(t, pressedCard, func(h *freezeTable) {
		h.fj.refuse = map[int64]int{1: http.StatusBadGateway}
		h.row("class_frozen", 5)
		h.pass()
		h.fj.refuse = nil
		h.humanClose(1, false)
		h.pass()
	}, "#1 done frozen R1 | open  | 2 comments, 1 ends, 0 wakes", lostClose("#1 waiting frozen R1 | open #1 | 2 comments, 1 ends, 0 wakes"))
}

// A human's close inside the five-minute hold, with or without its webhook, ends the card done under its
// resumed face with one comment, counted once. The resume held, so the frozen card wakes once.
func TestFreezeCardFaultsOfAHumanCloseInsideTheHold(t *testing.T) {
	for name, webhook := range map[string]bool{"the webhook lands": true, "no webhook lands": false} {
		t.Run(name, func(t *testing.T) {
			freezeScenario(t, func(h *freezeTable) {
				h.row("class_frozen", 5)
				h.pass()
				h.at(118 * time.Minute)
				h.row("class_resumed", 5)
				h.pass()
				h.at(2 * time.Hour)
			}, func(h *freezeTable) {
				h.humanClose(1, webhook)
				h.pass()
				// a close that left no record leaves the card to close itself
				// at 14:03, with the self-resume's comment and not the human's
			}, "#1 done resumed R1 | open  | 1 comments, 1 ends, 1 wakes", lostClose("#1 done resumed R1 | open  | 1 comments, 1 ends, 1 wakes"))
		})
	}
}

// When two repositories arm one class, each holds its own open card. A filing Forgejo did not take is
// made again by the next pass or by a watcher built anew, in either repository.
func TestFreezeCardFaultsOfTwoRepositoriesFilings(t *testing.T) {
	freezeScenario(t, func(h *freezeTable) {}, func(h *freezeTable) {
		h.rowIn("sf/acme", "class_frozen", 5)
		h.rowIn("sf/other", "class_frozen", 5)
		h.pass()
	}, "#1 waiting frozen R1; #2 waiting frozen R1 | open #1 #2 | 0 comments, 0 ends, 0 wakes", nil)
}

// When one human presses twice and the provider refuses twice, every close and every reopen posts its own
// comment, whichever write or call failed once, with a restart too. A lost press leaves the resumed face, which the next refusal puts back on its holding face.
func TestFreezeCardFaultsOfASecondPressByTheSameHuman(t *testing.T) {
	freezeScenario(t, func(h *freezeTable) {
		h.row("class_frozen", 5)
		h.pass()
		h.at(110 * time.Minute)
		h.press()
		h.pass()
		h.at(115 * time.Minute)
		h.row("class_frozen", 5)
		h.pass()
		h.at(2 * time.Hour)
	}, func(h *freezeTable) {
		h.press()
		h.pass()
		h.now = h.now.Add(time.Minute)
		h.row("class_frozen", 5)
		h.pass()
	}, "#1 waiting frozen R1 | open #1 | 4 comments, 1 ends, 0 wakes", lostPress("#1 waiting frozen R1 | open #1 | 2 comments, 1 ends, 0 wakes"))
}

// A re-arm inside the two minutes a close waits for its finish leaves the card waiting again with the
// press's comment and the re-arm's. A press comment whose post failed is still posted.
func TestFreezeCardFaultsOfAReArmRightAfterThePress(t *testing.T) {
	freezeScenario(t, frozenCard, func(h *freezeTable) {
		h.press()
		h.pass()
		h.now = h.now.Add(time.Minute)
		h.row("class_frozen", 5)
		h.pass()
	}, "#1 waiting frozen R1 | open #1 | 2 comments, 1 ends, 0 wakes", lostPress("#1 waiting frozen R1 | open #1 | 0 comments, 0 ends, 0 wakes"))
}

// One repository whose Forgejo answers 500 to every call stops no other class. The pass ends past
// every row, the healthy repository files its card at once, and a class that resumed wakes and closes as usual.
func TestFreezeCardOneRepositorysForgejoStopsNoOtherClass(t *testing.T) {
	h := newFreezeTable(t)
	h.store.tasks["work-small"] = Task{ID: "work-small", Kind: "agent", Status: "running", Repository: "sf/acme", RequiredCapabilities: []string{"small"}}
	h.fj.downRepos = map[string]bool{"sf/broken": true}
	row := func(repo, kind, class string) {
		h.store.rows = append(h.store.rows, FreezeEvent{ID: int64(len(h.store.rows) + 1), Repository: repo, At: h.now, Kind: kind, Class: class,
			Reset: freezeTableBase.Add(120 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	}
	row("sf/broken", "class_frozen", "big")
	row("sf/broken", "class_resumed", "big")
	row("sf/acme", "class_frozen", "small")
	for minute := range 30 {
		h.at(time.Duration(minute) * time.Minute)
		if minute == 10 {
			row("sf/acme", "class_resumed", "small")
		}
		if err := h.w.Check(context.Background()); err != nil {
			t.Logf("the pass at %s: %v", h.now.Format("15:04"), err)
		}
		wantCursor, wantCard, wantWakes := int64(3), "#1 waiting frozen R1", []string(nil)
		switch {
		case minute >= 15:
			wantCursor, wantCard, wantWakes = 4, "#1 done resumed R1", []string{"work-big", "work-small"}
		case minute >= 10:
			wantCursor, wantCard, wantWakes = 4, "#1 waiting resumed R1", []string{"work-big"}
		case minute >= 5:
			wantWakes = []string{"work-big"}
		}
		if got := h.cards(); h.store.storedCursor != wantCursor || got != wantCard || !slices.Equal(h.wakes, wantWakes) || h.fj.repos[0] != "sf/acme" {
			t.Fatalf("at %s: cursor %d, cards %q in %q, wakes %q; want cursor %d, %q in sf/acme, wakes %q",
				h.now.Format("15:04"), h.store.storedCursor, got, h.fj.repos, h.wakes, wantCursor, wantCard, wantWakes)
		}
	}
}

// A gateway row whose repository is not owner/name cannot be served and holds no other class. The pass
// ends past every row, the other repository files its card, and the next pass does nothing more.
func TestFreezeCardAMalformedRepositoryStopsNoOtherClass(t *testing.T) {
	h := newFreezeTable(t)
	for i, row := range []FreezeEvent{
		{Repository: "nonsense", Kind: "class_frozen", Class: "big"},
		{Repository: "nonsense", Kind: "class_resumed", Class: "big"},
		{Repository: "sf/acme", Kind: "class_frozen", Class: "small"},
	} {
		row.ID, row.At, row.Words = int64(i+1), h.now, "free quota exhausted"
		row.Reset = freezeTableBase.Add(120 * time.Hour).Format(time.RFC3339)
		h.store.rows = append(h.store.rows, row)
	}
	for minute := range 3 {
		h.at(time.Duration(minute) * time.Minute)
		if err := h.w.Check(context.Background()); err != nil {
			t.Logf("the pass at %s: %v", h.now.Format("15:04"), err)
		}
		if got := h.cards(); h.store.storedCursor != 3 || got != "#1 waiting frozen R1" || len(h.fj.repos) != 1 || h.fj.repos[0] != "sf/acme" {
			t.Fatalf("at %s: cursor %d, cards %q in %q; want cursor 3 and small's #1 in sf/acme", h.now.Format("15:04"), h.store.storedCursor, got, h.fj.repos)
		}
	}
}

// An arm that lands between a press's two halves leaves the freeze standing, so the next pass reopens
// the card with the re-arm's comment. A press that clears the hold the arm armed answers the arm too and
// leaves the card closed with one comment, counted once, and the resume that held wakes the frozen card.
func TestFreezeCardFaultsOfAnArmBetweenAPressesClearAndItsClose(t *testing.T) {
	second := freezeFaultException{"the press's write failed and the press made again cleared the hold the arm armed: no freeze stands", "#1 done pressed R1 | open  | 1 comments, 1 ends, 1 wakes"}
	secondPress := map[string]freezeFaultException{"EndFreezeCard": second, "EndFreezeCard/restart": second,
		"EndFreezeCard/made again later": second, "EndFreezeCard/restart/made again later": second}
	freezeScenario(t, frozenCard, func(h *freezeTable) {
		pressed := h.clear()
		h.row("class_frozen", 5)
		h.pass()
		if pressed {
			h.closePressed()
		}
		h.pass()
	}, "#1 waiting frozen R1 | open #1 | 2 comments, 1 ends, 0 wakes", secondPress)
}

// A failed read of the held resumes loses no wake. The passes after the error read the rows again, the
// card closes itself, and the resume that held wakes the running card once.
func TestFreezeCardAFailedReadOfTheHeldResumesLosesNoWake(t *testing.T) {
	h := newFreezeTable(t)
	h.row("class_frozen", 5)
	h.pass()
	h.at(10 * time.Minute)
	h.row("class_resumed", 5)
	h.store.failHeldAt = 2
	if err := h.w.Check(context.Background()); err == nil {
		t.Fatal("the pass whose read of the held resumes failed ended without an error")
	}
	for at := 11 * time.Minute; at <= 16*time.Minute; at += time.Minute {
		h.at(at)
		h.pass()
	}
	if c := freezeCardOn(t, h.store, 1); c.Status != "done" || !slices.Equal(h.wakes, []string{"work-big"}) {
		t.Fatalf("at 12:16 #1 stands %s with the wakes %q, want it done and the running card woken once", c.Status, h.wakes)
	}
}

// A failed read of the standing freezes loses no arm. When Forgejo answers again, the freeze stands by
// the rows and the next pass files the card with the arm's reset, and no second card follows.
func TestFreezeCardAFailedReadOfTheStandingFreezesLosesNoArm(t *testing.T) {
	h := newFreezeTable(t)
	h.row("class_frozen", 5)
	h.fj.mu.Lock()
	h.fj.downRepos = map[string]bool{"sf/acme": true}
	h.fj.mu.Unlock()
	h.store.failStandingAt = 1
	if err := h.w.Check(context.Background()); err == nil {
		t.Fatal("the pass whose read of the standing freezes failed ended without an error")
	}
	h.fj.mu.Lock()
	h.fj.downRepos = nil
	h.fj.mu.Unlock()
	for _, at := range []time.Duration{time.Minute, 2 * time.Minute} {
		h.at(at)
		h.pass()
		if got := h.reached(); got != "#1 waiting frozen R1 | open #1 | 0 comments, 0 ends, 0 wakes" {
			t.Fatalf("at %s the cards reach %q, want #1 filed for the freeze that stands", h.now.Format("15:04"), got)
		}
	}
}

// A lapse and its re-arm that land just before a press are answered by the press, because its row is
// after both arms. The card stays closed with the press's one comment, counted once, and the frozen card wakes once.
// A lost press leaves the card to close itself after the resume.
func TestFreezeCardFaultsOfALapseAndItsReArmRightBeforeThePress(t *testing.T) {
	freezeScenario(t, frozenCard, func(h *freezeTable) {
		h.row("class_resumed", 5)
		h.row("class_frozen", 5)
		h.press()
		h.pass()
	}, "#1 done pressed R1 | open  | 1 comments, 1 ends, 1 wakes", lostPress("#1 done resumed R1 | open  | 1 comments, 1 ends, 1 wakes"))
}

// When a freeze ends, the card first withdraws its ask with the comment's first sentence as a clause,
// and then closes itself.
func TestFreezeCardWithdrawsItsAskWhenItsFreezeEnds(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, _ := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	w.Timeline = &Timeline{Objects: &fakeObjectStore{}, Events: store.fakeStore, Store: store.fakeStore}
	store.rows = append(store.rows, FreezeEvent{ID: 1, Repository: "sf/acme", At: base, Kind: "class_frozen", Class: "big",
		Reset: base.Add(30 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	for _, at := range []time.Duration{0, 25 * time.Hour} {
		now = base.Add(at)
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	card := freezeCardOn(t, store, 1)
	if asks := freezeAsks(t, store)[card.ID]; asks != 1 {
		t.Fatalf("the card asked %d times, want 1", asks)
	}
	now = base.Add(25*time.Hour + 5*time.Minute)
	store.rows = append(store.rows, FreezeEvent{ID: 2, Repository: "sf/acme", At: now, Kind: "class_resumed", Class: "big", Reset: base.Add(30 * time.Hour).Format(time.RFC3339)})
	for _, at := range []time.Duration{0, 6 * time.Minute} {
		now = base.Add(25*time.Hour + 5*time.Minute + at)
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := freezeCardOn(t, store, 1); got.Status != "done" {
		t.Fatalf("the card is %s, want done", got.Status)
	}
	requireWithdrawn(t, store.fakeStore, card.ID, "the freeze of the big class ended: the freeze held 25h 05m, and the card closes", nil)
}

// A press of Retry now, and a card given up on its refused issue, are the
// freeze card's own answers: neither writes a withdrawal row.
func TestFreezeCardRetryAndGiveUpWriteNoWithdrawal(t *testing.T) {
	ctx := context.Background()
	store := &freezeStore{fakeStore: newFakeStore()}
	forgejo, fj := newAlertForgejo(t)
	base := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	now := base
	w := freezeWatcher(store, forgejo, &now)
	w.Timeline = &Timeline{Objects: &fakeObjectStore{}, Events: store.fakeStore, Store: store.fakeStore}
	store.rows = append(store.rows,
		FreezeEvent{ID: 1, Repository: "sf/acme", At: base, Kind: "class_frozen", Class: "big", Reset: base.Add(30 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"},
		FreezeEvent{ID: 2, Repository: "sf/acme", At: base, Kind: "class_frozen", Class: "small", Reset: base.Add(30 * time.Hour).Format(time.RFC3339), Words: "free quota exhausted"})
	if err := w.Check(ctx); err != nil {
		t.Fatal(err)
	}
	fj.deleted = map[int64]bool{2: true}
	now = base.Add(25 * time.Hour)
	for range 2 {
		if err := w.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.CloseOnRetry(ctx, "sf/acme", "big", "sebastian"); err != nil {
		t.Fatal(err)
	}
	for n := int64(1); n <= 2; n++ {
		c := freezeCardOn(t, store, n)
		if c.Status != "done" || len(withdrawnRows(store.fakeStore, c.ID)) != 0 {
			t.Fatalf("#%d is %s with %d withdrawal rows, want it done with none", n, c.Status, len(withdrawnRows(store.fakeStore, c.ID)))
		}
	}
}
