package agentdoc_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

var fixtureStart = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

func fixtureAt(m int) time.Time { return fixtureStart.Add(time.Duration(m) * time.Minute) }

// recordAll moved to the pg package with draws_pg_test.go; this copy stays
// for the fixture seeds that still record here.
func recordAll(t *testing.T, s *factoryd.PGStore, events ...kernel.Event) {
	t.Helper()
	for _, e := range events {
		if _, err := s.Record(context.Background(), e); err != nil {
			t.Fatalf("Record %+v: %v", e, err)
		}
	}
}

type fixtureSeed struct {
	store   *factoryd.PGStore
	objects *objects.S3
	ex      *factoryd.FixtureExporter
}

func newFixtureSeed(t *testing.T, id string, issue int64) fixtureSeed {
	t.Helper()
	ctx := context.Background()
	s := pgStore(t, "fixture", `TRUNCATE tasks, events, audit, approval_requests, cases CASCADE`)
	if err := s.CreateTask(ctx, kernel.Task{ID: id, Kind: "agent", BudgetEUR: 5, Status: "running", Repository: "sf/r", IssueNumber: issue,
		Track: "direct", Source: "webhook", CreatedAt: fixtureStart, Objective: "Filter the divide panels by repository."}); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	objects, _ := objectStore(t)
	tree := policy.Tree{Projects: map[string]policy.ProjectConfig{
		"app":   {Repository: "sf/r", Autonomy: policy.AutonomyAutonomous, MergeRule: policy.MergeHuman},
		"other": {Repository: "sf/other", Approvers: []string{"carol"}}}}
	return fixtureSeed{store: s, objects: objects,
		ex: &factoryd.FixtureExporter{Store: s, Objects: objects, Policy: tree, Scrub: redact.New(), Now: func() time.Time { return fixtureAt(60) }}}
}

func (g fixtureSeed) line(t *testing.T, id string, m int, step string, detail map[string]any) {
	t.Helper()
	ctx := context.Background()
	key := "sessions/" + id + "/timeline.jsonl"
	prev, err := g.objects.Get(ctx, key)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("read the timeline: %v", err)
	}
	entry := map[string]any{"time": fixtureAt(m), "step": step}
	maps.Copy(entry, detail)
	raw, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.objects.Put(ctx, key, slices.Concat(prev, raw, []byte("\n"))); err != nil {
		t.Fatalf("append %s: %v", step, err)
	}
}

// session writes a session of attempt from minute from to minute to.
func (g fixtureSeed) session(t *testing.T, id string, attempt, from, to int, outcome, commit, summary string) {
	t.Helper()
	sid := "s" + string(rune('0'+attempt))
	g.line(t, id, from, "session_start", map[string]any{"session": sid, "model": "factory/small", "attempt": attempt})
	if commit != "" {
		g.line(t, id, to, "pushed", map[string]any{"session": sid, "commit": commit})
	}
	g.line(t, id, to, "session_end", map[string]any{"session": sid, "model": "factory/small", "attempt": attempt, "outcome": outcome,
		"summary": summary, "started": fixtureRFC3339(fixtureAt(from))})
}

// The export of a seeded card of three sessions equals its golden. The golden carries the audit
// rows, the review, the checks, a resolved session-cap case, the costs, the agent times and the
// budget the seed implies.
func TestExportFixtureOfASeededCardEqualsItsGolden(t *testing.T) {
	ctx := context.Background()
	g := newFixtureSeed(t, "t-fx", 1410)
	if _, err := g.store.DB().ExecContext(ctx, `INSERT INTO audit (task_id, decision, reason, kind, tool, call_cost_eur, ts) VALUES
		('t-fx', 'allowed', '', 'agent', '', 0.40, '2026-11-01 00:02:00Z'),
		('t-fx', 'allowed', '', 'agent', '', 0.35, '2026-11-01 00:05:00Z'),
		('t-fx', 'allowed', '', 'agent', '', 0.20, '2026-11-01 00:22:00Z'),
		('t-fx', 'allowed', '', 'agent', '', 0.50, '2026-11-01 00:31:00Z'),
		('t-fx', 'allowed', '', 'agent', '', 0.25, '2026-11-01 00:35:00Z'),
		('t-fx', 'allowed', '', 'agent', '', 0.25, '2026-11-01 00:40:00Z')`); err != nil {
		t.Fatalf("seed audit: %v", err)
	}
	g.session(t, "t-fx", 1, 1, 11, "pushed", "1111111", "first push")
	g.line(t, "t-fx", 12, "model_review", map[string]any{"pr": 3, "commit": "1111111", "model": "factory/big", "verdict": "concerns",
		"summary": "two findings", "findings": []string{findingA, findingB}, "round": 1})
	g.line(t, "t-fx", 13, "checks", map[string]any{"commit": "1111111", "state": "failure", "findings": []string{"go test failed"}})
	g.line(t, "t-fx", 14, "checkin", map[string]any{"round": 1, "decision": "handover", "reason_kind": "findings", "reason": "two findings stand",
		"verdicts": map[string]any{findingA: map[string]any{"state": "confirmed"}, findingB: map[string]any{"state": "dropped", "evidence": "x.go:1 at head: guarded"}},
		"record":   map[string]any{"session": "ck1", "parent_session": "s1", "moment": "review", "decision": "handover"}})
	g.session(t, "t-fx", 2, 20, 25, "no_push", "", "no change made")
	g.session(t, "t-fx", 3, 30, 42, "pushed", "3333333", "second push")
	g.line(t, "t-fx", 43, "checks", map[string]any{"commit": "3333333", "state": "success", "findings": []string{}})
	spec, err := json.Marshal(factoryd.MergeSpec{HeadSHA: "1111111", FailedTests: []factoryd.FailedTest{{Test: "TestA", Package: "pkg/a", Kind: "failed"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.store.OpenApproval(ctx, factoryd.ApprovalRequest{Kind: factoryd.ApprovalMerge, TaskID: "t-fx", Project: "sf/r", PRNumber: 3, Spec: spec}); err != nil {
		t.Fatalf("OpenApproval: %v", err)
	}
	c, _, err := g.store.OpenCase(ctx, factoryd.Case{TaskID: "t-fx", Repository: "sf/r", Kind: factoryd.CaseSessionCap, StateKey: "attempts 3 of 3",
		Problem: "The card used its 3 sessions.", Facts: map[string]any{"attempts": 3, "cap": 3}})
	if err != nil {
		t.Fatalf("OpenCase: %v", err)
	}
	detail := map[string]any{"pool": true, "rung": 3, "case_id": c.ID}
	if err := g.store.ResolveCase(ctx, c.ID, factoryd.CaseResolution{By: "sebastian", Rung: 3, Action: factoryd.ActExtend, Args: map[string]any{"sessions": 1, "answer": "extend it by one"}, Reason: "the third attempt was close"},
		&factoryd.CaseDraw{Rung: 3, Extend: policy.Draw{Sessions: 1}, FundEUR: 1.5, PolicyCeiling: 10,
			Event: kernel.Event{Repository: "sf/r", TaskID: "t-fx", IssueNumber: 1410, Actor: "sebastian", Via: kernel.ViaConsole, Detail: detail}},
		&factoryd.CaseStep{Rung: 3, Actor: "sebastian", Decision: factoryd.ActExtend, Grounds: "one more session", Outcome: factoryd.StepResolved}, nil); err != nil {
		t.Fatalf("ResolveCase: %v", err)
	}
	recordAll(t, g.store, kernel.Event{Repository: "sf/r", TaskID: "t-fx", IssueNumber: 1410, Kind: kernel.EventSessionGranted, Actor: "sebastian", Via: kernel.ViaConsole,
		At: fixtureAt(50), Detail: map[string]any{"action": factoryd.ActExtend, "case_id": c.ID, "answer": "one more session, 1.50 EUR"}})

	got, err := g.ex.Export(ctx, "sf/r", 1410)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	body, err := got.JSON()
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "fixtures", "export-three-sessions.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, want) {
		t.Fatalf("the export differs from its golden:\n%s", body)
	}
	path := filepath.Join(t.TempDir(), "f.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := factoryd.LoadFixture(path)
	if err != nil {
		t.Fatalf("LoadFixture: %v", err)
	}
	if !reflect.DeepEqual(loaded, got) {
		t.Fatalf("the loaded fixture differs from the export:\nloaded %+v\nexport %+v", loaded, got)
	}
}

// extra creates another card of the seed's database.
func (g fixtureSeed) extra(t *testing.T, task kernel.Task) {
	t.Helper()
	task.Kind, task.Status, task.Repository, task.CreatedAt = "agent", cmp.Or(task.Status, "running"), "sf/r", fixtureStart
	task.Track, task.Source = cmp.Or(task.Track, "direct"), cmp.Or(task.Source, "webhook")
	if err := g.store.CreateTask(context.Background(), task); err != nil {
		t.Fatalf("CreateTask %s: %v", task.ID, err)
	}
}

func (g fixtureSeed) event(t *testing.T, id string, issue int64, m int, kind, actor, via string, detail map[string]any) {
	t.Helper()
	recordAll(t, g.store, kernel.Event{Repository: "sf/r", TaskID: id, IssueNumber: issue, Kind: kind, Actor: actor, Via: via, At: fixtureAt(m), Detail: detail})
}

func (g fixtureSeed) export(t *testing.T, issue int64) (factoryd.Fixture, string) {
	t.Helper()
	got, err := g.ex.Export(context.Background(), "sf/r", issue)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	body, err := got.JSON()
	if err != nil {
		t.Fatal(err)
	}
	return got, string(body)
}

// Every text path the export carries is scrubbed and sanitized. A URL with userinfo and a
// bearer value sit in each source and leave masked and defanged, and a path that copies its
// text raw leaves its own marker unmasked.
func TestExportFixtureMasksEveryTextPath(t *testing.T) {
	ctx := context.Background()
	g := newFixtureSeed(t, "t-lk", 1420)
	n := 0
	canary := func() string {
		n++
		return fmt.Sprintf("https://user:pass@h%d.example.org/x Authorization: Bearer abc123def456 Ｂｅａｒｅｒ wide789ghi012 Ａｕｔｈｏｒｉｚａｔｉｏｎ: ｔｏｋｅｎ ｗｉｄｅ０１２３４５６７８９ａｂｃｄｅｆ", n)
	}
	g.extra(t, kernel.Task{ID: "t-plan", IssueNumber: 1400, Track: "plan", Source: "webhook"})
	if _, err := g.store.DB().ExecContext(ctx, `UPDATE tasks SET plan_name = $1 WHERE id = 't-plan'`, canary()); err != nil {
		t.Fatal(err)
	}
	if _, err := g.store.DB().ExecContext(ctx, `UPDATE tasks SET source = 'plan', parent_task = 't-plan' WHERE id = 't-lk'`); err != nil {
		t.Fatal(err)
	}
	g.extra(t, kernel.Task{ID: "t-dep", IssueNumber: 1401, Status: "closed"})
	if err := g.store.AddTaskDeps(ctx, "t-lk", []string{"t-dep"}); err != nil {
		t.Fatal(err)
	}
	g.event(t, "t-dep", 1401, 5, kernel.EventTaskEnded, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"reason": canary()})

	g.session(t, "t-lk", 1, 1, 11, "no_push", "", canary())
	g.line(t, "t-lk", 12, factoryd.StepProviderRefused, map[string]any{"status": "429", "reason": canary(), "backoff_s": 30})
	g.line(t, "t-lk", 13, "model_review", map[string]any{"commit": "c1", "verdict": "concerns", "findings": []string{canary()}, "round": 1})
	g.line(t, "t-lk", 14, "audit", map[string]any{"commit": "c1", "verdict": "findings", "findings": []factoryd.AuditFinding{{Item: canary()}}})
	g.line(t, "t-lk", 15, "gate_criteria", map[string]any{"commit": "c1", "verdict": "", "findings": []string{canary()}, "start_failed": canary()})
	g.line(t, "t-lk", 16, "checks", map[string]any{"commit": "c1", "state": "failure", "findings": []string{canary()}})
	g.line(t, "t-lk", 17, "checkin", map[string]any{"decision": "handover", "reason_kind": "findings", "reason": canary(),
		"record": map[string]any{"parent_session": "s1", "moment": "review"}})
	spec, err := json.Marshal(factoryd.MergeSpec{HeadSHA: "c1", FailedTests: []factoryd.FailedTest{{Job: canary(), Test: canary(), Package: canary(), Kind: canary()}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.store.OpenApproval(ctx, factoryd.ApprovalRequest{Kind: factoryd.ApprovalMerge, TaskID: "t-lk", Project: "sf/r", PRNumber: 3, Spec: spec}); err != nil {
		t.Fatal(err)
	}
	g.event(t, "t-lk", 1420, 20, kernel.EventModelReview, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"commit": "c2", "reviewed": false, "reason": canary()})
	g.event(t, "t-lk", 1420, 21, kernel.EventGateAudit, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"commit": "c2", "ran": false, "reason": canary()})
	g.event(t, "t-lk", 1420, 22, kernel.EventQuestionAsked, kernel.FactoryDecider, kernel.ViaFactoryd,
		map[string]any{"ask": canary(), "why": canary(), "recommendation": canary(), "reason": canary(), "case_kind": "other"})
	c, _, err := g.store.OpenCase(ctx, factoryd.Case{TaskID: "t-lk", Repository: "sf/r", Kind: factoryd.CaseOther, StateKey: canary(), Problem: canary(),
		Facts: map[string]any{"nested": map[string]any{"list": []any{canary()}}, canary(): "key"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.store.ResolveCase(ctx, c.ID, factoryd.CaseResolution{By: "sebastian", Rung: 2, Action: "answer", Args: map[string]any{"note": canary()}, Reason: canary()}, nil,
		&factoryd.CaseStep{Rung: 2, Actor: "sebastian", Found: canary(), Decision: canary(), Grounds: canary(), Outcome: factoryd.StepResolved}, nil); err != nil {
		t.Fatal(err)
	}
	g.event(t, "t-lk", 1420, 30, kernel.EventQuestionAnswered, "sebastian", kernel.ViaChat, map[string]any{"case_id": c.ID, "answer": canary()})
	g.event(t, "t-lk", 1420, 31, kernel.EventCardClosed, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"reason": canary()})

	_, body := g.export(t, 1420)
	for _, leak := range []string{"user:pass", "abc123def456", "wide789ghi012", "wide0123456789abcdef", "https://"} {
		if strings.Contains(body, leak) {
			t.Fatalf("the export holds %q:\n%s", leak, body)
		}
	}
	for i := 1; i <= n; i++ {
		if want := fmt.Sprintf("hxxps://[redacted]@h%d.example.org/[path]", i); !strings.Contains(body, want) {
			t.Errorf("no text of the export holds %q: the path of source %d does not mask its text", want, i)
		}
	}
	if got := strings.Count(body, "Bearer [redacted]"); got < 2*n {
		t.Errorf("%d masked bearer values, want at least %d", got, 2*n)
	}
	if got := strings.Count(body, "Authorization: token [redacted]"); got < n {
		t.Errorf("%d masked token headers, want at least %d", got, n)
	}
}

// A shape of a person or of an inside host that the mask does not know
// fails the export; the error names the JSON path and the class, not the
// text.
func TestExportFixtureRefusesWhatLooksPersonal(t *testing.T) {
	for _, tc := range []struct {
		name, problem, class, path, value string
		facts                             map[string]any
	}{
		{"email", "write to mia.keller@corp.example", "an email address", "$.cases[0].problem", "mia.keller", nil},
		{"mention", "thanks @dave77", "an @mention", "$.cases[0].problem", "dave77", nil},
		{"key", "x", "an email address", "$.cases[0].facts{key}", "zed", map[string]any{"zed@corp.example": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newFixtureSeed(t, "t-sh", 1440)
			if _, _, err := g.store.OpenCase(context.Background(), factoryd.Case{TaskID: "t-sh", Repository: "sf/r", Kind: factoryd.CaseOther, StateKey: "k", Problem: tc.problem, Facts: tc.facts}); err != nil {
				t.Fatal(err)
			}
			_, err := g.ex.Export(context.Background(), "sf/r", 1440)
			if err == nil || !strings.Contains(err.Error(), tc.class) || !strings.Contains(err.Error(), tc.path) || strings.Contains(err.Error(), tc.value) {
				t.Fatalf("Export = %v, want a refusal naming %s at %s and no part of the value %q", err, tc.class, tc.path, tc.value)
			}
		})
	}
}

// The review and the audit that never ran leave only their fact rows. The gates hold them with
// the reason, the finished ones with the verdict and the findings of their timeline lines, and
// an audit that gave no verdict is no finding. The gates sort by time.
func TestExportFixtureReadsGatesFromFactRows(t *testing.T) {
	g := newFixtureSeed(t, "t-gt", 1450)
	g.line(t, "t-gt", 10, "model_review", map[string]any{"commit": "c1", "verdict": "concerns", "findings": []string{findingA}, "round": 1})
	g.line(t, "t-gt", 11, "audit", map[string]any{"commit": "c1", "verdict": "findings", "findings": []factoryd.AuditFinding{{Item: "x lacks y"}}})
	g.line(t, "t-gt", 30, "audit", map[string]any{"commit": "c3", "verdict": "findings", "findings": []factoryd.AuditFinding{{Item: "the audit gave no verdict"}}})
	g.event(t, "t-gt", 1450, 10, kernel.EventModelReview, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"commit": "c1", "round": 1, "reviewed": true, "verdict": "concerns"})
	g.event(t, "t-gt", 1450, 11, kernel.EventGateAudit, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"commit": "c1", "ran": true, "verdict": "findings"})
	g.event(t, "t-gt", 1450, 20, kernel.EventModelReview, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"commit": "c2", "round": 1, "reviewed": false, "reason": "the card's budget refused the call"})
	g.event(t, "t-gt", 1450, 21, kernel.EventGateAudit, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"commit": "c2", "ran": false, "reason": "the provider refused: 429"})
	got, _ := g.export(t, 1450)
	want := []factoryd.FixtureGate{
		{Head: "c1", Gate: "review", Verdict: "concerns", Findings: []factoryd.FixtureFinding{{Text: findingA, ID: idA}}},
		{Head: "c1", Gate: "audit", Verdict: "findings", Findings: []factoryd.FixtureFinding{{Text: "x lacks y", ID: "ba0337192d0a"}}},
		{Head: "c2", Gate: "review", Findings: []factoryd.FixtureFinding{}, NotRun: "the card's budget refused the call"},
		{Head: "c2", Gate: "audit", Findings: []factoryd.FixtureFinding{}, NotRun: "the provider refused: 429"},
		{Head: "c3", Gate: "audit", Findings: []factoryd.FixtureFinding{}, NotRun: "the audit gave no verdict"},
	}
	if !reflect.DeepEqual(got.Gates, want) {
		t.Fatalf("gates = %+v\nwant %+v", got.Gates, want)
	}
}

// Every answer kind of the codebase is an answer with its own action when the row names none.
// A merge decision, a plan decision or a close names the kind of the approval request it
// settles, and a board close or an answer with no ask has no kind. The role follows the actor.
func TestExportFixtureNamesAnApprovalDecisionsRequestKind(t *testing.T) {
	ctx := context.Background()
	g := newFixtureSeed(t, "t-an", 1460)
	g.event(t, "t-an", 1460, 10, kernel.EventQuestionAnswered, "sebastian", kernel.ViaChat, map[string]any{"answer": "yes"})
	g.event(t, "t-an", 1460, 14, kernel.EventApprovalRequested, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"kind": factoryd.ApprovalMerge, "pr": 3})
	g.event(t, "t-an", 1460, 20, kernel.EventMergeApproved, "sebastian", kernel.ViaConsole, map[string]any{"pr": 3})
	g.event(t, "t-an", 1460, 24, kernel.EventApprovalRequested, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"kind": factoryd.ApprovalMerge, "pr": 4})
	g.event(t, "t-an", 1460, 30, kernel.EventMergeDenied, "sebastian", kernel.ViaConsole, map[string]any{"pr": 4})
	g.event(t, "t-an", 1460, 34, kernel.EventApprovalRequested, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"kind": factoryd.ApprovalPlan})
	g.event(t, "t-an", 1460, 36, kernel.EventPlanChangesRequested, "sebastian", kernel.ViaConsole, map[string]any{"reason": "split it"})
	g.event(t, "t-an", 1460, 38, kernel.EventCardClosed, "sebastian", kernel.ViaConsole, map[string]any{"note": "superseded"})
	g.event(t, "t-an", 1460, 44, kernel.EventApprovalRequested, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"kind": factoryd.ApprovalMerge, "pr": 5})
	g.event(t, "t-an", 1460, 50, kernel.EventCardClosed, "sebastian", kernel.ViaConsole, map[string]any{"note": "closed"})
	if _, err := g.store.DB().ExecContext(ctx, `DELETE FROM cases WHERE task_id = 't-an'`); err != nil {
		t.Fatal(err)
	}
	got, _ := g.export(t, 1460)
	want := []factoryd.FixtureAnswer{
		{AtS: 600, By: factoryd.RoleProjectAgent, Action: kernel.EventQuestionAnswered, Args: map[string]any{}, Note: "yes"},
		{AtS: 1200, By: factoryd.RoleHuman, CaseKind: "merge_approval", Action: kernel.EventMergeApproved, Args: map[string]any{}},
		{AtS: 1800, By: factoryd.RoleHuman, CaseKind: "merge_approval", Action: kernel.EventMergeDenied, Args: map[string]any{}},
		{AtS: 2160, By: factoryd.RoleHuman, CaseKind: "plan_confirmation", Action: kernel.EventPlanChangesRequested, Args: map[string]any{}, Note: typed("split it")},
		{AtS: 2280, By: factoryd.RoleHuman, Action: kernel.EventCardClosed, Args: map[string]any{}, Note: typed("superseded")},
		{AtS: 3000, By: factoryd.RoleHuman, Action: kernel.EventCardClosed, Args: map[string]any{}, Note: typed("closed")},
	}
	if !reflect.DeepEqual(got.Answers, want) {
		t.Fatalf("answers = %+v\nwant %+v", got.Answers, want)
	}
}

// The export reads through a connection that cannot write: it opens no
// migration (an empty database stays empty) and gives the same fixture as a
// read-write store; a write or a schema change through it fails.
func TestExportFixtureRunsReadOnly(t *testing.T) {
	ctx := context.Background()
	g := newFixtureSeed(t, "t-ro", 1470)
	g.session(t, "t-ro", 1, 1, 11, "pushed", "1111111", "done")
	ro, err := factoryd.OpenStoreReadOnly(ctx, schematest.DSN(t, "fixture"))
	if err != nil {
		t.Fatalf("OpenStoreReadOnly: %v", err)
	}
	defer ro.Close()
	ex := *g.ex
	ex.Store = ro
	viaRO, err := ex.Export(ctx, "sf/r", 1470)
	if err != nil {
		t.Fatalf("Export through the read-only store: %v", err)
	}
	if viaRW, _ := g.export(t, 1470); !reflect.DeepEqual(viaRO, viaRW) {
		t.Fatalf("the read-only export differs:\n%+v\n%+v", viaRO, viaRW)
	}
	for _, stmt := range []string{`UPDATE tasks SET status = 'done'`, `CREATE TABLE fixture_ddl (x int)`, `INSERT INTO events (repository, kind) VALUES ('r', 'k')`} {
		if _, err := ro.DB().ExecContext(ctx, stmt); err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Errorf("%s through the read-only store = %v, want a read-only refusal", stmt, err)
		}
	}
	empty, err := factoryd.OpenStoreReadOnly(ctx, schematest.DSN(t, "fixture_empty"))
	if err != nil {
		t.Fatalf("OpenStoreReadOnly of an empty database: %v", err)
	}
	defer empty.Close()
	var tables int
	if err := empty.DB().QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_schema = 'public'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("an empty database holds %d tables (%v) after the read-only open, want 0: no migration ran", tables, err)
	}
}

func TestLoadFixtureRefusesWhatTheFormatDoesNotHave(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tc := range []struct{ name, body, want string }{
		{"typo", `{"scritp": {}}`, "scritp"},
		{"nested", `{"script": {"rung1": [{"case_kind": "session_cap", "anwser": {}}]}}`, "anwser"},
		{"tool", `{"script": {"rung2": [{"case_kind": "session_cap", "answer": {"tool": "shout", "args": {}}}]}}`, "shout"},
		{"two", `{} {}`, "more than one"},
		{"stray", `{} }`, "more than one"},
		{"rung", `{"expect": {"resolved_by_rung": [4]}}`, "resolved_by_rung 4"},
		{"count", `{"expect": {"sessions": -1}}`, "negative"},
		{"humans", `{"expect": {"human_cases": -1}}`, "negative"},
	} {
		if _, err := factoryd.LoadFixture(write(tc.name+".json", tc.body)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("LoadFixture of %s = %v, want an error naming %q", tc.name, err, tc.want)
		}
	}
	ok := `{"script": {"rung1": [{"case_kind": "session_cap", "answer": {"decision": "extend"}}], "rung2": [{"case_kind": "session_cap", "answer": {"tool": "attach_analysis", "args": {}}}]}, "expect": {"resolved_by_rung": [1, -1], "sessions": 1, "human_cases": 0, "face": []}}`
	f, err := factoryd.LoadFixture(write("ok.json", ok))
	if err != nil || f.Expect == nil || !reflect.DeepEqual(f.Expect.ResolvedByRung, []int{1, factoryd.ResolvedOpen}) {
		t.Fatalf("LoadFixture of a hand-written script = %+v, %v", f.Expect, err)
	}
	if f, err := factoryd.LoadFixture(write("none.json", `{}`)); err != nil || f.Expect != nil {
		t.Fatalf("a fixture with no expect = %+v, %v; want expect nil, an authored zero is another value", f.Expect, err)
	}
}

// Each login of the card's records is masked wherever a text names it, whichever record names
// the login: the policy's approvers, the card's author, the actor of an event, and the rung 2
// actor of a case's resolution and of its step.
func TestExportFixtureMasksLoginsFromEverySource(t *testing.T) {
	ctx := context.Background()
	g := newFixtureSeed(t, "t-lg", 1490)
	g.ex.Policy.Projects = nil
	g.ex.Policy.Document.Approvers = []string{"dora"}
	if _, err := g.store.DB().ExecContext(ctx, `UPDATE tasks SET author = 'frank' WHERE id = 't-lg'`); err != nil {
		t.Fatal(err)
	}
	g.event(t, "t-lg", 1490, 5, kernel.EventCardCommented, "erin", kernel.ViaConsole, map[string]any{})
	c, _, err := g.store.OpenCase(ctx, factoryd.Case{TaskID: "t-lg", Repository: "sf/r", Kind: factoryd.CaseOther, StateKey: "k", Problem: "dora erin frank gina hank"})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.store.ResolveCase(ctx, c.ID, factoryd.CaseResolution{By: "gina", Rung: 2, Action: "answer"}, nil,
		&factoryd.CaseStep{Rung: 2, Actor: "hank", Outcome: factoryd.StepResolved}, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := g.export(t, 1490)
	if p := got.Cases[0].Problem; p != "human human human human human" {
		t.Fatalf("problem = %q, want every login masked", p)
	}
}

func fixtureError(t *testing.T, g fixtureSeed, issue int64) string {
	t.Helper()
	_, err := g.ex.Export(context.Background(), "sf/r", issue)
	if err == nil {
		t.Fatal("Export = nil, want a refusal")
	}
	return err.Error()
}

// A host named in a regular expression, with its separators escaped, goes
// as the plain host does, the escaped port with it.
func TestExportFixtureMasksEscapedHosts(t *testing.T) {
	g := newFixtureSeed(t, "t-eh", 1561)
	g.ex.Hosts = []string{"forgejo-http.forgejo.svc.cluster.local", "git.corp.example"}
	g.session(t, "t-eh", 1, 1, 2, "no_push", "",
		`want ^forgejo\-http\.forgejo\.svc\.cluster\.local\:3000$ and forgejo\-http\.forgejo\.svc\.cluster\.local, `+
			`git\.corp\.example:443 and Git\.Corp\.Example`)
	got, body := g.export(t, 1561)
	want := "want ^host.example$ and host.example, host.example and host.example"
	if s := got.Sessions[0].Summary; s != want {
		t.Fatalf("summary = %q\nwant %q", s, want)
	}
	for _, leak := range []string{"forgejo", "corp"} {
		if strings.Contains(strings.ToLower(body), leak) {
			t.Errorf("the export holds %q:\n%s", leak, body)
		}
	}
}

// IPv6 addresses, a user at an IP, a URL on an IP host and a configured host with no scheme go
// whole. A URL on a public host keeps its host and loses its path, query and fragment, and a
// full-width login is the login.
func TestExportFixtureMasksTheRestOfTheLeakProbe(t *testing.T) {
	g := newFixtureSeed(t, "t-lp", 1570)
	g.ex.Hosts = []string{"git.corp.example"}
	g.ex.Repositories = []string{"sf/factory-config"}
	g.ex.Policy.Document.Approvers = []string{"sebastian"}
	pub := "github.com/" + "sebastianrueckerai/ai-software-factory-code"
	g.session(t, "t-lp", 1, 1, 2, "no_push", "",
		"fd00::1 and [2a01:4f8:c0c:1234::1]:443 at 12:30:45; ssh hans@10.0.0.5; http://10.0.0.5:8080/hans-mueller/payroll; "+
			"git.corp.example/hans-mueller/payroll/issues/2; https://grafana.acme-corp.de/d/abc; https://"+pub+"/pulls/1 and "+pub+"; "+
			"ｓｅｂａｓｔｉａｎ approved sf/factory-config; "+
			"sebastian@example.com, 99+nobody@users.noreply.github.com, git@github.com:sebastian/x.git; "+
			"ssh hans@2a01:4f8::1 and hans@[2a01:4f8::1]; https://grafana.acme-corp.de?orgId=1&var-user=hans-mueller#panel-2 and https://grafana.acme-corp.de#hans-mueller; "+
			"https://git.corp.example?user=hans-mueller; git@git.corp.example:hans/x.git; https://"+pub+"-private/issues/1 and https://"+pub+"x/y; clone https://"+pub+".git.")
	got, _ := g.export(t, 1570)
	want := "2001:db8::1 and [2001:db8::1]:443 at 12:30:45; ssh user@192.0.2.1; host.example; host.example; " +
		"hxxps://grafana[.]acme-corp[.]de/[path]; hxxps://github[.]com/" + "sebastianrueckerai/ai-software-factory-code" + "/pulls/1 and " + pub + "; human approved owner/repo-1; " +
		"human@example.invalid, human@example.invalid, [git remote]; " +
		"ssh user@2001:db8::1 and user@[2001:db8::1]; hxxps://grafana[.]acme-corp[.]de/[path] and hxxps://grafana[.]acme-corp[.]de/[path]; " +
		"host.example; [git remote]; hxxps://github[.]com/[path] and hxxps://github[.]com/[path]; clone hxxps://github[.]com/" + "sebastianrueckerai/ai-software-factory-code" + ".git."
	if s := got.Sessions[0].Summary; s != want {
		t.Fatalf("summary = %q\nwant %q", s, want)
	}
}

// Each refusal names the export's own list that clears it, never the policy's approvers. An
// unknown login or mail domain goes into FIXTURE_MASK and is masked, and a code annotation goes
// into FIXTURE_KEEP and stays.
func TestExportFixtureRefusalsClearOnTheirNamedList(t *testing.T) {
	for _, tc := range []struct {
		name, text, list, want string
		act                    func(*factoryd.FixtureExporter)
	}{
		{"email by login", "mail mia@corp.example", "FIXTURE_MASK", "mail human@example.invalid",
			func(e *factoryd.FixtureExporter) { e.Mask = []string{"mia"} }},
		{"email by dotted login", "mail mia.keller@corp.example", "FIXTURE_MASK", "mail human@example.invalid",
			func(e *factoryd.FixtureExporter) { e.Mask = []string{"mia.keller"} }},
		{"email by mail domain", "mail mia@corp.example, see corp.example/x", "FIXTURE_MASK", "mail human@example.invalid, see host.example",
			func(e *factoryd.FixtureExporter) { e.Mask = []string{"corp.example"} }},
		{"mention by login", "thanks @dave77", "FIXTURE_MASK", "thanks @human",
			func(e *factoryd.FixtureExporter) { e.Mask = []string{"dave77"} }},
		{"annotation kept", "added @Override to run, and @override", "FIXTURE_KEEP", "added @Override to run, and @override",
			func(e *factoryd.FixtureExporter) { e.Keep = []string{"Override"} }},
		{"decorator kept", "added a @pytest.fixture", "FIXTURE_KEEP", "added a @pytest.fixture",
			func(e *factoryd.FixtureExporter) { e.Keep = []string{"pytest"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newFixtureSeed(t, "t-ca", 1580)
			g.session(t, "t-ca", 1, 1, 2, "no_push", "", tc.text)
			g.ex.Policy.Projects = nil
			msg := fixtureError(t, g, 1580)
			if !strings.Contains(msg, tc.list) || strings.Contains(msg, "approver") {
				t.Fatalf("refusal %q, want it to name %s and no approver", msg, tc.list)
			}
			tc.act(g.ex)
			got, err := g.ex.Export(context.Background(), "sf/r", 1580)
			if err != nil {
				t.Fatalf("Export with %s set = %v, want it to pass", tc.list, err)
			}
			if s := got.Sessions[0].Summary; s != tc.want {
				t.Fatalf("summary = %q, want %q", s, tc.want)
			}
		})
	}
}

// The policy gate's class on a head comes out as a gate row, from the
// timeline's approval request: the replay serves it per head.
func TestExportFixtureCarriesTheRiskClassOfAnApprovedHead(t *testing.T) {
	g := newFixtureSeed(t, "t-pc", 1564)
	g.session(t, "t-pc", 1, 1, 11, "pushed", "1111111", "first push")
	g.line(t, "t-pc", 12, "approval_requested", map[string]any{"approval": 4, "pr": 3, "commit": "1111111", "class": "migration"})
	got, _ := g.export(t, 1564)
	want := []factoryd.FixtureGate{{Head: "1111111", Gate: "policy", Verdict: "migration", Findings: []factoryd.FixtureFinding{}}}
	if !reflect.DeepEqual(got.Gates, want) {
		t.Fatalf("gates = %+v, want %+v", got.Gates, want)
	}
}

const (
	findingA = "metricDivideReplans lacks e.repository = $1"
	findingB = "metricDividePlansByRounds lacks e.repository = $1"
	idA      = "d13e822977d1"
)

func fixtureRFC3339(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func written(author, s string) string {
	if s == "" {
		return ""
	}
	return fmt.Sprintf("[written by %s, %d bytes]", author, len(s))
}

func typed(s string) string { return written("a person", s) }
