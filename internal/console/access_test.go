package console

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The access table guards every route and every write tool. Each refuses a human who
// lacks a role of the table's rule, by the role's words: a member who writes another
// project, and for an approver's rule a writer of the project who is no approver. A
// hidden card's page answers as a page that is not there. Nothing underneath runs: no
// event row, no Forgejo call, no recorded action.
func TestAccessTableRefusesEveryRouteAndTool(t *testing.T) {
	r, _, _ := newChatRig(t)
	members(r)
	r.repoWriters["demo/demo"] = []string{"bob", "dana"}
	r.forgetWriters()
	r.routines.views = []factoryd.RoutineView{weeklyBump()}
	// the card of the pending resource request 3, which its door's refusal names
	r.tasks.tasks = append(r.tasks.tasks, factoryd.BoardTask{Task: kernel.Task{ID: "t-res", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 21}})
	type who struct {
		name string
		ck   *http.Cookie
		s    *session
	}
	login := func(name string) who {
		ck, s := memberLogin(t, r, name)
		return who{name, ck, s}
	}
	// alice writes the factory's code and approves it, bob writes and approves
	// demo alone, dana writes demo alone, controller writes the factory's code
	// and approves nothing
	alice, bob, dana, controller := login("alice"), login("bob"), login("dana"), login("controller")

	// a leg is a human whom the rule refuses, the project its scope names, and
	// the refusal the missing role owes: the factory's writers' page words,
	// the writer's subject, or the approver's action. A demo scope refuses
	// alice as no writer and dana as no approver, the others bob and
	// controller.
	type leg struct {
		who              who
		project, subject string
		code             int
		words            string
	}
	legs := func(rule accessRule) []leg {
		project, subject, outsider, insider := "ai-software-factory-code", "card #5", bob, controller
		if rule.scope == scApproval {
			subject = "card #21"
		}
		if rule.scope == scProject || rule.scope == scChat {
			project, subject, outsider, insider = "demo", "demo", alice, dana
		}
		var out []leg
		switch {
		case rule.need&factoryWriter != 0:
			out = append(out, leg{outsider, project, subject, http.StatusForbidden, "Only the writers of the factory's own code see the factory's pages."})
		case rule.need&writer != 0:
			out = append(out, leg{outsider, project, subject, http.StatusForbidden, "you write no project of " + subject})
		}
		if rule.need&approver != 0 {
			out = append(out, leg{insider, project, subject, http.StatusForbidden, "Only the approvers of project " + project + " may " + rule.what + "."})
		}
		return out
	}
	// path fills pattern's {id} (a card of sf/code (t-c), its pending request,
	// a resource, a proposal), and {project} and {name} with the
	// leg's project.
	path := func(pattern, name string) string {
		_, p, _ := strings.Cut(pattern, " ")
		p = strings.NewReplacer("{project}", name, "{name}", name).Replace(p)
		id := "1"
		for _, fill := range []struct{ prefix, v string }{{"/tasks/", "t-c"}, {"/cards/", "t-c"},
			{"/approvals/", "3"}, {"/resources/", "11"}} {
			if strings.HasPrefix(p, fill.prefix) {
				id = fill.v
			}
		}
		return strings.ReplaceAll(strings.ReplaceAll(p, "{id}", id), "{token}", "x")
	}
	changes := func() []int {
		return []int{r.events.count(), len(r.fg.calls), len(r.retried), len(r.closed), len(r.invited),
			len(r.synced), len(r.issueDeps), len(r.resources.calls),
			len(r.routines.skips), len(r.routines.ran), len(r.routines.needsMe)}
	}
	before := changes()

	// The pages: every route whose rule goes beyond the login. The login-only
	// routes are accounted for by name, so a route lost or re-ruled fails.
	gets, err := r.c.getRoutes()
	if err != nil {
		t.Fatal(err)
	}
	var patterns []string
	for _, g := range gets {
		patterns = append(patterns, g.pattern)
	}
	for _, p := range r.c.postRoutes() {
		patterns = append(patterns, p.pattern)
	}
	pages, skipped := 0, []string{}
	for _, pattern := range patterns {
		rule := accessTable[pattern]
		if rule.need == 0 || rule.need == member {
			skipped = append(skipped, pattern)
			continue
		}
		for _, l := range legs(rule) {
			if rule.hide {
				l.code, l.words = http.StatusNotFound, "404 page not found"
			}
			req := httptest.NewRequest(http.MethodGet, path(pattern, l.project), nil)
			if strings.HasPrefix(pattern, "POST ") {
				req = post(path(pattern, l.project), url.Values{"csrf": {l.who.s.csrf}})
			}
			rec := r.do(req, l.who.ck)
			if code, body := rec.Code, strings.TrimSpace(rec.Body.String()); code != l.code || body != l.words {
				t.Errorf("%s as %s = %d %q, want %d %q", pattern, l.who.name, code, body, l.code, l.words)
			}
			pages++
		}
	}
	// the login-only routes judge the project's sight in their handlers (TestDocsReadAccess,
	// TestStreamAnswers403ForNonMember) or are the human's own
	equal(t, "the login-only routes", skipped, []string{"GET /notifications", "GET /messengers/discord/start", "GET /messengers/discord/callback",
		"GET /static/", "GET /login", "GET /auth/callback", "GET /{$}", "GET /board", "GET /board/finished", "GET /projects/{name}/events/stream",
		"GET /projects/{name}/cards/{id}/cases/{case}", "GET /tasks/{id}/digest", "GET /projects/{name}/docs/{path...}",
		"POST /messengers/telegram", "POST /mcp", "POST /notifications/telegram/code", "POST /notifications/disconnect", "POST /notifications/level",
		"POST /notifications/tokens", "POST /notifications/tokens/revoke", "POST /logout", "POST /projects/{name}/docs/{path...}"})
	equal(t, "the legs of the routes", pages, 65)

	// The chat: every write tool, on the turn of the leg's project.
	turnOf := func(s *session, name string) *turn {
		p, _, err := r.c.projectOf(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/projects/"+p.Name+"/chat", nil)
		req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, s))
		return &turn{c: r.c, r: req, a: actor{s: s, repository: p.Repository, via: kernel.ViaChat}, p: p}
	}
	writes := 0
	for _, tool := range tools {
		if !tool.write {
			continue
		}
		rule := accessTable[tool.name]
		ls := legs(rule)
		if len(ls) == 0 {
			t.Errorf("tool %s's rule refuses no one", tool.name)
		}
		for _, l := range ls {
			project := l.project
			if rule.scope == scFactory && l.who.name == "bob" {
				project = "demo" // bob asks from the chat of the project he writes
			}
			e := turnOf(l.who.s, project).admitTool(tool.name, toolInput{TaskID: "t-c", ID: 11})
			var no *refusal
			if !errors.As(e, &no) || no.status != l.code || no.msg != l.words {
				t.Errorf("tool %s as %s = %v, want %d %q", tool.name, l.who.name, e, l.code, l.words)
			}
			writes++
		}
	}
	equal(t, "the legs of the write tools", writes, 39)
	// what only the factory's writers and what only a project's approvers may
	// do, by name, so a rule that loses its role fails here
	var factory, approvers []string
	for key, rule := range accessTable {
		if rule.need&factoryWriter != 0 {
			factory = append(factory, key)
		}
		if rule.need&approver != 0 {
			approvers = append(approvers, key)
		}
	}
	slices.Sort(factory)
	slices.Sort(approvers)
	equal(t, "the factory's", factory, []string{"GET /costs", "GET /policy", "GET /projects/{name}/status", "GET /resources", "GET /settings",
		"GET /settings/new", "GET /tasks/new", "POST /caps/{cap}/reset", "POST /projects", "POST /projects/{name}/merge", "POST /resources/{id}/promote",
		"POST /resources/{id}/release", "POST /tasks", "alerts", "costs", "policy", "promote_resource", "release_resource", "resources", "settings"})
	equal(t, "the approvers'", approvers, []string{"GET /tasks/{id}/fund", "GET /tasks/{id}/room", "POST /approvals/{id}/approve",
		"POST /projects", "POST /projects/{name}/autonomy", "POST /projects/{name}/cap/reset", "POST /projects/{name}/chat/budget",
		"POST /projects/{name}/chat/fund", "POST /projects/{name}/chat/reset", "POST /projects/{name}/deploy-now", "POST /projects/{name}/export",
		"POST /projects/{name}/export/remove", "POST /projects/{name}/export/sync", "POST /projects/{name}/intake", "POST /projects/{name}/merge",
		"POST /projects/{name}/pool/reset", "POST /resources/{id}/promote", "answer_criteria", "approve_merge", "github_export", "github_sync",
		"invite", "promote_resource", "replan", "retry", "routine_delete", "routine_write", "set_autonomy", "set_pool"})

	if after := changes(); !slices.Equal(before, after) {
		t.Errorf("a refused write changed the factory: %v -> %v", before, after)
	}
}

// The completeness check fails a route or tool the access table misses, and an
// entry no route or tool has. New refuses to start a console whose tables and the
// access table disagree.
func TestAccessTableCatchesAMissingEntry(t *testing.T) {
	c := &Console{}
	if err := c.checkAccess(); err != nil {
		t.Fatalf("the table as committed is whole: %v", err)
	}
	forget := func(key string) func() {
		rule := accessTable[key]
		delete(accessTable, key)
		return func() { accessTable[key] = rule }
	}

	t.Cleanup(forget("POST /tasks"))
	err := c.checkAccess()
	if want := "console: route POST /tasks is not in the access table"; err == nil || err.Error() != want {
		t.Fatalf("checkAccess without POST /tasks = %v, want %q", err, want)
	}

	t.Cleanup(forget("new_card"))
	if err := c.checkAccess(); err == nil ||
		!strings.Contains(err.Error(), "console: tool new_card is not in the access table") {
		t.Fatalf("checkAccess without new_card = %v, want the tool's error", err)
	}

	accessTable["POST /ghost"] = rMember
	t.Cleanup(func() { delete(accessTable, "POST /ghost") })
	if err := c.checkAccess(); err == nil ||
		!strings.Contains(err.Error(), "console: the access table names POST /ghost, which is no route or tool") {
		t.Fatalf("checkAccess with POST /ghost = %v, want the stale entry's error", err)
	}
}

// Every write tool has its one check, which its offer and its run both
// run (checkWrite): New refuses to start a console with a write tool that
// has none, so the next write tool cannot ship without one.
func TestEveryWriteToolHasItsCheck(t *testing.T) {
	c := &Console{}
	if err := c.checkAccess(); err != nil {
		t.Fatalf("the tools as committed are whole: %v", err)
	}
	i := slices.IndexFunc(tools, func(tool chatTool) bool { return tool.name == "set_accent" })
	check := tools[i].check
	tools[i].check = nil
	t.Cleanup(func() { tools[i].check = check })
	if err := c.checkAccess(); err == nil || err.Error() != "console: write tool set_accent has no check" {
		t.Fatalf("checkAccess with set_accent unchecked = %v, want the tool's error", err)
	}
}

// The opened card's answers keep their doors' rules. A writer who is no approver
// sees the merge disabled and gets 403 for an approver's answer, and nothing
// changes. A case's other actions leave out what the writer may not press.
func TestAWriterPressesNoApproversAnswer(t *testing.T) {
	r := newRig(t)
	withRequestCards(r)
	k, err := factoryd.RequestCase(r.approvals.get(4))
	if err != nil {
		t.Fatal(err)
	}
	k.ID, k.Status = 90, factoryd.CaseAtHuman
	r.openCases = map[string][]factoryd.Case{"t-m": {k}, "t-g": {{ID: 91, TaskID: "t-g", Kind: factoryd.CaseGateStop, Status: factoryd.CaseAtHuman,
		Facts: roomyFacts(func(f *factoryd.CaseFacts) { f.Kind, f.Gate, f.Attempts = factoryd.CaseGateStop, "review", 1 })}}}
	r.tasks.tasks = append(r.tasks.tasks,
		factoryd.BoardTask{Task: kernel.Task{ID: "t-run", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 22, BudgetEUR: 2}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-f", Kind: "agent", Status: "failed", Repository: "sf/code", IssueNumber: 23}},
		factoryd.BoardTask{Task: kernel.Task{ID: "t-g", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 24, BudgetEUR: 2}})
	r.fg.user, r.repoWriters["sf/code"] = "alice", []string{"sebastian", "alice"}
	r.forgetWriters()
	ck, s := r.loggedIn(t)
	ask := askBlockOf(t, drawer(t, r, ck, "t-m", "overview"))
	if !strings.Contains(ask, `<p class="o-who">Only the project&#39;s approvers may choose Merge it.</p>`) ||
		!strings.Contains(ask, `<button type="button" class="pick" disabled>Merge it</button>`) || !strings.Contains(ask, `data-answer="deny_merge"`) {
		t.Errorf("a writer's merge ask lacks the line, the disabled merge or the return:\n%s", ask)
	}
	before := r.events.count()
	for _, tc := range []struct {
		id   string
		form url.Values
	}{
		{"t-m", url.Values{"case_id": {"90"}, "action": {factoryd.ActApproveMerge}}},
		{"t-f", url.Values{"action": {factoryd.ActRetry}}},
		{"t-run", url.Values{"action": {factoryd.ActReplan}, "replan.note": {"cut it smaller"}}},
		{"t-run", url.Values{"action": {factoryd.ActExtend}, "extend.sessions": {"1"}, "extend.money": {"yes"}}},
		{"t-g", url.Values{"case_id": {"91"}, "action": {factoryd.ActReplan}, "replan.note": {"cut it smaller"}}},
		{"t-g", url.Values{"case_id": {"91"}, "action": {factoryd.ActExtend}, "extend.sessions": {"1"}, "extend.money": {"yes"}}},
	} {
		tc.form.Set("csrf", s.csrf)
		if rec := r.do(post("/tasks/"+tc.id+"/resolve", tc.form), ck); rec.Code != http.StatusForbidden {
			t.Errorf("%s by a writer on %s = %d, want 403: %s", tc.form.Get("action"), tc.id, rec.Code, rec.Body)
		}
	}
	if r.approvals.get(4).Status != "pending" || r.events.count() != before || len(r.acted) != 0 {
		t.Errorf("a refused press acted: request %s, %d rows, Act %+v", r.approvals.get(4).Status, r.events.count()-before, r.acted)
	}
	if more := otherActionsOf(t, drawer(t, r, ck, "t-g", "overview")); strings.Contains(more, `data-answer="replan"`) ||
		strings.Contains(more, `data-answer="extend"`) {
		t.Errorf("the case's other actions offer a writer an approver's action:\n%s", more)
	}
	if k, _, _ := r.tasks.Task(t.Context(), "t-run"); k.BudgetEUR != 2 || k.Status != "running" {
		t.Errorf("t-run = %s with %.2f EUR, want running with 2.00", k.Status, k.BudgetEUR)
	}
}
