package gateway

import (
	"context"
	"errors"
	"math"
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

	spend, limit, held := 2.75, 1024, 0.01
	if err := s.InsertAudit(ctx, AuditRow{
		TaskID: "t1", Decision: "allowed", ModelAlias: "small", SpendEUR: &spend, PolicyVersion: &v.ID,
		OutputLimit: &limit, HoldEUR: &held, OverHold: "COST OVER HOLD: x", Deployment: "zai/glm-5.3", Session: "s-1", Step: "coding", Thread: "th-1",
	}); err != nil {
		t.Fatalf("InsertAudit: %v", err)
	}
	if err := s.InsertAudit(ctx, AuditRow{TaskID: "t2", Kind: policy.PurposeReview, Decision: "allowed", ModelAlias: "big"}); err != nil {
		t.Fatalf("InsertAudit (review): %v", err)
	}
	var got1 string
	if err := s.db.QueryRowContext(ctx, `SELECT string_agg(task_id || '=' || kind || '=' || over_hold || '=' || deployment || '=' || output_limit::text || '=' || hold_eur::float8::text || '=' || session || '=' || step || '=' || thread, ';' ORDER BY id) FROM audit WHERE spend_eur IS NOT NULL`).Scan(&got1); err != nil ||
		got1 != "t1=agent=COST OVER HOLD: x=zai/glm-5.3=1024=0.01=s-1=coding=th-1" {
		t.Fatalf("audit = (%q, %v)", got1, err)
	}
	var kinds string
	if err := s.db.QueryRowContext(ctx, `SELECT string_agg(kind, ';' ORDER BY id) FROM audit`).Scan(&kinds); err != nil || kinds != "agent;review" {
		t.Fatalf("audit kinds = (%q, %v), want agent then review", kinds, err)
	}
}

// pgStore opens the store on GATEWAY_TEST_DATABASE_URL, closed when the
// test ends, and runs reset on it first unless reset is empty.
func pgStore(t *testing.T, reset string) *PGStore {
	t.Helper()
	dsn := os.Getenv("GATEWAY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("GATEWAY_TEST_DATABASE_URL not set: run `scripts/pg-test.sh go test ./...` or `make test`")
	}
	s, err := OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.db.Close() })
	if reset != "" {
		if _, err := s.db.ExecContext(context.Background(), reset); err != nil {
			t.Fatalf("reset %q: %v", reset, err)
		}
	}
	return s
}

// The premium month headroom is the cap less this UTC month's ledger rows on premium and
// the outstanding premium holds. Rows on other aliases and in earlier months do not
// count. A call that no longer fits is refused with refused_premium_cap.
func TestPGPremiumHeadroom(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, `TRUNCATE tasks, audit, ledger, holds, policy_activations, policy_versions CASCADE;
		INSERT INTO tasks (id, budget_eur, spent_eur, status, required_capabilities, repository, model_alias, track) VALUES ('t1', 10, 0, 'running', '["chat"]', 'sf/app', '', 'direct');
		INSERT INTO ledger (task_id, kind, ref, eur) VALUES ('t1', 'model', 'operator/premium', 0.03), ('t1', 'model', 'premium', 0.01), ('t1', 'model', 'operator/big', 5);
		INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES ('t1', (date_trunc('month', now() AT TIME ZONE 'UTC') - interval '1 day')::date, 'model', 'premium', 9);
		INSERT INTO holds (task_id, kind, ref, eur, expires_at) VALUES ('t1', 'model', 'review/premium', 0.005, now() + interval '1 hour')`)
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

// Requires a disposable Postgres (GATEWAY_TEST_DATABASE_URL). A class's freeze stands
// while its newest freeze row is a class_frozen. A class_resumed ends it, and a class
// without a row has none.
func TestPGStoreFreezeStands(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, `DELETE FROM events WHERE kind IN ('class_frozen', 'class_resumed')`)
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
