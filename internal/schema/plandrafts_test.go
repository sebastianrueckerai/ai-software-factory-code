package schema_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// A draft that holds whole parts becomes the items they held when the
// spec and criteria items arrive: each part a hand-in passed (the draft
// holds no findings, or a later part) becomes the spec item or the
// criterion items and names its step handed, and a passed revert its
// cards to take off main. A draft on a revision gets that revision's
// spec and criteria beside its cards. A refused part is left behind.
func TestTheDraftSpecMigrationKeepsThePartsAHandInPassed(t *testing.T) {
	ctx := context.Background()
	_, db := schematest.Empty(t, "plandrafts")
	const (
		spec     = `{"spec": {"outcome": "o", "rules_off": []}, "summary": "s", "questions": [{"text": "q"}]}`
		criteria = `{"criteria": [{"id": "a", "kind": "invariant", "suite": "./..."}, {"id": "b", "kind": "human", "claim": "c", "evidence": "e"}]}`
	)
	for _, q := range []string{
		`ALTER TABLE plan_drafts ADD COLUMN IF NOT EXISTS plan jsonb NOT NULL DEFAULT '{}'`,
		`INSERT INTO tasks (id, budget_eur, status, track) VALUES ('t-spec', 1, 'running', 'plan'), ('t-refused', 1, 'running', 'plan'),
			('t-criteria', 1, 'running', 'plan'), ('t-cards', 1, 'running', 'plan'), ('t-replan', 1, 'running', 'plan')`,
		`INSERT INTO plan_revisions (task_id, revision, plan, sha256) VALUES
			('t-replan', 1, '{"spec": {"outcome": "r", "deploy": false, "rules_off": null}, "summary": "rs", "criteria": [{"id": "c", "kind": "invariant", "suite": "./..."}], "cards": []}', 'sha')`,
		`INSERT INTO plan_drafts (task_id, base, plan, findings) VALUES
			('t-spec', 0, '{"planner-spec": ` + spec + `}', '[]'),
			('t-refused', 0, '{"planner-spec": ` + spec + `}', '["plan: the spec has no outcome"]'),
			('t-criteria', 0, '{"planner-spec": ` + spec + `, "planner-criteria": ` + criteria + `}', '["plan: criterion a: kind invariant names its suite"]'),
			('t-cards', 0, '{"planner-spec": ` + spec + `, "planner-criteria": ` + criteria + `, "planner-cards": {}}', '["plan: card x: brief empty"]'),
			('t-replan', 1, '{"planner-revert": {"cards": [{"key": "k", "reason": "it breaks"}]}}', '[]')`,
		`INSERT INTO plan_draft_items (task_id, kind, id, pos, body) VALUES ('t-cards', 'card', 'x', 1, '{"key": "x"}'), ('t-replan', 'card', 'y', 1, '{"key": "y"}')`,
		`DELETE FROM schema_migrations WHERE name = 'factoryd/20261223090000_plan_draft_spec.sql'`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := schema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	specItem := `{"outcome": "o", "rules_off": [], "summary": "s", "questions": [{"text": "q"}]}`
	type item struct{ kind, id, body string }
	for id, want := range map[string]struct {
		handed, takeOff string
		items           []item
	}{
		"t-spec":     {"{planner-spec}", "[]", []item{{"spec", "spec", specItem}}},
		"t-refused":  {"{}", "[]", nil},
		"t-criteria": {"{planner-spec}", "[]", []item{{"spec", "spec", specItem}}},
		"t-cards": {"{planner-spec,planner-criteria}", "[]", []item{{"card", "x", `{"key": "x"}`},
			{"criterion", "a", `{"id": "a", "kind": "invariant", "suite": "./..."}`}, {"criterion", "b", `{"id": "b", "kind": "human", "claim": "c", "evidence": "e"}`},
			{"spec", "spec", specItem}}},
		"t-replan": {"{planner-revert}", `[{"key": "k", "reason": "it breaks"}]`, []item{{"card", "y", `{"key": "y"}`},
			{"criterion", "c", `{"id": "c", "kind": "invariant", "suite": "./..."}`}, {"spec", "spec", `{"outcome": "r", "deploy": false, "rules_off": null, "summary": "rs"}`}}},
	} {
		var handed string
		var takeOff bool
		if err := db.QueryRowContext(ctx, `SELECT handed::text, take_off = $2::jsonb FROM plan_drafts WHERE task_id = $1`, id, want.takeOff).Scan(&handed, &takeOff); err != nil || handed != want.handed || !takeOff {
			t.Fatalf("%s: handed %q, take_off as want %v, %v; want handed %q, take_off %s", id, handed, takeOff, err, want.handed, want.takeOff)
		}
		rows, err := db.QueryContext(ctx, `SELECT kind, id, body::text FROM plan_draft_items WHERE task_id = $1 ORDER BY kind, pos`, id)
		if err != nil {
			t.Fatal(err)
		}
		var got []item
		for rows.Next() {
			var it item
			if err := rows.Scan(&it.kind, &it.id, &it.body); err != nil {
				t.Fatal(err)
			}
			got = append(got, it)
		}
		rows.Close()
		if len(got) != len(want.items) {
			t.Fatalf("%s: items %q, want %q", id, got, want.items)
		}
		for i, it := range got {
			var same bool
			if err := db.QueryRowContext(ctx, `SELECT $1::jsonb = $2::jsonb`, it.body, want.items[i].body).Scan(&same); err != nil || it.kind != want.items[i].kind || it.id != want.items[i].id || !same {
				t.Fatalf("%s: item %d is %q, want %q", id, i, it, want.items[i])
			}
		}
	}
}

// A card row that holds its brief gives it to the card's brief item, with
// its unchecked stamp and its findings, and keeps the rest with none; a
// row with an empty brief gets no brief item and keeps its findings but
// "brief empty".
func TestTheDraftBriefsMigrationMovesEachBriefOutOfItsRow(t *testing.T) {
	ctx := context.Background()
	_, db := schematest.Empty(t, "plandrafts")
	for _, q := range []string{
		`INSERT INTO tasks (id, budget_eur, status, track) VALUES ('t-cards', 1, 'running', 'plan')`,
		`INSERT INTO plan_drafts (task_id, findings) VALUES ('t-cards', '[]')`,
		`INSERT INTO plan_draft_items (task_id, kind, id, pos, body) VALUES
			('t-cards', 'card', 'a', 1, '{"key": "a", "brief": "Build a."}'),
			('t-cards', 'card', 'b', 2, '{"key": "b", "brief": "Build b.", "brief_unchecked": true}'),
			('t-cards', 'card', 'c', 3, '{"key": "c", "brief": ""}')`,
		`UPDATE plan_draft_items SET findings = '["plan: card a: rung x: want cheap, frontier or none", "plan: card a: The brief names #9."]' WHERE id = 'a'`,
		`UPDATE plan_draft_items SET findings = '["plan: card c: brief empty", "plan: card c: depends on itself"]' WHERE id = 'c'`,
		`DELETE FROM schema_migrations WHERE name = 'factoryd/20261223140000_plan_draft_briefs.sql'`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := schema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`brief a {"text": "Build a."} ["plan: card a: rung x: want cheap, frontier or none", "plan: card a: The brief names #9."]`,
		`brief b {"text": "Build b.", "unchecked": true} []`,
		`card a {"key": "a"} []`,
		`card b {"key": "b"} []`,
		`card c {"key": "c"} ["plan: card c: depends on itself"]`,
	}
	rows, err := db.QueryContext(ctx, `SELECT kind || ' ' || id || ' ' || body::text || ' ' || findings::text FROM plan_draft_items WHERE task_id = 't-cards' ORDER BY kind, pos`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		got = append(got, line)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("items\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The drafts of tasks that already ended done or closed go, with their
// items; a failed or a running task's draft stays.
func TestTheEndedTasksDraftsMigrationDeletesThem(t *testing.T) {
	ctx := context.Background()
	_, db := schematest.Empty(t, "plandrafts")
	for _, q := range []string{
		`INSERT INTO tasks (id, budget_eur, status, track, finished_at) VALUES ('t-done', 1, 'done', 'plan', now()), ('t-closed', 1, 'closed', 'plan', now()),
			('t-failed', 1, 'failed', 'plan', now()), ('t-run', 1, 'running', 'plan', NULL)`,
		`INSERT INTO plan_drafts (task_id, findings) VALUES ('t-done', '[]'), ('t-closed', '[]'), ('t-failed', '[]'), ('t-run', '[]')`,
		`INSERT INTO plan_draft_items (task_id, kind, id, pos, body) VALUES ('t-done', 'spec', 'spec', 1, '{}'), ('t-failed', 'spec', 'spec', 1, '{}')`,
		`DELETE FROM schema_migrations WHERE name = 'factoryd/20261223150000_plan_drafts_of_ended_tasks.sql'`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := schema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var drafts, items string
	if err := db.QueryRowContext(ctx, `SELECT string_agg(task_id, ' ' ORDER BY task_id) FROM plan_drafts`).Scan(&drafts); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT string_agg(task_id, ' ' ORDER BY task_id) FROM plan_draft_items`).Scan(&items); err != nil {
		t.Fatal(err)
	}
	if drafts != "t-failed t-run" || items != "t-failed" {
		t.Fatalf("drafts %q, items %q; want t-failed t-run and t-failed", drafts, items)
	}
}
