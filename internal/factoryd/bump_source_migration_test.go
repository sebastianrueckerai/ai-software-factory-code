package factoryd

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// The migration gives source bump to each open card the weekly bump filed
// with its pull request, and to nothing else: no ended card, no card of
// another routine, no human card of the weekly bump with no pull request.
func TestBumpSourceMigrationMarksTheOpenBumpCards(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("pgx", schematest.DSN(t, "factoryd_bump_source"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, stmt, args...); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	const name = "factoryd/20261203193500_bump_source.sql"
	entries, err := os.ReadDir("../schema/migrations/factoryd")
	if err != nil {
		t.Fatal(err)
	}
	exec(`CREATE TABLE IF NOT EXISTS schema_migrations (name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`)
	held := 0
	for _, e := range entries {
		if n := "factoryd/" + e.Name(); n >= name {
			exec(`INSERT INTO schema_migrations (name) VALUES ('` + n + `')`)
			held++
		}
	}
	if held == 0 {
		t.Fatalf("no migration file is named %s", name)
	}
	if err := schema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		id, routine, status string
		pr                  int
	}{
		{"t-open", "weekly-bump", "in-review", 2400},
		{"t-queued", "weekly-bump", "queued", 2401},
		{"t-done", "weekly-bump", "done", 2300},
		{"t-human", "weekly-bump", "waiting-human", 0},
		{"t-audit", "audit", "running", 2402},
	} {
		exec(`INSERT INTO tasks (id, priority, budget_eur, status, repository, kind, source, track, pr_number, finished_at)
			VALUES ($1, 1, 0, $2, 'sf/r', 'agent', 'routine', 'direct', $3, CASE WHEN $2 = 'done' THEN now() END)`, r.id, r.status, r.pr)
		exec(`INSERT INTO routine_runs (project, routine, run, due, started, trigger, outcome, task_id)
			VALUES ('p', $1, (SELECT count(*) + 1 FROM routine_runs WHERE routine = $1), now(), now(), 'cron', 'filed', $2)`, r.routine, r.id)
	}
	exec(`DELETE FROM schema_migrations WHERE name = $1`, name)
	if err := schema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM tasks WHERE source = 'bump' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var bumps []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		bumps = append(bumps, id)
	}
	if want := []string{"t-open", "t-queued"}; !slices.Equal(bumps, want) {
		t.Errorf("bump cards %v, want %v", bumps, want)
	}
}

// SetTaskMerge names a merged pull request and its merge commit on the
// row, over what the row named before: a bump card's trials each merge
// their own pull request, and the row names the last. A trial's opening
// clears the commit; a task that does not exist is ErrNotFound.
func TestPGStoreSetTaskMergeNamesTheLastMerge(t *testing.T) {
	ctx := context.Background()
	s, err := OpenStore(ctx, schematest.DSN(t, "factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.CreateTask(ctx, Task{ID: "t-bump", Status: "in-review", Repository: "sf/r", Kind: "agent", Source: SourceBump, Track: "direct", PRNumber: 2400}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		pr     int64
		commit string
	}{{2401, "mc1"}, {2402, ""}, {2402, "mc2"}} {
		if err := s.SetTaskMerge(ctx, "t-bump", step.pr, step.commit); err != nil {
			t.Fatal(err)
		}
		got, _, err := s.Task(ctx, "t-bump")
		if err != nil || got.PRNumber != step.pr || got.MergeCommit != step.commit {
			t.Errorf("row pr %d commit %q (%v), want %d %q", got.PRNumber, got.MergeCommit, err, step.pr, step.commit)
		}
	}
	if err := s.SetTaskMerge(ctx, "t-none", 1, "x"); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetTaskMerge of no task = %v, want ErrNotFound", err)
	}
}
