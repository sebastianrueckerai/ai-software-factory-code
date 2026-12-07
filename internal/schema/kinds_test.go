package schema

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// kindConstants reads the string constants of package factoryd whose names
// match pattern from its source: factoryd imports this package, so the test
// cannot import factoryd, and a list kept here would miss the next kind.
func kindConstants(t *testing.T, pattern string) map[string]string {
	t.Helper()
	paths, err := filepath.Glob("../factoryd/*.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(pattern)
	out := map[string]string{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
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
					if !re.MatchString(name.Name) || i >= len(vs.Values) {
						continue
					}
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						out[name.Name], _ = strconv.Unquote(lit.Value)
					}
				}
			}
		}
	}
	if len(out) == 0 {
		t.Fatalf("no constant of factoryd matches %s", pattern)
	}
	return out
}

// Every migration that adds a kind rewrites the whole check, so of two
// parallel ones only the last applied keeps its kind: after all migrations,
// every alert kind, alert verdict, approval kind, roll request state, case
// kind, case status, case step outcome, criteria verdict source and plan
// proof state, origin and flag factoryd names is accepted.
func TestKindChecksAccept(t *testing.T) {
	db, err := sql.Open("pgx", schematest.DSN(t, "schema_kinds"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM alerts; DELETE FROM approval_requests; DELETE FROM roll_requests`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, status, track) VALUES ('kinds-verdicts', 5, 'running', 'direct') ON CONFLICT (id) DO NOTHING;
		DELETE FROM criteria_verdicts WHERE task_id = 'kinds-verdicts'`); err != nil {
		t.Fatal(err)
	}
	for name, kind := range kindConstants(t, `^Alert[A-Z]`) {
		if _, err := db.ExecContext(ctx, `INSERT INTO alerts (kind, source, task_id) VALUES ($1, 'kinds', $2)`, kind, "t-"+kind); err != nil {
			t.Errorf("alert kind %s (%q): %v", name, kind, err)
		}
	}
	for name, verdict := range kindConstants(t, `^Verdict[A-Z]`) {
		if _, err := db.ExecContext(ctx, `INSERT INTO alerts (kind, source, task_id, verdict, resolved_at) VALUES ('escalation', 'kinds', $1, $2, now())`, "v-"+verdict, verdict); err != nil {
			t.Errorf("alert verdict %s (%q): %v", name, verdict, err)
		}
	}
	for name, kind := range kindConstants(t, `^Approval[A-Z]`) {
		if _, err := db.ExecContext(ctx, `INSERT INTO approval_requests (kind, task_id, project) VALUES ($1, $2, 'o/r')`, kind, "t-"+kind); err != nil {
			t.Errorf("approval kind %s (%q): %v", name, kind, err)
		}
	}
	// a skip alone has no task
	for name, state := range kindConstants(t, `^Roll[A-Z][a-z]+ed$`) {
		if _, err := db.ExecContext(ctx, `INSERT INTO roll_requests (sha, repository, run_id, state, task_id)
			VALUES ($1, 'o/r', 1, $1, CASE WHEN $1 = 'skipped' THEN NULL ELSE 't-' || $1 END)`, state); err != nil {
			t.Errorf("roll request state %s (%q): %v", name, state, err)
		}
	}
	// a Case constant that is no status is a kind; CaseAnswer is a
	// resolution action, no kind
	statuses := kindConstants(t, `^Case(Open|AtHuman|Resolved|Withdrawn)$`)
	for name, kind := range kindConstants(t, `^Case[A-Z]`) {
		if _, ok := statuses[name]; ok || name == "CaseAnswer" {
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
	for name, outcome := range kindConstants(t, `^Step(InProgress|Resolved|HandedUp|Withdrawn)$`) {
		if _, err := db.ExecContext(ctx, `INSERT INTO case_steps (case_id, rung, actor, outcome) VALUES ($1, 0, 'kinds', $2)`, caseID, outcome); err != nil {
			t.Errorf("case step outcome %s (%q): %v", name, outcome, err)
		}
	}
	for name, source := range kindConstants(t, `^CriteriaSource[A-Z]`) {
		if _, err := db.ExecContext(ctx, `INSERT INTO criteria_verdicts (task_id, criterion_id, kind, verdict, source) VALUES ('kinds-verdicts', $1, 'test', 'met', $1)`, source); err != nil {
			t.Errorf("criteria verdict source %s (%q): %v", name, source, err)
		}
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM plan_proofs WHERE task_id = 'kinds-proofs'`); err != nil {
		t.Fatal(err)
	}
	n := 0
	proof := func(kind, name, value, origin, state, flag string) {
		n++
		id, criterion := fmt.Sprintf("p%d", n), ""
		if origin == "criterion" {
			criterion = id
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO plan_proofs (task_id, idx, round, id, origin, criterion, claim, state, flag, path, suite, name, code)
			VALUES ('kinds-proofs', $1, 1, $2, $3, $4, 'c', $5, $6, 'a/a_test.go', './a', 'TestA', 'package a')`, n, id, origin, criterion, state, flag); err != nil {
			t.Errorf("plan proof %s %s (%q): %v", kind, name, value, err)
		}
	}
	for name, state := range kindConstants(t, `^Proof(Proposed|Okayed|Dropped|Filed|Stored|Opened)$`) {
		proof("state", name, state, "hold-out", state, "")
	}
	for name, origin := range kindConstants(t, `^ProofOrigin[A-Z]`) {
		proof("origin", name, origin, origin, "stored", "")
	}
	for name, flag := range kindConstants(t, `^ProofFlag[A-Z]`) {
		proof("flag", name, flag, "hold-out", "stored", flag)
	}
}

// The board-kinds migration relabels what the old kinds held: a check-in's
// policy-class stop, and the human cards filed by a held roll, a refused
// configuration and a red main. Every other row keeps its kind.
func TestCaseKindsBoardMigrationRelabelsExistingRows(t *testing.T) {
	db, err := sql.Open("pgx", schematest.DSN(t, "schema_kinds_board"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	const old = `'checkin_human','human_card','session_cap'`
	for _, stmt := range []string{
		`ALTER TABLE cases DROP CONSTRAINT cases_kind_check`,
		`DELETE FROM cases`,
		`ALTER TABLE cases ADD CONSTRAINT cases_kind_check CHECK (kind IN (` + old + `))`,
		`INSERT INTO cases (task_id, kind, state_key, status, problem, facts) VALUES
		 ('a', 'checkin_human', 'k1', 'at_human', 'p', '{"reason_kind": "policy_class"}'),
		 ('b', 'checkin_human', 'k2', 'at_human', 'p', '{"reason_kind": "access_factory_lacks"}'),
		 ('c', 'human_card', 'k3', 'at_human', 'p', '{"source": "production-held"}'),
		 ('d', 'human_card', 'k4', 'at_human', 'p', '{"source": "config"}'),
		 ('e', 'human_card', 'k5', 'at_human', 'p', '{"source": "still-red"}'),
		 ('f', 'human_card', 'k6', 'at_human', 'p', '{"source": "chain-repair"}'),
		 ('g', 'session_cap', 'k7', 'at_human', 'p', '{}')`,
		`DELETE FROM schema_migrations WHERE name = 'factoryd/20261118110000_case_kinds_board.sql'`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT task_id, kind FROM cases ORDER BY task_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var task, kind string
		if err := rows.Scan(&task, &kind); err != nil {
			t.Fatal(err)
		}
		got = append(got, task+"="+kind)
	}
	want := "a=policy_class b=checkin_human c=roll_held d=config_refused e=red_main f=human_card g=session_cap"
	if strings.Join(got, " ") != want {
		t.Fatalf("kinds after the migration = %v, want %s", got, want)
	}
}

// The factory month cap migration relabels the month cap cases of human
// cards, the factory's own month cap card, and the agent_request_info cases
// no ask opens any more. An agent card's month cap stop keeps month_cap, and
// every other row keeps its kind.
func TestFactoryMonthCapMigrationRelabelsExistingRows(t *testing.T) {
	db, err := sql.Open("pgx", schematest.DSN(t, "schema_kinds_month_cap"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	const old = `'month_cap','agent_request_info','session_cap'`
	for _, stmt := range []string{
		`ALTER TABLE cases DROP CONSTRAINT cases_kind_check`,
		`DELETE FROM cases`,
		`DELETE FROM tasks WHERE id IN ('mc-human', 'mc-agent', 'mc-info', 'mc-other')`,
		`ALTER TABLE cases ADD CONSTRAINT cases_kind_check CHECK (kind IN (` + old + `))`,
		`INSERT INTO tasks (id, kind, budget_eur, status, track) VALUES
		 ('mc-human', 'human', 0, 'waiting-human', 'direct'),
		 ('mc-agent', 'agent', 5, 'waiting-human', 'direct'),
		 ('mc-info', 'agent', 5, 'waiting-human', 'direct'),
		 ('mc-other', 'human', 0, 'waiting-human', 'direct')`,
		`INSERT INTO cases (task_id, kind, state_key, status, problem) VALUES
		 ('mc-human', 'month_cap', 'k1', 'at_human', 'p'),
		 ('mc-agent', 'month_cap', 'k2', 'at_human', 'p'),
		 ('mc-info', 'agent_request_info', 'k3', 'resolved', 'p'),
		 ('mc-other', 'session_cap', 'k4', 'resolved', 'p')`,
		`DELETE FROM schema_migrations WHERE name = 'factoryd/20261122100000_factory_month_cap_kind.sql'`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT task_id, kind FROM cases ORDER BY task_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var task, kind string
		if err := rows.Scan(&task, &kind); err != nil {
			t.Fatal(err)
		}
		got = append(got, task+"="+kind)
	}
	want := "mc-agent=month_cap mc-human=factory_month_cap mc-info=agent_escalate mc-other=session_cap"
	if strings.Join(got, " ") != want {
		t.Fatalf("kinds after the migration = %v, want %s", got, want)
	}
}

// The ask-kinds migration names the kind of each old ask row that names no
// case and no kind, of a cap's or the supervisor's source, as its reason's
// opening gave it. By hand, per the rules that read the reason then: a cap's
// row is the agent-time cap's at the agent time's or the planner's opening,
// else the session cap's; a failed check-in's label, a cap stop and an
// unreadable answer give checkin_failed, the deadlock's mark
// findings_repeated, the spend's label checkin_share, a policy class's label
// policy_class, any other check-in label checkin_human, the gate
// supervisor's stop gate_stop, the screening screening_suspect, a closed
// dependency dependency_closed, and any other reason other, which the ask
// row of no reason reads by its ask. A row of another source, one that
// names a case or a kind, and a plan's row keep what they hold.
func TestAskCaseKindsMigrationNamesTheOldRowsKinds(t *testing.T) {
	db, err := sql.Open("pgx", schematest.DSN(t, "schema_ask_case_kinds"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	rows := []struct {
		detail, want string
	}{
		{`{"source": "cap", "reason": "the agent time is used up: every finding sent to the agent so far goes to a human\nlast: x"}`, "agent_time_cap"},
		{`{"source": "cap", "reason": "the agent time is used up: the ladder judges this stop before a human is asked\nlast: x"}`, "agent_time_cap"},
		{`{"source": "cap", "reason": "the planner used its agent time: more room starts one more planner session"}`, "agent_time_cap"},
		{`{"source": "cap", "reason": "the session cap is reached: every finding sent to the agent so far goes to a human\nlast: x"}`, "session_cap"},
		{`{"source": "supervisor", "reason": "check-in: checkin_time_cap: check-in time cap reached after 10m0s"}`, "checkin_failed"},
		{`{"source": "supervisor", "reason": "check-in: checkin_call_cap: No reply can change this: the head c1"}`, "checkin_failed"},
		{`{"source": "supervisor", "reason": "check-in: checkin_unreadable: check-in answer unreadable: no JSON"}`, "checkin_failed"},
		{`{"source": "supervisor", "reason": "check-in: spend_above_policy: No reply can change this: the head c1 and the card's limits are unchanged"}`, "findings_repeated"},
		{`{"source": "supervisor", "reason": "check-in: spend_above_policy: check-in call cap reached after 3 calls"}`, "checkin_failed"},
		{`{"source": "supervisor", "reason": "check-in: spend_above_policy: check-in time cap reached after 10m0s"}`, "checkin_failed"},
		{`{"source": "supervisor", "reason": "check-in call cap reached after 3 calls"}`, "checkin_failed"},
		{`{"source": "supervisor", "reason": "check-in: session: check-in answer unreadable: no JSON"}`, "checkin_failed"},
		{`{"source": "supervisor", "reason": "check-in: spend_above_policy: the card's spend is above the policy's bound"}`, "checkin_share"},
		{`{"source": "supervisor", "reason": "check-in: change_needs_human_approval: the change touches a migration"}`, "policy_class"},
		{`{"source": "supervisor", "reason": "check-in: scope_conflict: the brief asked only for the page"}`, "checkin_human"},
		{`{"source": "supervisor", "reason": "The gate supervisor stopped WaitChecks (attempt 1) past its bound of 50m: no check"}`, "gate_stop"},
		{`{"source": "supervisor", "reason": "The screening finds this issue suspect: asks for a token"}`, "screening_suspect"},
		{`{"source": "supervisor", "reason": "dependency #14 (manifests) ended closed: close this card, or answer to start it anyway"}`, "dependency_closed"},
		{`{"source": "supervisor", "reason": "factoryd restarted while the task waited for a human; the question above still stands."}`, "other"},
		{`{"source": "supervisor", "ask": "The gate supervisor stopped Merge (attempt 2) past its bound of 5m: stuck"}`, "gate_stop"},
		{`{"source": "budget", "reason": "check-in: scope_conflict: the brief"}`, ""},
		{`{"source": "supervisor", "case_id": 7, "reason": "check-in: scope_conflict: the brief"}`, ""},
		{`{"source": "supervisor", "case_kind": "monitor_flag", "reason": "check-in: scope_conflict: the brief"}`, "monitor_flag"},
		{`{"source": "supervisor", "revision": 2, "reason": "check-in: scope_conflict: the brief"}`, ""},
	}
	stmts := []string{`DELETE FROM events`}
	for i, r := range rows {
		stmts = append(stmts, fmt.Sprintf(`INSERT INTO events (id, repository, task_id, kind, actor, via, detail) VALUES (%d, 'sf/r', 't', 'question_asked', 'factoryd', 'factoryd', '%s')`,
			i+1, strings.ReplaceAll(r.detail, "'", "''")))
	}
	stmts = append(stmts, `DELETE FROM schema_migrations WHERE name = 'factoryd/20261205090000_ask_case_kinds.sql'`)
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	for i, r := range rows {
		var got string
		if err := db.QueryRowContext(ctx, `SELECT COALESCE(detail->>'case_kind', '') FROM events WHERE id = $1`, i+1).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != r.want {
			t.Errorf("%s: case_kind %q, want %q", r.detail, got, r.want)
		}
	}
}

// The stop facts migration names on an old case what only the words of its
// stop said: the cap a wait ends on by itself and the one the run's floor
// waits on, a gate stop's gate, try, bound and diagnosis, the review it
// overrules, a red head's leaving the merge queue, a model the floor cannot
// price, the sessions a stop counts in a row, a check-in's time cap and its
// own ask, the tool card an image wait waits for, and a cap that refused a
// session's first call. By hand, per the rules that read the words then. A
// case whose words give a fact none keeps none, and a fact a case holds
// stays.
func TestStopFactsMigrationNamesTheOldCasesFacts(t *testing.T) {
	db, err := sql.Open("pgx", schematest.DSN(t, "schema_stop_facts"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	keys := []string{"cap_resumes", "cap_decision", "review_refused", "gate", "attempt", "bound", "diagnosis", "left_queue", "floor_unread", "in_a_row", "cap", "tool_card", "tool", "cap_at_call", "at_cap"}
	resumes := "the day cap is reached: the card resumes on its own at 2026-11-03T00:00:00Z"
	gate := "The gate supervisor stopped review (attempt 3) past its bound of 20m0s: the review hangs; 5 of 6 checks are green."
	rows := []struct {
		kind, facts, want string
	}{
		{"day_cap", `{"reason": "` + resumes + `", "cap_wait": "the month cap is reached: the card resumes on its own at x"}`,
			`{"cap_resumes": "refused_day_cap", "cap_decision": "refused_month_cap"}`},
		{"session_cap", `{"reason": "the session cap is reached: every finding sent to the agent so far goes to a human", "cap_wait": "the project's month cap is reached: the card resumes on its own at y"}`,
			`{"cap_decision": "refused_project_cap"}`},
		{"month_cap", `{"reason": "the month cap is reached: the gateway refused this task's spend (refused_month_cap): spent"}`, `{"cap_at_call": true}`},
		{"session_cap", `{"cap_wait": "a cap the words do not name"}`, `{}`},
		{"gate_stop", `{"reason": "` + gate + `\nRecommendation: wait"}`,
			`{"gate": "review", "attempt": 3, "bound": "20m0s", "diagnosis": "the review hangs; 5 of 6 checks are green."}`},
		{"gate_stop", `{"gate": "Merge", "reason": "The gate supervisor stopped Merge (attempt 2) past its bound of 5m: stuck"}`,
			`{"gate": "Merge", "attempt": 2, "bound": "5m", "diagnosis": "stuck"}`},
		{"gate_stop", `{"gate": "review", "reason": "The gate supervisor stopped review (attempt 3) past its bound of 20m0s: review: concerns on the head c1"}`,
			`{"gate": "review", "attempt": 3, "bound": "20m0s", "diagnosis": "review: concerns on the head c1", "review_refused": true}`},
		{"gate_stop", `{"gate": "review", "review_refused": false, "reason": "The gate supervisor stopped review (attempt 3) past its bound of 20m0s: x"}`,
			`{"gate": "review", "attempt": 3, "bound": "20m0s", "diagnosis": "x", "review_refused": false}`},
		{"gate_stop", `{"gate": "merge", "reason": "the checks are still red after the merge queue's turns on c1"}`, `{"gate": "merge", "left_queue": true}`},
		{"gate_stop", `{"gate": "review"}`, `{"gate": "review"}`},
		{"other", `{"reason": "the attempt's floor on big cannot be read: no price"}`, `{"floor_unread": true}`},
		{"budget_floor", `{"reason": "the remaining budget cannot fund a call: raise it"}`, `{}`},
		{"provider_refused", `{"reason": "the model provider refused the first call of 6 sessions in a row (status 429): x"}`, `{"in_a_row": 6}`},
		{"provider_refused", `{"reason": "the model provider refused the first call of 6 sessions in a row (status 429): x", "in_a_row": 2}`, `{"in_a_row": 2}`},
		{"no_answer", `{"reason": "No session got a model answer: 2 sessions in a row ended without one and took no number of the session cap."}`, `{"in_a_row": 2}`},
		{"pod_never_started", `{"reason": "No node started the session's pod: 3 sessions in a row waited for a node."}`, `{"in_a_row": 3}`},
		{"platform_fault", `{"reason": "The platform ended the card's last sessions: 3 in a row."}`, `{"in_a_row": 3}`},
		{"checkin_failed", `{"reason_kind": "checkin_time_cap", "reason": "check-in: checkin_time_cap: check-in time cap reached after 10m0s"}`, `{"cap": "10m0s", "at_cap": true}`},
		{"checkin_failed", `{"reason_kind": "checkin_time_cap", "reason": "check-in: checkin_time_cap: No reply can change this: the head c1"}`, `{}`},
		{"day_cap", `{"reason": "the day cap is reached: the gateway refused this task's spend (refused_day_cap): spent"}`, `{"cap_at_call": true}`},
		{"day_cap", `{"reason": "the day cap is reached: the card resumes on its own at x", "cap_at_call": false}`, `{"cap_resumes": "refused_day_cap", "cap_at_call": false}`},
		{"image_wait", `{"reason": "The card has waited 24 h for image ffmpeg, which tool card #12 adds ffmpeg to: is #12 or the image's build stuck?"}`,
			`{"tool_card": 12, "tool": "ffmpeg"}`},
		{"image_wait", `{"reason": "The card has waited 24 h for image ffmpeg, which has no pin in force"}`, `{}`},
	}
	stmts := []string{`DELETE FROM cases`}
	for i, r := range rows {
		stmts = append(stmts, fmt.Sprintf(`INSERT INTO cases (id, task_id, repository, kind, state_key, status, problem, facts) VALUES (%d, 't%d', 'sf/r', '%s', 'k', 'open', 'p', '%s')`,
			i+1, i+1, r.kind, strings.ReplaceAll(r.facts, "'", "''")))
	}
	stmts = append(stmts, `DELETE FROM schema_migrations WHERE name = 'factoryd/20261205090100_stop_facts.sql'`)
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	for i, r := range rows {
		var b []byte
		if err := db.QueryRowContext(ctx, `SELECT COALESCE(jsonb_object_agg(e.k, e.v), '{}') FROM cases, jsonb_each(cases.facts) e(k, v) WHERE id = $1 AND e.k = ANY($2)`, i+1, keys).Scan(&b); err != nil {
			t.Fatalf("%s: %v", r.facts, err)
		}
		var got, want map[string]any
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(r.want), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s %s: facts %s, want %s", r.kind, r.facts, b, r.want)
		}
	}
}
