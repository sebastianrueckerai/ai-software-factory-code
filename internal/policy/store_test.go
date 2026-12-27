package policy_test

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// testDB opens a disposable Postgres: FACTORYD_TEST_DATABASE_URL must point
// at a database this test may wipe. Skipped otherwise; CI stays hermetic.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := schematest.DSN(t, "policy")
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	for range 2 { // idempotent
		if err := policy.Migrate(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	// the tasks table belongs to the binaries; these columns are all the
	// headroom queries and the sweep's audit rows read
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS tasks (
		id text PRIMARY KEY, budget_eur numeric NOT NULL, spent_eur numeric NOT NULL DEFAULT 0, status text NOT NULL, repository text NOT NULL DEFAULT '',
		author text NOT NULL DEFAULT '', settled_at timestamptz, finished_at timestamptz)`); err != nil {
		t.Fatal(err)
	}
	// the gateway's audit table, the columns the sweep writes
	if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS audit (
		id bigserial PRIMARY KEY, ts timestamptz NOT NULL DEFAULT now(), task_id text NOT NULL, decision text NOT NULL,
		reason text NOT NULL, model_alias text NOT NULL DEFAULT '', tool text NOT NULL DEFAULT '', spend_eur numeric,
		hold_eur numeric, kind text NOT NULL DEFAULT 'agent', author text NOT NULL DEFAULT '')`); err != nil {
		t.Fatal(err)
	}
	// the gateway's cap resets, as its migrations create them
	for _, name := range []string{"20261120130000_cap_resets.sql", "20261124120000_cap_resets_premium.sql", "20261129100600_cap_resets_pool.sql"} {
		resets, err := os.ReadFile("../schema/migrations/gateway/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, string(resets)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `TRUNCATE policy_activations, policy_versions, ledger, holds, tasks, audit, cap_resets CASCADE`); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestPolicyVersions(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	if _, ok, err := policy.Current(ctx, db); err != nil || ok {
		t.Fatalf("Current on empty = (%v, %v), want (false, nil)", ok, err)
	}
	d1, err := policy.ParseTree(fixtureTree(t))
	if err != nil {
		t.Fatal(err)
	}
	d2 := d1
	d2.Document.Budget.DayEUR = 7

	v1, inserted, err := policy.Record(ctx, db, "c1", d1)
	if err != nil || !inserted {
		t.Fatalf("Record new = (%v, %v)", inserted, err)
	}
	if !reflect.DeepEqual(v1.Tree, d1) || v1.Commit != "c1" || v1.LoadedAt.IsZero() || v1.ActivatedAt.Before(v1.LoadedAt) {
		t.Fatalf("recorded version = %+v", v1)
	}
	// the content in force again: no new activation
	if again, _, err := policy.Record(ctx, db, "c1", d1); err != nil || again.ID != v1.ID || !again.ActivatedAt.Equal(v1.ActivatedAt) {
		t.Fatalf("Record of the current content = (%+v, %v), want version %d activated at %s", again, err, v1.ID, v1.ActivatedAt)
	}
	v2, inserted, err := policy.Record(ctx, db, "c2", d2)
	if err != nil || !inserted || v2.ID == v1.ID {
		t.Fatalf("Record second = (%+v, %v, %v)", v2, inserted, err)
	}
	cur, ok, err := policy.Current(ctx, db)
	if err != nil || !ok || cur.ID != v2.ID || cur.Document.Budget.DayEUR != 7 {
		t.Fatalf("Current = (%+v, %v, %v), want version %d", cur, ok, err, v2.ID)
	}
	back, inserted, err := policy.Record(ctx, db, "c1", d1)
	if err != nil || inserted || back.ID != v1.ID || !back.LoadedAt.Equal(v1.LoadedAt) || !back.ActivatedAt.After(v1.ActivatedAt) {
		t.Fatalf("Record revert = (%+v, %v, %v), want version %d, not inserted, activated anew", back, inserted, err, v1.ID)
	}
	// a task's pinned version, whatever is current
	pinned, ok, err := policy.VersionByID(ctx, db, v2.ID)
	if err != nil || !ok || pinned.Commit != "c2" || pinned.Document.Budget.DayEUR != 7 || !reflect.DeepEqual(pinned.Projects, d1.Projects) {
		t.Fatalf("VersionByID(%d) = (%+v, %v, %v)", v2.ID, pinned, ok, err)
	}
	if _, ok, err := policy.VersionByID(ctx, db, v2.ID+100); err != nil || ok {
		t.Fatalf("VersionByID of no version = (%v, %v), want (false, nil)", ok, err)
	}
	var activations []int64
	rows, err := db.QueryContext(ctx, `SELECT version_id FROM policy_activations ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		activations = append(activations, id)
	}
	if !reflect.DeepEqual(activations, []int64{v1.ID, v2.ID, v1.ID}) {
		t.Fatalf("activations = %v, want v1 v2 v1", activations)
	}
	for _, stmt := range []string{
		`UPDATE policy_versions SET document = '{}'`,
		`DELETE FROM policy_versions`,
		`UPDATE policy_activations SET version_id = version_id`,
		`DELETE FROM policy_activations`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err == nil {
			t.Fatalf("%s succeeded, want the immutability trigger to refuse", stmt)
		}
	}
}

var testPrice = policy.Price{In: 1e-6, Out: 4e-6, MaxOutput: unbound}

// unbound is an alias's output limit no test's headroom reaches.
const unbound = 1 << 30

// A release whose commit answer was lost is made again. The call cost 0.013
// EUR against a hold of 0.01: the first release books 0.013, and the second
// answers that booking and books nothing.
func TestAReleaseMadeAgainBooksOnce(t *testing.T) {
	db := testDB(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status) VALUES ('a', 0.01, 0, 'running')`); err != nil {
		t.Fatal(err)
	}
	h, err := policy.TakeHold(ctx, db, policy.HoldRequest{TaskID: "a", Kind: policy.KindModel, Ref: "small", Bytes: 1000, Price: testPrice, DayEUR: 20, MonthEUR: 50, ProjectEUR: inf}, time.Now())
	if err != nil || !near(h.EUR, 0.01) {
		t.Fatalf("hold = (%+v, %v), want 0.01 EUR", h, err)
	}
	cost := 0.013
	for i := range 2 {
		if b, err := policy.ReleaseHold(ctx, db, h, &cost, policy.Usage{}); err != nil || !near(b.Spent, 0.013) || !near(b.Booked, 0.013) || b.OverHold == "" {
			t.Fatalf("release %d = (%+v, %v), want 0.013 spent and booked, flagged", i+1, b, err)
		}
	}
	var rows int
	var eur float64
	if err := db.QueryRowContext(ctx, `SELECT count(*), sum(eur)::float8 FROM ledger`).Scan(&rows, &eur); err != nil || rows != 1 || !near(eur, 0.013) {
		t.Fatalf("ledger = %d rows of %v EUR (%v), want one of 0.013", rows, eur, err)
	}
}

func TestHolds(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status) VALUES
		('a', 0.02, 0.01, 'running'), ('b', 1, 0, 'running')`); err != nil {
		t.Fatal(err)
	}
	req := policy.HoldRequest{TaskID: "a", Kind: policy.KindModel, Ref: "small", Bytes: 1000, Price: testPrice, DayEUR: 20, MonthEUR: 50, ProjectEUR: inf}

	// task a: 0.01 free; 1000 input tokens cost 0.001, 0.009 buys 2250 output tokens
	h, err := policy.TakeHold(ctx, db, req, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if h.MaxOut != 2250 || !near(h.EUR, 0.01) {
		t.Fatalf("hold = %+v, want 2250 tokens, 0.01 EUR", h)
	}
	// the hold takes all of a's headroom: the next call is refused
	var r *policy.Refusal
	if _, err := policy.TakeHold(ctx, db, req, time.Now()); !errors.As(err, &r) || r.Decision != "refused_budget" {
		t.Fatalf("second hold = %v, want refused_budget", err)
	}
	// released at its real cost, the rest is free again
	cost := 0.004
	b, err := policy.ReleaseHold(ctx, db, h, &cost, policy.Usage{})
	if err != nil || !near(b.Spent, 0.014) || !near(b.Booked, 0.004) || b.OverHold != "" {
		t.Fatalf("release = (%+v, %v), want spent 0.014, booked 0.004, no flag", b, err)
	}
	// released once only: a second release answers the first one's booking
	if b, err := policy.ReleaseHold(ctx, db, h, &cost, policy.Usage{}); err != nil || !near(b.Spent, 0.014) || !near(b.Booked, 0.004) {
		t.Fatalf("second release = (%+v, %v), want spent unchanged at 0.014 and the booking of 0.004", b, err)
	}
	// 0.006 free: 0.005 after the input buys 1250 tokens
	h2, err := policy.TakeHold(ctx, db, req, time.Now())
	if err != nil || h2.MaxOut != 1250 {
		t.Fatalf("hold after release = (%+v, %v), want 1250 tokens", h2, err)
	}
	// unknown cost: the hold is booked in full
	if b, err := policy.ReleaseHold(ctx, db, h2, nil, policy.Usage{}); err != nil || !near(b.Spent, 0.02) || !near(b.Booked, 0.006) || b.OverHold != "" {
		t.Fatalf("release without a cost = (%+v, %v), want spent 0.02, the hold's 0.006 booked, no flag", b, err)
	}

	// the day: 0.01 booked in the ledger; a day cap of 0.01 leaves task b
	// nothing. A standing resource's hours are its project's monthly line
	// and take nothing of the day.
	if _, err := db.ExecContext(ctx, `INSERT INTO ledger (task_id, kind, ref, eur) VALUES ('standing:sf/app', 'standing', 'resource/1', 5)`); err != nil {
		t.Fatal(err)
	}
	bReq := req
	bReq.TaskID, bReq.DayEUR = "b", 0.01
	bReq.Bytes = 0
	if _, err := policy.TakeHold(ctx, db, bReq, time.Now()); !errors.As(err, &r) || r.Decision != "refused_day_cap" {
		t.Fatalf("hold under a full day = %v, want refused_day_cap", err)
	}
	bReq.DayEUR = 0.02 // 0.01 free today: 2500 tokens
	hb, err := policy.TakeHold(ctx, db, bReq, time.Now())
	if err != nil || hb.MaxOut != 2500 {
		t.Fatalf("day-bound hold = (%+v, %v), want 2500 tokens", hb, err)
	}

	// an expired hold is booked in full by the sweep, and its caller's late
	// release books nothing more
	if _, err := db.ExecContext(ctx, `INSERT INTO holds (task_id, kind, ref, eur, expires_at) VALUES ('b', 'model', 'x', 0.003, now() - interval '1 second'),
		('b', 'resource', 'cx23', 0.0096, now() - interval '1 second')`); err != nil {
		t.Fatal(err)
	}
	// the expired resource reservation is accrual's to book and drop
	if n, err := policy.SweepHolds(ctx, db); err != nil || n != 1 {
		t.Fatalf("sweep = (%d, %v), want 1", n, err)
	}
	var left int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM holds WHERE kind = 'resource'`).Scan(&left); err != nil || left != 1 {
		t.Fatalf("resource holds left = %d, %v", left, err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM holds WHERE kind = 'resource'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM holds WHERE id = $1`, hb.ID); err != nil {
		t.Fatal(err)
	}
	if b, err := policy.ReleaseHold(ctx, db, hb, &cost, policy.Usage{}); err != nil || !near(b.Spent, 0.003) {
		t.Fatalf("release of a swept hold = (%v, %v), want b's spent 0.003 (the sweep's)", b.Spent, err)
	}
	// a swept hold of 0.001 whose call cost 0.004: the sweep booked 0.001,
	// the release books the 0.003 above it
	swept := policy.Hold{ID: -1, TaskID: "b", Kind: policy.KindModel, Ref: "y", EUR: 0.001}
	over := 0.004
	b, err = policy.ReleaseHold(ctx, db, swept, &over, policy.Usage{})
	if err != nil || !near(b.Spent, 0.006) || !near(b.Booked, 0.003) || b.OverHold != "COST OVER HOLD: model y cost less than 0.01 EUR against a hold of less than 0.01 EUR; booked in full" {
		t.Fatalf("late release above the swept hold = (%+v, %v), want b's spent 0.006, flagged", b, err)
	}
	// a cost that is not a finite non-negative number books the hold
	for _, bad := range []float64{math.NaN(), math.Inf(1), -0.5} {
		h, err := policy.TakeHold(ctx, db, policy.HoldRequest{TaskID: "b", Kind: policy.KindModel, Ref: "z", Price: testPrice, WantOut: 1000, DayEUR: 20, MonthEUR: 50, ProjectEUR: inf}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		before := 0.0
		db.QueryRowContext(ctx, `SELECT spent_eur::float8 FROM tasks WHERE id = 'b'`).Scan(&before)
		if b, err := policy.ReleaseHold(ctx, db, h, &bad, policy.Usage{}); err != nil || !near(b.Spent, before+0.004) {
			t.Fatalf("release at cost %v = (%v, %v), want the hold 0.004 booked on top of %v", bad, b.Spent, err, before)
		}
	}
	var ledger []string
	rows, err := db.QueryContext(ctx, `SELECT task_id || ' ' || kind || ' ' || ref || ' ' || eur::text FROM ledger ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var l string
		rows.Scan(&l)
		ledger = append(ledger, l)
	}
	want := []string{"a model small 0.004", "a model small 0.006", "standing:sf/app standing resource/1 5", "b model x 0.003", "b model y 0.003",
		"b model z 0.004", "b model z 0.004", "b model z 0.004"}
	if !reflect.DeepEqual(ledger, want) {
		t.Fatalf("ledger = %q, want %q", ledger, want)
	}
}

// The opening window reads the task's own sessions alone. A task's first session prices
// on its own openings, never another task's, in the ref-scoped window and the any-ref
// fallback alike.
func TestReadOpeningWindowsTheTasksOwnSessions(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO ledger (task_id, kind, ref, session, held_at, created_at, want_out, eur, prompt_tokens, body_bytes) VALUES
		('own-a', 'model', 'own-window', 's-a1', '2026-10-15T10:00:00Z', '2026-10-15T10:00:02Z', 4096, 0.001, 300, 1000),
		('own-a', 'model', 'own-window', 's-a2', '2026-10-15T10:05:00Z', '2026-10-15T10:05:02Z', 4096, 0.002, 600, 2000),
		('own-b', 'model', 'own-window', 's-b1', '2026-10-15T11:00:00Z', '2026-10-15T11:00:02Z', 24576, 0.05, 11000, 50000),
		('own-b', 'model', 'own-window', 's-b2', '2026-10-15T11:05:00Z', '2026-10-15T11:05:02Z', 24576, 0.06, 12000, 60000),
		('own-b', 'model', 'own-window', 's-b3', '2026-10-15T11:10:00Z', '2026-10-15T11:10:02Z', 24576, 0.07, 13000, 70000)`); err != nil {
		t.Fatal(err)
	}
	cheap := policy.Usage{PromptTokens: 600, BodyBytes: 2000}
	dear := policy.Usage{PromptTokens: 13000, BodyBytes: 70000}
	if o, err := policy.ReadOpening(ctx, db, "own-a", "own-window"); err != nil ||
		!reflect.DeepEqual(o, policy.Opening{Sessions: [][]policy.OpeningCall{
			{{Ref: "own-window", Bytes: 2000, WantOut: 4096, Earlier: cheap}},
			{{Ref: "own-window", Bytes: 1000, WantOut: 4096, Earlier: cheap}}}}) {
		t.Fatalf("own-a's opening = (%+v, %v), want its own 2 cheap sessions, newest first", o, err)
	}
	if o, err := policy.ReadOpening(ctx, db, "own-b", "own-window"); err != nil ||
		!reflect.DeepEqual(o, policy.Opening{Sessions: [][]policy.OpeningCall{
			{{Ref: "own-window", Bytes: 70000, WantOut: 24576, Earlier: dear}},
			{{Ref: "own-window", Bytes: 60000, WantOut: 24576, Earlier: dear}},
			{{Ref: "own-window", Bytes: 50000, WantOut: 24576, Earlier: dear}}}}) {
		t.Fatalf("own-b's opening = (%+v, %v), want its own 3 expensive sessions, newest first", o, err)
	}
	if o, err := policy.ReadOpening(ctx, db, "own-c", "own-window"); err != nil || !reflect.DeepEqual(o, policy.Opening{AnyRef: true}) {
		t.Fatalf("own-c's opening on the ref = (%+v, %v), want none", o, err)
	}
	// the any-ref fallback stays inside the task's own sessions: own-a's
	// two, read on a ref it never called, own-c's none
	if o, err := policy.ReadOpening(ctx, db, "own-a", "own-other"); err != nil ||
		!reflect.DeepEqual(o, policy.Opening{Sessions: [][]policy.OpeningCall{
			{{Ref: "own-other", Bytes: 2000, WantOut: 4096}},
			{{Ref: "own-other", Bytes: 1000, WantOut: 4096}}}, AnyRef: true}) {
		t.Fatalf("own-a's any-ref opening = (%+v, %v), want its own 2 sessions alone", o, err)
	}
	if o, err := policy.ReadOpening(ctx, db, "own-c", "own-other"); err != nil || !reflect.DeepEqual(o, policy.Opening{AnyRef: true}) {
		t.Fatalf("own-c's any-ref opening = (%+v, %v), want none", o, err)
	}
}

// Tool holds count the tool's requests and euros per task, holds and
// ledger rows alike, and fit the task's and the day's headroom.
func TestToolHolds(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, status) VALUES ('a', 0.1, 'running'), ('b', 1, 'running')`); err != nil {
		t.Fatal(err)
	}
	req := policy.HoldRequest{TaskID: "a", Kind: policy.KindTool, Ref: policy.ToolWebScrape, EUR: 0.02, DayEUR: 20, MonthEUR: 50, ProjectEUR: inf,
		Cap: policy.ToolCap{MaxRequests: 2, MaxEUR: 0.05}}
	var r *policy.Refusal
	h1, err := policy.TakeHold(ctx, db, req, time.Now())
	if err != nil || h1.EUR != 0.02 {
		t.Fatalf("first hold = (%+v, %v)", h1, err)
	}
	// the open hold counts: a second request fits, a third does not
	h2, err := policy.TakeHold(ctx, db, req, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.TakeHold(ctx, db, req, time.Now()); !errors.As(err, &r) || r.Decision != "refused_tool_requests" {
		t.Fatalf("third hold = %v, want refused_tool_requests", err)
	}
	// a free call still books a row: it was a request
	if b, err := policy.ReleaseHold(ctx, db, h1, &zeroEUR, policy.Usage{}); err != nil || b.Spent != 0 {
		t.Fatalf("free release = (%v, %v)", b.Spent, err)
	}
	cost := 0.005
	if _, err := policy.ReleaseHold(ctx, db, h2, &cost, policy.Usage{}); err != nil {
		t.Fatal(err)
	}
	if _, err := policy.TakeHold(ctx, db, req, time.Now()); !errors.As(err, &r) || r.Decision != "refused_tool_requests" {
		t.Fatalf("hold after two booked requests = %v, want refused_tool_requests", err)
	}
	// euros: 0.005 used, 0.02 + 0.02 more fit 0.05, a third 0.02 does not
	req.Cap.MaxRequests = 10
	h3, err := policy.TakeHold(ctx, db, req, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.TakeHold(ctx, db, req, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := policy.TakeHold(ctx, db, req, time.Now()); !errors.As(err, &r) || r.Decision != "refused_tool_eur" {
		t.Fatalf("hold past 0.05 EUR = %v, want refused_tool_eur", err)
	}
	// an unknown cost books the hold; the caps count it
	if b, err := policy.ReleaseHold(ctx, db, h3, nil, policy.Usage{}); err != nil || !near(b.Spent, 0.025) {
		t.Fatalf("release without a cost = (%v, %v), want spent 0.025", b.Spent, err)
	}
	// another tool has its own caps
	other := req
	other.Ref = policy.ToolWebSearch
	if _, err := policy.TakeHold(ctx, db, other, time.Now()); err != nil {
		t.Fatalf("web_search hold = %v", err)
	}
	// task headroom: 0.1 - 0.025 spent - 0.04 held = 0.035; 0.04 does not fit
	big := req
	big.Ref, big.EUR, big.Cap = policy.ToolReplicate, 0.04, policy.ToolCap{MaxRequests: 5, MaxEUR: 1}
	if _, err := policy.TakeHold(ctx, db, big, time.Now()); !errors.As(err, &r) || r.Decision != "refused_budget" {
		t.Fatalf("hold past the task headroom = %v, want refused_budget", err)
	}
	// the day: 0.025 booked, 0.04 held; a day cap of 0.1 leaves b 0.035
	big.TaskID, big.DayEUR = "b", 0.1
	if _, err := policy.TakeHold(ctx, db, big, time.Now()); !errors.As(err, &r) || r.Decision != "refused_day_cap" {
		t.Fatalf("hold past the day = %v, want refused_day_cap", err)
	}
	var rows []string
	res, err := db.QueryContext(ctx, `SELECT kind || ' ' || ref || ' ' || eur::text FROM ledger ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for res.Next() {
		var l string
		res.Scan(&l)
		rows = append(rows, l)
	}
	want := []string{"tool web_scrape 0", "tool web_scrape 0.005", "tool web_scrape 0.02"}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("ledger = %q, want %q", rows, want)
	}
}

var zeroEUR = 0.0

// Many concurrent calls of two tasks against a day, then a month, with
// room for exactly four: exactly four get a hold, the rest the cap's
// refusal.
func TestHoldsConcurrent(t *testing.T) {
	for _, tc := range []struct {
		name             string
		dayEUR, monthEUR float64
		decision         string
	}{
		{"day", 0.032, 50, "refused_day_cap"},
		{"month", 20, 0.032, "refused_month_cap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testDB(t)
			ctx := context.Background()
			if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, status) VALUES ('a', 1, 'running'), ('b', 1, 'running')`); err != nil {
				t.Fatal(err)
			}
			// each call: 0 input, 2000 tokens at 4e-6 = 0.008; the cap has 0.032
			var mu sync.Mutex
			var wg sync.WaitGroup
			granted, refused := 0, 0
			for i := range 16 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					task := []string{"a", "b"}[i%2]
					_, err := policy.TakeHold(ctx, db, policy.HoldRequest{TaskID: task, Kind: policy.KindModel, Ref: "m", Price: testPrice, WantOut: 2000, DayEUR: tc.dayEUR, MonthEUR: tc.monthEUR, ProjectEUR: inf}, time.Now())
					mu.Lock()
					defer mu.Unlock()
					var r *policy.Refusal
					switch {
					case err == nil:
						granted++
					case errors.As(err, &r) && r.Decision == tc.decision:
						refused++
					default:
						t.Error(err)
					}
				}()
			}
			wg.Wait()
			if granted != 4 || refused != 12 {
				t.Fatalf("granted %d, refused %d, want 4 and 12", granted, refused)
			}
		})
	}
}

// A project's month cap bounds its tasks together: the cap less the month's ledger rows
// and outstanding holds of the tasks of its repository. Earlier months and standing
// lines count for no task. A project without a cap has no project bound.
func TestProjectCapBoundsHeadroom(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `
		INSERT INTO tasks (id, budget_eur, spent_eur, status, repository) VALUES
			('a', 2, 0, 'running', 'p/p'), ('o', 2, 0.9, 'running', 'p/p'), ('b', 2, 0, 'running', 'q/q');
		INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES
			('o', date_trunc('month', now() AT TIME ZONE 'UTC')::date - 1, 'model', 'x', 5),
			('o', (now() AT TIME ZONE 'UTC')::date, 'model', 'x', 0.9),
			('standing:p/p', (now() AT TIME ZONE 'UTC')::date, 'standing', 'resource/1', 3)`); err != nil {
		t.Fatal(err)
	}
	free := func(r policy.HoldRequest) policy.Free {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		f, err := policy.FreeHeadroom(ctx, tx, r, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	tool := policy.HoldRequest{TaskID: "a", Kind: policy.KindTool, Ref: policy.ToolWebScrape, EUR: 0.2, Cap: policy.ToolCap{MaxRequests: 3, MaxEUR: 1},
		DayEUR: 20, MonthEUR: 50, Project: "p", ProjectEUR: 1}
	f := free(tool)
	if !near(f.Task, 2) || !near(f.Day, 19.1) || !near(f.Month, 49.1) || !near(f.Project, 0.1) {
		t.Fatalf("a's headroom = %+v, want task 2, day 19.10, month 49.10, project 0.10", f)
	}
	if got, bound := policy.HeadroomBound(f.Task, f.Day, f.Month, f.Project); !near(got, 0.1) || bound != policy.RefusedProjectCap {
		t.Fatalf("a's free headroom = (%g, %s), want 0.10 bound by the project's cap", got, bound)
	}
	var r *policy.Refusal
	if _, err := policy.TakeHold(ctx, db, tool, time.Now()); !errors.As(err, &r) || r.Decision != policy.RefusedProjectCap ||
		r.Reason != "web_scrape: worst case 0.20 EUR exceeds the free headroom 0.10 EUR by 0.10 EUR (task 2.00, day 19.10, month 49.10, project 0.10); "+
			"the tool call's worst case exceeds the project's remaining month headroom (budget.month_eur in projects/p.yaml), and only a human resets its count in the console's status panel or raises it by a commit" {
		t.Fatalf("a's call with a worst case of 0.20 = %v, want refused_project_cap", err)
	}
	other := tool
	other.TaskID, other.Project, other.ProjectEUR = "b", "", inf
	h, err := policy.TakeHold(ctx, db, other, time.Now())
	if err != nil || !near(h.EUR, 0.2) {
		t.Fatalf("b's call = (%+v, %v), want 0.20 held", h, err)
	}
	// o's hold counts against p/p's cap, b's (q/q) only against the day and
	// month: 1000 input tokens and 1024 output tokens hold 0.005096
	model := policy.HoldRequest{TaskID: "o", Kind: policy.KindModel, Ref: "m", Bytes: 1000, Price: testPrice, WantOut: 1024, DayEUR: 20, MonthEUR: 50, Project: "p", ProjectEUR: 1}
	h, err = policy.TakeHold(ctx, db, model, time.Now())
	if err != nil || h.MaxOut != 1024 || !near(h.EUR, 0.005096) {
		t.Fatalf("o's hold = (%+v, %v), want 1024 tokens, 0.005096 EUR", h, err)
	}
	if f := free(tool); !near(f.Project, 0.094904) || !near(f.Day, 18.894904) || !near(f.Month, 48.894904) {
		t.Fatalf("a's headroom after both holds = %+v, want project 0.094904, day 18.894904, month 48.894904", f)
	}
	// a cap of 0.90 is spent: a's model call is refused
	model.TaskID, model.ProjectEUR = "a", 0.9
	if _, err := policy.TakeHold(ctx, db, model, time.Now()); !errors.As(err, &r) || r.Decision != policy.RefusedProjectCap ||
		!strings.HasSuffix(r.Reason, "; the project cap budget.month_eur in projects/p.yaml is spent, and only a human resets its count in the console's status panel or raises it by a commit") {
		t.Fatalf("a's model call under a spent cap = %v, want refused_project_cap naming projects/p.yaml", err)
	}
}

// The day is UTC whatever the session's zone: spend booked on the session's local
// date, a day off UTC's, does not count for today, at the day's first instant and at
// its last.
func TestHeadroomIsUTC(t *testing.T) {
	for _, tc := range []struct {
		zone       string
		today      time.Time
		localDelta int
	}{
		{"Etc/GMT+12", time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), -1},            // UTC-12, the month's turn
		{"Etc/GMT-14", time.Date(2026, 3, 14, 23, 59, 59, 999999000, time.UTC), 1}, // UTC+14
	} {
		t.Run(tc.zone, func(t *testing.T) {
			testDB(t)
			u, err := url.Parse(schematest.DSN(t, "policy"))
			if err != nil {
				t.Fatal(err)
			}
			q := u.Query()
			q.Set("timezone", tc.zone)
			u.RawQuery = q.Encode()
			db, err := sql.Open("pgx", u.String())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ctx := context.Background()
			if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status) VALUES ('z', 5, 0, 'running')`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES ('other', $1, 'model', 'x', 30), ('today', $2, 'model', 'x', 0.04)`,
				tc.today.AddDate(0, 0, tc.localDelta).Format(time.DateOnly), tc.today.Format(time.DateOnly)); err != nil {
				t.Fatal(err)
			}
			// a day cap of 1 leaves 0.96, 240,000 output tokens at 4e-6
			h, err := policy.TakeHold(ctx, db, policy.HoldRequest{TaskID: "z", Kind: policy.KindModel, Ref: "m", Price: testPrice, DayEUR: 1, MonthEUR: 1000, ProjectEUR: inf}, tc.today)
			if err != nil || h.MaxOut != 240000 || !near(h.EUR, 0.96) {
				t.Fatalf("hold at %s in session zone %s = (%+v, %v), want 240000 tokens, the UTC day's free 0.96", tc.today, tc.zone, h, err)
			}
		})
	}
}

func near(a, b float64) bool { return a-b < 1e-12 && b-a < 1e-12 }

// A finished plan's own review takes a hold on a done task and reopens its final
// settlement. No other purpose and no sandbox call does, and a refused hold leaves the
// settlement as it was.
func TestHoldsForTheCallsOnADoneTask(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status, settled_at) VALUES
		('done', 1, 0, 'done', now()), ('done2', 1, 0, 'done', now()), ('closed', 1, 0, 'closed', now()), ('broke', 0, 0, 'done', now())`); err != nil {
		t.Fatal(err)
	}
	take := func(task, ref, session string) error {
		_, err := policy.TakeHold(ctx, db, policy.HoldRequest{TaskID: task, Kind: policy.KindModel, Ref: ref, Session: session, Bytes: 10, Price: testPrice,
			DayEUR: 20, MonthEUR: 50, ProjectEUR: inf}, time.Now())
		return err
	}
	settled := func(task string) bool {
		var s bool
		if err := db.QueryRowContext(ctx, `SELECT settled_at IS NOT NULL FROM tasks WHERE id = $1`, task).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, c := range []struct{ task, ref, session string }{
		{"done", "supervisor/small", ""},
		{"done", "brief/small", ""},
		{"done", "review/small", "s-1"},
		{"closed", "brief/small", ""},
		{"broke", "brief/small", ""},
	} {
		var r *policy.Refusal
		if err := take(c.task, c.ref, c.session); !errors.As(err, &r) {
			t.Errorf("%s %s %q: err = %v, want a refusal", c.task, c.ref, c.session, err)
		}
		if !settled(c.task) {
			t.Errorf("%s %s %q: a refused hold reopened the settlement", c.task, c.ref, c.session)
		}
	}
	if err := take("done2", "review/small", ""); err != nil {
		t.Fatalf("review on a done task: %v", err)
	}
	if settled("done2") {
		t.Error("the review's hold left the final settlement closed")
	}
}

// A call cut by a restart never releases its hold. The sweep books it and writes the
// call's audit row with decision swept, so every booked call has one. Kind, alias,
// author, session and start come from the hold.
func TestSweepWritesAnAuditRowPerHold(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, status, author) VALUES ('s', 5, 'failed', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO holds (task_id, kind, ref, session, eur, expires_at) VALUES
		('s', 'model', 'audit/big', '', 0.146422, now() - interval '1 second'),
		('s', 'model', 'small', 's-1', 0.004, now() - interval '1 second'),
		('s', 'tool', 'web_scrape', 's-1', 0.02, now() - interval '1 second'),
		('s', 'model', 'small', 's-1', 0.5, now() + interval '1 hour'),
		('s', 'resource', 'cx23', '', 0.0096, now() - interval '1 second')`); err != nil {
		t.Fatal(err)
	}
	if n, err := policy.SweepHolds(ctx, db); err != nil || n != 3 {
		t.Fatalf("sweep = (%d, %v), want 3: the open hold and the resource reservation stay", n, err)
	}
	var got []string
	rows, err := db.QueryContext(ctx, `SELECT kind || ' ' || decision || ' ' || model_alias || ' ' || tool || ' ' || spend_eur::text || ' ' || hold_eur::text || ' ' || (reason <> '')::text
		|| ' ' || author FROM audit WHERE task_id = 's' ORDER BY spend_eur`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			t.Fatal(err)
		}
		got = append(got, l)
	}
	want := []string{
		"agent swept small  0.004 0.004 true alice",
		"agent swept  web_scrape 0.02 0.02 true alice",
		"audit swept big  0.146422 0.146422 true alice",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("audit rows = %q, want %q", got, want)
	}
	var booked string
	if err := db.QueryRowContext(ctx, `SELECT string_agg(ref || '@' || session || '@' || (held_at IS NOT NULL)::text, ' ' ORDER BY eur) FROM ledger WHERE task_id = 's'`).Scan(&booked); err != nil ||
		booked != "small@s-1@true web_scrape@s-1@true audit/big@@true" {
		t.Fatalf("ledger = (%q, %v), want each swept hold's session and start", booked, err)
	}
	var spent float64
	if err := db.QueryRowContext(ctx, `SELECT spent_eur::float8 FROM tasks WHERE id = 's'`).Scan(&spent); err != nil || !near(spent, 0.170422) {
		t.Fatalf("spent = %v (%v), want 0.170422, the three swept holds", spent, err)
	}
}

// press is the instant the reset tests press at: noon UTC, with room on
// its day before and after.
var press = time.Date(2026, 3, 14, 12, 0, 0, 0, time.UTC)

// book writes a model row of eur for task, booked at at on its UTC day.
func book(t *testing.T, db *sql.DB, task string, at time.Time, eur string) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO ledger (task_id, day, kind, ref, eur, created_at)
		VALUES ($1, ($2::timestamptz AT TIME ZONE 'UTC')::date, 'model', 'x', $3::numeric, $2::timestamptz)`, task, at, eur); err != nil {
		t.Fatal(err)
	}
}

// settle stamps task's finish and books its final settlement of eur at at
// on its finish day, as factoryd's final settlement does.
func settle(t *testing.T, db *sql.DB, task string, finished, at time.Time, eur string) {
	t.Helper()
	if _, err := db.Exec(`UPDATE tasks SET finished_at = $2 WHERE id = $1`, task, finished); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ledger (task_id, day, kind, ref, eur, created_at)
		VALUES ($1, ($2::timestamptz AT TIME ZONE 'UTC')::date, 'settlement', 'litellm-final', $3::numeric, $4::timestamptz)`,
		task, finished, eur, at); err != nil {
		t.Fatal(err)
	}
}

// resetCap is sebastian's press on cap's count as it stands at at: it saw
// the cap's newest reset of the period.
func resetCap(t *testing.T, db *sql.DB, cap, repository string, at time.Time) policy.CapReset {
	t.Helper()
	ctx := context.Background()
	var seen int64
	if n, err := policy.NewestCapReset(ctx, db, cap, repository, at); err != nil {
		t.Fatal(err)
	} else if n != nil {
		seen = n.ID
	}
	r, err := policy.ResetCap(ctx, db, cap, repository, "sebastian", seen, at)
	if err != nil {
		t.Fatalf("reset %s %q: %v", cap, repository, err)
	}
	return r
}

func enforcedAt(t *testing.T, db *sql.DB, at time.Time) policy.Enforced {
	t.Helper()
	e, err := policy.LedgerEnforced(context.Background(), db, at)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func readFree(t *testing.T, db *sql.DB, r policy.HoldRequest, at time.Time) policy.Free {
	t.Helper()
	_, f, err := policy.ReadFree(context.Background(), db, r, at)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func runningTasks(t *testing.T, db *sql.DB, repositories map[string]string) {
	t.Helper()
	for id, repository := range repositories {
		if _, err := db.Exec(`INSERT INTO tasks (id, budget_eur, status, repository) VALUES ($1, 5, 'running', $2)`, id, repository); err != nil {
			t.Fatal(err)
		}
	}
}

// A day reset restarts the day's count at the press, while DayAll and the month keep
// the whole day. Spend booked after the press forms the new count.
func TestResetRestartsTheDayCount(t *testing.T) {
	db := testDB(t)
	runningTasks(t, db, map[string]string{"t": ""})
	book(t, db, "t", press.Add(-2*time.Hour), "12.00")
	book(t, db, "t", press.Add(-time.Hour), "7.62")
	r := resetCap(t, db, policy.CapDay, "", press)
	if r.ID == 0 || r.Cap != policy.CapDay || r.Repository != "" || !r.At.Equal(press) || r.Login != "sebastian" || !near(r.BeforeEUR, 19.62) {
		t.Fatalf("reset = %+v, want the day's by sebastian at %s, 19.62 EUR before", r, press)
	}
	after := press.Add(time.Minute)
	book(t, db, "t", after, "0.40")
	e := enforcedAt(t, db, after)
	if !near(e.Day, 0.40) || !near(e.DayAll, 20.02) || !near(e.Month, 20.02) || !near(e.MonthAll, 20.02) {
		t.Fatalf("enforced = %+v, want day 0.40 of 20.02, month 20.02 of 20.02", e)
	}
	if e.DayReset == nil || e.DayReset.ID != r.ID || e.MonthReset != nil {
		t.Fatalf("resets = day %+v, month %+v; want the day's press %+v alone", e.DayReset, e.MonthReset, r)
	}
	if f := readFree(t, db, policy.HoldRequest{TaskID: "t", DayEUR: 100, MonthEUR: 1000, ProjectEUR: inf}, after); !near(f.Day, 99.60) || !near(f.Month, 979.98) {
		t.Fatalf("free = %+v, want day 99.60, month 979.98", f)
	}
}

// A reset holds inside its UTC period alone. At midnight UTC on the month's turn the day's and
// the month's counts start over, a row booked at that instant counts in the new period, and a
// press there sees no reset of the period before.
func TestResetEndsWithItsPeriod(t *testing.T) {
	db := testDB(t)
	runningTasks(t, db, map[string]string{"t": ""})
	turn := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	book(t, db, "t", turn.Add(-2*time.Hour), "5.00")
	resetCap(t, db, policy.CapDay, "", turn.Add(-time.Hour))
	resetCap(t, db, policy.CapMonth, "", turn.Add(-time.Hour))
	book(t, db, "t", turn.Add(-time.Minute), "1.00")
	if e := enforcedAt(t, db, turn.Add(-time.Microsecond)); !near(e.Day, 1) || !near(e.DayAll, 6) || !near(e.Month, 1) || !near(e.MonthAll, 6) || e.DayReset == nil || e.MonthReset == nil {
		t.Fatalf("enforced just before the turn = %+v, want day and month 1.00 of 6.00 since the resets", e)
	}
	book(t, db, "t", turn, "0.25")
	if e := enforcedAt(t, db, turn); !near(e.Day, 0.25) || !near(e.DayAll, 0.25) || !near(e.Month, 0.25) || !near(e.MonthAll, 0.25) || e.DayReset != nil || e.MonthReset != nil {
		t.Fatalf("enforced at the turn = %+v, want day and month 0.25 and no reset", e)
	}
	if r, err := policy.ResetCap(context.Background(), db, policy.CapMonth, "", "sebastian", 0, turn); err != nil || !near(r.BeforeEUR, 0.25) {
		t.Fatalf("a press at the turn that saw no reset = (%+v, %v), want it to pass with 0.25 EUR before", r, err)
	}
}

// A press names the newest reset of its cap it saw. A second press on the same count
// is refused. Another cap's or repository's reset stays out of the check.
func TestResetRefusesAPressOnAnOlderCount(t *testing.T) {
	db, ctx := testDB(t), context.Background()
	rows := func(cap string) (n int) {
		t.Helper()
		if err := db.QueryRow(`SELECT count(*) FROM cap_resets WHERE cap = $1`, cap).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	first, err := policy.ResetCap(ctx, db, policy.CapDay, "", "sebastian", 0, press)
	if err != nil {
		t.Fatal(err)
	}
	var stale *policy.StaleResetError
	if _, err := policy.ResetCap(ctx, db, policy.CapDay, "", "alice", 0, press.Add(time.Minute)); !errors.As(err, &stale) || stale.Newest.ID != first.ID || rows(policy.CapDay) != 1 {
		t.Fatalf("a second press on the same view = %v, %d day rows; want refused with %+v and one row", err, rows(policy.CapDay), first)
	}
	for _, other := range []struct{ cap, repository string }{{policy.CapMonth, ""}, {policy.CapPremium, ""}, {policy.CapProject, "a"}, {policy.CapProject, "b"}} {
		if _, err := policy.ResetCap(ctx, db, other.cap, other.repository, "alice", 0, press.Add(time.Minute)); err != nil {
			t.Fatalf("the first press on %s %q = %v, want it to pass", other.cap, other.repository, err)
		}
	}
	second, err := policy.ResetCap(ctx, db, policy.CapDay, "", "alice", first.ID, press.Add(time.Minute))
	if err != nil || second.ID == first.ID || second.Login != "alice" || rows(policy.CapDay) != 2 {
		t.Fatalf("a press that saw %d = (%+v, %v), %d day rows; want alice's new reset, two rows", first.ID, second, err, rows(policy.CapDay))
	}
}

// A reset forgives a task finished before it, its final settlement too. A task finishing
// after the press settles into the new count, except a negative settlement of a task that
// booked before it. The day's, the month's and the project's counts agree.
func TestResetCountsTheSettlementsOfItsCount(t *testing.T) {
	db := testDB(t)
	before := func(k int) time.Time { return press.Add(time.Duration(k-5) * time.Hour) }
	runningTasks(t, db, map[string]string{"t": "a", "u": "a", "v": "a", "w": "a"})
	book(t, db, "w", before(1), "12.00")
	book(t, db, "v", before(2), "1.00")
	book(t, db, "t", before(3), "2.00")
	if _, err := db.Exec(`UPDATE tasks SET finished_at = $1 WHERE id = 'w'`, before(4)); err != nil {
		t.Fatal(err)
	}
	for _, cap := range []struct{ cap, repository string }{{policy.CapDay, ""}, {policy.CapMonth, ""}, {policy.CapProject, "a"}} {
		resetCap(t, db, cap.cap, cap.repository, press)
	}
	after := func(k int) time.Time { return press.Add(time.Duration(k) * time.Minute) }
	book(t, db, "t", after(1), "1.50")
	book(t, db, "v", after(2), "0.50")
	book(t, db, "u", after(3), "0.80")
	settle(t, db, "t", after(4), after(8), "-1.00")
	settle(t, db, "u", after(5), after(9), "-0.30")
	settle(t, db, "v", after(6), after(10), "0.20")
	settle(t, db, "w", before(4), after(7), "1.00")
	// counted: 1.50 + 0.50 + 0.80 - 0.30 + 0.20; the whole day adds 12 + 1 + 2 - 1 + 1
	if e := enforcedAt(t, db, after(10)); !near(e.Day, 2.7) || !near(e.Month, 2.7) || !near(e.DayAll, 17.7) || !near(e.MonthAll, 17.7) {
		t.Fatalf("enforced = %+v, want day and month 2.70 of 17.70", e)
	}
	if f := readFree(t, db, policy.HoldRequest{TaskID: "u", DayEUR: 100, MonthEUR: 100, Project: "a", ProjectEUR: 10}, after(10)); !near(f.Project, 7.3) {
		t.Fatalf("free = %+v, want project 7.30", f)
	}
}
