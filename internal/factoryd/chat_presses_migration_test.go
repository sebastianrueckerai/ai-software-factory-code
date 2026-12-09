package factoryd

import (
	"context"
	"database/sql"
	"maps"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL). The chat_presses
// migration marks each older human row whose words are a choice of an earlier row
// of its thread as the press of the newest such row; other words, a wake's row and
// another thread's rows stay typed.
func TestChatPressesMigration(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("pgx", schematest.DSN(t, "factoryd_chat_presses"))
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
	if err := schema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO chat_messages (id, repository, login, role, content, conversation, kind, choices, birth_kind) VALUES
		(1, 'sf/r', 'anna', 'assistant', 'Night or hour?', 1, 'ask', '["Yes", "No"]', ''),
		(2, 'sf/r', 'anna', 'assistant', '#1 failed.', 1, 'poke', '["Try again", "Not now"]', 'task_ended'),
		(3, 'sf/r', 'anna', 'user', 'Yes', 1, '', NULL, ''),
		(4, 'sf/r', 'anna', 'user', 'Not now', 1, '', NULL, ''),
		(5, 'sf/r', 'anna', 'user', 'Yes, but later', 1, '', NULL, ''),
		(6, 'sf/r', 'anna', 'assistant', 'Keep it?', 1, 'ask', '["Yes"]', ''),
		(7, 'sf/r', 'anna', 'user', 'Yes', 1, '', NULL, ''),
		(8, 'sf/r', 'anna', 'user', 'Yes', 2, '', NULL, ''),
		(9, 'sf/r', 'anna', 'user', 'Yes', 1, '', NULL, 'wake_ask')`)
	want := map[int64]int64{3: 1, 4: 2, 5: 0, 7: 6, 8: 0, 9: 0}
	const name = "factoryd/20261209220000_chat_presses.sql"
	for range 2 {
		exec(`UPDATE chat_messages SET presses = 0`, `DELETE FROM schema_migrations WHERE name = '`+name+`'`)
		if err := schema.Migrate(ctx, db); err != nil {
			t.Fatal(err)
		}
		got := map[int64]int64{}
		rows, err := db.QueryContext(ctx, `SELECT id, presses FROM chat_messages WHERE role = 'user'`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id, presses int64
			if err := rows.Scan(&id, &presses); err != nil {
				t.Fatal(err)
			}
			got[id] = presses
		}
		rows.Close()
		if !maps.Equal(got, want) {
			t.Fatalf("the presses after the migration = %v, want %v", got, want)
		}
	}
}
