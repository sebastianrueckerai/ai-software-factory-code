package schema

import (
	"io/fs"
	"os"
	"slices"
	"testing"
)

func TestContractions(t *testing.T) {
	for _, c := range []struct {
		name, sql string
		want      []Contraction
	}{
		{"a nullable column", "ALTER TABLE tasks ADD COLUMN x text", nil},
		{"a NOT NULL column with a default", "ALTER TABLE tasks ADD COLUMN IF NOT EXISTS x text NOT NULL DEFAULT ''", nil},
		{"a NOT NULL column without a default", "ALTER TABLE tasks ADD COLUMN x int NOT NULL",
			[]Contraction{{"ALTER TABLE tasks ADD COLUMN x int NOT NULL", doesAddNull}}},
		{"a serial column", "ALTER TABLE tasks ADD COLUMN n bigserial NOT NULL", nil},
		{"NOT NULL inside a check", "ALTER TABLE tasks ADD COLUMN x int CHECK (x IS NOT NULL)", nil},
		{"a table, an index, a constraint, an enum value",
			"CREATE TABLE t (id int NOT NULL); CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS t_id ON t (id);\n" +
				"ALTER TABLE tasks ADD CONSTRAINT tasks_n CHECK (n > 0); ALTER TYPE mood ADD VALUE 'calm'", nil},
		{"anything on a table the file creates", "CREATE TABLE t (id int); ALTER TABLE t ADD COLUMN y int NOT NULL, DROP COLUMN id", nil},
		{"a table created if not there may be old", "CREATE TABLE IF NOT EXISTS t (id int); ALTER TABLE t DROP COLUMN id",
			[]Contraction{{"ALTER TABLE t DROP COLUMN id", doesDrop}}},
		{"a column dropped", "ALTER TABLE tasks DROP COLUMN IF EXISTS lane",
			[]Contraction{{"ALTER TABLE tasks DROP COLUMN IF EXISTS lane", doesDrop}}},
		{"a column renamed", "ALTER TABLE tasks RENAME COLUMN a TO b",
			[]Contraction{{"ALTER TABLE tasks RENAME COLUMN a TO b", doesRename}}},
		{"a table renamed", "ALTER TABLE plan_holdouts RENAME TO plan_proofs",
			[]Contraction{{"ALTER TABLE plan_holdouts RENAME TO plan_proofs", doesRename}}},
		{"a table moved", "ALTER TABLE ONLY tasks SET SCHEMA archive",
			[]Contraction{{"ALTER TABLE ONLY tasks SET SCHEMA archive", doesRename}}},
		{"an index renamed", "ALTER INDEX a RENAME TO b",
			[]Contraction{{"ALTER INDEX a RENAME TO b", doesRename}}},
		{"a type changed", "ALTER TABLE tasks ALTER COLUMN n TYPE bigint",
			[]Contraction{{"ALTER TABLE tasks ALTER COLUMN n TYPE bigint", doesType}}},
		{"a type changed without COLUMN", "ALTER TABLE tasks ALTER n SET DATA TYPE bigint",
			[]Contraction{{"ALTER TABLE tasks ALTER n SET DATA TYPE bigint", doesType}}},
		{"NOT NULL set", "ALTER TABLE tasks ALTER COLUMN n SET NOT NULL",
			[]Contraction{{"ALTER TABLE tasks ALTER COLUMN n SET NOT NULL", doesSetNull}}},
		{"NOT NULL dropped, a default set", "ALTER TABLE tasks ALTER COLUMN n DROP NOT NULL, ALTER COLUMN n SET DEFAULT 0", nil},
		{"a default dropped", "ALTER TABLE tasks ALTER COLUMN n DROP DEFAULT",
			[]Contraction{{"ALTER TABLE tasks ALTER COLUMN n DROP DEFAULT", doesDrop}}},
		{"the one action of several", "ALTER TABLE p\n\tADD COLUMN a text,\n\tDROP COLUMN b,\n\tDROP COLUMN c",
			[]Contraction{{"ALTER TABLE p DROP COLUMN b", doesDrop}}},
		{"a check made again", "ALTER TABLE cases DROP CONSTRAINT IF EXISTS cases_kind_check;\n" +
			"ALTER TABLE cases ADD CONSTRAINT cases_kind_check CHECK (kind IN ('a', 'b'))", nil},
		{"a constraint dropped", "ALTER TABLE rolls DROP CONSTRAINT rolls_pkey",
			[]Contraction{{"ALTER TABLE rolls DROP CONSTRAINT rolls_pkey", doesDrop}}},
		{"an index made again", "DROP INDEX IF EXISTS a_idx; CREATE INDEX a_idx ON t (x, y)", nil},
		{"an index dropped", "DROP INDEX IF EXISTS a_idx",
			[]Contraction{{"DROP INDEX IF EXISTS a_idx", doesDrop}}},
		{"one of two indexes made again", "DROP INDEX a, b; CREATE INDEX a ON t (x)",
			[]Contraction{{"DROP INDEX a, b", doesDrop}}},
		{"a table dropped", "DROP TABLE IF EXISTS roll_holds",
			[]Contraction{{"DROP TABLE IF EXISTS roll_holds", doesDrop}}},
		{"a trigger and its function made again", "DROP TRIGGER IF EXISTS trg ON t; DROP FUNCTION IF EXISTS f();\n" +
			"CREATE FUNCTION f() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;\n" +
			"CREATE OR REPLACE TRIGGER trg BEFORE UPDATE OR DELETE ON t FOR EACH ROW EXECUTE FUNCTION f()", nil},
		{"a DO block", "DO $$ BEGIN\n    IF true THEN\n        ALTER TABLE ledger RENAME COLUMN a TO b;\n    END IF;\nEND $$;",
			[]Contraction{{"ALTER TABLE ledger RENAME COLUMN a TO b", doesRename}}},
		{"a function body", "CREATE FUNCTION g() RETURNS void LANGUAGE plpgsql AS $f$ BEGIN DROP TABLE x; END $f$",
			[]Contraction{{"DROP TABLE x", doesDrop}}},
		{"comments and strings", "-- DROP TABLE tasks;\n/* ALTER TABLE t RENAME TO u; */\n" +
			"INSERT INTO notes (body) VALUES ('DROP TABLE tasks; ALTER TABLE t RENAME TO u');\n" +
			"COMMENT ON TABLE t IS $$DROP TABLE t$$", nil},
		{"quoted names", `ALTER TABLE "Tasks" DROP COLUMN "Lane"`,
			[]Contraction{{`ALTER TABLE "Tasks" DROP COLUMN "Lane"`, doesDrop}}},
		{"a column named like a keyword", "COMMENT ON COLUMN t.drop IS 'when'; SELECT t.drop, t.rename FROM t", nil},
		{"after ELSE and LOOP", "DO $$ BEGIN IF a THEN NULL; ELSE DROP TABLE x; END IF; LOOP ALTER INDEX i RENAME TO j; END LOOP; END $$",
			[]Contraction{{"DROP TABLE x", doesDrop}, {"ALTER INDEX i RENAME TO j", doesRename}}},
		{"lower case", "alter table tasks drop column lane",
			[]Contraction{{"alter table tasks drop column lane", doesDrop}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := Contractions(c.sql); !slices.Equal(got, c.want) {
				t.Errorf("Contractions = %q, want %q", got, c.want)
			}
		})
	}
}

// beforeTheRule are the migrations from before the rule that a migration
// only adds. They applied long ago and stay as they are.
var beforeTheRule = map[string]bool{
	"factoryd/0004_drop_spend_settled.sql":               true,
	"factoryd/0011_task_branch_human_status.sql":         true,
	"factoryd/0013_drop_started_at.sql":                  true,
	"factoryd/0024_projects.sql":                         true,
	"factoryd/0030_roll_tasks.sql":                       true,
	"factoryd/0032_projects_from_files.sql":              true,
	"factoryd/20260930225347_drop_half_way_done.sql":     true,
	"factoryd/20261015120000_chat_threads.sql":           true,
	"factoryd/20261103000000_extra_checkin_gone.sql":     true,
	"factoryd/20261103100000_task_track.sql":             true,
	"factoryd/20261108110000_queue_pause_rerun_gone.sql": true,
	"factoryd/20261115100000_plan_proofs.sql":            true,
	"factoryd/20261119100000_ask_anchors.sql":            true,
	"factoryd/20261120110000_drop_roll_holds.sql":        true,
	"factoryd/20261127100000_drop_task_extra_lines.sql":  true,
	"gateway/20261119120000_drop_alias_switches.sql":     true,
}

// policyBeforeTheRule are the policy schema's statements from before the
// rule. Each runs only on a database older than its block, which none is.
var policyBeforeTheRule = []Contraction{
	{"ALTER TABLE policy_versions RENAME COLUMN sha256 TO commit_sha", doesRename},
	{"DROP TABLE policy_current", doesDrop},
}

// Every migration only adds, except a removal and the migrations from
// before the rule. The policy schema, which every boot applies whole,
// only adds.
func TestEveryMigrationOnlyAdds(t *testing.T) {
	seen := 0
	for _, set := range sets {
		entries, err := fs.ReadDir(files, "migrations/"+set)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			name := set + "/" + e.Name()
			p := "internal/schema/migrations/" + name
			if !MustOnlyAdd(p) {
				continue
			}
			text, err := files.ReadFile("migrations/" + name)
			if err != nil {
				t.Fatal(err)
			}
			got := Contractions(string(text))
			if beforeTheRule[name] {
				seen++
				if len(got) == 0 {
					t.Errorf("%s only adds: take it off beforeTheRule", name)
				}
				continue
			}
			for _, c := range got {
				t.Error(OnlyAddsRefusal(p, c))
			}
		}
	}
	if seen != len(beforeTheRule) {
		t.Errorf("found %d of the %d migrations of beforeTheRule", seen, len(beforeTheRule))
	}
	text, err := os.ReadFile("../policy/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	got := Contractions(string(text))
	for _, c := range got {
		if !slices.Contains(policyBeforeTheRule, c) {
			t.Error(OnlyAddsRefusal(PolicySchemaPath, c))
		}
	}
	for _, c := range policyBeforeTheRule {
		if !slices.Contains(got, c) {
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
		if got := MustOnlyAdd(p); got != want {
			t.Errorf("MustOnlyAdd(%s) = %v, want %v", p, got, want)
		}
	}
	if !IsRemoval("internal/schema/migrations/gateway/20261203120000_x_removal.sql") || IsRemoval("internal/policy/schema.sql") {
		t.Error("IsRemoval names a migration of a set whose name ends in _removal.sql, and nothing else")
	}
}
