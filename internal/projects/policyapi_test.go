//go:build projects_policy

package projects_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// policyAsked is a PolicyStore that records the ranges Costs is asked for
// and answers from the Postgres store under it.
type policyAsked struct {
	factoryd.PolicyStore
	mu     sync.Mutex
	ranges [][2]time.Time
}

func (s *policyAsked) Costs(ctx context.Context, from, to time.Time) (policy.Costs, error) {
	s.mu.Lock()
	s.ranges = append(s.ranges, [2]time.Time{from, to})
	s.mu.Unlock()
	return s.PolicyStore.Costs(ctx, from, to)
}

func TestTheVersionInForceIsServedWithItsWholeTreeAndNoVersionIsAnUnavailableService(t *testing.T) {
	ctx := context.Background()
	rig := newPolicyRig(t)
	rr := httptest.NewRecorder()
	factoryd.PolicyHandler(rig.store)(rr, httptest.NewRequest("GET", "/policy", nil))
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("without a version = %d, want 503", rr.Code)
	}
	if _, _, err := rig.store.RecordPolicy(ctx, "abc", policyTree(t, policyDocYAML)); err != nil {
		t.Fatal(err)
	}
	rr = httptest.NewRecorder()
	factoryd.PolicyHandler(rig.store)(rr, httptest.NewRequest("GET", "/policy", nil))
	var got policy.Version
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || rr.Code != http.StatusOK {
		t.Fatalf("GET /policy = %d %s", rr.Code, rr.Body.String())
	}
	if got.ID != 1 || got.Commit != "abc" || got.Document.Budget.TaskMaxEUR != 5 || len(got.Processes["maintenance"].Stages) != 5 || got.LoadedAt.IsZero() {
		t.Fatalf("GET /policy = %+v", got)
	}
	for _, key := range []string{`"id"`, `"commit"`, `"loaded_at"`, `"activated_at"`, `"policy"`, `"projects"`, `"processes"`, `"task_default_eur"`, `"coder"`} {
		if !strings.Contains(rr.Body.String(), key) {
			t.Fatalf("GET /policy body lacks %s: %s", key, rr.Body.String())
		}
	}
}

func TestTheCostsRangeDefaultsToTodayAndABadOneNeverReachesTheLedger(t *testing.T) {
	today := time.Now().UTC().Format(policy.DateLayout)
	for _, tc := range []struct {
		query            string
		status           int
		wantFrom, wantTo string
	}{
		{"", http.StatusOK, today, today},
		{"?from=2026-09-01&to=2026-09-27", http.StatusOK, "2026-09-01", "2026-09-27"},
		{"?from=2026-09-27&to=2026-09-27", http.StatusOK, "2026-09-27", "2026-09-27"},
		{"?from=2026-09-28&to=2026-09-27", http.StatusBadRequest, "", ""},
		{"?from=2025-01-01&to=2026-09-27", http.StatusBadRequest, "", ""},
		{"?from=27.09.2026", http.StatusBadRequest, "", ""},
		{"?to=2026-9-27", http.StatusBadRequest, "", ""},
	} {
		store := &policyAsked{PolicyStore: newPolicyRig(t).store}
		rr := httptest.NewRecorder()
		factoryd.CostsHandler(store)(rr, httptest.NewRequest("GET", "/costs"+tc.query, nil))
		if rr.Code != tc.status {
			t.Fatalf("GET /costs%s = %d %s, want %d", tc.query, rr.Code, rr.Body.String(), tc.status)
		}
		if tc.status != http.StatusOK {
			if len(store.ranges) != 0 {
				t.Fatalf("GET /costs%s reached the ledger", tc.query)
			}
			continue
		}
		if len(store.ranges) != 1 || store.ranges[0][0].Format(policy.DateLayout) != tc.wantFrom || store.ranges[0][1].Format(policy.DateLayout) != tc.wantTo {
			t.Fatalf("GET /costs%s asked the ledger for %v, want %s..%s", tc.query, store.ranges, tc.wantFrom, tc.wantTo)
		}
		var got policy.Costs
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || got.From != tc.wantFrom || got.To != tc.wantTo {
			t.Fatalf("GET /costs%s = %s (%v), want the range %s..%s", tc.query, rr.Body.String(), err, tc.wantFrom, tc.wantTo)
		}
	}
}

func TestTheCostsAreTheLedgersDaysByKindAndTasksWithTheirLines(t *testing.T) {
	ctx := context.Background()
	rig := newPolicyRig(t)
	if _, err := rig.store.DB().ExecContext(ctx, `INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES
		('t1', '2026-09-26', 'model', 'small', 0.5), ('t1', '2026-09-27', 'model', 'small', 1.25), ('t1', '2026-09-27', 'tool', 'webfetch', 0.25),
		('t2', '2026-09-27', 'model', 'big', 2)`); err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	factoryd.CostsHandler(rig.store)(rr, httptest.NewRequest("GET", "/costs?from=2026-09-27&to=2026-09-27", nil))
	var got policy.Costs
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || rr.Code != http.StatusOK {
		t.Fatalf("GET /costs = %d %s", rr.Code, rr.Body.String())
	}
	if len(got.Days) != 1 || got.Days[0].Day != "2026-09-27" || got.Days[0].Total != 3.5 || got.Days[0].ByKind["model"] != 3.25 || got.Days[0].ByKind["tool"] != 0.25 {
		t.Fatalf("days = %+v, want 2026-09-27 at 3.5: model 3.25, tool 0.25", got.Days)
	}
	if len(got.Tasks) != 2 || got.Tasks[0].TaskID != "t2" || got.Tasks[0].EUR != 2 || got.Tasks[1].TaskID != "t1" || got.Tasks[1].EUR != 1.5 ||
		len(got.Tasks[1].Lines) != 2 || got.Tasks[1].Lines[0] != (policy.CostLine{Kind: "model", Ref: "small", EUR: 1.25}) || got.Tasks[1].Lines[1] != (policy.CostLine{Kind: "tool", Ref: "webfetch", EUR: 0.25}) {
		t.Fatalf("tasks = %+v, want t2 at 2 then t1 at 1.5 with its two lines", got.Tasks)
	}
}

func TestTheSweepLoopBooksAnExpiredHoldAtItsFullAmountUntilItsContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rig := newPolicyRig(t)
	if _, err := rig.store.DB().ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status, repository, kind, source, track) VALUES ('t-held', 5, 0, 'running', 'sf/app', 'agent', 'webhook', 'direct')`); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.store.DB().ExecContext(ctx, `INSERT INTO holds (task_id, kind, ref, eur, expires_at) VALUES
		('t-held', 'model', 'review/big', 0.75, now() - interval '1 minute'), ('t-held', 'model', 'small', 0.5, now() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		factoryd.SweepLoop(ctx, rig.store, time.Millisecond)
		close(done)
	}()
	deadline := time.Now().Add(time.Minute)
	for {
		var booked, left int
		if err := rig.store.DB().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM ledger WHERE task_id = 't-held'), (SELECT count(*) FROM holds)`).Scan(&booked, &left); err != nil {
			t.Fatal(err)
		}
		if booked == 1 && left == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after a minute the sweep booked %d ledger rows and left %d holds, want 1 and 1", booked, left)
		}
		time.Sleep(time.Millisecond)
	}
	var spent float64
	if err := rig.store.DB().QueryRowContext(ctx, `SELECT spent_eur::float8 FROM tasks WHERE id = 't-held'`).Scan(&spent); err != nil || spent != 0.75 {
		t.Fatalf("spent after the sweep = %v (%v), want 0.75", spent, err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("the sweep loop outlived its context")
	}
}

func TestTheWatchLoadsTheHeadAtEachIntervalUntilItsContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rig := newPolicyRig(t)
	rig.push(policyTreeFiles(policyDocYAML))
	l := &factoryd.PolicyLoader{Source: rig.src, Store: rig.store}
	if err := l.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		l.Watch(ctx, time.Millisecond)
		close(done)
	}()
	c2 := rig.push(policyTreeFiles(strings.Replace(policyDocYAML, "day_eur: 20", "day_eur: 7", 1)))
	deadline := time.Now().Add(time.Minute)
	for l.Current().Commit != c2 {
		if time.Now().After(deadline) {
			t.Fatalf("after a minute the loader still holds %s, want %s", l.Current().Commit, c2)
		}
		time.Sleep(time.Millisecond)
	}
	if l.Budget().DayEUR != 7 {
		t.Fatalf("budget = %+v, want day_eur 7", l.Budget())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Minute):
		t.Fatal("the watch outlived its context")
	}
}

func TestOpenCardsAreTheUnfinishedAgentCardsOfTheProjectsInForceWithTheirProcess(t *testing.T) {
	ctx := context.Background()
	rig := newPolicyRig(t)
	tree, err := policy.ParseTree(policyFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rig.store.RecordPolicy(ctx, "open-cards", tree); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.store.DB().ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status, repository, kind, source, track, process, issue_number, finished_at) VALUES
		('t-plan', 1, 0, 'queued', 'linkshort/linkshort', 'agent', 'webhook', 'plan', 'spec', 2, NULL),
		('t-own', 1, 0, 'running', 'demo-app/demo-app', 'agent', 'webhook', 'direct', 'maintenance', 3, NULL),
		('t-inherits', 1, 0, 'running', 'demo-app/demo-app', 'agent', 'webhook', 'direct', NULL, 4, NULL),
		('t-done', 1, 0, 'done', 'linkshort/linkshort', 'agent', 'webhook', 'direct', 'spec', 5, now()),
		('t-failed', 1, 0, 'failed', 'linkshort/linkshort', 'agent', 'webhook', 'direct', 'spec', 6, now()),
		('t-stranger', 1, 0, 'queued', 'stranger/repo', 'agent', 'webhook', 'direct', 'spec', 7, NULL)`); err != nil {
		t.Fatal(err)
	}
	got, err := rig.store.OpenCardsByTrack(ctx)
	want := []factoryd.OpenCard{
		{Project: "linkshort", Track: "plan", Process: "spec", Issue: 2},
		{Project: "demo-app", Track: "direct", Process: "maintenance", Issue: 3},
		{Project: "demo-app", Track: "direct", Process: "maintenance", Issue: 4},
	}
	if err != nil || len(got) != len(want) {
		t.Fatalf("OpenCardsByTrack = %+v, %v, want %+v", got, err, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("card %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
