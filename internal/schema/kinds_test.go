package schema_test

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// factorydConstants reads the string constants of the engine from the
// source of its package, of the state machine beside it (internal/taskflow),
// of the packages below it that hold its kinds (internal/words,
// internal/kernel) and of the roll, whose states the schema checks
// (internal/roll): the engine imports this package, so the test cannot
// import it, and a list kept here would miss the next kind.
// kinds picks those whose names match pattern.
func factorydConstants(t *testing.T) (kinds func(pattern string) map[string]string) {
	t.Helper()
	var paths []string
	for _, dir := range []string{"../factoryd/*.go", "../taskflow/*.go", "../words/*/*.go", "../kernel/*.go", "../roll/*.go"} {
		ps, err := filepath.Glob(dir)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, ps...)
	}
	all := map[string]string{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						all[name.Name], _ = strconv.Unquote(lit.Value)
					}
				}
			}
		}
	}
	return func(pattern string) map[string]string {
		t.Helper()
		re := regexp.MustCompile(pattern)
		out := map[string]string{}
		for name, value := range all {
			if re.MatchString(name) {
				out[name] = value
			}
		}
		if len(out) == 0 {
			t.Fatalf("no constant of factoryd matches %s", pattern)
		}
		return out
	}
}

// Every migration that adds a kind rewrites the whole check, so after all migrations every
// kind, verdict, state and status that factoryd names is accepted.
func TestKindChecksAccept(t *testing.T) {
	_, db := schematest.Empty(t, "schema_kinds")
	ctx := context.Background()
	kindConstants := factorydConstants(t)
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, status, track) VALUES ('kinds-verdicts', 5, 'running', 'direct')`); err != nil {
		t.Fatal(err)
	}
	// AlertNoLongerFires is a refusal's reason, no kind
	for name, kind := range kindConstants(`^Alert[A-Z]`) {
		if name == "AlertNoLongerFires" {
			continue
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO alerts (kind, source, task_id) VALUES ($1, 'kinds', $2)`, kind, "t-"+kind); err != nil {
			t.Errorf("alert kind %s (%q): %v", name, kind, err)
		}
	}
	for name, verdict := range kindConstants(`^Verdict[A-Z]`) {
		if _, err := db.ExecContext(ctx, `INSERT INTO alerts (kind, source, task_id, verdict, resolved_at) VALUES ('escalation', 'kinds', $1, $2, now())`, "v-"+verdict, verdict); err != nil {
			t.Errorf("alert verdict %s (%q): %v", name, verdict, err)
		}
	}
	for name, kind := range kindConstants(`^Approval[A-Z]`) {
		if _, err := db.ExecContext(ctx, `INSERT INTO approval_requests (kind, task_id, project) VALUES ($1, $2, 'o/r')`, kind, "t-"+kind); err != nil {
			t.Errorf("approval kind %s (%q): %v", name, kind, err)
		}
	}
	// a skip alone has no task
	for name, state := range kindConstants(`^Roll[A-Z][a-z]+ed$`) {
		if _, err := db.ExecContext(ctx, `INSERT INTO roll_requests (sha, repository, run_id, state, task_id)
			VALUES ($1, 'o/r', 1, $1, CASE WHEN $1 = 'skipped' THEN NULL ELSE 't-' || $1 END)`, state); err != nil {
			t.Errorf("roll request state %s (%q): %v", name, state, err)
		}
	}
	// a Case constant that is no status is a kind; CaseAnswer is a
	// resolution action, no kind, and CaseLiveStatuses the statuses' SQL list
	statuses := kindConstants(`^Case(Open|AtHuman|Resolved|Withdrawn)$`)
	for name, kind := range kindConstants(`^Case[A-Z]`) {
		if _, ok := statuses[name]; ok || name == "CaseAnswer" || name == "CaseLiveStatuses" {
			continue
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO cases (task_id, kind, state_key, status, problem) VALUES ($1, $2, 'kinds', 'resolved', 'kinds')`, "t-"+kind, kind); err != nil {
			t.Errorf("case kind %s (%q): %v", name, kind, err)
		}
	}
	for name, status := range statuses {
		if _, err := db.ExecContext(ctx, `INSERT INTO cases (task_id, kind, state_key, status, problem) VALUES ($1, 'other', 'kinds', $2, 'kinds')`, "s-"+status, status); err != nil {
			t.Errorf("case status %s (%q): %v", name, status, err)
		}
	}
	var caseID int64
	if err := db.QueryRowContext(ctx, `INSERT INTO cases (task_id, kind, state_key, status, problem) VALUES ('steps', 'other', 'kinds', 'resolved', 'kinds') RETURNING id`).Scan(&caseID); err != nil {
		t.Fatal(err)
	}
	for name, outcome := range kindConstants(`^Step(InProgress|Resolved|HandedUp|Withdrawn)$`) {
		if _, err := db.ExecContext(ctx, `INSERT INTO case_steps (case_id, rung, actor, outcome) VALUES ($1, 0, 'kinds', $2)`, caseID, outcome); err != nil {
			t.Errorf("case step outcome %s (%q): %v", name, outcome, err)
		}
	}
	for name, source := range kindConstants(`^CriteriaSource[A-Z]`) {
		if _, err := db.ExecContext(ctx, `INSERT INTO criteria_verdicts (task_id, criterion_id, kind, verdict, source) VALUES ('kinds-verdicts', $1, 'test', 'met', $1)`, source); err != nil {
			t.Errorf("criteria verdict source %s (%q): %v", name, source, err)
		}
	}
	n := 0
	proof := func(kind, name, value, origin, state string) {
		n++
		id, criterion := fmt.Sprintf("p%d", n), ""
		if origin == "criterion" {
			criterion = id
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO plan_proofs (task_id, idx, round, id, origin, criterion, claim, state, path, suite, name, code)
			VALUES ('kinds-proofs', $1, 1, $2, $3, $4, 'c', $5, 'a/a_test.go', './a', 'TestA', 'package a')`, n, id, origin, criterion, state); err != nil {
			t.Errorf("plan proof %s %s (%q): %v", kind, name, value, err)
		}
	}
	for name, state := range kindConstants(`^Proof(Proposed|Okayed|Dropped|Filed|Stored|Opened)$`) {
		proof("state", name, state, "hold-out", state)
	}
	for name, origin := range kindConstants(`^ProofOrigin[A-Z]`) {
		proof("origin", name, origin, origin, "stored")
	}
	for name, asserts := range kindConstants(`^Asserts[A-Z]`) {
		n++
		if _, err := db.ExecContext(ctx, `INSERT INTO plan_proofs (task_id, idx, round, id, origin, claim, state, path, suite, name, code, asserts)
			VALUES ('kinds-proofs', $1, 1, $2, 'hold-out', 'c', 'stored', 'a/a_test.go', './a', 'TestA', 'package a', $3)`, n, fmt.Sprintf("p%d", n), asserts); err != nil {
			t.Errorf("plan proof asserts %s (%q): %v", name, asserts, err)
		}
	}
}
