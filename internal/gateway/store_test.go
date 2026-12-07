package gateway

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Requires a disposable Postgres: GATEWAY_TEST_DATABASE_URL must point at a
// database this test may wipe. It fails without one.
func TestPGStore(t *testing.T) {
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("GATEWAY_TEST_DATABASE_URL not set: run `scripts/pg-test.sh go test ./...` or `make test`")
	}
	ctx := context.Background()

	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer s.db.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, audit, ledger, holds, policy_activations, policy_versions CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	// Booting twice must be safe: migrations are idempotent.
	s2, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("second OpenStore: %v", err)
	}
	defer s2.db.Close()

	if _, ok, err := s.Task(ctx, "t1"); err != nil || ok {
		t.Fatalf("unknown task = (%v, %v), want (false, nil)", ok, err)
	}

	// factoryd owns task rows; seed one the way it would.
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO tasks (id, budget_eur, spent_eur, status, required_capabilities, repository, model_alias, track) VALUES ('t1', 10, 2, 'running', '["coder"]', 'sf/app', 'small', 'direct')`,
	); err != nil {
		t.Fatalf("seed: %v", err)
	}
	got, ok, err := s.Task(ctx, "t1")
	if err != nil || !ok {
		t.Fatalf("Task = (%v, %v), want (true, nil)", ok, err)
	}
	want := Task{ID: "t1", BudgetEUR: 10, SpentEUR: 2, Status: "running", Classes: []string{"coder"}, Repository: "sf/app", ModelAlias: "small"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("task = %+v, want %+v", got, want)
	}
	// a card that continues a tool card carries the tool card's image
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO tasks (id, budget_eur, spent_eur, status, required_capabilities, repository, model_alias, track, source, tool_image) VALUES ('t-succ', 10, 0, 'running', '["coder"]', 'sf/app', 'small', 'direct', 'successor', 'video')`,
	); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if got, ok, err := s.Task(ctx, "t-succ"); err != nil || !ok || got.Source != "successor" || got.ToolImage != "video" {
		t.Fatalf("successor = (%+v, %v, %v), want source successor, image video", got, ok, err)
	}

	// a hold and its release book the task and the ledger together
	h, err := s.TakeHold(ctx, policy.HoldRequest{TaskID: "t1", Kind: policy.KindModel, Ref: "small",
		Bytes: 1000, Price: policy.Price{In: 1e-6, Out: 4e-6, MaxOutput: 32768}, WantOut: 1024, DayEUR: 20, MonthEUR: 50, ProjectEUR: math.Inf(1)})
	if err != nil || h.MaxOut != 1024 {
		t.Fatalf("TakeHold = (%+v, %v), want 1024 tokens", h, err)
	}
	cost := 0.5
	// the hold is 1000 × 1e-6 + 1024 × 4e-6 = 0.005096 EUR: 0.5 is over it
	if b, err := s.ReleaseHold(ctx, h, &cost, policy.Usage{}); err != nil || b.Spent != 2.5 ||
		b.OverHold != "COST OVER HOLD: model small cost 0.50 EUR against a hold of 0.01 EUR; booked in full" {
		t.Fatalf("ReleaseHold = (%+v, %v), want spent 2.5, flagged", b, err)
	}
	var ledger string
	if err := s.db.QueryRowContext(ctx, `SELECT string_agg(task_id || ' ' || kind || ' ' || ref || ' ' || eur::text, ';') FROM ledger`).Scan(&ledger); err != nil || ledger != "t1 model small 0.5" {
		t.Fatalf("ledger = (%q, %v)", ledger, err)
	}

	if _, ok, err := s.CurrentPolicy(ctx); err != nil || ok {
		t.Fatalf("CurrentPolicy before any load = (%v, %v), want (false, nil)", ok, err)
	}
	doc := testPolicy(0, 20).Document
	v, _, err := policy.Record(ctx, s.db, "abc", policy.Tree{Document: doc})
	if err != nil {
		t.Fatal(err)
	}
	cur, ok, err := s.CurrentPolicy(ctx)
	if err != nil || !ok || cur.ID != v.ID || !reflect.DeepEqual(cur.Document, doc) {
		t.Fatalf("CurrentPolicy = (%+v, %v, %v), want version %d", cur, ok, err, v.ID)
	}

	spend := 2.75
	if err := s.InsertAudit(ctx, AuditRow{
		TaskID: "t1", Decision: "allowed", Reason: "", ModelAlias: "small", SpendEUR: &spend, PolicyVersion: &v.ID,
		OutputLimit: &h.MaxOut, HoldEUR: &h.EUR, OverHold: "COST OVER HOLD: x", Deployment: "zai/glm-5.3",
	}); err != nil {
		t.Fatalf("InsertAudit: %v", err)
	}
	if err := s.InsertAudit(ctx, AuditRow{
		TaskID: "t1", Decision: "refused_budget", Reason: "budget_exhausted", Tool: "web_scrape",
	}); err != nil {
		t.Fatalf("InsertAudit (no spend): %v", err)
	}

	if err := s.InsertAudit(ctx, AuditRow{TaskID: "t2", Kind: policy.PurposeReview, Decision: "allowed", ModelAlias: "big"}); err != nil {
		t.Fatalf("InsertAudit (review): %v", err)
	}
	var kinds string
	if err := s.db.QueryRowContext(ctx, `SELECT string_agg(task_id || '=' || kind, ';' ORDER BY id) FROM audit`).Scan(&kinds); err != nil ||
		kinds != "t1=agent;t1=agent;t2=review" {
		t.Fatalf("audit kinds = (%q, %v), want an agent's two and the review", kinds, err)
	}

	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM audit WHERE task_id = 't1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("audit rows = %d, want 2", n)
	}
	var flags string
	if err := s.db.QueryRowContext(ctx, `SELECT string_agg(decision || '=' || over_hold, ';' ORDER BY id) FROM audit WHERE task_id = 't1'`).Scan(&flags); err != nil ||
		flags != "allowed=COST OVER HOLD: x;refused_budget=" {
		t.Fatalf("over_hold = (%q, %v)", flags, err)
	}
	var deployments string
	if err := s.db.QueryRowContext(ctx, `SELECT string_agg(decision || '=' || deployment, ';' ORDER BY id) FROM audit WHERE task_id = 't1'`).Scan(&deployments); err != nil ||
		deployments != "allowed=zai/glm-5.3;refused_budget=" {
		t.Fatalf("deployment = (%q, %v)", deployments, err)
	}
	var nullSpend any
	if err := s.db.QueryRowContext(ctx,
		`SELECT spend_eur FROM audit WHERE decision = 'refused_budget'`).Scan(&nullSpend); err != nil {
		t.Fatal(err)
	}
	if nullSpend != nil {
		t.Fatalf("spend_eur of refusal = %v, want NULL", nullSpend)
	}
	var tools []string
	rows, err := s.db.QueryContext(ctx, `SELECT tool FROM audit WHERE task_id = 't1' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var tool string
		rows.Scan(&tool)
		tools = append(tools, tool)
	}
	if !reflect.DeepEqual(tools, []string{"", "web_scrape"}) {
		t.Fatalf("audit tools = %q, want a model call's empty tool, then web_scrape", tools)
	}
	var auditVersion int64
	var limit int
	var held float64
	if err := s.db.QueryRowContext(ctx,
		`SELECT policy_version_id, output_limit, hold_eur::float8 FROM audit WHERE decision = 'allowed'`).Scan(&auditVersion, &limit, &held); err != nil ||
		auditVersion != v.ID || limit != 1024 || held != h.EUR {
		t.Fatalf("audit = version %d, limit %d, hold %v (%v); want %d, 1024, %v", auditVersion, limit, held, err, v.ID, h.EUR)
	}
}

// A settled stream books LiteLLM's cost from its final chunk, which prices
// the cached tokens at the cache-read rate: on an alias of 0.30 in, 0.03
// cache read and 1.50 out EUR per million, 140,000 prompt tokens, 131,600 of
// them cached, and 900 output tokens cost 8,400 × 0.30e-6 + 131,600 ×
// 0.03e-6 + 900 × 1.50e-6 = 0.00252 + 0.003948 + 0.00135 = 0.007818 EUR,
// booked with the usage and the bytes sent upstream.
func TestSettledStreamBooksItsUsage(t *testing.T) {
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("GATEWAY_TEST_DATABASE_URL not set: run `scripts/pg-test.sh go test ./...` or `make test`")
	}
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, audit, ledger, holds, policy_activations, policy_versions CASCADE;
		INSERT INTO tasks (id, budget_eur, spent_eur, status, required_capabilities, repository, model_alias, track) VALUES ('t1', 10, 0, 'running', '["coder"]', 'sf/app', 'small', 'direct')`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := policy.Record(ctx, s.db, "abc", policy.Tree{Document: testPolicy(0, 20).Document}); err != nil {
		t.Fatal(err)
	}
	stub := newStubUpstream(t)
	stub.setResp(stubResp{status: http.StatusOK, headers: map[string]string{"Content-Type": "text/event-stream"},
		body: "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n" +
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":140000,\"completion_tokens\":900,\"prompt_tokens_details\":{\"cached_tokens\":131600},\"cost\":0.007818}}\n\n" +
			"data: [DONE]\n\n"})
	srv := NewServer(ServerOptions{Auth: fakeAuth{id: Identity{TaskID: "t1", SAUID: "sa"}}, Store: s, Minter: &fakeMinter{}, LiteLLMURL: stub.URL,
		Prices: fakePrices{"small": {In: 0.30e-6, CacheRead: 0.03e-6, Out: 1.50e-6, MaxOutput: 32768}}})
	if rr := doChat(t, srv.Routes("test"), `{"model":"small","stream":true,"messages":[]}`); rr.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rr.Code, rr.Body.String())
	}
	_, bodies, _ := stub.seen()
	var row string
	if err := s.db.QueryRowContext(ctx, `SELECT eur::text || ' ' || prompt_tokens || ' ' || cached_tokens || ' ' || output_tokens || ' ' || body_bytes
		FROM ledger WHERE task_id = 't1'`).Scan(&row); err != nil || len(bodies) != 1 || row != fmt.Sprintf("0.007818 140000 131600 900 %d", len(bodies[0])) {
		t.Fatalf("ledger row = %q (%v), want 0.007818 EUR, 140000 prompt, 131600 cached, 900 output tokens and the upstream body's bytes", row, err)
	}
}

// The premium month headroom is the cap less this UTC
// month's ledger rows on premium, an agent's ref and factoryd's alike, and
// the outstanding premium holds: 0.05 - 0.03 - 0.01 - 0.005 = 0.005 EUR.
// Big's row and last month's premium row do not count. A call of 1000
// bytes at 1e-6 in and 4e-6 out fits (0.005 - 0.001) / 4e-6 = 1000 output
// tokens there, below the minimum call: refused_premium_cap. Under a cap
// of 1 EUR it fits.
func TestPGPremiumHeadroom(t *testing.T) {
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("GATEWAY_TEST_DATABASE_URL not set: run `scripts/pg-test.sh go test ./...` or `make test`")
	}
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, audit, ledger, holds, policy_activations, policy_versions CASCADE;
		INSERT INTO tasks (id, budget_eur, spent_eur, status, required_capabilities, repository, model_alias, track) VALUES ('t1', 10, 0, 'running', '["chat"]', 'sf/app', '', 'direct');
		INSERT INTO ledger (task_id, kind, ref, eur) VALUES ('t1', 'model', 'operator/premium', 0.03), ('t1', 'model', 'premium', 0.01), ('t1', 'model', 'operator/big', 5);
		INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES ('t1', (date_trunc('month', now() AT TIME ZONE 'UTC') - interval '1 day')::date, 'model', 'premium', 9);
		INSERT INTO holds (task_id, kind, ref, eur, expires_at) VALUES ('t1', 'model', 'review/premium', 0.005, now() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	if e, err := policy.LedgerEnforced(ctx, s.db, time.Now()); err != nil || math.Abs(e.Premium-0.045) > 1e-9 {
		t.Fatalf("premium spend this month = (%v, %v), want 0.045, the ledger's 0.04 with the premium hold", e.Premium, err)
	}
	req := policy.HoldRequest{TaskID: "t1", Kind: policy.KindModel, Ref: "operator/premium", Bytes: 1000,
		Price: policy.Price{In: 1e-6, Out: 4e-6, MaxOutput: 32768}, DayEUR: 100, MonthEUR: 100, ProjectEUR: math.Inf(1), PremiumEUR: 0.05}
	var ref *policy.Refusal
	if _, err := s.TakeHold(ctx, req); !errors.As(err, &ref) || ref.Decision != policy.RefusedPremiumCap || !strings.Contains(ref.Reason, "premium 0.01)") {
		t.Fatalf("premium cap 0.05 = %v, want refused_premium_cap at 0.005 EUR", err)
	}
	req.PremiumEUR = 1
	if _, err := s.TakeHold(ctx, req); err != nil {
		t.Fatalf("premium cap 1 = %v, want a hold", err)
	}
}

// A sandbox's call books its ledger row under the session its token's pod
// names (roadmap 243), and every audit row names its task's issue author,
// the human behind the call (roadmap 41): the allowed call's and a
// refusal's, and nobody for a task no row knows.
func TestRowsCarryTheSessionAndTheAuthor(t *testing.T) {
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("GATEWAY_TEST_DATABASE_URL not set: run `scripts/pg-test.sh go test ./...` or `make test`")
	}
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE tasks, audit, ledger, holds, policy_activations, policy_versions CASCADE;
		INSERT INTO tasks (id, budget_eur, spent_eur, status, required_capabilities, repository, model_alias, author, track)
		VALUES ('t1', 10, 0, 'running', '["coder"]', 'sf/app', 'small', 'alice', 'direct')`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := policy.Record(ctx, s.db, "abc", policy.Tree{Document: testPolicy(0, 20).Document}); err != nil {
		t.Fatal(err)
	}
	stub := newStubUpstream(t)
	stub.setResp(stubResp{status: http.StatusOK, headers: map[string]string{"Content-Type": "text/event-stream"},
		body: "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":10,\"cost\":0.0004}}\n\ndata: [DONE]\n\n"})
	srv := NewServer(ServerOptions{Auth: fakeAuth{id: Identity{TaskID: "t1", SAUID: "sa", Session: "s-1"}}, Store: s, Minter: &fakeMinter{}, LiteLLMURL: stub.URL,
		Prices: fakePrices{"small": {In: 0.30e-6, Out: 1.50e-6, MaxOutput: 32768}}})
	if rr := doChat(t, srv.Routes("test"), `{"model":"small","stream":true,"messages":[]}`); rr.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rr.Code, rr.Body.String())
	}
	if rr := doChat(t, srv.Routes("test"), `{"model":"big","messages":[]}`); rr.Code != http.StatusForbidden {
		t.Fatalf("another model's call = %d (%s), want the capability refusal", rr.Code, rr.Body.String())
	}
	if err := s.InsertAudit(ctx, AuditRow{TaskID: "t-gone", Decision: "refused_task_unknown"}); err != nil {
		t.Fatal(err)
	}
	var session string
	if err := s.db.QueryRowContext(ctx, `SELECT session FROM ledger WHERE task_id = 't1'`).Scan(&session); err != nil || session != "s-1" {
		t.Fatalf("ledger session = (%q, %v), want s-1", session, err)
	}
	var authors string
	if err := s.db.QueryRowContext(ctx, `SELECT string_agg(decision || '=' || author, ';' ORDER BY id) FROM audit`).Scan(&authors); err != nil ||
		authors != "allowed=alice;refused_capability=alice;refused_task_unknown=" {
		t.Fatalf("audit authors = (%q, %v)", authors, err)
	}
}

// Requires a disposable Postgres (GATEWAY_TEST_DATABASE_URL). A tool
// call's audit row keeps its session and its step, and a session holds a
// skill once a row of it read the skill or had it handed out: another
// session of the same task, another skill or another decision does not.
func TestAuditRowsKeepTheSessionAndTheStep(t *testing.T) {
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("GATEWAY_TEST_DATABASE_URL not set: run `scripts/pg-test.sh go test ./...` or `make test`")
	}
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.db.Close()
	if _, err := s.db.ExecContext(ctx, `TRUNCATE audit`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []AuditRow{
		{TaskID: "t1", Session: "s-1", Step: "coding", Tool: "escalate", Decision: DecisionSkillHanded, Reason: "escalate"},
		{TaskID: "t1", Session: "s-1", Step: "coding", Tool: "manual", Decision: DecisionSkillRead, Reason: "debugging"},
		{TaskID: "t1", Session: "s-1", Step: "coding", Tool: "delegate", Decision: "refused_brief", Reason: "delegate"},
	} {
		if err := s.InsertAudit(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	var rows string
	if err := s.db.QueryRowContext(ctx, `SELECT string_agg(session || ' ' || step || ' ' || decision, ';' ORDER BY id) FROM audit`).Scan(&rows); err != nil ||
		rows != "s-1 coding skill_handed;s-1 coding skill_read;s-1 coding refused_brief" {
		t.Fatalf("audit rows = (%q, %v), want each with session s-1 and step coding", rows, err)
	}
	for _, tc := range []struct {
		session, skill string
		want           bool
	}{{"s-1", "escalate", true}, {"s-1", "debugging", true}, {"s-1", "delegate", false}, {"s-2", "escalate", false}} {
		if has, err := s.HasSkill(ctx, "t1", tc.session, tc.skill); err != nil || has != tc.want {
			t.Errorf("HasSkill(%s, %s) = (%v, %v), want %v", tc.session, tc.skill, has, err, tc.want)
		}
	}
}

// Requires a disposable Postgres (GATEWAY_TEST_DATABASE_URL). A class's
// freeze stands while its newest freeze row is a class_frozen: big's arm
// stands with its reset and words, small's ended with its class_resumed,
// and premium has no row.
func TestPGStoreFreezeStands(t *testing.T) {
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("GATEWAY_TEST_DATABASE_URL not set: run `scripts/pg-test.sh go test ./...` or `make test`")
	}
	ctx := context.Background()
	s, err := OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	defer s.db.Close()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM events WHERE kind IN ('class_frozen', 'class_resumed')`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []EventRow{
		{Repository: "sf/app", Kind: "class_frozen", Detail: map[string]any{"class": "big", "reset": "2026-11-14T17:05:50Z", "words": "first"}},
		{Repository: "sf/app", Kind: "class_frozen", Detail: map[string]any{"class": "small", "reset": "2026-11-14T18:00:00Z", "words": "small's"}},
		{Repository: "sf/app", Kind: "class_resumed", Detail: map[string]any{"class": "small"}},
		{Repository: "sf/app", Kind: "class_frozen", Detail: map[string]any{"class": "big", "reset": "2026-11-15T09:00:00Z", "words": "second"}},
	} {
		if err := s.InsertEvent(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	for class, want := range map[string][3]any{"big": {"2026-11-15T09:00:00Z", "second", true}, "small": {"", "", false}, "premium": {"", "", false}} {
		reset, words, stands, err := s.FreezeStands(ctx, class)
		if err != nil || stands != want[2] || stands && (reset != want[0] || words != want[1]) {
			t.Errorf("FreezeStands(%s) = %q, %q, %v, %v; want %v", class, reset, words, stands, err, want)
		}
	}
}
