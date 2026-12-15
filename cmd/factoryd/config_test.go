package main

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// tree copies the policy package's fixture tree into a temporary
// directory, with the generated schemas under schema/.
func tree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files, err := policy.ReadDir("../../internal/policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"schema", "--out", filepath.Join(dir, "schema"), "--commit", commit}, &bytes.Buffer{}, &bytes.Buffer{}); code != 0 {
		t.Fatalf("schema exit %d", code)
	}
	for name, b := range files {
		write(t, filepath.Join(dir, name), string(b))
	}
	return dir
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The schemas and, beside them, the commit of the code they come from,
// by which the schema copier orders the copies against its build.
func TestSchemaCommandWritesTheGeneratedSchemas(t *testing.T) {
	out := filepath.Join(t.TempDir(), "schema")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"schema", "--out", out, "--commit", commit}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	want, err := policy.Schemas()
	if err != nil {
		t.Fatal(err)
	}
	want["commit"] = []byte(commit + "\n")
	got, err := policy.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.EqualFunc(got, want, bytes.Equal) {
		t.Fatalf("wrote %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
	}
	for name, args := range map[string][]string{
		"without --out":    {"schema", "--commit", commit},
		"without --commit": {"schema", "--out", out},
		"a short commit":   {"schema", "--out", out, "--commit", commit[:7]},
	} {
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("schema %s: exit %d, want 2", name, code)
		}
	}
}

// commit is the code commit the tests' schema copies name.
const commit = "0123456789abcdef0123456789abcdef01234567"

func TestConfigCheck(t *testing.T) {
	var stdout, stderr bytes.Buffer
	dir := tree(t)
	if code := run([]string{"config", "check", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("valid tree: exit %d: %s", code, stderr.String())
	}
	if want := dir + ": ok, 4 projects, 2 processes, 1 template\nopen cards per track: checked by the running factoryd only\n"; stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}

	for name, tc := range map[string]struct {
		change func(dir string)
		want   []string
	}{
		"invalid enum and unknown key": {func(dir string) {
			write(t, filepath.Join(dir, "projects/ai-software-factory-infra.yaml"), "# yaml-language-server: $schema=../schema/project.schema.json\nrepository: sf/ai-software-factory-infra\nmerge_rule: human\nobjects: flux\nagents: none\n")
			b, _ := os.ReadFile(filepath.Join(dir, "processes/spec.yaml"))
			write(t, filepath.Join(dir, "processes/spec.yaml"), strings.Replace(string(b), "enabled: true}", "enabled: true, retries: 2}", 1))
		}, []string{`projects/ai-software-factory-infra.yaml: project ai-software-factory-infra: objects "flux"`, "processes/spec.yaml: yaml: unmarshal errors:"}},
		"ladder model left out": {func(dir string) {
			b, _ := os.ReadFile(filepath.Join(dir, "policy.yaml"))
			write(t, filepath.Join(dir, "policy.yaml"), strings.Replace(string(b), "models: [small, big]", "models: [small]", 1))
		}, []string{`policy.yaml: capability class "coder" does not allow the ladder model "big" (track direct of processes/maintenance.yaml starts it)`}},
		"a looser project file": {func(dir string) {
			b, _ := os.ReadFile(filepath.Join(dir, "projects/demo-app.yaml"))
			write(t, filepath.Join(dir, "projects/demo-app.yaml"), strings.Replace(string(b), "max_lease_hours: 2", "max_lease_hours: 48", 1))
		}, []string{"projects/demo-app.yaml: project demo-app: envelope.max_lease_hours 48 is looser than policy.yaml's envelope_default.max_lease_hours 4"}},
		"the old workflow file": {func(dir string) {
			write(t, filepath.Join(dir, "workflow.yaml"), "# yaml-language-server: $schema=schema/workflow.schema.json\nstages: []\n")
			write(t, filepath.Join(dir, "schema/workflow.schema.json"), "{}\n")
		}, []string{`workflow.yaml: unknown file "workflow.yaml": the tree holds policy.yaml, commands.yaml, processes/<name>.yaml, projects/<name>.yaml, templates/<name>/, routines/<name>.md and schema/`,
			"schema/workflow.schema.json is not a schema factoryd writes"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := tree(t)
			tc.change(dir)
			var stdout, stderr bytes.Buffer
			if code := run([]string{"config", "check", dir}, &stdout, &stderr); code != 1 {
				t.Fatalf("exit %d, want 1; stderr %s", code, stderr.String())
			}
			for _, want := range tc.want {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("stderr lacks %q:\n%s", want, stderr.String())
				}
			}
		})
	}
	for _, args := range [][]string{{"config", "check"}, {"config"}, {"config", "lint", dir}} {
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
	if code := run([]string{"config", "check", filepath.Join(dir, "absent")}, &stdout, &stderr); code != 1 {
		t.Errorf("absent directory: exit %d, want 1", code)
	}
}

// runExplain runs config explain on the fixture tree.
func runExplain(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"config", "explain", "--tree", tree(t)}, args...), &stdout, &stderr)
	return stdout.String(), stderr.String(), code
}

func TestExplainSpecChild(t *testing.T) {
	const want = `process spec (processes/spec.yaml), card kind child
 1. card created: by factoryd from a plan with no open question, on track direct, with the plan's dependencies
 2. track direct: waits until every card it depends on is done ("waiting on #n")
      a dependency ends failed or closed -> human card: an answer -> step 3, a close -> end: closed
 3. track direct: starts a task of class coder (session code)
 4. stage screening: an outside account's card only; findings -> human card
 5. coder session (at most 3 per task, limits.sessions)
 6. stage policy: findings -> end: failed
 7. stage migration: findings -> human card
 8. stage reproduction: findings -> back to the coder (step 5)
 9. stage checks: findings -> back to the coder (step 5)
10. stage review: findings -> back to the coder (step 5); no verdict -> human card
11. stage audit: projects with audit: true only; findings -> human card
12. merge queue (project): one pull request at a time; main merged in and the checks run again when main moved
      a conflict or red checks -> back to the coder (step 5)
13. stage approval: human card, or merge rule auto without one
      request changes -> back to the coder (step 5); reject -> end: failed
14. stage merge: a refusal -> human card; a conflict -> back to the coder (step 5)
15. merged: waits until the chain runs the change live (done names the run that covers it)
16. end: done; the cards that depend on this one may start
 caps: every return to the coder counts against limits.sessions (3); at the cap -> human card
`
	if got, stderr, code := runExplain(t, "spec", "child"); code != 0 || got != want {
		t.Fatalf("exit %d, stderr %q, stdout:\n%s\nwant:\n%s", code, stderr, got, want)
	}
}

// The manual command rewrites the marked section of a copy of the manual page
// with the generated table in the schema's order. A second run writes the same
// bytes, wrong flags exit 2 and a file without both markers exits 1.
func TestManualHoldsAllCaps(t *testing.T) {
	doc, err := os.ReadFile("../../docs/manual/policy.md")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "policy.md")
	if err := os.WriteFile(path, doc, 0o600); err != nil {
		t.Fatal(err)
	}
	table, err := policy.SpendRailTable()
	if err != nil {
		t.Fatalf("SpendRailTable: %v", err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"manual", "--out", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("first run: exit %d: %s", code, stderr.String())
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"manual", "--out", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("second run: exit %d: %s", code, stderr.String())
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("the second run changed the file")
	}
	if !bytes.Contains(first, []byte(table)) {
		t.Fatal("the file does not hold the generated table")
	}
	wantRows := []string{
		"limits.sessions", "limits.agent_time", "limits.check_in",
		"limits.supervisor_timeout", "limits.stronger_after", "limits.steps", "limits.nudge_after",
		"limits.nudges", "limits.same_call", "limits.review_diff_kib", "limits.checkin_calls",
		"limits.checkin_time", "limits.checkin_tail_kib", "limits.checkin_handover_chars",
		"limits.checkin_sessions", "limits.warn_at", "limits.plan_warn_at", "limits.no_push_spend",
		"limits.gate_reserve_eur",
		"budget.task_default_eur", "budget.plan_eur", "budget.task_max_eur", "budget.day_eur", "budget.month_eur",
		"budget.session_floor_cheap_eur", "budget.session_floor_frontier_eur", "budget.premium_month_eur",
		"escalation.pool.sessions", "escalation.pool.agent_time", "escalation.pool.eur",
		"escalation.card_draw.sessions", "escalation.card_draw.agent_time", "escalation.card_draw.eur",
		"tracks.direct.line_bound", "tracks.plan.session_time",
		"chat.monthly_eur", "classes.<c>.tools", "envelope_default",
	}
	var gotRows []string
	inSection := false
	for _, line := range strings.Split(string(first), "\n") {
		switch {
		case strings.HasPrefix(line, policy.SpendRailBegin):
			inSection = true
		case strings.HasPrefix(line, policy.SpendRailEnd):
			inSection = false
		case inSection && strings.HasPrefix(line, "| ") && !strings.HasPrefix(line, "| key ") && !strings.HasPrefix(line, "| ---"):
			gotRows = append(gotRows, strings.TrimSpace(strings.SplitN(line[2:], " |", 2)[0]))
		}
	}
	if !slices.Equal(gotRows, wantRows) {
		t.Fatalf("the table holds %d rows, want %d in order; got:\n%v", len(gotRows), len(wantRows), gotRows)
	}
	for name, args := range map[string][]string{
		"without --out": {"manual"},
		"an extra arg":  {"manual", "--out", path, "extra"},
	} {
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("manual %s: exit %d, want 2", name, code)
		}
	}
	stripped := filepath.Join(t.TempDir(), "stripped.md")
	strippedDoc := strings.ReplaceAll(string(doc), policy.SpendRailBegin+"\n", "")
	strippedDoc = strings.ReplaceAll(strippedDoc, policy.SpendRailEnd+"\n", "")
	if err := os.WriteFile(stripped, []byte(strippedDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"manual", "--out", stripped}, &stdout, &stderr); code != 1 {
		t.Errorf("a file without both markers: exit %d, want 1", code)
	}
	missing := filepath.Join(t.TempDir(), "absent.md")
	if code := run([]string{"manual", "--out", missing}, &stdout, &stderr); code != 1 {
		t.Errorf("a missing file: exit %d, want 1", code)
	}
}
