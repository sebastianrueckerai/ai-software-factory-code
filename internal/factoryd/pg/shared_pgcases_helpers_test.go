package pg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// monitorAt is the monitor rig's clock: 12:00 on 2026-11-04.
var monitorAt = time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

// monitorRig is a monitor on Postgres over demo-app/demo-app at monitorAt,
// under the project tree's policy, whose queue bound is 2h. Forgejo keeps
// the comments by issue, answers an issue's state and closes it, and the
// object store fails the read of one key. The workflows record every
// signal.
type monitorRig struct {
	m       *Monitor
	s       *PGStore
	forge   *monitorForge
	objects *unreadableObjects
	signals *caseSignals
}

// unreadableObjects is a fake object store whose Get of key unreadable
// fails, as S3 does when it is down.
type unreadableObjects struct {
	fakeObjectStore
	unreadable string
}

func (o *unreadableObjects) Get(ctx context.Context, key string) ([]byte, error) {
	if key == o.unreadable {
		return nil, errors.New("the object store is down")
	}
	return o.fakeObjectStore.Get(ctx, key)
}

// monitorForge is a Forgejo for the issues of demo-app/demo-app.
type monitorForge struct {
	mu       sync.Mutex
	comments map[int64][]string
	posted   int
	closed   map[int64]bool
	closes   []int64
	// failComments fails that many comment posts, and failClose every
	// close
	failComments int
	failClose    bool
	// branches answers each named branch of the bot's fork with its head;
	// any other branch is missing
	branches map[string]string
}

func (f *monitorForge) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if head, ok := f.branches[strings.TrimPrefix(r.URL.Path, "/api/v1/repos/factory-agent/demo-app/branches/")]; ok {
			fmt.Fprintf(w, `{"commit": {"id": %q}}`, head)
			return
		}
		rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/repos/demo-app/demo-app/issues/")
		if !ok {
			rest, ok = strings.CutPrefix(r.URL.Path, "/api/v1/repos/sf/r/issues/")
		}
		number, sub, _ := strings.Cut(rest, "/")
		n, err := strconv.ParseInt(number, 10, 64)
		switch {
		case !ok || err != nil:
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && sub == "comments" && f.failComments > 0:
			f.failComments--
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodPost && sub == "comments":
			var c struct{ Body string }
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &c)
			f.comments[n] = append(f.comments[n], c.Body)
			f.posted++
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id": %d}`, 500+f.posted)
		case strings.HasPrefix(sub, "labels"):
			fmt.Fprint(w, `[]`)
		case r.Method == http.MethodGet && sub == "":
			state := "open"
			if f.closed[n] {
				state = "closed"
			}
			fmt.Fprintf(w, `{"number": %d, "state": %q}`, n, state)
		case r.Method == http.MethodPatch && sub == "" && f.failClose:
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodPatch && sub == "":
			f.closed[n] = true
			f.closes = append(f.closes, n)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		default:
			// an issue's dependencies among them: none
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// monitorStore is a Postgres store with no cards but cardCaseStore's
// t1410 on sf/r, no events and no monitor cursor.
func monitorStore(t *testing.T) *PGStore {
	t.Helper()
	s := cardCaseStore(t, "pg_monitor")
	if _, err := s.PgDB().ExecContext(context.Background(), `TRUNCATE monitor_cursor`); err != nil {
		t.Fatal(err)
	}
	return s
}

func newMonitorRig(t *testing.T) monitorRig {
	t.Helper()
	s := monitorStore(t)
	v := policy.Version{ID: 7, Tree: projectTree(t)}
	cfg := testRunnerConfig()
	cfg.Policy = func() policy.Version { return v }
	signals := &caseSignals{}
	cfg.Workflows = signals
	forge := &monitorForge{comments: map[int64][]string{}, closed: map[int64]bool{}}
	objects := &unreadableObjects{}
	now := func() time.Time { return monitorAt }
	r := factoryd.PgRigRunner(s, objects, cfg, &Timeline{Objects: objects, Events: s, Store: s},
		&Forgejo{BaseURL: forge.serve(t).URL, BotUser: "factory-agent", BotPassword: "pw"})
	r.PgSetNow(now)
	m := &Monitor{Store: s, Runner: r, Policy: func() policy.Tree { return v.Tree }, Now: now}
	return monitorRig{m: m, s: s, forge: forge, objects: objects, signals: signals}
}

// card files agent card id on issue of demo-app/demo-app on the direct
// track in status at 08:00, four hours before the rig's clock.
func (g monitorRig) card(t *testing.T, id string, issue int64, status string) {
	t.Helper()
	ctx := context.Background()
	if err := g.s.CreateTask(ctx, Task{ID: id, Kind: "agent", Status: status, Objective: "x", Repository: "demo-app/demo-app",
		IssueNumber: issue, Track: policy.TrackDirect, BudgetEUR: 3}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if _, err := g.s.PgDB().ExecContext(ctx, `UPDATE tasks SET created_at = $2 WHERE id = $1`, id, monitorAt.Add(-4*time.Hour)); err != nil {
		t.Fatal(err)
	}
}

// queued files queued card id on issue, held by the count since 09:00:
// three hours against the queue's bound of 2h, passed over by the card of
// issue+100 (aheadOf).
func (g monitorRig) queued(t *testing.T, id string, issue int64) {
	t.Helper()
	g.card(t, id, issue, "queued")
	if err := g.s.SetQueueReason(context.Background(), id, "work bound 3 of 3", monitorAt.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	g.aheadOf(t, id, issue)
}

// aheadOf files the card of issue+100, merged now, filed at 10:00 after
// the card of id and admitted at 11:00 while that card waited: the queue
// passed the card of id over.
func (g monitorRig) aheadOf(t *testing.T, id string, issue int64) {
	t.Helper()
	g.card(t, id+"-ahead", issue+100, "merged")
	if _, err := g.s.PgDB().ExecContext(context.Background(), `UPDATE tasks SET created_at = $2, admitted_at = $3 WHERE id = $1`,
		id+"-ahead", monitorAt.Add(-2*time.Hour), monitorAt.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
}

// event records an event of kind on card id, on issue, at at.
func (g monitorRig) event(t *testing.T, id string, issue int64, kind string, detail map[string]any, at time.Time) int64 {
	t.Helper()
	n, err := g.s.Record(context.Background(), Event{Repository: "demo-app/demo-app", TaskID: id, IssueNumber: issue, Kind: kind,
		Actor: FactoryDecider, Via: ViaFactoryd, Detail: detail, At: at})
	if err != nil || n == 0 {
		t.Fatalf("Record %s = %d, %v", kind, n, err)
	}
	return n
}

// filed records card id's card_created row with its budget of 3 EUR, so
// the budget moved by no event.
func (g monitorRig) filed(t *testing.T, id string, issue int64) int64 {
	t.Helper()
	return g.event(t, id, issue, EventCardCreated, map[string]any{"budget_eur": 3.0}, monitorAt.Add(-4*time.Hour))
}

func (g monitorRig) pass(t *testing.T) {
	t.Helper()
	if err := g.m.Pass(context.Background()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
}

// rung2Faces hands up, with nothing found, each of card id's cases rung 2
// holds, as rung 2's turn does, so each faces the human.
func (g monitorRig) rung2Faces(t *testing.T, id string) {
	t.Helper()
	ctx := context.Background()
	cases, err := g.s.OpenCasesOf(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if _, err := g.m.Runner.HandUpRung2(ctx, id, c.ID, "", RungTwoRecommendation{}, nil); err != nil {
			t.Fatalf("rung 2's hand-up of case %d: %v", c.ID, err)
		}
	}
}

// wakeCases runs the case-wake pass once.
func (g monitorRig) wakeCases(t *testing.T) {
	t.Helper()
	if err := g.m.WakeCases(context.Background()); err != nil {
		t.Fatalf("WakeCases: %v", err)
	}
}

func (g monitorRig) cursor(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := g.s.PgDB().QueryRowContext(context.Background(), `SELECT event_id FROM monitor_cursor`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// flagCases are card id's monitor_flag cases by state key, one case per
// key in any status.
func (g monitorRig) flagCases(t *testing.T, id string) map[string]Case {
	t.Helper()
	cases, err := g.s.CasesOf(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Case{}
	for _, c := range cases {
		if c.Kind != CaseMonitorFlag {
			continue
		}
		if have, ok := out[c.StateKey]; ok {
			t.Fatalf("%s has two flag cases on %s: %d (%s) and %d (%s)", id, c.StateKey, have.ID, have.Status, c.ID, c.Status)
		}
		out[c.StateKey] = c
	}
	return out
}

// A queued card held three hours by the count since 09:00, the filing at
// 08:00, against the 2h bound: queued_over_bound's case, which
// wait_over_bound on the same wait leaves alone.
const (
	queuedSince    = "2026-11-04T09:00:00Z"
	queuedKey      = "queued_over_bound|queued|" + queuedSince
	queuedLine     = "Monitor flag: queued_over_bound(#112 started ahead of it)"
	queuedAsk      = "Another card started ahead of this card while it waited for a free place to run. Is that fine?"
	queuedPress    = "“It is fine, go on” or “Not now”"
	monitorHandsUp = "no resolver fits"
)

// face is the comment of a monitor case's face on card id for line: the
// card goes on, and press names the answers its face on the board offers.
func face(ask, why, press string) string {
	return ask + "\n\n" + why + "\n\nThis card builds “x”.\n\nNo session has run on its 3.00 EUR budget yet.\n\nAll of its work is still to do.\n\n" +
		"The card goes on meanwhile. Press " + press + " on the board."
}

const (
	queuedWhy = "The queue takes resumed cards first, then the oldest, and starts one whenever a place is free."
)

// assertQueueCase checks that card id carries the queue's flag case alone,
// at the human with rung 0's hand-up, rung 2's and the human's step, its
// facts naming the flag, its state and the wait, beside the digest, and that the card
// stays queued on its reason with no ask of its own.
func (g monitorRig) assertQueueCase(t *testing.T, id string, issue int64) {
	t.Helper()
	ctx := context.Background()
	cases := g.flagCases(t, id)
	c, ok := cases[queuedKey]
	detail := fmt.Sprintf("#%d started ahead of it", issue+100)
	if len(cases) != 1 || !ok || c.Status != CaseAtHuman || c.Problem != queuedAsk || c.Facts["reason"] != "Monitor flag: queued_over_bound("+detail+")" {
		t.Fatalf("%s's flag cases = %v, want %s alone at the human asking %q on %q", id, slices.Sorted(maps.Keys(cases)), queuedKey, queuedAsk, detail)
	}
	digest, _ := c.Facts["digest"].(string)
	if c.Facts["flag"] != "queued_over_bound" || c.Facts["detail"] != detail || c.Facts["state"] != "queued|"+queuedSince ||
		c.Facts["wait"] != "queued" || c.Facts["since"] != queuedSince || c.Facts["bound"] != "2h" ||
		!strings.Contains(digest, "flags: queued_over_bound("+detail+"), wait_over_bound(queued since +1:00)") {
		t.Fatalf("%s's case facts = %v, want the flag, its detail, state queued|%s, the queued wait since then against 2h and the digest", id, c.Facts, queuedSince)
	}
	steps := caseStepsOf(t, g.s, c.ID)
	if len(steps) != 3 || steps[0].Rung != 0 || steps[0].Found != monitorHandsUp || steps[0].Outcome != StepHandedUp ||
		steps[1].Rung != 2 || steps[1].Outcome != StepHandedUp || steps[2].Rung != 3 || steps[2].Outcome != StepInProgress {
		t.Fatalf("%s's case steps = %+v, want rung 0's hand-up, rung 2's and the human's step", id, steps)
	}
	task, _, err := g.s.Task(ctx, id)
	if err != nil || task.Status != "queued" || task.QueueReason != "work bound 3 of 3" {
		t.Fatalf("%s = %s on %q, %v; want it queued on its reason", id, task.Status, task.QueueReason, err)
	}
	if intake, err := g.s.IntakeEvents(ctx, id); err != nil || len(intake) != 0 {
		t.Fatalf("%s's intake rows = %+v, %v; want none: the card asked nothing", id, intake, err)
	}
}

// logs captures the log lines a test writes.
func logs(t *testing.T) *strings.Builder {
	t.Helper()
	var b strings.Builder
	was := log.Writer()
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(was) })
	return &b
}

func storedOffers(t *testing.T, ask map[string]any) []AskOffer {
	t.Helper()
	b, err := json.Marshal(ask["offers"])
	if err != nil {
		t.Fatal(err)
	}
	var out []AskOffer
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("stored offers %s: %v", b, err)
	}
	return out
}

func offerValues(offers []AskOffer) []string {
	var out []string
	for _, o := range offers {
		out = append(out, o.Value)
	}
	return out
}
