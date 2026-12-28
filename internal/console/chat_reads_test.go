package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// readsTimeline is t-r's timeline as factoryd writes it: one session that
// pushed c0ffee1, two checks runs (the newest 1/2), two model reviews and
// an audit.
const readsTimeline = `{"step":"session_start","time":"2026-10-11T09:00:00Z","session":"s-1","attempt":1,"model":"small"}
{"step":"checks","time":"2026-10-11T09:20:00Z","started":"2026-10-11T09:15:00Z","commit":"c0ffee0","state":"failure","jobs":[{"name":"test","status":"failure","run_s":58}]}
{"step":"model_review","time":"2026-10-11T09:21:00Z","started":"2026-10-11T09:20:00Z","commit":"c0ffee0","verdict":"concerns","summary":"the cache leaks","findings":["cache.go: evict","cache.go: bound","cache_test.go: test"],"round":1}
{"step":"pushed","time":"2026-10-11T09:40:00Z","session":"s-1","branch":"factory/t-r","commit":"c0ffee1"}
{"step":"session_end","time":"2026-10-11T09:40:01Z","session":"s-1","attempt":1,"outcome":"pushed","started":"2026-10-11T09:00:00Z","commit":"c0ffee1"}
{"step":"checks","time":"2026-10-11T09:45:00Z","started":"2026-10-11T09:41:00Z","commit":"c0ffee1","state":"failure","jobs":[{"name":"test","status":"success","run_s":61,"queue_s":3},{"name":"vet","status":"failure","run_s":12},{"name":"deploy","status":"skipped","run_s":0}]}
{"step":"model_review","time":"2026-10-11T09:46:00Z","started":"2026-10-11T09:45:00Z","commit":"c0ffee1","verdict":"concerns","summary":"the key ignores the tenant","findings":["cache.go:12: key the entries by tenant","cache_test.go: add a test of two tenants"],"note":"read in one part","round":2}
{"step":"audit","time":"2026-10-11T09:47:00Z","started":"2026-10-11T09:46:00Z","commit":"c0ffee1","verdict":"clear"}
`

// newReadsRig is the chat rig with what the reads read. Plan card t-p #20
// holds revision 1 of three cards, accept a draft with its brief, of
// which api is filed as #21 t-c1
// (running, three sessions spent of its cap of four) and web as #22 t-c2
// (waiting on #21, after #19 t-d, done); t-r #11 has spent 1.23 of
// 5.00 EUR and one session, and its pull request #9 the timeline
// readsTimeline.
func newReadsRig(t *testing.T) (*rig, *chatGateway) {
	r, _, g := newChatRig(t)
	plan, err := json.Marshal(plans.Plan{Summary: "An API, then its web UI.", Cards: []plans.PlanCard{
		{Key: "api", Role: "foundation", Title: "API layer"},
		{Key: "web", Role: "feature", Title: "Web UI", DependsOn: []string{"api"}},
		{Key: "accept", Role: "integration", Title: "Acceptance tests", Brief: "# Prove the shortener\n\nTurn the spec's checks into tests under acceptance/.\n",
			Acceptance: []plans.PlanItem{{Text: "go test ./acceptance passes against a fresh server"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	r.patch(t, "t-r", `budget_eur = $2, spent_eur = $3, attempts = $4`, 5, 1.23, 1)
	for _, k := range []kernel.Task{
		{ID: "t-p", Status: "done", Track: policy.TrackPlan, Process: "spec", IssueNumber: 20, Objective: "Build the link shortener."},
		{ID: "t-d", Status: "done", IssueNumber: 19, Objective: "Add the schema."},
		{ID: "t-c1", Status: "running", Gate: gateresults.GateSession, Track: policy.TrackDirect, Process: "maintenance", IssueNumber: 21,
			Source: kernel.SourcePlan, Parent: "t-p", PlanKey: "api", BudgetEUR: 2, SpentEUR: 0.5,
			Usage: kernel.TaskUsage{Attempts: 3, ExtraAttempts: 1}, Objective: "Build the API."},
		{ID: "t-c2", Status: "waiting-deps", Track: policy.TrackDirect, Process: "maintenance", IssueNumber: 22,
			Source: kernel.SourcePlan, Parent: "t-p", PlanKey: "web", BudgetEUR: 2, Objective: "Build the web UI."},
	} {
		k.Kind, k.Repository = "agent", "sf/code"
		bt := cardfaces.BoardTask{Task: k}
		if k.ID == "t-c2" {
			bt.Dependencies = []cases.DepFact{{TaskID: "t-d"}, {TaskID: "t-c1"}}
		}
		r.cards(t, bt)
	}
	r.plan(t, "t-p", plan, "5e1f")
	r.objects["sessions/t-r/timeline.jsonl"] = []byte(readsTimeline)
	return r, g
}

// reads runs the calls (name, arguments, ...) in one round of a chat
// turn and answers what the agent reads of each; a read records no event.
// A rare tool is fetched first by a tool_schema call ahead of it.
func reads(t *testing.T, r *rig, g *chatGateway, nameArgs ...string) []string {
	t.Helper()
	ck, s := r.loggedIn(t)
	before := r.events.count()
	g.replies = [][]string{{fetchCall(1, nameArgs...)}, {say("Read.")}}
	if code, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"read"}}); code != http.StatusOK || events[len(events)-1] != "done {}" {
		t.Fatalf("turn = %d %v", code, events)
	}
	chatRows(t, r.events, before, "sebastian")
	calls := g.calls()
	msgs := messages(t, calls[len(calls)-1])
	var out []string
	for _, m := range msgs[len(msgs)-len(nameArgs)/2:] {
		equal(t, "the message's role", m["role"], "tool")
		out = append(out, m["content"].(string))
	}
	return out
}

// refused runs tool name on in as the rig's human, outside a chat turn
// but with the project's chat block, and answers its refusal's status and
// sentence.
func refused(t *testing.T, r *rig, name string, in toolInput) (int, string) {
	t.Helper()
	_, s := r.loggedIn(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
	tool, _ := r.c.chatTool(name)
	v, _ := r.c.inForce(req.Context())
	_, _, err := runWriteOn(tool, &turn{c: r.c, r: req, a: actor{s: s, repository: "sf/code", via: kernel.ViaChat},
		p: kernel.Project{Name: "ai-software-factory-code", Repository: "sf/code"}, cfg: v.Document.ChatOf(v.Projects["ai-software-factory-code"])}, in)
	var no *refusal
	if !errors.As(err, &no) {
		t.Fatalf("%s %+v = %v, want a refusal", name, in, err)
	}
	return no.status, no.msg
}

// The card read is the card in full: state, gate, spend, lane, issue, sessions, dependencies
// both ways and its pull request. It points to the reads that hold the reviews, the audit,
// the checks, the plan and the sessions.
func TestChatCardInFull(t *testing.T) {
	r, g := newReadsRig(t)
	// t-r's four small calls (trCalls): prompt tokens 30,000 to
	// 52,000, the lower of the middle two 40,000; 130,000 of 168,651 cached
	// (77.1%); 0.0072 EUR over four
	equal(t, "the card reads", reads(t, r, g, "card", `{"task_id":"t-r"}`, "card", `{"task_id":"t-c2"}`, "card", `{"task_id":"t-c1"}`), []string{
		"#11 · budget 5.00 spent 1.23 holds 0.00 EUR · running, session\nflags: none\n\n" +
			`#11 t-r "Speed up the board." running (runs an agent session), gate session (an agent works in a sandbox), 1.23 of 5.00 EUR` + "\n" +
			"track direct of process maintenance\nissue https://git.example/sf/code/issues/11\nsessions: 1 of 3\n" +
			s2Cost + "cost: small, 4 calls, prompt tokens per call median 40,000 max 52,000, 77% cached, 0.0018 EUR per call\n" +
			"pull request #9 https://git.example/sf/code/pulls/9, head c0ffee1, open\n" +
			"reviews: concerns (2 findings): see pr\naudit: clear: see pr\nchecks: 1/2: see pr\nsessions: 1: see session\n" +
			"objective: Speed up the board.\ncomments: none",
		"#22 · budget 2.00 spent 0.00 holds 0.00 EUR · waiting-deps, intake\nflags: none\n\n" +
			`#22 t-c2 "Build the web UI." waiting-deps (waits for the cards it depends on), gate intake (the issue becomes a card), 0.00 of 2.00 EUR` + "\n" +
			"track direct of process maintenance\nissue https://git.example/sf/code/issues/22\nsessions: 0 of 3\ncost: no model calls\n" +
			"depends on #21 (runs an agent session)\ndepends on #19 (is done)\nplan: see plan\nobjective: Build the web UI.\ncomments: none",
		"#21 · budget 2.00 spent 0.50 holds 0.00 EUR · running, session\nflags: none\n\n" +
			`#21 t-c1 "Build the API." running (runs an agent session), gate session (an agent works in a sandbox), 0.50 of 2.00 EUR` + "\n" +
			"track direct of process maintenance\nissue https://git.example/sf/code/issues/21\nsessions: 3 of 4\ncost: no model calls\n" +
			"needed by #22 (waits for the cards it depends on)\nplan: see plan\nobjective: Build the API.\ncomments: none",
	})
	r.objects["sessions/t-r/timeline.jsonl"] = []byte(readsTimeline + `{"step":"signal","time":"2026-10-11T10:00:00Z","signal":"pr_merged","author":"sebastian"}` + "\n")
	if got := reads(t, r, g, "card", `{"task_id":"t-r"}`)[0]; !strings.Contains(got, "\npull request #9 https://git.example/sf/code/pulls/9, head c0ffee1, merged\n") {
		t.Errorf("the card of a merged pull request reads\n%s", got)
	}
	r.objects["sessions/t-r/timeline.jsonl"] = []byte(readsTimeline +
		`{"step":"queue_synced","time":"2026-10-11T10:00:00Z","from":"c0ffee1","to":"c0ffee2","main":"0a1b2c3"}` + "\n" +
		`{"step":"signal","time":"2026-10-11T10:01:00Z","signal":"pr_merged","author":"sebastian","pr":10,"ignored":"not the task's pull request"}` + "\n")
	if got := reads(t, r, g, "card", `{"task_id":"t-r"}`)[0]; !strings.Contains(got, "\npull request #9 https://git.example/sf/code/pulls/9, head c0ffee2, open\n") {
		t.Errorf("the card of a pull request the queue synced, with another pull request merged, reads\n%s", got)
	}
	r.objects["sessions/t-r/timeline.jsonl"] = []byte(readsTimeline +
		`{"step":"checks_rerun","time":"2026-10-11T10:00:00Z","commit":"c0ffee1","head":"c0ffee3"}` + "\n")
	if got := reads(t, r, g, "card", `{"task_id":"t-r"}`)[0]; !strings.Contains(got, "\npull request #9 https://git.example/sf/code/pulls/9, head c0ffee3, open\n") {
		t.Errorf("the card of a pull request whose checks ran again on an empty commit reads\n%s", got)
	}
}

// longFile is the rig's long.txt: 5,000 lines of 16 bytes each, so the
// 64 KiB cut falls on the boundary after line 4096 and every range reads
// whole lines.
var longFile = func() string {
	var b strings.Builder
	for i := 1; i <= 5000; i++ {
		fmt.Fprintf(&b, "body %010d\n", i)
	}
	return b.String()
}()

// ciHead is main's head in the fake Forgejo.
var ciHead = "abc1234" + strings.Repeat("0", 33)

// The reads run at once and act on nothing: none is a write, and none is
// in the default confirm list.
func TestChatReadsAreNeverProposed(t *testing.T) {
	for _, name := range []string{"plan", "card", "pr", "file", "session", "session_steps", "session_step", "session_search", "ci"} {
		tool, ok := (&Console{}).chatTool(name)
		if !ok || tool.write || slices.Contains(policy.DefaultChat.Confirm, name) {
			t.Errorf("tool %s: offered %v, write %v, confirmed by default %v; want a read run at once", name, ok, tool.write, slices.Contains(policy.DefaultChat.Confirm, name))
		}
	}
}

// code_stats is a rare tool of the project agent: it reads the chat's own project, takes detail as a boolean and
// refuses a path with no history with the store's sentence.
func TestChatCodeStats(t *testing.T) {
	r, g := newReadsRig(t)
	equal(t, "the reads", reads(t, r, g, "code_stats", `{"path":"internal/a"}`, "code_stats", `{"path":".","detail":true}`, "code_stats", `{"path":"nope"}`), []string{
		"stats of internal/a in sf/code, detail false",
		"stats of . in sf/code, detail true",
		`Refused: no file or directory "nope" in the stored history of sf/code`,
	})
	tool, _ := r.c.chatTool("code_stats")
	d := tool.def(false)
	if d.Description != codehealth.ToolAbout || !strings.Contains(fmt.Sprint(d.Parameters), codehealth.PathAbout) || !strings.Contains(fmt.Sprint(d.Parameters), codehealth.DetailAbout) {
		t.Errorf("declaration = %+v", d)
	}
}

// inspect is a rare tool of the project agent and a tool of the architect:
// both declare the one text, with the command as its only argument. The
// call hands factoryd the turn's project and the command, and a refusal
// reaches the agent word for word.
func TestTheConsoleAndTheArchitectDeclareInspect(t *testing.T) {
	const declaration = "Run one read-only shell command in this project's inspection pod: bash, git, kubectl, jq, and for the factory psql. kubectl reads the project's namespaces ($GATE_NAMESPACES, pass -n), and git clone $GATE_GIT/<owner>/<name> reads its repositories. For the factory, gate:8080 is SigNoz, and `cat /etc/gate/signoz.md` shows how to query it. Nothing can be changed."
	i := slices.IndexFunc(tools, func(tool chatTool) bool { return tool.name == policy.ToolInspect })
	architect := factoryd.ArchitectTools()
	a := slices.IndexFunc(architect, func(tool factoryd.CheckinTool) bool { return tool.Name == policy.ToolInspect })
	if i < 0 || a < 0 {
		t.Fatalf("inspect among the console's tools %t and the architect's %t, want both", i >= 0, a >= 0)
	}
	for name, tool := range map[string]factoryd.OperatorTool{
		"the console's":   tools[i].def(false),
		"the architect's": {Name: architect[a].Name, Description: architect[a].Description, Parameters: architect[a].Parameters},
	} {
		schema, _ := json.Marshal(tool.Parameters)
		if tool.Description != declaration || tool.Name != policy.ToolInspect || !strings.Contains(string(schema), `"properties":{"command":{"description":"the shell command, one line","type":"string"}},"required":["command"]`) {
			t.Errorf("%s declaration = %+v %s", name, tool, schema)
		}
	}
	r, g := newReadsRig(t)
	equal(t, "the reads", reads(t, r, g, "inspect", `{"command":"kubectl get pods -n factory"}`), []string{
		"exit 0, 56 bytes\nai-software-factory-code ran kubectl get pods -n factory"})
	r.inspectErr = factoryd.ErrInspectBusy
	equal(t, "the refusal", reads(t, r, g, "inspect", `{"command":"kubectl get pods -n factory"}`), []string{
		"Refused: two inspect commands of this project run: wait for one to end"})
	r.inspectErr = errors.New("the inspection pod was not created: quota exhausted")
	equal(t, "the failure", reads(t, r, g, "inspect", `{"command":"kubectl get pods -n factory"}`), []string{
		"Refused: the inspection did not run: the inspection pod was not created: quota exhausted"})
}

// Through the factory's gate inspect reads every project's rows and all of
// SigNoz, so it takes a writer of the factory's code, as the factory's
// other cross-project tools do. Through a customer's gate a member of the
// project inspects.
func TestInspectThroughTheFactorysGateNeedsAFactoryWriter(t *testing.T) {
	r, _, _ := newChatRig(t)
	members(r)
	factory := kernel.Project{Name: "ai-software-factory-code", Repository: "sf/code", Objects: policy.ObjectsSeed, Namespaces: []string{"factory"}}
	demo := kernel.Project{Name: "demo", Repository: "demo/demo", Objects: policy.ObjectsFactory, Namespaces: []string{"demo-staging"}}
	for _, tc := range []struct {
		name, user string
		project    kernel.Project
		status     int
		want       string
	}{
		{"a writer of the factory's code", "alice", factory, 0, "exit 0, 45 bytes\nai-software-factory-code ran kubectl get pods"},
		{"a human who writes another project", "bob", factory, http.StatusForbidden, "inspect through the factory's gate reads every project's data: ask a factory writer"},
		{"a human who writes the customer's project", "bob", demo, 0, "exit 0, 25 bytes\ndemo ran kubectl get pods"},
	} {
		_, s := memberLogin(t, r, tc.user)
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
		tool, _ := r.c.chatTool(policy.ToolInspect)
		v, _ := r.c.inForce(req.Context())
		got, _, err := runWriteOn(tool, &turn{c: r.c, r: req, a: actor{s: s, repository: tc.project.Repository, via: kernel.ViaChat},
			p: tc.project, cfg: v.Document.ChatOf(v.Projects[tc.project.Name])}, toolInput{Command: "kubectl get pods"})
		var no *refusal
		switch {
		case tc.status == 0 && (err != nil || got != tc.want):
			t.Errorf("%s: inspect = %q, %v, want %q", tc.name, got, err, tc.want)
		case tc.status != 0 && (!errors.As(err, &no) || no.status != tc.status || no.msg != tc.want):
			t.Errorf("%s: inspect = %q, %v, want %d %q", tc.name, got, err, tc.status, tc.want)
		}
	}
}

// The plan read holds the plan's account as lines, a line per stage and
// the total, with stagedPlan's sums as TestThePlanCardShowsItsAccountByStage
// derives them; it says what the account does not count.
// The plan read with a card's key is that card's brief and acceptance as
// the revision holds them, filed or not, and a key the revision lacks is
// refused with the keys it holds.
func TestThePlanReadWithAKeyIsThatCardsBrief(t *testing.T) {
	r, g := newReadsRig(t)
	got := reads(t, r, g, "plan", `{"task_id":"t-p","key":"accept"}`, "plan", `{"task_id":"#21","key":"apl"}`)
	equal(t, "the unfiled card's brief", got[0], "card accept of plan #20, revision 1, draft\n"+
		"# Prove the shortener\n\nTurn the spec's checks into tests under acceptance/.\n\n"+
		"Acceptance:\n- go test ./acceptance passes against a fresh server")
	list := reads(t, r, g, "plan", `{"task_id":"t-p"}`)[0]
	if want := "\nA card with no issue is a draft whose brief is written. The factory files the drafts as issues once this revision has no open question. To read a draft's brief, call `plan` with its `key`." +
		"\napi foundation \"API layer\" depends on none issue #21" +
		"\nweb feature \"Web UI\" depends on api issue #22" +
		"\naccept integration \"Acceptance tests\" depends on api, web draft\n"; !strings.Contains(list, want) {
		t.Errorf("the plan read lacks%s\nin\n%s", want, list)
	}
	// a closed plan files no draft, so its read promises none
	if _, err := r.pg.DB().ExecContext(t.Context(), `UPDATE tasks SET status = 'closed' WHERE id = 't-p'`); err != nil {
		t.Fatal(err)
	}
	if closed := reads(t, r, g, "plan", `{"task_id":"t-p"}`)[0]; !strings.Contains(closed, "\nA card with no issue is a draft whose brief is written. To read a draft's brief, call `plan` with its `key`.\n") {
		t.Errorf("the closed plan's read\n%s", closed)
	}
	equal(t, "the refusal", got[1], "Refused: Revision 1 of plan #20 has no card apl: its cards are api, web, accept.")
}

func TestThePlanReadHoldsItsAccountByStage(t *testing.T) {
	r, g := newReadsRig(t)
	stagedPlan(t, r)
	got := reads(t, r, g, "plan", `{"task_id":"t-sp"}`)[0]
	const want = "\naccount (EUR includes the cost of cases and of check-ins; the card editor's briefs and chat turns outside a case are not counted):" +
		"\n- core: 3.29 EUR, 7 sessions, 2 of 3 cards done, 0.09 EUR of it on cases, 0.00 EUR on check-ins." +
		"\n- polish: 1.23 EUR, 3 sessions, 0 of 2 cards done, 0.06 EUR of it on cases, 0.00 EUR on check-ins." +
		"\n- sharing: 0.00 EUR, 0 sessions, 0 of 0 cards done, 0.00 EUR of it on cases, 0.00 EUR on check-ins." +
		"\n- total: 4.52 EUR, 10 sessions, 2 of 5 cards done, 0.15 EUR of it on cases, 0.00 EUR on check-ins.\n"
	if !strings.Contains(got, want) {
		t.Errorf("the plan read lacks%s\nin\n%s", want, got)
	}
}

// A pull request's read on a card with none names the read of its work before one, and a
// card's read that names no card names the field it lacks.
func TestACardReadThatCannotRunNamesWhatToSendInstead(t *testing.T) {
	r, _ := newWritesRig(t)
	for _, name := range []string{"diff", "pr"} {
		code, msg := refused(t, r, name, toolInput{TaskID: "t-a"})
		equal(t, name, []any{code, msg}, []any{http.StatusConflict, "Card #21 has no pull request: `session` lists the files its sessions changed."})
	}
	code, msg := refused(t, r, "session_search", toolInput{Query: "cache"})
	equal(t, "session_search without a card", []any{code, msg},
		[]any{http.StatusBadRequest, "`task_id` is empty: name the card by its task id, issue number or console link."})
}
