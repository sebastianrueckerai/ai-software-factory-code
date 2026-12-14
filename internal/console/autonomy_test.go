package console

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// At assisted the agent's own filing runs unconfirmed, and its event row
// records the decider: the level, the merge rule, the chat task behind it
// (roadmap 239's recording).
func TestChatRecordsTheDecider(t *testing.T) {
	r, chat, g := newChatRig(t)
	instructed(t, chat, "sf/code", "sebastian", "new_card")
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", Autonomy: policy.AutonomyAssisted, MergeRule: policy.MergeHuman}}
	args := `{"title":"Fix the feed","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"The feed drops items.","acceptance":["The feed keeps its items"],"track":"direct","track_reason":"one bug"}`
	g.replies = [][]string{{call(1, "new_card", args)}, {say("Filed it.")}}
	ck, s := r.loggedIn(t)
	code, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"file the feed bug"}})
	equal(t, "code", code, 200)
	applied := `applied {"result":"Filed sf/code#41 on track direct.","tool":"new_card"}`
	if !slices.Contains(events, applied) {
		t.Errorf("the stream lacks the applied line: %v", events)
	}
	var filed *kernel.Event
	for i, e := range r.events.all() {
		if e.Kind == factoryd.EventCardFiled && e.IssueNumber == 41 {
			filed = &r.events.all()[i]
		}
	}
	if filed == nil {
		t.Fatal("no card_filed row")
	}
	if filed.Detail["autonomy"] != "assisted" || filed.Detail["decider"] != "agent" {
		t.Errorf("detail = %v, want autonomy assisted and decider agent", filed.Detail)
	}
	if filed.Detail["merge_rule"] != "human" {
		t.Errorf("detail merge_rule = %v, want human", filed.Detail["merge_rule"])
	}
	if filed.Detail["chat_task"] != factoryd.ChatTaskID("ai-software-factory-code", time.Time{}, time.Now()) {
		t.Errorf("detail chat_task = %v, want this month's chat task", filed.Detail["chat_task"])
	}
}

// The selector's two keys land in the project file, comments kept, the
// cap only away from the default; a cap of 0 keeps the file's, and the
// default takes the key off.
func TestEditProjectFile(t *testing.T) {
	raw := []byte("# the code project\nrepository: sf/code\nmerge_rule: human\n")
	out, err := editProjectFile(raw, autonomyEdit(policy.AutonomyAssisted, 0))
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	for _, want := range []string{"# the code project", "repository: sf/code", "autonomy: assisted"} {
		if !strings.Contains(got, want) {
			t.Errorf("editProjectFile lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "queue_cap") {
		t.Errorf("editProjectFile wrote the default cap:\n%s", got)
	}
	out, err = editProjectFile(out, autonomyEdit(policy.AutonomyAutonomous, 3))
	if err != nil {
		t.Fatal(err)
	}
	if got = string(out); !strings.Contains(got, "autonomy: autonomous") || !strings.Contains(got, "queue_cap: 3") {
		t.Errorf("editProjectFile = %s, want autonomous with cap 3", got)
	}
	// an existing cap changes as an integer: a quoted "5" fails the schema
	if out, err = editProjectFile(out, autonomyEdit(policy.AutonomyAutonomous, 5)); err != nil {
		t.Fatal(err)
	}
	if got = string(out); !strings.Contains(got, "queue_cap: 5\n") {
		t.Errorf("editProjectFile = %s, want queue_cap: 5 unquoted", got)
	}
	if out, err = editProjectFile(out, autonomyEdit(policy.AutonomyManual, 0)); err != nil {
		t.Fatal(err)
	}
	if got = string(out); !strings.Contains(got, "autonomy: manual") || !strings.Contains(got, "queue_cap: 5\n") {
		t.Errorf("editProjectFile = %s, want manual with cap 5 kept", got)
	}
	if out, err = editProjectFile(out, autonomyEdit(policy.AutonomyManual, policy.DefaultQueueCap)); err != nil {
		t.Fatal(err)
	}
	if got = string(out); strings.Contains(got, "queue_cap") {
		t.Errorf("editProjectFile kept the cap at the default:\n%s", got)
	}
}

// The four states in the project file (C14): full auto is autonomous with
// merge_rule auto, every other level writes merge_rule human.
func TestEditProjectFileStates(t *testing.T) {
	raw := []byte("repository: sf/code\nmerge_rule: auto\n")
	for _, tt := range []struct{ state, want string }{
		{policy.AutonomyAssisted, "repository: sf/code\nmerge_rule: human\nautonomy: assisted\n"},
		{policy.AutonomyAutonomous, "repository: sf/code\nmerge_rule: human\nautonomy: autonomous\n"},
		{policy.AutonomyFullAuto, "repository: sf/code\nmerge_rule: auto\nautonomy: autonomous\n"},
		{policy.AutonomyManual, "repository: sf/code\nmerge_rule: human\nautonomy: manual\n"},
	} {
		out, err := editProjectFile(raw, autonomyEdit(tt.state, 0))
		equal(t, tt.state, []any{string(out), err}, []any{tt.want, error(nil)})
	}
}

// The level control reads the project file with the config token and judges it
// the loader's way, then the approver commits, opens and merges. One event
// names the change, and a file the loader refuses commits nothing.
func TestSetAutonomyFilesAndMergesAsTheApprover(t *testing.T) {
	r := newRig(t)
	infra := withInfra(t, r)
	infra.files = map[string]string{"factory/projects/demo-app.yaml": "# demo\nrepository: demo-app/demo-app\nmerge_rule: human\n"}
	reloads := 0
	r.c.cfg.PolicyReload = func(context.Context) error { reloads++; return nil }
	var checked []string
	r.c.cfg.CheckChange = func(_ context.Context, changes map[string][]byte) ([]string, error) {
		for path, file := range changes {
			checked = append(checked, path+": "+string(file))
		}
		return nil, nil
	}
	ck, s := r.loggedIn(t)
	before := r.events.count()
	rec := r.do(post("/projects/demo-app/autonomy", url.Values{"csrf": {s.csrf}, "autonomy": {"full auto"}}), ck)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST autonomy = %d %s", rec.Code, rec.Body.String())
	}
	file := "# demo\nrepository: demo-app/demo-app\nmerge_rule: auto\nautonomy: autonomous\n"
	equal(t, "the read and the check", []any{infra.reads, checked}, []any{[]string{"Bearer config-token"}, []string{"projects/demo-app.yaml: " + file}})
	if len(infra.contents) != 1 || infra.contents[0].auth != "Bearer access-1" {
		t.Fatalf("contents = %+v", infra.contents)
	}
	body := infra.contents[0].body
	change := body["files"].([]any)[0].(map[string]any)
	content, _ := base64.StdEncoding.DecodeString(change["content"].(string))
	branch, _ := body["new_branch"].(string)
	if body["branch"] != "main" || !strings.HasPrefix(branch, "config-demo-app-") || body["message"] != "Project demo-app: autonomy full auto\n\nFactory-Role: console\nRequested-by: sebastian\n" ||
		change["operation"] != "update" || change["path"] != "factory/projects/demo-app.yaml" || change["sha"] != "blob1" || string(content) != file {
		t.Fatalf("the commit = %+v (%q)", body, content)
	}
	if len(infra.pulls) != 1 || infra.pulls[0].auth != "Bearer access-1" || infra.pulls[0].body["head"] != branch || infra.pulls[0].body["title"] != "Project demo-app: autonomy full auto" {
		t.Fatalf("pulls = %+v", infra.pulls)
	}
	if len(infra.merges) != 1 || infra.merges[0].auth != "Bearer access-1" {
		t.Fatalf("merges = %+v", infra.merges)
	}
	equal(t, "the policy loads after the merge", reloads, 1)
	rows := r.events.all()[before:]
	if len(rows) != 1 {
		t.Fatalf("%d events, want 1: %+v", len(rows), rows)
	}
	equal(t, "the event", rows[0], kernel.Event{ID: rows[0].ID, At: rows[0].At, Repository: "demo-app/demo-app", Kind: factoryd.EventAutonomyChanged,
		Actor: "sebastian", Via: factoryd.ViaButton, Detail: map[string]any{"from": "manual", "to": "full auto", "pr": int64(12)}})

	r.c.cfg.CheckChange = func(context.Context, map[string][]byte) ([]string, error) {
		return []string{"projects/demo-app.yaml: autonomy: no"}, nil
	}
	rec = r.do(post("/projects/demo-app/autonomy", url.Values{"csrf": {s.csrf}, "autonomy": {"assisted"}}), ck)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "The project file would not load: projects/demo-app.yaml: autonomy: no") {
		t.Fatalf("a refused file = %d %s", rec.Code, rec.Body.String())
	}
	if len(infra.contents) != 1 {
		t.Fatalf("a refused file committed: %+v", infra.contents)
	}
	equal(t, "a refused file loads nothing", reloads, 1)
}

// A press whose Forgejo session cannot be refreshed answers the refusal
// and its remedy, commits nothing and ends the login.
func TestSetAutonomyOnAnEndedForgejoSessionIsRefused(t *testing.T) {
	r := newRig(t)
	infra := withInfra(t, r)
	infra.files = map[string]string{"factory/projects/demo-app.yaml": "# demo\nrepository: demo-app/demo-app\nmerge_rule: human\n"}
	r.c.cfg.CheckChange = func(context.Context, map[string][]byte) ([]string, error) { return nil, nil }
	ck, s := r.loggedIn(t)
	r.setTokenExpiry(t, ck, time.Now())
	r.fg.mu.Lock()
	r.fg.refuse = true
	r.fg.mu.Unlock()
	rec := r.do(post("/projects/demo-app/autonomy", url.Values{"csrf": {s.csrf}, "autonomy": {"full auto"}}), ck)
	want := "Forgejo ended your login, so the console could not commit the project file. Log in again at /login, then press again.\n"
	if rec.Code != http.StatusUnauthorized || rec.Body.String() != want {
		t.Fatalf("POST autonomy on an ended session = %d %q, want 401 %q", rec.Code, rec.Body.String(), want)
	}
	if len(infra.contents) != 0 {
		t.Fatalf("an ended session committed: %+v", infra.contents)
	}
	if len(r.sessions.rows) != 0 {
		t.Fatal("the login outlived its refused refresh")
	}
}

// A chat tool whose Forgejo session cannot be refreshed answers the agent
// the same state and remedy, worded for the agent to pass on, and commits
// nothing.
func TestSetAutonomyToolOnAnEndedForgejoSessionNamesTheLogin(t *testing.T) {
	r := newRig(t)
	infra := withInfra(t, r)
	infra.files = map[string]string{"factory/projects/demo-app.yaml": "# demo\nrepository: demo-app/demo-app\nmerge_rule: human\n"}
	r.c.cfg.CheckChange = func(context.Context, map[string][]byte) ([]string, error) { return nil, nil }
	ck, _ := r.loggedIn(t)
	r.setTokenExpiry(t, ck, time.Now())
	s := r.readSession(t, ck)
	r.fg.mu.Lock()
	r.fg.refuse = true
	r.fg.mu.Unlock()
	tool, _ := r.c.chatTool("set_autonomy")
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(context.WithValue(t.Context(), ctxKey{}, s))
	a := actor{s: s, repository: "demo-app/demo-app", via: factoryd.ViaChat, decider: "member"}
	_, _, err := runWriteOn(tool, &turn{c: r.c, r: req, a: a, p: kernel.Project{Name: "demo-app", Repository: "demo-app/demo-app"}},
		toolInput{Autonomy: "full auto"})
	want := "Forgejo ended the human's login, so the console could not commit the project file. The human logs in again at /login and asks again."
	if got := errSentence(a, err); got != want {
		t.Fatalf("set_autonomy on an ended session tells the agent %q, want %q", got, want)
	}
	if len(infra.contents) != 0 {
		t.Fatalf("an ended session committed: %+v", infra.contents)
	}
}

// A check that cannot read infra's head refuses the switch with the
// error and the two remedies, committing nothing.
func TestSetAutonomyNamesTheUnreadConfiguration(t *testing.T) {
	r := newRig(t)
	infra := withInfra(t, r)
	infra.files = map[string]string{"factory/projects/demo-app.yaml": "# demo\nrepository: demo-app/demo-app\nmerge_rule: human\n"}
	r.c.cfg.CheckChange = func(context.Context, map[string][]byte) ([]string, error) {
		return nil, errors.New("infra's head did not answer the read of projects/demo-app.yaml")
	}
	ck, s := r.loggedIn(t)
	rec := r.do(post("/projects/demo-app/autonomy", url.Values{"csrf": {s.csrf}, "autonomy": {"full auto"}}), ck)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("POST autonomy over an unread head = %d %s", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != "The configuration at infra's head could not be read: infra's head did not answer the read of projects/demo-app.yaml. "+
		"Try the switch again, or edit the project file on Forgejo." {
		t.Errorf("the refusal = %q", got)
	}
	if len(infra.contents) != 0 {
		t.Fatalf("an unread head committed: %+v", infra.contents)
	}
}

// A level the project file already holds changes nothing: the POST
// answers 409 naming the file, and no branch, pull request, merge or
// event follows.
func TestSetAutonomyToTheLevelInForceChangesNothing(t *testing.T) {
	r := newRig(t)
	infra := withInfra(t, r)
	infra.files = map[string]string{"factory/projects/demo-app.yaml": "# demo\nrepository: demo-app/demo-app\nmerge_rule: human\nautonomy: assisted\n"}
	ck, s := r.loggedIn(t)
	before := r.events.count()
	rec := r.do(post("/projects/demo-app/autonomy", url.Values{"csrf": {s.csrf}, "autonomy": {"assisted"}}), ck)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "Nothing changes: projects/demo-app.yaml already holds this.") {
		t.Fatalf("POST autonomy at the level in force = %d %s", rec.Code, rec.Body.String())
	}
	if len(infra.contents) != 0 || len(infra.pulls) != 0 || len(infra.merges) != 0 || r.events.count() != before {
		t.Fatalf("a change of nothing committed %+v, opened %+v, merged %+v or recorded %d rows", infra.contents, infra.pulls, infra.merges, r.events.count()-before)
	}
}

// The roadmap structure check: numbers unique, Sources and
// Where-it-stands kept.
func TestRoadmapFindings(t *testing.T) {
	item := func(n int, sources, stands bool) string {
		s := "- **" + strconv.Itoa(n) + ". The item.** The body."
		if sources {
			s += " Sources: the discussion."
		}
		if stands {
			s += " Where it stands: planned."
		}
		return s + "\n"
	}
	if f := roadmapFindings(item(1, true, true) + item(2, true, true)); len(f) != 0 {
		t.Errorf("a sound roadmap: findings %v, want none", f)
	}
	f := roadmapFindings(item(1, true, true) + item(1, true, true))
	if len(f) != 1 || f[0] != "item 1 appears twice" {
		t.Errorf("a doubled item: findings %v, want the twice line", f)
	}
	f = roadmapFindings(item(1, false, true))
	if len(f) != 1 || f[0] != "item 1 lost its Sources line" {
		t.Errorf("a sourceless item: findings %v, want the Sources line", f)
	}
	f = roadmapFindings(item(1, true, false))
	if len(f) != 1 || f[0] != "item 1 lost its Where-it-stands line" {
		t.Errorf("a standless item: findings %v, want the Where-it-stands line", f)
	}
	f = roadmapFindings("no items at all\n")
	if len(f) != 1 || f[0] != "the roadmap holds no numbered items" {
		t.Errorf("an empty roadmap: findings %v, want the no-items line", f)
	}
}
