package schema

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
	"io/fs"
	"log"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Two binaries booting together (factoryd and the gateway after a roll)
// apply each migration once: one applies them all under the lock, the
// other finds them recorded.
func TestConcurrentMigratorsApplyEachFileOnce(t *testing.T) {
	dsn := schematest.DSN(t, "schema")
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	// an empty database: the rows other packages' tests leave behind would
	// meet a later migration's check on the re-run
	if _, err := db.ExecContext(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = Migrate(ctx, db)
		}()
	}
	wg.Wait()
	log.SetOutput(os.Stderr)
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("migrate = %v", errs)
	}
	var names []string
	for _, set := range sets {
		entries, _ := fs.ReadDir(files, "migrations/"+set)
		for _, e := range entries {
			names = append(names, set+"/"+e.Name())
		}
	}
	out := buf.String()
	for _, name := range names {
		if n := strings.Count(out, "migration "+name+" applied"); n != 1 {
			t.Fatalf("%s applied %d times, want once:\n%s", name, n, out)
		}
	}
	if n := strings.Count(out, "migrations up to date"); n != 1 {
		t.Fatalf("up to date logged %d times, want once (the second migrator):\n%s", n, out)
	}
	var recorded int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&recorded); err != nil || recorded != len(names) {
		t.Fatalf("recorded = %d, %v; want %d", recorded, err, len(names))
	}
}

// The spend repair: the final settlement of 2026-09-29 20:38:20Z added
// LiteLLM's figure onto 41 tasks settled before the ledger existed, whose
// spend already held it, so a settled task whose spend differs from its
// ledger sum gets that sum. Done and failed tasks from before finished_at
// was stamped get it from their last audit row or session, else from
// created_at, so the final settlement sees them. It runs on an empty
// database too: the ledger is the policy schema's.
func TestSpendRepairMigration(t *testing.T) {
	dsn := schematest.DSN(t, "spendrepair")
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate an empty database: %v", err)
	}
	for _, stmt := range []string{
		// the stage 4 rows ended before finished_at was stamped: they go
		// in beside the finished check of roadmap 271's migration, which
		// is restored once this migration stamped them
		`ALTER TABLE tasks DROP CONSTRAINT tasks_final_finished_at`,
		`INSERT INTO tasks (id, budget_eur, spent_eur, status, finished_at, settled_at, created_at, track) VALUES
			('doubled', 1, 0.02595072, 'done', '2026-09-26 20:53:41Z', '2026-09-29 20:38:20Z', '2026-09-28 16:56:56Z', 'direct'),
			('noise', 1, 0.031115548, 'done', '2026-09-27 22:55:14Z', '2026-09-30 00:55:40Z', '2026-09-28 16:56:56Z', 'direct'),
			('equal', 1, 0.5, 'failed', '2026-09-29 21:00:00Z', '2026-09-29 23:01:00Z', '2026-09-29 20:40:00Z', 'direct'),
			('stage4-audit', 1, 0.01017076, 'done', NULL, NULL, '2026-09-28 16:56:56Z', 'direct'),
			('stage4-session', 1, 0, 'failed', NULL, NULL, '2026-09-28 16:56:56Z', 'direct'),
			('stage4-none', 1, 0, 'failed', NULL, NULL, '2026-09-28 16:56:56Z', 'direct'),
			('running', 1, 0, 'running', NULL, NULL, '2026-09-30 09:00:00Z', 'direct')`,
		`INSERT INTO ledger (task_id, kind, ref, eur) VALUES
			('doubled', 'settlement', 'litellm-final', 0.01297536),
			('noise', 'model', 'small', 0.00277194799999999999), ('noise', 'settlement', 'litellm', 0.0283436),
			('equal', 'model', 'small', 0.5)`,
		`INSERT INTO audit (task_id, ts, decision, reason) VALUES
			('stage4-audit', '2026-09-26 20:22:23.816334Z', 'allowed', ''),
			('stage4-audit', '2026-09-26 20:22:01Z', 'allowed', ''),
			('running', '2026-09-30 09:01:00Z', 'allowed', '')`,
		`INSERT INTO sessions (id, task_id, created_at) VALUES
			('s1', 'stage4-audit', '2026-09-26 20:22:00.816171Z'),
			('s2', 'stage4-session', '2026-09-26 18:35:19.91198Z'), ('s3', 'stage4-session', '2026-09-26 18:35:29.219136Z')`,
		`DELETE FROM schema_migrations WHERE name = 'gateway/0009_task_spend_repair.sql'`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	// the finished check goes back on: this migration stamped every final
	// row, so none is left without its finish time
	if _, err := db.ExecContext(ctx, `ALTER TABLE tasks ADD CONSTRAINT tasks_final_finished_at
		CHECK (status NOT IN ('done', 'failed', 'closed') OR finished_at IS NOT NULL)`); err != nil {
		t.Fatalf("restore the finished check: %v", err)
	}
	want := map[string]string{
		"doubled":        "0.01297536 2026-09-26 20:53:41",
		"noise":          "0.031115548 2026-09-27 22:55:14",
		"equal":          "0.5 2026-09-29 21:00:00",
		"stage4-audit":   "0.01017076 2026-09-26 20:22:23.816334",
		"stage4-session": "0 2026-09-26 18:35:29.219136",
		"stage4-none":    "0 2026-09-28 16:56:56",
		"running":        "0 ",
	}
	rows, err := db.QueryContext(ctx, `SELECT id, spent_eur::text || ' ' || COALESCE((finished_at AT TIME ZONE 'UTC')::text, '') FROM tasks`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var id, row string
		if err := rows.Scan(&id, &row); err != nil {
			t.Fatal(err)
		}
		got[id] = row
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tasks (spent_eur finished_at) = %q, want %q", got, want)
	}
}

// The finished check (roadmap 271): a final row without its finish time
// first gets its gate_since, else its created_at, and the check refuses
// from then on any write that ends a task without the stamp — the SQL
// close that left #568's card in no column fails where it happens, and
// the write that carries its stamp goes through.
func TestFinalFinishedAtMigration(t *testing.T) {
	dsn := schematest.DSN(t, "finishedcheck")
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate an empty database: %v", err)
	}
	for _, stmt := range []string{
		`ALTER TABLE tasks DROP CONSTRAINT tasks_final_finished_at`,
		`INSERT INTO tasks (id, budget_eur, status, gate_since, created_at, track) VALUES
		 ('gated', 1, 'done', '2026-10-13 09:15:00Z', '2026-10-12 08:00:00Z', 'direct'),
		 ('filed', 1, 'failed', NULL, '2026-10-12 09:30:00Z', 'direct'),
		 ('live', 1, 'running', NULL, '2026-10-14 09:30:00Z', 'direct')`,
		`DELETE FROM schema_migrations WHERE name = 'factoryd/20261015180000_final_finished_at.sql'`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate over the unstamped finals: %v", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT id, COALESCE((finished_at AT TIME ZONE 'UTC')::text, '') FROM tasks`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var id, stamp string
		if err := rows.Scan(&id, &stamp); err != nil {
			t.Fatal(err)
		}
		got[id] = stamp
	}
	// gated takes its gate_since over the earlier filing, filed its
	// filing, and a task still live keeps none
	want := map[string]string{"gated": "2026-10-13 09:15:00", "filed": "2026-10-12 09:30:00", "live": ""}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("finish stamps = %q, want %q", got, want)
	}
	if _, err := db.ExecContext(ctx, `UPDATE tasks SET status = 'done' WHERE id = 'live'`); err == nil {
		t.Fatal("an UPDATE to done without finished_at was stored; the check is missing")
	}
	if _, err := db.ExecContext(ctx, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 'live'`); err != nil {
		t.Fatalf("an UPDATE to done with its stamp: %v", err)
	}
}

// The answer-once migration keeps the earliest of two rows naming the same
// task and answer comment and drops the later one, so its unique index
// builds on a table the old timing left a duplicate in. Another task's,
// another comment's, another kind's and a comment-less row all stay.
func TestEventsAnswerOnceMigration(t *testing.T) {
	dsn := schematest.DSN(t, "answeronce")
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate an empty database: %v", err)
	}
	for _, stmt := range []string{
		`DROP INDEX events_answer_comment_idx`,
		`INSERT INTO events (id, repository, task_id, kind, actor, via, detail) VALUES
		 (1, 'sf/r', 't-a', 'question_answered', 'alice', 'button', '{"comment": 7}'),
		 (2, 'sf/r', 't-a', 'question_answered', 'alice', 'webhook', '{"comment": 7}'),
		 (3, 'sf/r', 't-a', 'question_answered', 'alice', 'webhook', '{"comment": 8}'),
		 (4, 'sf/r', 't-b', 'question_answered', 'alice', 'webhook', '{"comment": 7}'),
		 (5, 'sf/r', 't-a', 'card_moved', 'alice', 'button', '{"comment": 7}'),
		 (6, 'sf/r', 't-a', 'question_answered', 'bob', 'webhook', NULL),
		 (7, 'sf/r', 't-a', 'question_answered', 'bob', 'webhook', NULL)`,
		`DELETE FROM schema_migrations WHERE name = 'factoryd/20261011004000_events_answer_once.sql'`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate over the duplicate: %v", err)
	}
	var ids []int64
	rows, err := db.QueryContext(ctx, `SELECT id FROM events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if want := []int64{1, 3, 4, 5, 6, 7}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("events left = %v, want %v", ids, want)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO events (repository, task_id, kind, actor, via, detail)
		VALUES ('sf/r', 't-a', 'question_answered', 'carol', 'webhook', '{"comment": 7}')`); err == nil {
		t.Fatal("a third row of comment 7 was stored; the unique index is missing")
	}
}

// The factory-close migration counts every factory_closed row recorded
// before it as confirmed, at its own creation time; a row of another kind
// stays unconfirmed.
func TestFactoryCloseConfirmedMigration(t *testing.T) {
	dsn := schematest.DSN(t, "closeconfirmed")
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate an empty database: %v", err)
	}
	for _, stmt := range []string{
		`ALTER TABLE intake_events DROP COLUMN confirmed_at`,
		`INSERT INTO tasks (id, status, objective, repository, kind, budget_eur, track) VALUES ('t-fc', 'running', 'o', 'sf/r', 'agent', 1, 'direct')`,
		`INSERT INTO intake_events (id, task_id, kind, author, body, comment_id, created_at) VALUES
		 (1, 't-fc', 'factory_closed', 'factoryd', 'c', 9, '2026-10-01T10:00:00Z'),
		 (2, 't-fc', 'issue_comment', 'sebastian', 'c', 11, '2026-10-01T11:00:00Z')`,
		`DELETE FROM schema_migrations WHERE name = 'factoryd/20261021090000_factory_close_confirmed.sql'`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate over the old rows: %v", err)
	}
	var closed, other sql.NullTime
	if err := db.QueryRowContext(ctx, `SELECT confirmed_at FROM intake_events WHERE id = 1`).Scan(&closed); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT confirmed_at FROM intake_events WHERE id = 2`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 10, 1, 10, 0, 0, 0, time.UTC); !closed.Valid || !closed.Time.Equal(want) {
		t.Fatalf("factory_closed confirmed_at = %v, want %v", closed, want)
	}
	if other.Valid {
		t.Fatalf("issue_comment confirmed_at = %v, want NULL", other)
	}
}

// The alert-unjudged migration judges the SigNoz alerts left open by a task
// that ended: a null-verdict alert row on a done, failed or closed task
// reads unjudged by factoryd. A task still waiting, a verdict a person gave
// and a row of another kind stay as they are.
func TestAlertUnjudgedOnEndMigration(t *testing.T) {
	dsn := schematest.DSN(t, "alertunjudged")
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate an empty database: %v", err)
	}
	for _, stmt := range []string{
		`INSERT INTO tasks (id, status, objective, repository, kind, budget_eur, finished_at, track) VALUES
		 ('t-failed', 'failed', 'o', 'sf/r', 'agent', 1, now(), 'direct'),
		 ('t-done', 'done', 'o', 'sf/r', 'agent', 1, now(), 'direct'),
		 ('t-closed', 'closed', 'o', 'sf/r', 'agent', 1, now(), 'direct')`,
		`INSERT INTO tasks (id, status, objective, repository, kind, budget_eur, track) VALUES ('t-wait', 'waiting-human', 'o', 'sf/r', 'agent', 1, 'direct')`,
		`INSERT INTO alerts (id, kind, source, task_id) VALUES
		 (1, 'alert', 's', 't-failed'), (2, 'alert', 's', 't-done'), (3, 'alert', 's', 't-closed'),
		 (4, 'alert', 's', 't-wait'), (6, 'escalation', 's', 't-failed')`,
		`INSERT INTO alerts (id, kind, source, task_id, verdict, resolved_by, resolved_at) VALUES (5, 'alert', 's', 't-failed', 'real', 'sebastian', '2026-10-01T10:00:00Z')`,
		`DELETE FROM schema_migrations WHERE name = 'factoryd/20261021090100_alert_unjudged_on_end.sql'`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate over the open alerts: %v", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT id, COALESCE(verdict, ''), COALESCE(resolved_by, ''), resolved_at IS NOT NULL FROM alerts ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id int
		var verdict, by string
		var resolved bool
		if err := rows.Scan(&id, &verdict, &by, &resolved); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%d %s %s %t", id, verdict, by, resolved))
	}
	want := []string{"1 unjudged factoryd true", "2 unjudged factoryd true", "3 unjudged factoryd true", "4   false", "5 real sebastian true", "6   false"}
	if !slices.Equal(got, want) {
		t.Fatalf("alerts = %q, want %q", got, want)
	}
}

// The import-pr migration gives each import row the pull request of its
// project's last project_filed event when that event names the row's
// remote. A row whose last filing named another remote, a row with no
// filing, one that records a pull request already and an export row keep
// theirs.
func TestImportPRMigration(t *testing.T) {
	dsn := schematest.DSN(t, "importpr")
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate an empty database: %v", err)
	}
	for _, stmt := range []string{
		`INSERT INTO project_mirrors (project, direction, remote, username, token, state, pr) VALUES
		 ('filed', 'import', 'acme/app', '', 'ghp_x', 'pending', 0),
		 ('refiled', 'import', 'acme/new', '', '', 'pending', 0),
		 ('moved', 'import', 'acme/old', '', '', 'pending', 0),
		 ('unfiled', 'import', 'acme/none', '', '', 'pending', 0),
		 ('linked', 'import', 'acme/linked', '', '', 'pending', 7),
		 ('filed', 'export', 'acme/app', 'u', 'ghp-e', 'created', 0)`,
		`INSERT INTO events (repository, kind, actor, via, detail) VALUES
		 ('filed/filed', 'project_filed', 'alice', 'button', '{"name": "filed", "pr": 35, "source": "acme/app"}'),
		 ('filed/filed', 'project_merged', 'alice', 'button', '{"name": "filed", "pr": 36}'),
		 ('refiled/refiled', 'project_filed', 'alice', 'button', '{"name": "refiled", "pr": 40, "source": "acme/old"}'),
		 ('refiled/refiled', 'project_filed', 'alice', 'button', '{"name": "refiled", "pr": 41, "source": "acme/new"}'),
		 ('moved/moved', 'project_filed', 'alice', 'button', '{"name": "moved", "pr": 50, "source": "acme/old"}'),
		 ('moved/moved', 'project_filed', 'alice', 'button', '{"name": "moved", "pr": 51, "source": "acme/new"}'),
		 ('linked/linked', 'project_filed', 'alice', 'button', '{"name": "linked", "pr": 60, "source": "acme/linked"}')`,
		`DELETE FROM schema_migrations WHERE name = 'factoryd/20261015091000_import_pr.sql'`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate over the unlinked rows: %v", err)
	}
	rows, err := db.QueryContext(ctx, `SELECT project || ' ' || direction, pr FROM project_mirrors`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]int64{}
	for rows.Next() {
		var row string
		var pr int64
		if err := rows.Scan(&row, &pr); err != nil {
			t.Fatal(err)
		}
		got[row] = pr
	}
	want := map[string]int64{"filed import": 35, "refiled import": 41, "moved import": 0, "unfiled import": 0, "linked import": 7, "filed export": 0}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pull requests %v, want %v", got, want)
	}
}

// The ask-case-ids migration names each live case on its newest earlier ask
// row that named none, as main wrote them; a case's own later ask, an ask
// that already names a case and an ended case's ask stay as they are.
func TestAskCaseIDsMigration(t *testing.T) {
	dsn := schematest.DSN(t, "askcaseids")
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate an empty database: %v", err)
	}
	for _, stmt := range []string{
		`INSERT INTO tasks (id, kind, status, objective, repository, budget_eur) VALUES ('t-a', 'human', 'waiting-human', 'x', 'sf/r', 1), ('t-b', 'human', 'waiting-human', 'x', 'sf/r', 1)`,
		`INSERT INTO cases (id, task_id, repository, kind, state_key, status, problem, opened_at) VALUES
		 (1, 't-a', 'sf/r', 'agent_escalate', 'k1', 'at_human', 'Which?', '2026-11-01 10:00:00+00'),
		 (2, 't-b', 'sf/r', 'other', 'k2', 'resolved', 'Old?', '2026-11-01 10:00:00+00')`,
		`INSERT INTO events (id, at, repository, task_id, kind, actor, via, detail) VALUES
		 (1, '2026-11-01 09:00:00+00', 'sf/r', 't-a', 'question_asked', 'factoryd', 'factoryd', '{"info": "older"}'),
		 (2, '2026-11-01 09:59:00+00', 'sf/r', 't-a', 'question_asked', 'factoryd', 'factoryd', '{"info": "newest before"}'),
		 (3, '2026-11-01 11:00:00+00', 'sf/r', 't-a', 'question_asked', 'factoryd', 'factoryd', '{"info": "after"}'),
		 (4, '2026-11-01 09:30:00+00', 'sf/r', 't-b', 'question_asked', 'factoryd', 'factoryd', '{"info": "ended"}'),
		 (5, '2026-11-01 09:40:00+00', 'sf/r', 't-a', 'question_asked', 'factoryd', 'factoryd', '{"info": "named", "case_id": 9}')`,
		`DELETE FROM schema_migrations WHERE name = 'factoryd/20261118120000_ask_case_ids.sql'`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate over the unnamed asks: %v", err)
	}
	got := map[int64]string{}
	rows, err := db.QueryContext(ctx, `SELECT id, COALESCE(detail->>'case_id', '') FROM events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var named string
		if err := rows.Scan(&id, &named); err != nil {
			t.Fatal(err)
		}
		got[id] = named
	}
	// the newest unnamed ask before the live case opened is named; the earlier, the later, the ended case's and the already named stay
	if want := map[int64]string{1: "", 2: "1", 3: "", 4: "", 5: "9"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("case ids on the asks = %v, want %v", got, want)
	}
}

// Two live cases that share one unnamed ask: the ask goes to the case that
// opened first at or after it, whichever id each has, and the later case,
// which has no ask of its own, takes none.
func TestAskCaseIDsMigrationGivesOneAskToOneCase(t *testing.T) {
	dsn := schematest.DSN(t, "askcaseonce")
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate an empty database: %v", err)
	}
	for _, stmt := range []string{
		`INSERT INTO tasks (id, kind, status, objective, repository, budget_eur) VALUES ('t-a', 'human', 'waiting-human', 'x', 'sf/r', 1)`,
		// the earlier-opened case has the higher id
		`INSERT INTO cases (id, task_id, repository, kind, state_key, status, problem, opened_at) VALUES
		 (3, 't-a', 'sf/r', 'monitor_flag', 'late', 'at_human', 'Flag', '2026-11-01 10:05:00+00'),
		 (4, 't-a', 'sf/r', 'other', 'early', 'at_human', 'Which?', '2026-11-01 10:00:00+00')`,
		`INSERT INTO events (id, at, repository, task_id, kind, actor, via, detail) VALUES
		 (1, '2026-11-01 10:00:00+00', 'sf/r', 't-a', 'question_asked', 'factoryd', 'factoryd', '{"info": "shared"}')`,
		`DELETE FROM schema_migrations WHERE name = 'factoryd/20261118120000_ask_case_ids.sql'`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate over the shared ask: %v", err)
	}
	var named string
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(detail->>'case_id', '') FROM events WHERE id = 1`).Scan(&named); err != nil {
		t.Fatal(err)
	}
	if named != "4" {
		t.Fatalf("the shared ask names case %q, want 4, the case that opened first", named)
	}
}

// The card-hold migration applies on an empty database, as a re-seed runs
// it, and again over its own columns: the hold's columns stand, a hold
// whose release card is no card is refused, and a task row without a hold
// reads none.
func TestCardHoldMigration(t *testing.T) {
	db, err := sql.Open("pgx", schematest.DSN(t, "cardhold"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate an empty database: %v", err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE name = 'factoryd/20261121090000_card_hold.sql'`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate over the hold's own columns: %v", err)
	}
	for _, stmt := range []string{
		`INSERT INTO tasks (id, budget_eur, status, track) VALUES ('t-r', 1, 'running', 'direct')`,
		`INSERT INTO tasks (id, budget_eur, status, track, hold_at, hold_by, hold_reason, hold_release)
		 VALUES ('t-q', 1, 'queued', 'direct', now(), 'sebastian', 'after #2062', 't-r')`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, err := db.ExecContext(ctx, `UPDATE tasks SET hold_release = 't-none' WHERE id = 't-q'`); err == nil {
		t.Fatal("a hold whose release card is no card was stored")
	}
	var by, reason, release string
	var held bool
	if err := db.QueryRowContext(ctx, `SELECT hold_at IS NOT NULL, hold_by, hold_reason, COALESCE(hold_release, '') FROM tasks WHERE id = 't-r'`).
		Scan(&held, &by, &reason, &release); err != nil {
		t.Fatal(err)
	}
	if held || by != "" || reason != "" || release != "" {
		t.Fatalf("a row without a hold reads held %t by %q reason %q release %q", held, by, reason, release)
	}
}

// The successor revision migration gives each plan card's successor filed
// before successors carried a revision the one its chain's plan card ran
// against: t-a ran at revision 2, so its successor and that successor's
// successor read 2. t-b never started, so its successor stays 0; a
// successor that holds a revision keeps it, and one without a key stays 0.
// A second run changes nothing.
func TestSuccessorPlanRevisionMigration(t *testing.T) {
	db, err := sql.Open("pgx", schematest.DSN(t, "successorrevision"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate an empty database: %v", err)
	}
	succ := func(id string) string {
		sum := sha256.Sum256([]byte("successor " + id))
		return "t-" + hex.EncodeToString(sum[:6])
	}
	a1, a2, b1, c1, d1 := succ("t-a"), succ(succ("t-a")), succ("t-b"), succ("t-c"), succ("t-d")
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, status, track, source) VALUES ('t-plan', 1, 'running', 'plan', 'webhook')`); err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct {
		id, status, source string
		key                any
		revision           int
	}{
		{"t-a", "failed", "plan", "api", 2}, {a1, "failed", "successor", "api", 0}, {a2, "running", "successor", "api", 0},
		{"t-b", "failed", "plan", "ui", 0}, {b1, "running", "successor", "ui", 0},
		{"t-c", "failed", "plan", "cli", 1}, {c1, "running", "successor", "cli", 4},
		{"t-d", "failed", "plan", "ops", 3}, {d1, "running", "successor", nil, 0},
	} {
		if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, status, track, source, parent_task, plan_key, plan_revision, finished_at)
			VALUES ($1, 1, $2, 'direct', $3, 't-plan', $4, $5, CASE WHEN $2 = 'failed' THEN now() END)`, r.id, r.status, r.source, r.key, r.revision); err != nil {
			t.Fatalf("insert %s: %v", r.id, err)
		}
	}
	want := map[string]int{"t-plan": 0, "t-a": 2, a1: 2, a2: 2, "t-b": 0, b1: 0, "t-c": 1, c1: 4, "t-d": 3, d1: 0}
	for _, run := range []string{"first", "second"} {
		if _, err := db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE name = 'factoryd/20261122090000_successor_plan_revision.sql'`); err != nil {
			t.Fatal(err)
		}
		if err := Migrate(ctx, db); err != nil {
			t.Fatalf("the %s run: %v", run, err)
		}
		rows, err := db.QueryContext(ctx, `SELECT id, plan_revision FROM tasks`)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int{}
		for rows.Next() {
			var id string
			var n int
			if err := rows.Scan(&id, &n); err != nil {
				t.Fatal(err)
			}
			got[id] = n
		}
		rows.Close()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("after the %s run the revisions are %v, want %v", run, got, want)
		}
	}
}

// The ask-binding-life migration only lets expires_at be NULL, and the
// next one adds the ask rows' index. Both leave every row as it was, so the
// image of the last rolled release reads and writes its rows on it. The
// schema takes a NULL expiry of any kind: the Go code refuses a proposal
// without one (PutProposal).
func TestAskBindingLifeMigration(t *testing.T) {
	dsn := schematest.DSN(t, "askbindinglife")
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate an empty database: %v", err)
	}
	for _, stmt := range []string{
		`DROP INDEX chat_messages_ask_idx`,
		`ALTER TABLE chat_proposals ALTER COLUMN expires_at SET NOT NULL`,
		`INSERT INTO chat_proposals (token, kind, repository, login, tool, args, expires_at, used_at) VALUES
		 ('a-live', 'ask', 'sf/r', 'anna', 'close', '{}', '2026-12-03 10:30:00+00', NULL),
		 ('a-gone', 'ask', 'sf/r', 'anna', 'close', '{}', '2026-12-03 09:30:00+00', NULL),
		 ('p-1', 'proposal', 'sf/r', 'anna', 'close', '{}', '2026-12-03 10:30:00+00', NULL)`,
		`INSERT INTO chat_messages (id, repository, login, role, content, conversation, kind, proposal) VALUES
		 (1, 'sf/r', 'anna', 'assistant', 'Close #5?', 1, 'ask', 'a-live'),
		 (2, 'sf/r', 'anna', 'assistant', 'Close #6?', 1, 'ask', 'a-gone')`,
		`DELETE FROM schema_migrations WHERE name IN ('factoryd/20261203100000_ask_binding_life.sql', 'factoryd/20261203100100_chat_ask_index.sql')`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("migrate over the dated bindings: %v", err)
	}
	expiries := map[string]string{}
	rows, err := db.QueryContext(ctx, `SELECT token, to_char(expires_at AT TIME ZONE 'UTC', 'HH24:MI') FROM chat_proposals`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var token, at string
		if err := rows.Scan(&token, &at); err != nil {
			t.Fatal(err)
		}
		expiries[token] = at
	}
	if want := map[string]string{"a-live": "10:30", "a-gone": "09:30", "p-1": "10:30"}; !reflect.DeepEqual(expiries, want) {
		t.Fatalf("the rows' expiries = %v, want %v", expiries, want)
	}
	named := map[int64]string{}
	msgs, err := db.QueryContext(ctx, `SELECT id, proposal FROM chat_messages`)
	if err != nil {
		t.Fatal(err)
	}
	defer msgs.Close()
	for msgs.Next() {
		var id int64
		var token string
		if err := msgs.Scan(&id, &token); err != nil {
			t.Fatal(err)
		}
		named[id] = token
	}
	if want := map[int64]string{1: "a-live", 2: "a-gone"}; !reflect.DeepEqual(named, want) {
		t.Fatalf("the ask rows' bindings = %v, want %v", named, want)
	}
	for _, stmt := range []string{
		`INSERT INTO chat_proposals (token, kind, repository, login, tool, args) VALUES ('a-new', 'ask', 'sf/r', 'anna', 'close', '{}')`,
		`INSERT INTO chat_proposals (token, kind, repository, login, tool, args, expires_at) VALUES ('a-old', 'ask', 'sf/r', 'anna', 'close', '{}', now())`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	var index string
	if err := db.QueryRowContext(ctx, `SELECT indexdef FROM pg_indexes WHERE indexname = 'chat_messages_ask_idx'`).Scan(&index); err != nil {
		t.Fatal(err)
	}
	if want := "CREATE INDEX chat_messages_ask_idx ON public.chat_messages USING btree (repository, login, id) WHERE (kind = 'ask'::text)"; index != want {
		t.Fatalf("the ask index = %q, want %q", index, want)
	}
}
