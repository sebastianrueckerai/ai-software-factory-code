package freeze_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// runBase is the clock's start in every test of the run, so two runs of one scenario read alike.
var runBase = time.Now().UTC().Truncate(time.Minute)

// words is a provider's refusal as the gateway records it on class_frozen.
const words = "free quota exhausted, resets 2026-11-22 01:04:50"

// rig is one watcher over a Postgres store and the fake Forgejo, on a clock the test sets. restart
// builds a watcher anew over the same store, as a factoryd restart does.
type rig struct {
	t       *testing.T
	s       *factoryd.PGStore
	f       *forgetest.Forgejo
	fault   *faulty
	fj      *forge.Forgejo
	tl      *factoryd.Timeline
	w       *factoryd.FreezeCard
	base    time.Time
	now     time.Time
	version policy.Version

	flaky *flaky

	mu       sync.Mutex
	signals  []string
	signalIn func(id string) error
}

var errInjected = errors.New("injected store fault")

// flaky is the PGStore with store calls that fail on demand: failing["EndFreezeCard"] = 2 fails that
// method's next two calls.
type flaky struct {
	*factoryd.PGStore
	mu      sync.Mutex
	failing map[string]int
	calls   map[string]int
	nth     map[string]int
	fired   int
}

// failAt makes the k-th call of op fail, counting from the start of the run.
func (f *flaky) failAt(op string, k int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nth[op] = k
}

func (f *flaky) hit(op string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[op]++
	if f.nth[op] == f.calls[op] {
		f.fired++
		return fmt.Errorf("%s: %w", op, errInjected)
	}
	if f.failing[op] > 0 {
		f.failing[op]--
		return fmt.Errorf("%s: %w", op, errInjected)
	}
	return nil
}

func (f *flaky) Task(ctx context.Context, id string) (kernel.Task, bool, error) {
	if err := f.hit("Task"); err != nil {
		return kernel.Task{}, false, err
	}
	return f.PGStore.Task(ctx, id)
}

func (f *flaky) FreezeEvents(ctx context.Context) ([]factoryd.FreezeEvent, int64, error) {
	if err := f.hit("FreezeEvents"); err != nil {
		return nil, 0, err
	}
	return f.PGStore.FreezeEvents(ctx)
}

func (f *flaky) StandingFreezes(ctx context.Context) ([]factoryd.FreezeEvent, error) {
	if err := f.hit("StandingFreezes"); err != nil {
		return nil, err
	}
	return f.PGStore.StandingFreezes(ctx)
}

func (f *flaky) HeldResumes(ctx context.Context) ([]factoryd.FreezeEvent, error) {
	if err := f.hit("HeldResumes"); err != nil {
		return nil, err
	}
	return f.PGStore.HeldResumes(ctx)
}

func (f *flaky) SetFreezeCursor(ctx context.Context, c int64) error {
	if err := f.hit("SetFreezeCursor"); err != nil {
		return err
	}
	return f.PGStore.SetFreezeCursor(ctx, c)
}

func (f *flaky) ListFrozenCards(ctx context.Context, class string) ([]kernel.Task, error) {
	if err := f.hit("ListFrozenCards"); err != nil {
		return nil, err
	}
	return f.PGStore.ListFrozenCards(ctx, class)
}

func (f *flaky) FreezeCards(ctx context.Context, status string) ([]kernel.Task, error) {
	if err := f.hit("FreezeCards"); err != nil {
		return nil, err
	}
	return f.PGStore.FreezeCards(ctx, status)
}

func (f *flaky) SetObjective(ctx context.Context, id, o string) error {
	if err := f.hit("SetObjective"); err != nil {
		return err
	}
	return f.PGStore.SetObjective(ctx, id, o)
}

func (f *flaky) FaceFreezeCard(ctx context.Context, id, face, info string, said kernel.Moments) error {
	if err := f.hit("FaceFreezeCard"); err != nil {
		return err
	}
	return f.PGStore.FaceFreezeCard(ctx, id, face, info, said)
}

func (f *flaky) AskFreezeCard(ctx context.Context, t kernel.Task, face string, a factoryd.HumanAsk) error {
	if err := f.hit("AskFreezeCard"); err != nil {
		return err
	}
	return f.PGStore.AskFreezeCard(ctx, t, face, a)
}

func (f *flaky) EndFreezeCard(ctx context.Context, t kernel.Task, face, comment string, said kernel.Moments) (bool, error) {
	if err := f.hit("EndFreezeCard"); err != nil {
		return false, err
	}
	return f.PGStore.EndFreezeCard(ctx, t, face, comment, said)
}

func (f *flaky) ReopenFreezeCard(ctx context.Context, t kernel.Task, face, comment string, a factoryd.HumanAsk) (string, error) {
	if err := f.hit("ReopenFreezeCard"); err != nil {
		return "", err
	}
	return f.PGStore.ReopenFreezeCard(ctx, t, face, comment, a)
}

func (f *flaky) OwedFreezeReopens(ctx context.Context) ([]factoryd.IntakeEvent, error) {
	if err := f.hit("OwedFreezeReopens"); err != nil {
		return nil, err
	}
	return f.PGStore.OwedFreezeReopens(ctx)
}

func (f *flaky) SettleFreezeReopen(ctx context.Context, id string, issue int64) error {
	if err := f.hit("SettleFreezeReopen"); err != nil {
		return err
	}
	return f.PGStore.SettleFreezeReopen(ctx, id, issue)
}

func (f *flaky) UnconfirmedFreezeCloses(ctx context.Context, d time.Duration) ([]factoryd.IntakeEvent, error) {
	if err := f.hit("UnconfirmedFreezeCloses"); err != nil {
		return nil, err
	}
	return f.PGStore.UnconfirmedFreezeCloses(ctx, d)
}

func (f *flaky) RecordFreezeWake(ctx context.Context, ev factoryd.FreezeEvent) error {
	if err := f.hit("RecordFreezeWake"); err != nil {
		return err
	}
	return f.PGStore.RecordFreezeWake(ctx, ev)
}

func (f *flaky) IntakeEvents(ctx context.Context, id string) ([]factoryd.IntakeEvent, error) {
	if err := f.hit("IntakeEvents"); err != nil {
		return nil, err
	}
	return f.PGStore.IntakeEvents(ctx, id)
}

func (f *flaky) ConfirmFactoryClose(ctx context.Context, id string, issue int64) error {
	if err := f.hit("ConfirmFactoryClose"); err != nil {
		return err
	}
	return f.PGStore.ConfirmFactoryClose(ctx, id, issue)
}

// fail makes the next n calls of store method op fail.
func (r *rig) fail(op string, n int) {
	r.flaky.mu.Lock()
	defer r.flaky.mu.Unlock()
	r.flaky.failing[op] = n
}

// newRig has repositories repos on the fake Forgejo. The clock starts at the real now, which the
// store's own time stamps (intake rows) are near.
func newRig(t *testing.T, repos ...string) *rig {
	t.Helper()
	s := pgStore(t)
	f, _ := newForge(t, repos...)
	fl, fj := withFaults(t, f)
	base := runBase
	r := &rig{t: t, s: s, flaky: &flaky{PGStore: s, failing: map[string]int{}, calls: map[string]int{}, nth: map[string]int{}}, f: f, fault: fl, fj: fj, tl: timeline(t, s), base: base, now: base}
	r.version = policy.Version{Tree: policy.Tree{Document: policy.Document{
		Classes: map[string]policy.Class{
			"big":   {Models: []string{"big"}, Provider: "zai"},
			"small": {Models: []string{"small"}, Provider: "zai"},
			"plain": {Models: []string{"small"}},
		},
		ProviderLimits: map[string]policy.ProviderLimit{"zai": {TZ: "Asia/Singapore"}},
		Waits:          policy.Waits{ProviderLimit: 30 * time.Minute},
	}}}
	r.restart()
	return r
}

// restart is a watcher built anew over the same store.
func (r *rig) restart() {
	r.w = &factoryd.FreezeCard{
		Store: r.flaky, Forgejo: r.fj, Timeline: r.tl,
		Current: func() policy.Version { return r.version },
		Now:     func() time.Time { return r.now },
		Signal: func(_ context.Context, id string) error {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.signals = append(r.signals, id)
			if r.signalIn != nil {
				return r.signalIn(id)
			}
			return nil
		},
	}
}

// at sets the clock d after the base.
func (r *rig) at(d time.Duration) { r.now = r.base.Add(d) }

// check runs one pass and fails the test on its error.
func (r *rig) check() {
	r.t.Helper()
	if err := r.w.Check(context.Background()); err != nil {
		r.t.Fatalf("Check: %v", err)
	}
}

// row writes a gateway row of kind for class on repository at the clock's time; reset names the
// freeze's end ("" for none) and task the card the row is on ("" for none).
func (r *rig) row(repository, kind, class string, reset time.Time, task string) int64 {
	r.t.Helper()
	detail := map[string]any{"class": class, "words": words}
	if !reset.IsZero() {
		detail["reset"] = reset.UTC().Format(time.RFC3339)
	}
	raw, _ := json.Marshal(detail)
	var id int64
	err := r.s.DB().QueryRowContext(context.Background(), `INSERT INTO events (at, repository, task_id, kind, actor, via, detail)
		VALUES ($1, $2, NULLIF($3, ''), $4, 'gateway', 'gateway', $5::jsonb) RETURNING id`, r.now, repository, task, kind, raw).Scan(&id)
	if err != nil {
		r.t.Fatalf("row %s: %v", kind, err)
	}
	return id
}

// frozen is the gateway arming class's hold on repository, resetting d after the clock.
func (r *rig) frozen(repository, class string, d time.Duration) int64 {
	return r.row(repository, "class_frozen", class, r.now.Add(d), "")
}

// resumed is the gateway ending class's hold on repository by itself at the clock's time.
func (r *rig) resumed(repository, class string) int64 {
	return r.row(repository, "class_resumed", class, r.now, "")
}

// work stores n cards of status that hold classes, in repository, named id0..id(n-1).
func (r *rig) work(repository, prefix, status string, n int, classes ...string) []string {
	r.t.Helper()
	var ids []string
	for i := range n {
		id := fmt.Sprintf("%s%d", prefix, i)
		create(r.t, r.s, kernel.Task{ID: id, Kind: "agent", Track: policy.TrackDirect, Status: status, Repository: repository, RequiredCapabilities: classes})
		ids = append(ids, id)
	}
	return ids
}

// freezeCards are the freeze cards of status, oldest first.
func (r *rig) freezeCards(status string) []kernel.Task {
	r.t.Helper()
	cards, err := r.s.FreezeCards(context.Background(), status)
	if err != nil {
		r.t.Fatal(err)
	}
	return cards
}

// cardOf is the one freeze card of class on repository, whatever its status; it fails on none or two.
func (r *rig) cardOf(repository, class string) kernel.Task {
	r.t.Helper()
	var found []kernel.Task
	for _, status := range []string{"waiting-human", "done"} {
		for _, c := range r.freezeCards(status) {
			if c.Repository == repository && strings.Contains(c.Objective, "\nClass: "+class+"\n") {
				found = append(found, c)
			}
		}
	}
	if len(found) != 1 {
		r.t.Fatalf("%s's cards of class %s = %+v, want one", repository, class, found)
	}
	return found[0]
}

// card is card id's row now.
func (r *rig) card(id string) kernel.Task { return task(r.t, r.s, id) }

// said are the comments of card c's issue.
func (r *rig) said(c kernel.Task) []string { return comments(r.f, c.Repository, c.IssueNumber) }

// count is how many of c's issue's comments contain part.
func (r *rig) count(c kernel.Task, part string) int {
	n := 0
	for _, s := range r.said(c) {
		if strings.Contains(s, part) {
			n++
		}
	}
	return n
}

// woken are the ids the watcher's Signal got, in order.
func (r *rig) woken() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.signals)
}

// asks is how many ask rows card id holds.
func (r *rig) asks(id string) int {
	return len(events(r.t, r.s, id, factoryd.EventQuestionAsked))
}

// humanCloses is a human's close of c through the console: Forgejo closes the issue, the close is
// recorded as factoryd's with note. With webhook the close's webhook then ends the row.
func (r *rig) humanCloses(c kernel.Task, note string, webhook bool) {
	r.t.Helper()
	ctx := context.Background()
	repo, err := kernel.SplitRepo(c.Repository)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.fj.CommentOnce(ctx, repo.Owner, repo.Name, c.IssueNumber, note); err != nil {
		r.t.Fatal(err)
	}
	r.f.Close(c.Repository, c.IssueNumber, "sebastian")
	if _, err := r.s.InsertIntakeEvent(ctx, factoryd.IntakeEvent{TaskID: c.ID, Kind: factoryd.IntakeFactoryClosed, Author: "factoryd", CommentID: c.IssueNumber, Body: note}); err != nil {
		r.t.Fatal(err)
	}
	if webhook {
		if err := r.s.TransitionTask(ctx, c.ID, []string{"waiting-human"}, "done"); err != nil {
			r.t.Fatal(err)
		}
	}
}

// backdate makes every intake row of card id older by d, as the store's clock moving on does.
func (r *rig) backdate(id string, d time.Duration) {
	exec(r.t, r.s, `UPDATE intake_events SET created_at = created_at - $2 * interval '1 second' WHERE task_id = $1`, id, d.Seconds())
}
