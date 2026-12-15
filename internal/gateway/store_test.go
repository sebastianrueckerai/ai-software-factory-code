package gateway_test

import (
	"context"
	"database/sql"
	"os"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"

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

	s, err := gateway.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `TRUNCATE tasks, audit, ledger, holds, policy_activations, policy_versions CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	// Booting twice must be safe: migrations are idempotent.
	if _, err := gateway.OpenStore(ctx, dsn); err != nil {
		t.Fatalf("second OpenStore: %v", err)
	}

	if _, ok, err := s.Task(ctx, "t1"); err != nil || ok {
		t.Fatalf("unknown task = (%v, %v), want (false, nil)", ok, err)
	}

	// factoryd owns task rows; seed one the way it would.
	if _, err := db.ExecContext(ctx,
		`INSERT INTO tasks (id, budget_eur, spent_eur, status, required_capabilities, repository, model_alias, track) VALUES ('t1', 10, 2, 'running', '["coder"]', 'sf/app', 'small', 'direct')`,
	); err != nil {
		t.Fatalf("seed: %v", err)
	}
	got, ok, err := s.Task(ctx, "t1")
	if err != nil || !ok {
		t.Fatalf("Task = (%v, %v), want (true, nil)", ok, err)
	}
	want := gateway.Task{ID: "t1", BudgetEUR: 10, SpentEUR: 2, Status: "running", Classes: []string{"coder"}, Repository: "sf/app", ModelAlias: "small"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("task = %+v, want %+v", got, want)
	}
	// a card that continues a tool card carries the tool card's image
	if _, err := db.ExecContext(ctx,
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
	v, _, err := policy.Record(ctx, db, "abc", policy.Tree{Document: doc})
	if err != nil {
		t.Fatal(err)
	}
	cur, ok, err := s.CurrentPolicy(ctx)
	if err != nil || !ok || cur.ID != v.ID || !reflect.DeepEqual(cur.Document, doc) {
		t.Fatalf("CurrentPolicy = (%+v, %v, %v), want version %d", cur, ok, err, v.ID)
	}

	spend, limit, held := 2.75, 1024, 0.01
	if err := s.InsertAudit(ctx, gateway.AuditRow{
		TaskID: "t1", Decision: "allowed", ModelAlias: "small", SpendEUR: &spend, PolicyVersion: &v.ID,
		OutputLimit: &limit, HoldEUR: &held, OverHold: "COST OVER HOLD: x", Deployment: "zai/glm-5.3", Session: "s-1", Step: "coding", Thread: "th-1",
	}); err != nil {
		t.Fatalf("InsertAudit: %v", err)
	}
	if err := s.InsertAudit(ctx, gateway.AuditRow{TaskID: "t2", Kind: policy.PurposeReview, Decision: "allowed", ModelAlias: "big"}); err != nil {
		t.Fatalf("InsertAudit (review): %v", err)
	}
	var got1 string
	if err := db.QueryRowContext(ctx, `SELECT string_agg(task_id || '=' || kind || '=' || over_hold || '=' || deployment || '=' || output_limit::text || '=' || hold_eur::float8::text || '=' || session || '=' || step || '=' || thread, ';' ORDER BY id) FROM audit WHERE spend_eur IS NOT NULL`).Scan(&got1); err != nil ||
		got1 != "t1=agent=COST OVER HOLD: x=zai/glm-5.3=1024=0.01=s-1=coding=th-1" {
		t.Fatalf("audit = (%q, %v)", got1, err)
	}
	var kinds string
	if err := db.QueryRowContext(ctx, `SELECT string_agg(kind, ';' ORDER BY id) FROM audit`).Scan(&kinds); err != nil || kinds != "agent;review" {
		t.Fatalf("audit kinds = (%q, %v), want agent then review", kinds, err)
	}
}
