package factoryd

import (
	"context"
	"fmt"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// factsRig is a runner on a fake store, a fake object store and a Forgejo
// whose head h2 is green and whose fork holds no branch of a card, at noon
// on 2026-11-03, under a policy where card t1, a card of
// demo-app/demo-app, runs the direct track's coder
// class: 3 sessions, 10 minutes of agent time, task_max_eur 5, floors of
// 0.30 EUR cheap and 0.60 EUR frontier, and the default pool and card
// draw. Its last session ran on small, whose recorded opening is two
// calls at once (TestSessionFundedPricesASessionsOpening's s1): 44,342
// bytes on big and 7,031 on small, each asking 24,576 output tokens, held
// at 0.501666 + 0.105335 = 0.607001 EUR.
type factsRig struct {
	r     *Runner
	store *fakeStore
	tl    *Timeline
}

func (g factsRig) event(task string, at time.Time, kind string, detail map[string]any) {
	g.store.events = append(g.store.events, Event{ID: int64(len(g.store.events) + 1), At: at, Repository: "demo-app/demo-app",
		TaskID: task, Kind: kind, Detail: detail})
}

// card writes t1's life: a draw at h1 with red checks, a push, h2 reviewed
// twice and approved the second time, green, a push of h3 the merge gate
// has not read whose review has concerns, and a fund at 10:04 on h2 with
// the findings idA and idB and no push after it. A draw of t1 last month and one of t2 this month count
// for the card and for the pool. t1 depends on a failed card already
// retried, one the policy forbade, one whose issue closed, a running and
// a done one. A case on h1 ran its checks again, one on h2 resumed.
func (g factsRig) card() {
	g.event("t1", time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC), EventCardFunded, map[string]any{"pool": true, "rung": 1, "amount_eur": 2.0})
	g.event("t2", factsAt(8, 0), EventCardFunded, map[string]any{"pool": true, "rung": 2, "amount_eur": 1.0})
	g.event("t1", factsAt(9, 0), EventCardExtended, map[string]any{"pool": true, "rung": 1, "sessions": 1, "agent_time_s": 300,
		"amount_eur": 0.0, "head": "h1", "checks": "red"})
	g.event("t1", factsAt(9, 10), EventGateHead, map[string]any{"head": "h1"})
	g.event("t1", factsAt(9, 20), EventSessionPushed, map[string]any{"session": "s2"})
	g.event("t1", factsAt(9, 30), EventModelReview, map[string]any{"commit": "h2", "round": 1, "reviewed": true, "verdict": "concerns"})
	g.event("t1", factsAt(9, 40), EventGateHead, map[string]any{"head": "h2"})
	g.event("t1", factsAt(9, 45), EventModelReview, map[string]any{"commit": "h2", "round": 2, "reviewed": true, "verdict": "approve"})
	g.event("t1", factsAt(9, 48), EventSessionPushed, map[string]any{"session": "s3"})
	g.event("t1", factsAt(9, 50), EventModelReview, map[string]any{"commit": "h3", "round": 1, "reviewed": true, "verdict": "concerns"})
	g.event("t1", factsAt(10, 4), EventCardFunded, map[string]any{"pool": true, "rung": 3, "amount_eur": 0.5, "head": "h2", "checks": "green",
		"findings": []any{idB, idA}})
	for id, d := range map[string]Task{
		"d1": {IssueNumber: 20, Status: "failed"}, "d2": {IssueNumber: 21, Status: "failed"},
		"d3": {IssueNumber: 22, Status: "running"}, "d4": {IssueNumber: 23, Status: "done"}, "d5": {IssueNumber: 24, Status: "closed"},
		RetryID("d1"): {IssueNumber: 30, Status: "queued"},
	} {
		d.ID, d.Repository = id, "demo-app/demo-app"
		g.store.tasks[id] = d
	}
	g.store.deps = map[string][]string{"t1": {"d1", "d2", "d3", "d4", "d5"}}
	g.event("d1", factsAt(8, 30), EventTaskEnded, map[string]any{"state": "failed", "reason": "session error: the pod is gone"})
	g.event("d1", factsAt(8, 31), EventQuestionWithdrawn, map[string]any{"reason": "moved on"})
	g.event("d2", factsAt(8, 40), EventTaskEnded, map[string]any{"state": "failed",
		"reason": "policy version 7: risk class forbidden is forbidden to agents: .forgejo/ci.yaml"})
	g.event("d5", factsAt(8, 50), EventTaskEnded, map[string]any{"state": "closed", "reason": ReasonIssueClosed})
	g.store.cases = []Case{
		{ID: 1, TaskID: "t1", Kind: CaseSessionCap, Facts: map[string]any{"head": "h1"}, Resolution: &CaseResolution{Action: ActRerunChecks}},
		{ID: 2, TaskID: "t1", Kind: CaseSessionCap, Facts: map[string]any{"head": "h2"}, Resolution: &CaseResolution{Action: ActResume}},
	}
}

// timeline writes t1's checks, reviews and audit: of the findings on h2,
// the newest review's and the audit's are open.
func (g factsRig) timeline(t *testing.T) {
	t.Helper()
	for _, l := range []struct {
		at     time.Time
		step   string
		detail map[string]any
	}{
		{factsAt(9, 5), "checks", map[string]any{"commit": "h1", "state": "failure", "findings": []string{"check lint failed"}}},
		{factsAt(9, 30), "model_review", map[string]any{"commit": "h2", "verdict": "concerns", "findings": []string{"an older remark"}}},
		{factsAt(9, 45), "model_review", map[string]any{"commit": "h2", "verdict": "approve", "findings": []string{findingA}}},
		{factsAt(9, 46), "audit", map[string]any{"commit": "h2", "verdict": "findings", "findings": []map[string]any{{"item": findingB}}}},
	} {
		g.tl.now = func() time.Time { return l.at }
		if err := g.tl.Append(context.Background(), "t1", l.step, l.detail); err != nil {
			t.Fatalf("append %s: %v", l.step, err)
		}
	}
}

// A merge conflict stands on the head the newest merge_conflict line names, with that line's
// refusal. None stands on a head no line names, on no head, or on an empty timeline, or once the
// pull request's head moved on outside the run.
func TestStandingConflictIsTheNewestRefusalOnTheHead(t *testing.T) {
	const conflict = `{"step":"merge_conflict","commit":"aaa","refusal":"X"}` + "\n"
	one := []byte(conflict + `{"step":"pushed","commit":"bbb"}` + "\n")
	two := []byte(`{"step":"merge_conflict","commit":"aaa","refusal":"X1"}` + "\n" + `{"step":"merge_conflict","commit":"aaa","refusal":"X2"}` + "\n")
	webhook := []byte(conflict + `{"step":"event","event":"merge_moved_head","pr":9,"head":"ccc"}` + "\n")
	gate := []byte(conflict + `{"step":"merge_moved_head","pr":9,"commit":"aaa","head":"ccc","approver":"sebastian"}` + "\n")
	before := []byte(`{"step":"event","event":"merge_moved_head","pr":9,"head":"ccc"}` + "\n" + conflict)
	same := []byte(conflict + `{"step":"event","event":"merge_moved_head","pr":9,"head":"aaa"}` + "\n")
	for _, c := range []struct {
		name string
		tl   []byte
		head string
		want string
	}{
		{"the conflict's head", one, "aaa", "X"},
		{"the pushed head", one, "bbb", ""},
		{"no head", one, "", ""},
		{"two lines on the head", two, "aaa", "X2"},
		{"no lines", nil, "aaa", ""},
		{"moved by the webhook", webhook, "aaa", ""},
		{"the webhook's moved head", webhook, "ccc", ""},
		{"moved at the merge gate", gate, "aaa", ""},
		{"moved before the conflict", before, "aaa", "X"},
		{"moved onto the conflict's head", same, "aaa", "X"},
	} {
		if got := standingConflict(c.tl, c.head); got != c.want {
			t.Errorf("%s: standingConflict = %q, want %q", c.name, got, c.want)
		}
	}
}

// pressedRoom is the money a press of "Give more room" with its defaults
// adds on facts f.
func pressedRoom(t *testing.T, f Facts) float64 {
	t.Helper()
	a, _ := AnswerFor(ActExtend, f)
	res, err := a.Press(f, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	room, _ := res.room(f.atCap())
	return room.EUR
}

// An extend of lines alone and an extend of nothing draw nothing from the pool. Their rows are
// no last draw, so the earlier fund stays the last, and a card with no other row has none.
func TestEventFactsPassOverADrawOfNothing(t *testing.T) {
	row := func(at time.Time, kind string, detail map[string]any) Event {
		d := map[string]any{"pool": true, "head": "h2", "checks": "green", "sessions": 0.0, "agent_time_s": 0.0, "amount_eur": 0.0}
		maps.Copy(d, detail)
		return Event{At: at, Kind: kind, Detail: d}
	}
	lines := row(factsAt(10, 30), EventCardExtended, map[string]any{"lines": 40.0})
	nothing := row(factsAt(10, 20), EventCardExtended, nil)
	fund := row(factsAt(10, 4), EventCardFunded, map[string]any{"amount_eur": 0.5})
	var f CaseFacts
	f.eventFacts([]Event{lines, nothing, fund})
	if f.LastDrawAt == nil || !f.LastDrawAt.Equal(factsAt(10, 4)) {
		t.Fatalf("last draw at %v, want the fund's 10:04", f.LastDrawAt)
	}
	var none CaseFacts
	if none.eventFacts([]Event{lines, nothing}); none.LastDrawAt != nil {
		t.Fatalf("last draw at %v, want none", none.LastDrawAt)
	}
}

// A limit of whole hours reads in hours, any other in whole minutes, and
// one under a minute in seconds.
func TestMinutesWordSaysWholeHoursInHours(t *testing.T) {
	for d, want := range map[time.Duration]string{
		time.Second:                     "1 second",
		30 * time.Second:                "30 seconds",
		time.Minute:                     "1 minute",
		59 * time.Minute:                "59 minutes",
		59*time.Minute + 40*time.Second: "1 hour",
		time.Hour:                       "1 hour",
		90 * time.Minute:                "90 minutes",
		2 * time.Hour:                   "2 hours",
		24 * time.Hour:                  "24 hours",
	} {
		if got := minutesWord(d); got != want {
			t.Errorf("%s reads %q, want %q", d, got, want)
		}
	}
}

// roomStore is a fake store whose Free reads the caps of the request as
// ReadFree does: the factory's month cap less monthSpent, the project's
// cap less projectSpent and projectHeld under a cap, +Inf without one.
type roomStore struct {
	*fakeStore
	monthSpent, projectSpent, projectHeld float64
	err                                   error
}

func (s roomStore) Free(ctx context.Context, r policy.HoldRequest) (policy.TaskFree, policy.Free, error) {
	if s.err != nil {
		return policy.TaskFree{}, policy.Free{}, s.err
	}
	own, f, err := s.fakeStore.Free(ctx, r)
	f.Day, f.Month, f.Project = math.Inf(1), r.MonthEUR-s.monthSpent, r.ProjectEUR-s.projectSpent-s.projectHeld
	return own, f, err
}

func newFactsRig(t *testing.T) factsRig {
	t.Helper()
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/repos/factory-agent/demo-app/branches/") {
			http.NotFound(w, r)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/demo-app/demo-app/commits/w1/status":
			fmt.Fprint(w, `{"state":"","statuses":[]}`)
			return
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/factory-agent/demo-app/git/commits/w1":
			fmt.Fprintf(w, `{"commit":{"committer":{"email":%q}},"parents":[{"sha":"h2"}]}`, wipEmail)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/repos/demo-app/demo-app/commits/h2/status" {
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, `{"state":"success","statuses":[{"status":"success","context":"ci / check"}]}`)
	}))
	t.Cleanup(forge.Close)
	v := policy.Version{ID: 7, Tree: projectTree(t)}
	v.Document.Budget.SessionFloorCheapEUR, v.Document.Budget.SessionFloorFrontierEUR = 0.3, 0.6
	// the card's agent time is 15m
	v.Document.Limits.AgentTime = 15 * time.Minute
	cfg := testRunnerConfig()
	cfg.Policy = func() policy.Version { return v }
	cfg.Prices = aliasPrices{"big": {In: 3e-6, CacheRead: 3e-7, Out: 1.5e-5, MaxOutput: 32768},
		"small": {In: 1e-6, CacheRead: 1e-7, Out: 4e-6, MaxOutput: 32768}}
	store, objects := newFakeStore(), &fakeObjectStore{}
	store.openings = map[string]policy.Opening{"small": {Sessions: [][]policy.OpeningCall{{
		{Ref: "big", Bytes: 44342, WantOut: 24576}, {Ref: "small", Bytes: 7031, WantOut: 24576}}}}}
	r := assemble(&runnerBase{store: store, objects: objects, cfg: cfg, now: func() time.Time { return factsNow },
		forgejo: &Forgejo{BaseURL: forge.URL, BotUser: "factory-agent", BotPassword: "pw"}})
	store.tasks["t1"] = Task{ID: "t1", Kind: "agent", Repository: "demo-app/demo-app", IssueNumber: 12, Status: "waiting-human",
		Gate: GateApproval, Track: policy.TrackDirect, PRNumber: 9, ModelAlias: "small",
		BudgetEUR: 5, SpentEUR: 4.5, HeldEUR: 0.25,
		Usage: TaskUsage{Attempts: 3, AgentTime: 8 * time.Minute, RaisedSessions: 1, RaisedTime: 5 * time.Minute}}
	return factsRig{r: r, store: store, tl: &Timeline{Objects: objects}}
}

// card writes t1's life: a draw at h1 with red checks, a push, h2 reviewed
// twice and approved the second time, green, a push of h3 the merge gate
// has not read whose review has concerns, and a fund at 10:04 on h2 with
// the findings idA and idB and no push after it. A draw of t1 last month and one of t2 this month count

var factsNow = time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)

func factsAt(hh, mm int) time.Time { return time.Date(2026, 11, 3, hh, mm, 0, 0, time.UTC) }
