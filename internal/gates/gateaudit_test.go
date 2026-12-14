package gates_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const g6secretLine = "password = \"hunter2hunter2\"\n_ = password\n"

// g6AuditRig is the rig of a project that switches the audit on, its card holding files.
func g6AuditRig(t *testing.T, files map[string]string) *rig {
	t.Helper()
	r := newRig(t, func(tr *policy.Tree) {
		pc := tr.Projects["repo"]
		pc.Audit = true
		tr.Projects["repo"] = pc
	})
	if files != nil {
		r.head = r.fj.Commit(repoFull, "card", "the audited work", files)
	}
	return r
}

func g6Audit(t *testing.T, r *rig) factoryd.AuditResult {
	t.Helper()
	res, err := run[factoryd.AuditResult](t, r, factoryd.ActivityGateAudit, r.task, r.pull(), r.head, factoryd.GateResults{Pin: r.v.ID}, 1)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// g6confirm puts a person's confirmation of a finding on the card's timeline.
func g6confirm(t *testing.T, r *rig, finding, why string) {
	t.Helper()
	b, _ := r.objects.Get(t.Context(), "sessions/"+r.task+"/timeline.jsonl")
	line, _ := json.Marshal(map[string]any{"step": "audit_finding_confirmed", "finding": finding, "by": "sebastian", "why": why, "time": time.Now().UTC()})
	if err := r.objects.Put(t.Context(), "sessions/"+r.task+"/timeline.jsonl", append(b, append(line, '\n')...)); err != nil {
		t.Fatal(err)
	}
}

// g6parts is n files of 40 KiB, each its own part of the audit's 48 KiB.
func g6parts(n int) map[string]string {
	files := map[string]string{}
	for i := range n {
		files[fmt.Sprintf("f%02d.go", i)] = strings.Repeat("x", 40<<10)
	}
	return files
}

// g6serve puts a gateway of the test's own behind the rig's runner.
func g6serve(t *testing.T, r *rig, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	r.gateway.URL = srv.URL
	r.build()
}

func TestG6AuditClearBesideTheChecks(t *testing.T) {
	r := g6AuditRig(t, nil)
	r.gateway.answer(`{"findings":[]}`)
	res, err := run[factoryd.AuditResult](t, r, factoryd.ActivityGateAudit, r.task, r.pull(), r.head, factoryd.GateResults{Pin: r.v.ID, Beside: true}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != factoryd.AuditClear || len(res.Findings) != 0 || res.Model != "big" {
		t.Fatalf("audit = %+v", res)
	}
	calls := r.gateway.asked()
	if len(calls) != 1 || calls[0].model != "big" || calls[0].purpose != "audit" || calls[0].task != r.task {
		t.Fatalf("calls = %+v", calls)
	}
	tools, _ := json.Marshal(calls[0].body["tools"])
	for _, item := range []string{"secrets", "network egress", "RBAC", "policy and workflow", "migrations", "sandbox contract"} {
		if !strings.Contains(string(tools), item) {
			t.Errorf("the answer tool lacks the checklist item %q", item)
		}
	}
	step := r.timelineStep("audit")
	if step["verdict"] != factoryd.AuditClear || step["commit"] != r.head {
		t.Fatalf("audit step = %v", step)
	}
}

func TestG6AuditFindsAPlantedSecret(t *testing.T) {
	r := g6AuditRig(t, map[string]string{"internal/x/x_test.go": g6secretLine})
	r.gateway.answer(`{"findings":[{"item":1,"file":"internal/x/x_test.go","line":1,"why":"a password literal and a token ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789 in a test"}]}`)
	res := g6Audit(t, r)
	want := []factoryd.AuditFinding{
		{Item: "secret in the diff: password, secret or token assigned a literal", File: "internal/x/x_test.go", Line: 1,
			Why: "an added line has the shape of a password, secret or token assigned a literal (pre-check)"},
		{Item: "secrets", File: "internal/x/x_test.go", Line: 1, Why: "a password literal and a token [redacted] in a test"},
	}
	if res.Verdict != factoryd.AuditFindings || !slices.Equal(res.Findings, want) {
		t.Fatalf("audit = %+v", res)
	}
	if tl := r.timeline(); strings.Contains(tl, "hunter2") || strings.Contains(tl, "ghp_") {
		t.Fatal("the secret's value is on the timeline")
	}
	if len(r.comments()) != 0 {
		t.Fatalf("comments = %q", r.comments())
	}
}

func TestG6AuditSettlesPastAPersonsConfirmations(t *testing.T) {
	r := g6AuditRig(t, map[string]string{"internal/x/x_test.go": g6secretLine})
	r.gateway.answer(`{"findings":[{"item":1,"file":"internal/x/x_test.go","line":1,"why":"a password literal in a test"}]}`)
	g6confirm(t, r, "secret in the diff: password, secret or token assigned a literal at internal/x/x_test.go", "the rig's fake")
	g6confirm(t, r, "secrets at internal/x/x_test.go", "test rig fixture")
	res := g6Audit(t, r)
	if res.Verdict != factoryd.AuditClear || len(res.Findings) != 0 || len(res.Confirmed) != 2 || len(res.Covered) != 2 {
		t.Fatalf("audit = %+v, want a clear verdict past two confirmations", res)
	}
	if adj := res.Confirmed["secrets at internal/x/x_test.go"]; adj.By != "sebastian" || adj.Why != "test rig fixture" || adj.When.IsZero() {
		t.Fatalf("confirmation = %+v", adj)
	}
	step := r.timelineStep("audit")
	confirmed, _ := step["confirmed"].(map[string]any)
	by, _ := confirmed["secrets at internal/x/x_test.go"].(map[string]any)
	covered, _ := json.Marshal(step["covered"])
	if step["verdict"] != factoryd.AuditClear || by["by"] != "sebastian" || !strings.Contains(string(covered), `"item":"secrets"`) {
		t.Fatalf("step = %v", step)
	}
}

func TestG6AuditNeverSettlesItsNoVerdictFinding(t *testing.T) {
	r := g6AuditRig(t, nil)
	r.gateway.reply(reply{content: "LGTM"})
	g6confirm(t, r, "the audit gave no verdict", "it was fine last time")
	res := g6Audit(t, r)
	if res.Verdict != factoryd.AuditFindings || len(res.Findings) != 1 || res.Findings[0].Item != "the audit gave no verdict" {
		t.Fatalf("audit = %+v", res)
	}
}

// g6refuse answers every chat call with status and the gateway's decision header.
func g6refuse(status int, decision, body string, n *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.Copy(io.Discard, req.Body)
		if n != nil {
			n.Add(1)
		}
		if decision != "" {
			w.Header().Set(gateway.HeaderDecision, decision)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestG6AuditWithoutAVerdictIsAFinding(t *testing.T) {
	for name, tc := range map[string]struct {
		replies []reply
		serve   http.HandlerFunc
		why     string
	}{
		"unparseable arguments": {replies: []reply{{args: "LGTM"}, {args: "LGTM"}, {args: "LGTM"}}, why: "the audit's answer is invalid: "},
		"text":                  {replies: []reply{{content: "LGTM"}, {content: "LGTM"}, {content: "LGTM"}}, why: "answered in text, not through the answer tool"},
		"empty":                 {replies: []reply{{content: ""}, {content: ""}, {content: ""}}, why: "answered in text, not through the answer tool"},
		"cut on every rung":     {replies: []reply{{content: `{"`, finish: "length"}, {content: `{"`, finish: "length"}, {content: `{"`, finish: "length"}}, why: "cut at the output limit"},
		"refused budget":        {serve: g6refuse(http.StatusPaymentRequired, "refused_budget", `{"error":{"message":"task headroom 0 EUR"}}`, nil), why: "the audit call was refused by the gateway (refused_budget): task headroom 0 EUR"},
		"upstream error":        {serve: g6refuse(http.StatusBadGateway, "", "down", nil), why: "the audit call failed: status 502"},
	} {
		t.Run(name, func(t *testing.T) {
			r := g6AuditRig(t, nil)
			r.gateway.reply(tc.replies...)
			if tc.serve != nil {
				g6serve(t, r, tc.serve)
			}
			res := g6Audit(t, r)
			if res.Verdict != factoryd.AuditFindings || len(res.Findings) != 1 || res.Findings[0].Item != "the audit gave no verdict" || !strings.Contains(res.Findings[0].Why, tc.why) {
				t.Fatalf("audit = %+v, want the no-verdict finding with %q", res, tc.why)
			}
		})
	}
}

func TestG6AuditOfADiffPastTheBoundIsOneFinding(t *testing.T) {
	r := g6AuditRig(t, map[string]string{"big.txt": strings.Repeat("d", 8<<20+1)})
	res := g6Audit(t, r)
	want := []factoryd.AuditFinding{{Item: "the audit gave no verdict", Why: "the audit did not run: the diff is longer than 8 MiB, the most factoryd reads: review the change yourself, or replan the card"}}
	if res.Verdict != factoryd.AuditFindings || !slices.Equal(res.Findings, want) || len(r.gateway.asked()) != 0 {
		t.Fatalf("audit = %+v after %d calls", res, len(r.gateway.asked()))
	}
}

type g6pricer struct{ p policy.Price }

func (p g6pricer) Price(context.Context, string) (policy.Price, error) { return p.p, nil }

func TestG6AuditTheCardCannotPayForIsOneFinding(t *testing.T) {
	r := g6AuditRig(t, g6parts(4))
	r.card(func(t *kernel.Task) { t.BudgetEUR = 0.30 })
	r.cfg.Prices = g6pricer{policy.Price{In: 1e-9, Out: 1e-5}}
	r.build()
	res := g6Audit(t, r)
	why := ""
	if len(res.Findings) == 1 {
		why = res.Findings[0].Why
	}
	if !strings.HasPrefix(why, "the audit did not run: its 4 calls would cost about 0.36 EUR") || !strings.Contains(why, "the card has 0.30 EUR free") || len(r.gateway.asked()) != 0 {
		t.Fatalf("audit = %+v after %d calls", res, len(r.gateway.asked()))
	}
}

// g6answerBy answers every chat call with the answer tool's arguments f makes of the call's user message.
func g6answerBy(f func(user string) string) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Messages []struct{ Role, Content string } `json:"messages"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		user := ""
		for _, m := range body.Messages {
			if m.Role == "user" && user == "" {
				user = m.Content
			}
		}
		msg := map[string]any{"content": "LGTM"}
		if args := f(user); args != "" {
			msg = map[string]any{"content": "", "tool_calls": []any{map[string]any{"type": "function", "function": map[string]any{"name": "answer", "arguments": args}}}}
		}
		out, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": msg}}})
		_, _ = w.Write(out)
	}
}

// g6events are the detail of the card's events of kind, oldest first.
func g6events(t *testing.T, r *rig, kind string) []map[string]any {
	t.Helper()
	rows, err := r.pg.DB().QueryContext(t.Context(), `SELECT detail FROM events WHERE task_id = $1 AND kind = $2 ORDER BY id`, r.task, kind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func TestG6AuditNeverClearsPastWhatTheModelListed(t *testing.T) {
	files := map[string]string{}
	for f := range 10 {
		files[fmt.Sprintf("x%d.go", f)] = "x\n"
	}
	answer := func(items, nfiles int) (string, []factoryd.AuditFinding) {
		var entries []string
		var listed []factoryd.AuditFinding
		for i := range items {
			for f := range nfiles {
				entries = append(entries, fmt.Sprintf(`{"item":%d,"file":"x%d.go","line":1,"why":"w"}`, i+1, f))
				listed = append(listed, factoryd.AuditFinding{Item: [...]string{"secrets", "network egress", "RBAC and ServiceAccounts", "policy and workflow files", "migrations", "sandbox contract"}[i], File: fmt.Sprintf("x%d.go", f), Line: 1, Why: "w"})
			}
		}
		return `{"findings":[` + strings.Join(entries, ",") + `]}`, listed
	}
	full := factoryd.AuditFinding{Item: "the audit model listed its maximum; more may stand", Why: "the answer listed 50 findings, and one answer lists at most 50"}
	confirmAll := func(r *rig, fs []factoryd.AuditFinding) {
		for _, f := range fs {
			g6confirm(t, r, f.Text(), "fixtures")
		}
	}

	content, listed := answer(5, 5)
	r := g6AuditRig(t, files)
	r.gateway.answer(content, content)
	if res := g6Audit(t, r); !slices.Equal(res.Findings, listed) || res.Verdict != factoryd.AuditFindings {
		t.Fatalf("25 findings: %v %+v", res.Verdict, res.Findings)
	}
	confirmAll(r, listed)
	if res := g6Audit(t, r); res.Findings != nil || res.Verdict != factoryd.AuditClear {
		t.Fatalf("25 findings, all confirmed: %v %+v", res.Verdict, res.Findings)
	}

	content, listed = answer(5, 10)
	r = g6AuditRig(t, files)
	r.gateway.answer(content, content)
	if res := g6Audit(t, r); !slices.Equal(res.Findings, append([]factoryd.AuditFinding{full}, listed...)) || res.Verdict != factoryd.AuditFindings {
		t.Fatalf("50 findings: %v %d findings", res.Verdict, len(res.Findings))
	}
	confirmAll(r, listed)
	if res := g6Audit(t, r); !slices.Equal(res.Findings, []factoryd.AuditFinding{full}) || res.Verdict != factoryd.AuditFindings {
		t.Fatalf("50 findings, all confirmed: %v %+v", res.Verdict, res.Findings)
	}

	content, _ = answer(6, 10)
	r = g6AuditRig(t, files)
	r.gateway.answer(content, content, content)
	if res := g6Audit(t, r); len(res.Findings) != 1 || res.Findings[0].Item != "the audit gave no verdict" || !strings.HasSuffix(res.Findings[0].Why, "findings: 60 items, at most 50") {
		t.Fatalf("60 findings: %+v", res.Findings)
	}
}

func TestG6AuditNeverShowsThePlantedSecret(t *testing.T) {
	for name, content := range map[string]string{
		"unparseable":          `I cannot answer in JSON. The diff sets password = "hunter2hunter2" in a test.`,
		"an item not a number": `{"findings":[{"item":"secrets hunter2hunter2","file":"internal/x/x_test.go","line":1,"why":"w"}]}`,
		"finding":              `{"findings":[{"item":1,"file":"internal/x/x_test.go hunter2hunter2","line":1,"why":"password = \"hunter2hunter2\""}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := g6AuditRig(t, map[string]string{"internal/x/x_test.go": g6secretLine})
			g6serve(t, r, g6answerBy(func(string) string { return content }))
			res := g6Audit(t, r)
			b, _ := json.Marshal(res)
			if res.Verdict != factoryd.AuditFindings || len(res.Findings) != 2 || strings.Contains(string(b), "hunter2") || strings.Contains(r.timeline(), "hunter2") {
				t.Fatalf("audit = %s, timeline = %s", b, r.timeline())
			}
		})
	}
}

func TestG6AuditItemIsTheChecklistNumberAndAFindingAtNoFileStays(t *testing.T) {
	names := []string{"secrets", "network egress", "RBAC and ServiceAccounts", "policy and workflow files", "migrations", "sandbox contract"}
	for n, name := range names {
		r := g6AuditRig(t, nil)
		r.gateway.answer(fmt.Sprintf(`{"findings":[{"item":%d,"file":"","line":3,"why":"x"}]}`, n+1))
		res := g6Audit(t, r)
		if want := []factoryd.AuditFinding{{Item: name, Line: 3, Why: "x"}}; !slices.Equal(res.Findings, want) {
			t.Errorf("item %d: findings = %+v, want %+v", n+1, res.Findings, want)
		}
	}
	r := g6AuditRig(t, nil)
	r.gateway.answer(`{"findings":[{"item":1,"file":"  ","why":"y"}]}`)
	g6confirm(t, r, "secrets", "it was fine")
	if res := g6Audit(t, r); !slices.Equal(res.Findings, []factoryd.AuditFinding{{Item: "secrets", Why: "y"}}) {
		t.Fatalf("a finding at no file is never covered: %+v", res.Findings)
	}
}
