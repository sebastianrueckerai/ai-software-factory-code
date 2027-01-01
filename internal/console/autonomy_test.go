package console

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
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
		if e.Kind == kernel.EventCardFiled && e.IssueNumber == 41 {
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

// The level control reads the project file with the config token and judges it
// the loader's way, then the approver commits and opens, the gate approves that
// commit, and the approver merges it. One event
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
	equal(t, "the gate's approvals", infra.approvals, []string{"12 c0ffee1 The console checked this change of sebastian."})
	if len(infra.merges) != 1 || infra.merges[0].auth != "Bearer access-1" || infra.merges[0].body["head_commit_id"] != "c0ffee1" {
		t.Fatalf("merges = %+v", infra.merges)
	}
	equal(t, "the policy loads after the merge", reloads, 1)
	rows := r.events.all()[before:]
	if len(rows) != 1 {
		t.Fatalf("%d events, want 1: %+v", len(rows), rows)
	}
	equal(t, "the event", rows[0], kernel.Event{ID: rows[0].ID, At: rows[0].At, Repository: "demo-app/demo-app", Kind: kernel.EventAutonomyChanged,
		Actor: "sebastian", Via: kernel.ViaButton, Detail: map[string]any{"from": "manual", "to": "full auto", "pr": float64(12)}})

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

// A change that the gate does not approve cannot merge, so its pull request
// closes and its branch goes: the next press leaves none behind.
func TestAChangeWithoutTheGatesApprovalIsTakenBack(t *testing.T) {
	r := newRig(t)
	infra := withInfra(t, r)
	infra.files = map[string]string{"factory/projects/demo-app.yaml": "# demo\nrepository: demo-app/demo-app\nmerge_rule: human\n"}
	infra.approveErr = errors.New("the factory holds no gate token")
	ck, s := r.loggedIn(t)
	rec := r.do(post("/projects/demo-app/autonomy", url.Values{"csrf": {s.csrf}, "autonomy": {"full auto"}}), ck)
	if rec.Code < 400 || len(infra.merges) != 0 || len(infra.closes) != 1 || len(infra.branchDeletes) != 1 || len(infra.contents) != 1 ||
		infra.branchDeletes[0].path != fmt.Sprintf("/api/v1/repos/sf/infra/branches/%v", infra.contents[0].body["new_branch"]) {
		t.Fatalf("POST autonomy = %d %s, %d merges, %d closes, branch deletes %+v; want a refusal, the pull request closed and its branch gone", rec.Code, rec.Body, len(infra.merges), len(infra.closes), infra.branchDeletes)
	}
}
