package schema_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// A draft that holds a cards part filed whole loses that part and its
// hand-in's findings when the draft items arrive, and keeps the parts
// before it; a draft without one stays as it is.
func TestTheDraftItemsMigrationClearsAWholeCardsPart(t *testing.T) {
	ctx := context.Background()
	_, db := schematest.Empty(t, "plandrafts")
	for _, q := range []string{
		`INSERT INTO tasks (id, budget_eur, status, track) VALUES ('t-old', 1, 'running', 'plan'), ('t-spec', 1, 'running', 'plan')`,
		`INSERT INTO plan_drafts (task_id, plan, findings) VALUES
			('t-old', '{"planner-spec": {"summary": "s"}, "planner-cards": {"cards": [{"key": "a"}]}}', '["plan: card a: brief empty"]'),
			('t-spec', '{"planner-spec": {"summary": "s"}}', '["plan: the spec: outcome empty"]')`,
		`DELETE FROM schema_migrations WHERE name = 'factoryd/20261222120000_plan_draft_items.sql'`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := schema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{
		"t-old":  `{"planner-spec": {"summary": "s"}} []`,
		"t-spec": `{"planner-spec": {"summary": "s"}} ["plan: the spec: outcome empty"]`,
	} {
		var got string
		if err := db.QueryRowContext(ctx, `SELECT plan::text || ' ' || findings::text FROM plan_drafts WHERE task_id = $1`, id).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: %q, %v; want %q", id, got, err, want)
		}
	}
}
