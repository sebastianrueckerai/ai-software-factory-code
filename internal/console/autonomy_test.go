package console

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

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
	equal(t, "the event", rows[0], kernel.Event{ID: rows[0].ID, At: rows[0].At, Repository: "demo-app/demo-app", Kind: kernel.EventAutonomyChanged,
		Actor: "sebastian", Via: kernel.ViaButton, Detail: map[string]any{"from": "manual", "to": "full auto", "pr": int64(12)}})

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
