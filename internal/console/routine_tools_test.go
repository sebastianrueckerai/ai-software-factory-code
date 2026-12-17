package console

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// routineRig is the chat rig on demo-app with the policy package's test
// tree as infra's head: the fake infra holds the tree's
// projects/demo-app.yaml, and CheckChange judges a change against the
// tree the loader's way. A test moves the head by changing the map.
func routineRig(t *testing.T) (*rig, *chatGateway, *infraFake, map[string][]byte) {
	t.Helper()
	r, _, g := newChatRig(t)
	g.project = "demo-app"
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	infra := withInfra(t, r)
	infra.files = map[string]string{"factory/projects/demo-app.yaml": string(files["projects/demo-app.yaml"])}
	ladder := activityio.ModelLadder{Start: "factory/small", Stronger: "factory/big"}.Aliases()
	r.c.cfg.CheckChange = func(_ context.Context, changes map[string][]byte) ([]string, error) {
		if err := factoryd.CheckChange(files, changes, ladder); err != nil {
			return strings.Split(err.Error(), "\n"), nil
		}
		return nil, nil
	}
	return r, g, infra, files
}

// headAt makes the files infra's head and the configuration in force:
// the fake infra serves them and the ledger's demo-app is the tree's.
func headAt(t *testing.T, r *rig, infra *infraFake, files map[string][]byte) {
	t.Helper()
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	r.ledger.files = map[string]policy.ProjectConfig{"demo-app": tree.Projects["demo-app"]}
	infra.mu.Lock()
	defer infra.mu.Unlock()
	for name, b := range files {
		if name == "projects/demo-app.yaml" || strings.HasPrefix(name, "routines/") {
			infra.files["factory/"+name] = string(b)
		}
	}
}

// lastCommit is the fake infra's newest commit, each file as its
// operation, path, sha when it names one, and text.
func lastCommit(t *testing.T, infra *infraFake) []string {
	t.Helper()
	infra.mu.Lock()
	defer infra.mu.Unlock()
	if len(infra.contents) == 0 {
		t.Fatal("no commit")
	}
	var out []string
	for _, f := range infra.contents[len(infra.contents)-1].body["files"].([]any) {
		change := f.(map[string]any)
		line := fmt.Sprint(change["operation"], " ", change["path"])
		if sha, ok := change["sha"]; ok {
			line += fmt.Sprint(" ", sha)
		}
		text, _ := base64.StdEncoding.DecodeString(fmt.Sprint(change["content"]))
		out = append(out, line+"\n"+string(text))
	}
	return out
}

// routineDetail is a routine event's detail on demo-app, which the chat
// runs at manual with merge rule human, the member deciding.
func routineDetail(more map[string]any) map[string]any {
	d := map[string]any{"project": "demo-app", "autonomy": "manual", "merge_rule": "human", "decider": "member",
		"chat_task": factoryd.ChatTaskID("demo-app", time.Time{}, time.Now())}
	for k, v := range more {
		d[k] = v
	}
	return d
}

const depsBlock = "routines:\n  - name: dependency-update\n    title: Dependency update\n    schedule:\n      - cron: 0 6 * * 4\n    files: agent\n"

// routine_write proposes the routine as the YAML it writes, and Do it commits
// the project file with it appended and every other line kept. A second write
// of a name replaces the entry and its brief. Each proposal holds what it replaces.
func TestRoutineWriteProposesThenCommitsTheProjectFile(t *testing.T) {
	r, g, infra, files := routineRig(t)
	ck, s := r.loggedIn(t)
	before := r.events.count()
	original := string(files["projects/demo-app.yaml"])
	args := `{"name":"dependency-update","title":"Dependency update","schedule":[{"cron":"0 6 * * 4"}],"files":"agent"}`
	g.replies = [][]string{{fetchCall(1, "routine_write", args)}}
	_, proposed, tokens := chatPost(t, r, ck, s, "/projects/demo-app/chat", url.Values{"message": {"Every Thursday at six, update the dependencies"}})
	args = offered(t, args, "none")
	equal(t, "the proposal", proposed, []string{schemaEvent(t, r, "demo-app", "routine_write"), `proposal {"arguments":` + args + `,"description":"Write a routine, new in projects/demo-app.yaml:\n\n` +
		`- name: dependency-update\n  title: Dependency update\n  schedule:\n    - cron: 0 6 * * 4\n  files: agent","expires":"EXPIRES","id":"TOKEN","tool":"routine_write"}`,
		`done {}`})
	if len(infra.contents) != 0 {
		t.Fatalf("a proposal committed: %+v", infra.contents)
	}

	_, done, _ := chatPost(t, r, ck, s, "/projects/demo-app/chat/proposals/"+tokens[0], nil)
	equal(t, "Do it", done, ran("routine_write", args,
		"Pull request #12 added routine dependency-update to projects/demo-app.yaml. The board shows it once the factory loads the new configuration."))
	equal(t, "the commit", lastCommit(t, infra), []string{"update factory/projects/demo-app.yaml blob1\n" + original + depsBlock})
	equal(t, "the pull request and its merge", []any{len(infra.pulls), infra.pulls[0].body["title"], len(infra.merges)},
		[]any{1, "Project demo-app: routine dependency-update", 1})
	files["projects/demo-app.yaml"] = []byte(original + depsBlock)
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	rt, _ := tree.Routine("demo-app", "dependency-update")
	equal(t, "the routine in the tree", rt, policy.Routine{Name: "dependency-update", Title: "Dependency update",
		Schedule: []policy.Trigger{{Cron: "0 6 * * 4"}}, Files: policy.FilesAgent})

	headAt(t, r, infra, files)
	args = `{"name":"dependency-update","title":"Dependency update","schedule":[{"cron":"0 6 * * 4"},{"merges":20}],"files":"agent",` +
		`"brief_text":"Update the dependencies and run the tests."}`
	g.replies = [][]string{{call(1, "routine_write", args)}}
	_, proposed, tokens = chatPost(t, r, ck, s, "/projects/demo-app/chat", url.Values{"message": {"Also every 20 merges, with a brief"}})
	args = offered(t, args, heldRoutine(rt))
	equal(t, "the change's proposal", proposed, []string{`proposal {"arguments":` + args + `,"description":"Write a routine, in place of dependency-update in projects/demo-app.yaml:\n\n` +
		`- name: dependency-update\n  title: Dependency update\n  schedule:\n    - cron: 0 6 * * 4\n    - merges: 20\n  files: agent\n` +
		`  brief: routines/demo-app.dependency-update.md\n\nIts brief, routines/demo-app.dependency-update.md:\n\n` +
		`Update the dependencies and run the tests.","expires":"EXPIRES","id":"TOKEN","tool":"routine_write"}`, `done {}`})
	_, done, _ = chatPost(t, r, ck, s, "/projects/demo-app/chat/proposals/"+tokens[0], nil)
	equal(t, "the change's Do it", done, ran("routine_write", args,
		"Pull request #12 changed routine dependency-update in projects/demo-app.yaml and wrote its brief routines/demo-app.dependency-update.md. "+
			"The board shows it once the factory loads the new configuration."))
	changed := original + "routines:\n  - name: dependency-update\n    title: Dependency update\n    schedule:\n      - cron: 0 6 * * 4\n      - merges: 20\n" +
		"    files: agent\n    brief: routines/demo-app.dependency-update.md\n"
	equal(t, "the change's commit", lastCommit(t, infra), []string{"update factory/projects/demo-app.yaml blob1\n" + changed,
		"create factory/routines/demo-app.dependency-update.md\nUpdate the dependencies and run the tests.\n"})
	files["projects/demo-app.yaml"], files["routines/demo-app.dependency-update.md"] = []byte(changed), []byte("Update the dependencies and run the tests.\n")
	if tree, err = policy.ParseTree(files); err != nil {
		t.Fatal(err)
	}
	rt, _ = tree.Routine("demo-app", "dependency-update")
	brief, _ := tree.Brief(rt.Brief)
	equal(t, "the changed routine and its brief", []any{rt.Schedule, rt.Brief, brief},
		[]any{[]policy.Trigger{{Cron: "0 6 * * 4"}, {Merges: 20}}, "routines/demo-app.dependency-update.md", "Update the dependencies and run the tests.\n"})

	chatRows(t, r.events, before, "sebastian",
		kernel.Event{Repository: "demo-app/demo-app", Kind: kernel.EventRoutineWritten, Detail: routineDetail(map[string]any{"routine": "dependency-update", "created": true})},
		kernel.Event{Repository: "demo-app/demo-app", Kind: kernel.EventRoutineWritten, Detail: routineDetail(map[string]any{"routine": "dependency-update", "created": false})})
}

// The agent's own skip, at autonomous with no Do it, reaches the port as
// the project agent's, so the run's note never names the woken human.
func TestTheAgentsRoutineSkipIsTheChatUsers(t *testing.T) {
	r, _ := newWritesRig(t)
	r.routines.views = []upkeep.RoutineView{weeklyBump()}
	_, s := r.loggedIn(t)
	agent := actor{s: s, repository: "sf/code", via: kernel.ViaChat, decider: "agent", level: policy.AutonomyAutonomous}
	if _, err := r.c.doRoutineSkip(t.Context(), agent, "ai-software-factory-code", "weekly-bump", false); err != nil {
		t.Fatal(err)
	}
	equal(t, "the skip's by", r.routines.skips["ai-software-factory-code/weekly-bump"], kernel.ChatUser)
}
