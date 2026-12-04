package factoryd

import (
	"context"
	"database/sql"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL). The
// wake_cards migration gives each wake row stored before its column the
// task ids of the cards its first line named, a row of each wake kind
// among them: an issue's number becomes the card TaskByIssue picks, a
// live card before an ended one and of the ended ones the newest; a
// task's id stays; a card named again counts once. A number that is no
// card's issue, a pull request's number among them, a task the project
// lacks, a number too long for an issue and a card named past the first
// line give none. A row that is no wake's keeps NULL, and a second run
// changes nothing.
func TestWakeCardsMigration(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("pgx", schematest.DSN(t, "factoryd_wake_cards"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(stmts ...string) {
		t.Helper()
		for _, stmt := range stmts {
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
	}
	const name = "factoryd/20261204192530_wake_cards.sql"
	migrate := func() {
		t.Helper()
		exec(`DELETE FROM schema_migrations WHERE name = '` + name + `'`)
		if err := schema.Migrate(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	if err := schema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO tasks (id, budget_eur, spent_eur, status, repository, kind, source, track, issue_number, created_at, finished_at) VALUES
		('t-live', 1, 0, 'running', 'sf/r', 'agent', 'webhook', 'direct', 31, '2026-11-01', NULL),
		('t-gone', 1, 0, 'done', 'sf/r', 'agent', 'webhook', 'direct', 31, '2026-12-02', '2026-12-03'),
		('t-old', 1, 0, 'done', 'sf/r', 'agent', 'webhook', 'direct', 32, '2026-11-01', '2026-11-02'),
		('t-newer', 1, 0, 'failed', 'sf/r', 'agent', 'webhook', 'direct', 32, '2026-12-01', '2026-12-02'),
		('t-k1', 1, 0, 'queued', 'sf/r', 'agent', 'webhook', 'direct', 33, '2026-11-01', NULL)`,
		`INSERT INTO chat_messages (id, repository, login, role, content, conversation, birth_kind) VALUES
		(1, 'sf/r', 'sebastian', 'user', 'The watched card #31 (t-live) moved: read the card and act on where it stands.', 1, 'wake_card'),
		(2, 'sf/r', 'sebastian', 'user', 'Timer: PR #1923 checks on new head 645b7af should be done: approve merge if green, else report.. Run the check it stood for.', 1, 'wake_timer'),
		(3, 'sf/r', 'sebastian', 'user', 'Timer: #31, #32 and t-k1, then #31 again.. Run the check it stood for.', 1, 'wake_timer'),
		(4, 'sf/r', 'sebastian', 'user', 'Wake: 2 cases wait for the factory agent: #31, t-k1.', 1, 'case_climbed'),
		(5, 'sf/r', 'sebastian', 'user', 'Wake: 1 ask waits for a human.', 1, 'wake_ask'),
		(6, 'sf/r', 'sebastian', 'user', 'The queue fell below its refill line for #31 and t-none.', 1, 'queue_refill'),
		(7, 'sf/r', 'sebastian', 'user', 'Timer: none.' || chr(10) || 'About #31 and t-k1.', 1, 'wake_timer'),
		(8, 'sf/r', 'sebastian', 'user', 'look at #31 and t-k1', 1, ''),
		(9, 'sf/r', 'sebastian', 'assistant', 'Timer: #31 and #12a and #912345678901234567890123456789.', 1, 'wake_timer')`)
	want := map[int64]string{
		1: `["t-live"]`,
		2: `[]`,
		3: `["t-live", "t-newer", "t-k1"]`,
		4: `["t-live", "t-k1"]`,
		5: `[]`,
		6: `["t-live"]`,
		7: `[]`,
		9: `["t-live"]`,
	}
	for range 2 {
		migrate()
		for id, cards := range want {
			var got sql.NullString
			if err := db.QueryRowContext(ctx, `SELECT cards::text FROM chat_messages WHERE id = $1`, id).Scan(&got); err != nil || !got.Valid || got.String != cards {
				t.Fatalf("row %d after the migration: cards %v (%v), want %s", id, got, err, cards)
			}
		}
		var got sql.NullString
		if err := db.QueryRowContext(ctx, `SELECT cards::text FROM chat_messages WHERE id = 8`).Scan(&got); err != nil || got.Valid {
			t.Fatalf("the row that is no wake's after the migration: cards %v (%v), want NULL", got, err)
		}
	}
}
