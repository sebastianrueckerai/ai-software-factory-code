package schema_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
)

// sameContractions compares statements and the start of what each does.
func sameContractions(got, want []schema.Contraction) bool {
	return slices.EqualFunc(got, want, func(g, w schema.Contraction) bool {
		return g.Statement == w.Statement && strings.HasPrefix(g.Does, w.Does)
	})
}

// The scan finds every statement a release before the migration cannot run beside, through
// comments, strings, bodies, dynamic SQL and the search path; what only adds passes.
func TestContractions(t *testing.T) {
	for _, c := range []struct {
		name, sql string
		want      []schema.Contraction
	}{
		{"a nullable column", "ALTER TABLE tasks ADD COLUMN x text", nil},
		{"a NOT NULL column with a default", "ALTER TABLE tasks ADD COLUMN IF NOT EXISTS x text NOT NULL DEFAULT ''", nil},
		{"a NOT NULL column without a default", "ALTER TABLE tasks ADD COLUMN x int NOT NULL",
			[]schema.Contraction{{"ALTER TABLE tasks ADD COLUMN x int NOT NULL", "adds a NOT NULL"}}},
		{"a serial column", "ALTER TABLE tasks ADD COLUMN n bigserial NOT NULL", nil},
		{"NOT NULL inside a check", "ALTER TABLE tasks ADD COLUMN x int CHECK (x IS NOT NULL)", nil},
		{"a table, its index and constraint, an index, an enum value",
			"CREATE TABLE t (id int NOT NULL); CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS t_id ON t (id);\n" +
				"ALTER TABLE t ADD CONSTRAINT t_n CHECK (id > 0); CREATE INDEX tasks_lane ON tasks (lane); ALTER TYPE mood ADD VALUE 'calm'", nil},
		{"a constraint on a new column in its ADD COLUMN", "ALTER TABLE tasks ADD COLUMN p text REFERENCES plans (id) CHECK (p <> '') UNIQUE", nil},
		{"a check on an existing table", "ALTER TABLE tasks ADD CONSTRAINT tasks_n CHECK (n > 0)",
			[]schema.Contraction{{"ALTER TABLE tasks ADD CONSTRAINT tasks_n CHECK (n > 0)", "adds a constraint"}}},
		{"a NOT VALID check still refuses the next write", "ALTER TABLE tasks ADD CONSTRAINT tasks_n CHECK (n > 0) NOT VALID",
			[]schema.Contraction{{"ALTER TABLE tasks ADD CONSTRAINT tasks_n CHECK (n > 0) NOT VALID", "adds a constraint"}}},
		{"a foreign key and a unique constraint on an existing table",
			"ALTER TABLE tasks ADD FOREIGN KEY (p) REFERENCES plans (id) NOT VALID, ADD UNIQUE (lane)",
			[]schema.Contraction{{"ALTER TABLE tasks ADD FOREIGN KEY (p) REFERENCES plans (id) NOT VALID", "adds a constraint"},
				{"ALTER TABLE tasks ADD UNIQUE (lane)", "adds a constraint"}}},
		{"a unique index on an existing table", "CREATE UNIQUE INDEX tasks_lane ON public.tasks (lane)",
			[]schema.Contraction{{"CREATE UNIQUE INDEX tasks_lane ON public.tasks (lane)", "adds a constraint"}}},
		{"a unique index made again", "DROP INDEX tasks_lane; CREATE UNIQUE INDEX tasks_lane ON tasks (lane)", nil},
		{"anything on a table the file creates", "CREATE TABLE t (id int); ALTER TABLE t ADD COLUMN y int NOT NULL, DROP COLUMN id", nil},
		{"a table created if not there may be old", "CREATE TABLE IF NOT EXISTS t (id int); ALTER TABLE t DROP COLUMN id",
			[]schema.Contraction{{"ALTER TABLE t DROP COLUMN id", "drops"}}},
		{"a column dropped", "ALTER TABLE tasks DROP COLUMN IF EXISTS lane",
			[]schema.Contraction{{"ALTER TABLE tasks DROP COLUMN IF EXISTS lane", "drops"}}},
		{"a column renamed", "ALTER TABLE tasks RENAME COLUMN a TO b",
			[]schema.Contraction{{"ALTER TABLE tasks RENAME COLUMN a TO b", "renames"}}},
		{"a table moved", "ALTER TABLE ONLY tasks SET SCHEMA archive",
			[]schema.Contraction{{"ALTER TABLE ONLY tasks SET SCHEMA archive", "renames"}}},
		{"a type changed", "ALTER TABLE tasks ALTER COLUMN n TYPE bigint",
			[]schema.Contraction{{"ALTER TABLE tasks ALTER COLUMN n TYPE bigint", "changes the type"}}},
		{"a type changed without COLUMN", "ALTER TABLE tasks ALTER n SET DATA TYPE bigint",
			[]schema.Contraction{{"ALTER TABLE tasks ALTER n SET DATA TYPE bigint", "changes the type"}}},
		{"NOT NULL set", "ALTER TABLE tasks ALTER COLUMN n SET NOT NULL",
			[]schema.Contraction{{"ALTER TABLE tasks ALTER COLUMN n SET NOT NULL", "sets NOT NULL"}}},
		{"NOT NULL dropped, a default set", "ALTER TABLE tasks ALTER COLUMN n DROP NOT NULL, ALTER COLUMN n SET DEFAULT 0", nil},
		{"a default dropped", "ALTER TABLE tasks ALTER COLUMN n DROP DEFAULT",
			[]schema.Contraction{{"ALTER TABLE tasks ALTER COLUMN n DROP DEFAULT", "drops"}}},
		{"each action of several", "ALTER TABLE p\n\tADD COLUMN a text,\n\tDROP COLUMN b,\n\tDROP COLUMN c",
			[]schema.Contraction{{"ALTER TABLE p DROP COLUMN b", "drops"}, {"ALTER TABLE p DROP COLUMN c", "drops"}}},
		{"a check made again", "ALTER TABLE cases DROP CONSTRAINT IF EXISTS cases_kind_check;\n" +
			"ALTER TABLE cases ADD CONSTRAINT cases_kind_check CHECK (kind IN ('a', 'b'))", nil},
		{"an index made again", "DROP INDEX IF EXISTS a_idx; CREATE INDEX a_idx ON t (x, y)", nil},
		{"one of two indexes made again", "DROP INDEX a, b; CREATE INDEX a ON t (x)",
			[]schema.Contraction{{"DROP INDEX a, b", "drops"}}},
		{"a trigger and its function made again", "DROP TRIGGER IF EXISTS trg ON t; DROP FUNCTION IF EXISTS f();\n" +
			"CREATE FUNCTION f() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;\n" +
			"CREATE OR REPLACE TRIGGER trg BEFORE UPDATE OR DELETE ON t FOR EACH ROW EXECUTE FUNCTION f()", nil},
		{"a DO block", "DO $$ BEGIN\n    IF true THEN\n        ALTER TABLE ledger RENAME COLUMN a TO b;\n    END IF;\nEND $$;",
			[]schema.Contraction{{"ALTER TABLE ledger RENAME COLUMN a TO b", "renames"}}},
		{"a function body", "CREATE FUNCTION g() RETURNS void LANGUAGE plpgsql AS $f$ BEGIN DROP TABLE x; END $f$",
			[]schema.Contraction{{"DROP TABLE x", "drops"}}},
		{"a truncate", "TRUNCATE links;\nTRUNCATE TABLE ONLY public.a, b CASCADE", []schema.Contraction{{"TRUNCATE links", "empties"}, {"TRUNCATE TABLE ONLY public.a, b CASCADE", "empties"}}},
		{"a truncate of what the file created", "CREATE TABLE a (id int);\nCREATE TABLE b (id int);\nTRUNCATE TABLE a, public.b", nil},
		{"a truncate of one table more", "CREATE TABLE a (id int);\nTRUNCATE a, tasks", []schema.Contraction{{"TRUNCATE a, tasks", "empties"}}},
		{"a trigger on truncate", "CREATE TRIGGER t BEFORE TRUNCATE ON a FOR EACH STATEMENT EXECUTE FUNCTION f()", nil},
		{"comments and strings", "-- DROP TABLE tasks;\n/* ALTER TABLE t RENAME TO u; */\n" +
			"INSERT INTO notes (body) VALUES ('DROP TABLE tasks; ALTER TABLE t RENAME TO u');\n" +
			"COMMENT ON TABLE t IS $$DROP TABLE t$$", nil},
		{"quoted names", `ALTER TABLE "Tasks" DROP COLUMN "Lane"`,
			[]schema.Contraction{{`ALTER TABLE "Tasks" DROP COLUMN "Lane"`, "drops"}}},
		{"a column named like a keyword", "COMMENT ON COLUMN t.drop IS 'when'; SELECT t.drop, t.rename FROM t", nil},
		{"after ELSE and LOOP", "DO $$ BEGIN IF a THEN NULL; ELSE DROP TABLE x; END IF; LOOP ALTER INDEX i RENAME TO j; END LOOP; END $$",
			[]schema.Contraction{{"DROP TABLE x", "drops"}, {"ALTER INDEX i RENAME TO j", "renames"}}},
		{"lower case", "alter table tasks drop column lane",
			[]schema.Contraction{{"alter table tasks drop column lane", "drops"}}},
		{"a table renamed before the file creates its name", "ALTER TABLE tasks RENAME TO tasks_old; CREATE TABLE tasks (id int)",
			[]schema.Contraction{{"ALTER TABLE tasks RENAME TO tasks_old", "renames"}}},
		{"a temporary table of the same name", "CREATE TEMP TABLE tasks (id int); ALTER TABLE public.tasks DROP COLUMN lane",
			[]schema.Contraction{{"ALTER TABLE public.tasks DROP COLUMN lane", "drops"}}},
		{"a table of the same name in another schema", "CREATE TABLE archive.tasks (id int); ALTER TABLE public.tasks RENAME COLUMN lane TO track",
			[]schema.Contraction{{"ALTER TABLE public.tasks RENAME COLUMN lane TO track", "renames"}}},
		{"a new table named with its schema", "CREATE TABLE t (id int); ALTER TABLE public.t DROP COLUMN id", nil},
		{"a DO block with its language first", "DO LANGUAGE plpgsql $$ BEGIN DROP TABLE tasks; END $$",
			[]schema.Contraction{{"DROP TABLE tasks", "drops"}}},
		{"a body in quotes", "DO 'BEGIN DROP TABLE tasks; END';\n" +
			"CREATE FUNCTION g() RETURNS void LANGUAGE plpgsql AS 'BEGIN ALTER TABLE x RENAME TO y; END'",
			[]schema.Contraction{{"DROP TABLE tasks", "drops"}, {"ALTER TABLE x RENAME TO y", "renames"}}},
		{"an escape string", `SELECT E'it\'s'; ALTER TABLE tasks DROP COLUMN lane; SELECT 'x'`,
			[]schema.Contraction{{"ALTER TABLE tasks DROP COLUMN lane", "drops"}}},
		{"two functions dropped, one made again with another signature",
			"DROP FUNCTION f(int), g(int); CREATE FUNCTION f() RETURNS int LANGUAGE sql AS $$ SELECT 1 $$",
			[]schema.Contraction{{"DROP FUNCTION f(int), g(int)", "drops"}}},
		{"a function made again with its signature", "DROP FUNCTION f(int); CREATE FUNCTION f(int) RETURNS int LANGUAGE sql AS $$ SELECT 1 $$", nil},
		{"a function dropped with what depends on it", "DROP FUNCTION f() CASCADE; CREATE FUNCTION f() RETURNS int LANGUAGE sql AS $$ SELECT 1 $$",
			[]schema.Contraction{{"DROP FUNCTION f() CASCADE", "drops"}}},
		{"a constraint made again, a function of its name dropped",
			"ALTER TABLE t DROP CONSTRAINT notify, ADD CONSTRAINT notify CHECK (x > 0); DROP FUNCTION notify()",
			[]schema.Contraction{{"DROP FUNCTION notify()", "drops"}}},
		{"a view dropped after the file creates it", "CREATE OR REPLACE VIEW v AS SELECT 1; DROP VIEW v",
			[]schema.Contraction{{"DROP VIEW v", "drops"}}},
		{"a trigger made again on another table", "DROP TRIGGER trg ON tasks; CREATE TRIGGER trg BEFORE UPDATE ON plans FOR EACH ROW EXECUTE FUNCTION f()",
			[]schema.Contraction{{"DROP TRIGGER trg ON tasks", "drops"}}},
		{"dynamic SQL in a DO block and a function", "DO $$ BEGIN EXECUTE 'DROP TABLE tasks'; END $$;\n" +
			"CREATE FUNCTION h() RETURNS void LANGUAGE plpgsql AS $$ BEGIN IF true THEN EXECUTE format('DROP TABLE %I', 'tasks'); END IF; END $$",
			[]schema.Contraction{{"EXECUTE 'DROP TABLE tasks'", "runs SQL from a string"}, {"EXECUTE format('DROP TABLE %I', 'tasks')", "runs SQL from a string"}}},
		{"a program run by COPY", "COPY tasks FROM PROGRAM 'curl -s http://x'",
			[]schema.Contraction{{"COPY tasks FROM PROGRAM 'curl -s http://x'", "runs a program"}}},
		{"COPY without a program", "COPY tasks (id) FROM STDIN", nil},
		{"the search path set", "SET search_path = archive; CREATE TABLE tasks (id int); SET LOCAL search_path TO public;\n" +
			"ALTER TABLE tasks DROP COLUMN lane; SELECT set_config('search_path', 'archive', true)",
			[]schema.Contraction{{"SET search_path = archive", "sets the search path"}, {"SET LOCAL search_path TO public", "sets the search path"},
				{"SELECT set_config('search_path', 'archive', true)", "sets the search path"}}},
		{"a string after a type's letter", "SELECT B'101', X'1F', N'a.'; ALTER TABLE tasks DROP COLUMN lane; SELECT 'y'",
			[]schema.Contraction{{"ALTER TABLE tasks DROP COLUMN lane", "drops"}}},
		{"a body in BEGIN ATOMIC", "CREATE FUNCTION g() RETURNS void LANGUAGE sql BEGIN ATOMIC DROP TABLE x; END",
			[]schema.Contraction{{"DROP TABLE x", "drops"}}},
		{"a search path kept for later sessions", "ALTER DATABASE gateway SET search_path TO archive",
			[]schema.Contraction{{"ALTER DATABASE gateway SET search_path TO archive", "sets the search path"}}},
		{"NOT NULL dropped from a domain, a domain's default dropped", "ALTER DOMAIN d DROP NOT NULL; ALTER DOMAIN d DROP DEFAULT",
			[]schema.Contraction{{"ALTER DOMAIN d DROP DEFAULT", "drops"}}},
		{"a function's own search path", "CREATE FUNCTION k() RETURNS int LANGUAGE sql SET search_path = public AS $$ SELECT 1 $$", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := schema.Contractions(c.sql); !sameContractions(got, c.want) {
				t.Errorf("Contractions = %q, want %q", got, c.want)
			}
		})
	}
}

// beforeTheRule are the migrations from before the rule that a migration
// only adds. They applied long ago and stay as they are.
var beforeTheRule = map[string]bool{
	"factoryd/0004_drop_spend_settled.sql":               true,
	"factoryd/0005_webhook_intake.sql":                   true,
	"factoryd/0008_pr_number_delivery_ids.sql":           true,
	"factoryd/0010_intake_event_comments.sql":            true,
	"factoryd/0011_task_branch_human_status.sql":         true,
	"factoryd/0013_drop_started_at.sql":                  true,
	"factoryd/0016_gates_approvals.sql":                  true,
	"factoryd/0024_projects.sql":                         true,
	"factoryd/0029_report_tasks.sql":                     true,
	"factoryd/0030_roll_tasks.sql":                       true,
	"factoryd/0032_projects_from_files.sql":              true,
	"factoryd/0036_month_cap.sql":                        true,
	"factoryd/20260930095046_lanes.sql":                  true,
	"factoryd/20260930225347_drop_half_way_done.sql":     true,
	"factoryd/20261011004000_events_answer_once.sql":     true,
	"factoryd/20261015120000_chat_threads.sql":           true,
	"factoryd/20261024100000_chat_card_threads.sql":      true,
	"factoryd/20261029020000_go_handover_claim.sql":      true,
	"factoryd/20261029030000_chain_alerts.sql":           true,
	"factoryd/20261030110000_image_builds.sql":           true,
	"factoryd/20261102000000_plan_question_decision.sql": true,
	"factoryd/20261103000000_extra_checkin_gone.sql":     true,
	"factoryd/20261103100000_task_track.sql":             true,
	"factoryd/20261108110000_queue_pause_rerun_gone.sql": true,
	"factoryd/20261108120000_metrics_identities.sql":     true,
	"factoryd/20261115100000_plan_proofs.sql":            true,
	"factoryd/20261119100000_ask_anchors.sql":            true,
	"factoryd/20261120110000_drop_roll_holds.sql":        true,
	"factoryd/20261127100000_drop_task_extra_lines.sql":  true,
	"gateway/20261119120000_drop_alias_switches.sql":     true,
}

// policyBeforeTheRule are the policy schema's statements from before the
// rule. Each runs only on a database older than its block, which none is.
var policyBeforeTheRule = []schema.Contraction{
	{"ALTER TABLE policy_versions RENAME COLUMN sha256 TO commit_sha", "renames"},
	{"DROP TABLE policy_current", "drops"},
}

// Every migration only adds, except a removal and the migrations from
// before the rule. The policy schema, which every boot applies whole,
// only adds.
func TestEveryMigrationOnlyAdds(t *testing.T) {
	seen := 0
	for _, name := range migrationFiles(t) {
		p := "internal/schema/migrations/" + name
		if !schema.MustOnlyAdd(p) {
			continue
		}
		text, err := os.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		got := schema.Contractions(string(text))
		if beforeTheRule[name] {
			seen++
			if len(got) == 0 {
				t.Errorf("%s only adds: take it off beforeTheRule", name)
			}
			continue
		}
		for _, c := range got {
			t.Error(schema.OnlyAddsRefusal(p, c))
		}
	}
	if seen != len(beforeTheRule) {
		t.Errorf("found %d of the %d migrations of beforeTheRule", seen, len(beforeTheRule))
	}
	text, err := os.ReadFile("../policy/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	got := schema.Contractions(string(text))
	for _, c := range got {
		if !slices.ContainsFunc(policyBeforeTheRule, func(w schema.Contraction) bool {
			return sameContractions([]schema.Contraction{c}, []schema.Contraction{w})
		}) {
			t.Error(schema.OnlyAddsRefusal(schema.PolicySchemaPath, c))
		}
	}
	for _, c := range policyBeforeTheRule {
		if !slices.ContainsFunc(got, func(g schema.Contraction) bool {
			return sameContractions([]schema.Contraction{g}, []schema.Contraction{c})
		}) {
			t.Errorf("the policy schema no longer holds `%s`: take it off policyBeforeTheRule", c.Statement)
		}
	}
}

func TestMustOnlyAdd(t *testing.T) {
	for p, want := range map[string]bool{
		"internal/schema/migrations/factoryd/20261203120000_x.sql":         true,
		"internal/schema/migrations/gateway/20261203120000_x.sql":          true,
		"internal/schema/migrations/factoryd/20261203120000_x_removal.sql": false,
		"internal/policy/schema.sql":                                       true,
		"internal/schema/migrations/other/20261203120000_x.sql":            false,
		"internal/schema/migrations/factoryd/20261203130000_x.SQL":         true,
		"internal/schema/migrations/factoryd/notes.md":                     true,
		"migrations/factoryd/20261203120000_x.sql":                         false,
	} {
		if got := schema.MustOnlyAdd(p); got != want {
			t.Errorf("MustOnlyAdd(%s) = %v, want %v", p, got, want)
		}
	}
	if !schema.IsRemoval("internal/schema/migrations/gateway/20261203120000_x_removal.sql") || schema.IsRemoval("internal/policy/schema.sql") {
		t.Error("IsRemoval names a migration of a set whose name ends in _removal.sql, and nothing else")
	}
}
