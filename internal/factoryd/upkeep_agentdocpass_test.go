package factoryd

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

var (
	liveConfig = map[string][]byte{"policy.yaml": []byte("time_zone: Europe/Berlin\n"), "projects/ai-software-factory-code.yaml": []byte("repository: sf/ai-software-factory-code\n")}
	// regeneration is what the pod's agentdoc hands back, its paths in the
	// pod's clone of the document repository: title.md differs from the
	// committed one in its pins alone.
	regeneration = agentdoc.Result{Files: map[string]string{
		"../design/docs/agents/coding.md":       "coding v2\n",
		"../design/docs/agents/raw/coding.json": "{}\n",
		"../design/docs/agents/title.md":        "title at c0dec0d\n",
		"../design/docs/card-flow.md":           "flow v2\n",
	}, Gone: []string{"../design/docs/agents/old.md"}}
)

// resultLog is the pod's log: what agentdoc printed, then res.
func resultLog(t *testing.T, printed string, res agentdoc.Result) string {
	t.Helper()
	enc, err := res.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return printed + enc
}

// agentdocPod is an UpstreamPod with the worker image and the rolled
// commit, the bot a user of its token API.
func agentdocPod(t *testing.T) *UpstreamPod {
	t.Helper()
	u := newUpstreamPod(t)
	u.WorkerImage, u.Commit = workerImage, rolledCommit
	f := tokens(t, u)
	f.mu.Lock()
	f.users["factory-agent"] = "factory-agent@factory.local"
	f.mu.Unlock()
	return u
}

// configAt is the configuration tree's files at each commit.
type configAt map[string]map[string][]byte

func (c configAt) Head(context.Context) (string, error) { return "", fmt.Errorf("no head") }

func (c configAt) Files(_ context.Context, commit string) (map[string][]byte, error) {
	files, ok := c[commit]
	if !ok {
		return nil, fmt.Errorf("no commit %s", commit)
	}
	return files, nil
}

// agentMap is the code project's routine of pass agentdoc, which runs on
// demand.
var agentMap = policy.Routine{Name: "agent-map", Title: "Regenerate the agent context map and the card flow",
	Why:   "The map and the card flow are generated from the code and the live configuration, so a design repository that lags them shows a shape the factory lost.",
	Files: policy.FilesReport, Pass: policy.PassAgentdoc}

const designAPI = "/api/v1/repos/sf/ai-software-factory"

// designForge is the document repository as the agentdoc pass commits
// into it: master's files, the credential of each call and the commits it
// took. Every other call is codeIssues'.
type designForge struct {
	mu      sync.Mutex
	master  map[string]string
	auths   []string
	commits []map[string]any
}

func (f *designForge) handler(t *testing.T, issues http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p != designAPI && !strings.HasPrefix(p, designAPI+"/") {
			issues(w, r)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		answer := func(status int, v any) {
			w.WriteHeader(status)
			json.NewEncoder(w).Encode(v) // #nosec G104 -- test stub
		}
		switch {
		case p == designAPI && r.Method == http.MethodGet:
			answer(http.StatusOK, map[string]string{"default_branch": "master"})
		case strings.HasPrefix(p, designAPI+"/contents/") && r.Method == http.MethodGet && r.URL.Query().Get("ref") == "master":
			file := strings.TrimPrefix(p, designAPI+"/contents/")
			body, ok := f.master[file]
			if !ok {
				http.NotFound(w, r)
				return
			}
			answer(http.StatusOK, map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(body)), "encoding": "base64", "sha": "blob-" + file})
		case p == designAPI+"/contents" && r.Method == http.MethodPost:
			var in map[string]any
			json.NewDecoder(r.Body).Decode(&in) // #nosec G104 -- test stub
			f.commits = append(f.commits, in)
			answer(http.StatusCreated, map[string]any{"commit": map[string]string{"sha": "d0c5d0c5d0c5d0c5d0c5d0c5d0c5d0c5d0c5d0c5"}})
		default:
			t.Errorf("the document repository took %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}
}

// agentdocRun is the code project's runner with the agent-map routine,
// the document repository its chat names, served by the forge, the docs
// writer's token, the configuration in force at configCommit, and the pod
// whose log and exit answer.
func agentdocRun(t *testing.T, log string, exit int32) (*Runner, *fakeStore, *UpstreamPod, *designForge) {
	t.Helper()
	tree := withRoutines(routineTree(t), codeProject, agentMap)
	p := tree.Projects[codeProject]
	p.Chat = &policy.ChatConfig{DocRepo: "sf/ai-software-factory"}
	tree.Projects[codeProject] = p
	r, store, issues, _ := routineRunner(t, tree)
	forge := &designForge{master: map[string]string{"docs/agents/coding.md": "coding v1\n", "docs/agents/title.md": "title at c0dec0d\n",
		"docs/agents/old.md": "old\n", "docs/card-flow.md": "flow v1\n"}}
	srv := httptest.NewServer(forge.handler(t, issues.handler(t)))
	t.Cleanup(srv.Close)
	r.forgejo = &Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	r.DocsToken = "docs-tok"
	v := policy.Version{Commit: configCommit, Tree: tree}
	r.cfg.Policy, r.cfg.GitBaseURL = func() policy.Version { return v }, gitBase
	r.Config = configAt{configCommit: liveConfig}
	u := agentdocPod(t)
	podKube(u).run = func(map[string]string) (string, int32) { return log, exit }
	r.Upstream = u
	return r, store, u, forge
}

// A regeneration that moves files commits them into the document repository's default
// branch in one commit as the docs writer, and deletes a file the map drops. The run
// reports the count and the commit and files no card. Run again, it commits nothing.
func TestRoutineRunAgentdocCommitsTheRegeneration(t *testing.T) {
	ctx := context.Background()
	r, store, u, forge := agentdocRun(t, resultLog(t, staleLog, regeneration), 0)
	res, err := r.RoutineRun(ctx, RoutineRunInput{Project: codeProject, Routine: "agent-map", Trigger: TriggerRunNow, Due: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if want := (RoutineRunResult{Outcome: "reported", Note: "regenerated 4 files, commit d0c5d0c"}); res != want {
		t.Errorf("result %+v, want %+v", res, want)
	}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	want := []map[string]any{{"branch": "master", "message": "agents: the map and the card flow regenerate at code c0dec0d\n\nFactory-Role: routine\n", "files": []any{
		map[string]any{"operation": "update", "path": "docs/agents/coding.md", "sha": "blob-docs/agents/coding.md", "content": b64("coding v2\n")},
		map[string]any{"operation": "create", "path": "docs/agents/raw/coding.json", "sha": "", "content": b64("{}\n")},
		map[string]any{"operation": "update", "path": "docs/card-flow.md", "sha": "blob-docs/card-flow.md", "content": b64("flow v2\n")},
		map[string]any{"operation": "delete", "path": "docs/agents/old.md", "sha": "blob-docs/agents/old.md", "content": ""},
	}}}
	if !reflect.DeepEqual(forge.commits, want) {
		t.Errorf("commits\n%v\nwant\n%v", forge.commits, want)
	}
	for _, a := range forge.auths {
		if a != "token docs-tok" {
			t.Fatalf("a call on the document repository carried %q, want the docs writer's token", a)
		}
	}
	pokes := routinePokes(t, r, store)
	if len(pokes) != 1 || pokes[0].m.Content != "Nothing for you. Regenerated the agent context map and the card flow: 4 files, commit d0c5d0c." ||
		pokes[0].m.Decider != "routine agent-map · run 1 · on demand" {
		t.Errorf("pokes %+v", pokes)
	}
	if len(store.tasks) != 0 || len(podKube(u).created) != 1 {
		t.Errorf("tasks %v, pods %d: want no card after one pod", store.tasks, len(podKube(u).created))
	}

	podKube(u).run = func(map[string]string) (string, int32) {
		return resultLog(t, "agentdoc: current\n", agentdoc.Result{}), 0
	}
	res, err = r.RoutineRun(ctx, RoutineRunInput{Project: codeProject, Routine: "agent-map", Trigger: TriggerRunNow, Due: time.Now().Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if want := (RoutineRunResult{Outcome: "no change", Note: "the map and the card flow are current"}); res != want || len(forge.commits) != 1 || len(routinePokes(t, r, store)) != 1 {
		t.Errorf("result %+v, commits %d: want no change and the one commit", res, len(forge.commits))
	}
}

// A regeneration master holds already, a human's commit having landed it,
// commits nothing and ends the run "no change".
func TestRoutineRunAgentdocCommitsNothingMasterHolds(t *testing.T) {
	r, store, _, forge := agentdocRun(t, resultLog(t, staleLog, agentdoc.Result{Files: map[string]string{"../design/docs/agents/title.md": "title at c0dec0d\n"}}), 0)
	res, err := r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "agent-map", Trigger: TriggerRunNow, Due: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if want := (RoutineRunResult{Outcome: "no change", Note: "the map and the card flow are current"}); res != want || len(forge.commits) != 0 ||
		len(store.tasks) != 0 || len(routinePokes(t, r, store)) != 0 {
		t.Errorf("result %+v, commits %v, tasks %v", res, forge.commits, store.tasks)
	}
}

// A pod that fails commits nothing and fails the run with its words. A factoryd without
// the docs writer's token and a project with no document repository are refused for good
// before any pod.
func TestRoutineRunAgentdocFailsLoud(t *testing.T) {
	r, store, _, forge := agentdocRun(t, "agentdoc: symbols: factoryd.Sizing is gone from the code\n", 1)
	_, err := r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "agent-map", Trigger: TriggerRunNow, Due: time.Now()})
	if err == nil || !strings.HasPrefix(err.Error(), "the agentdoc pod failed with exit 1: agentdoc: symbols: factoryd.Sizing is gone from the code") ||
		len(store.tasks) != 0 || len(forge.auths) != 0 {
		t.Errorf("err %v, tasks %v, calls %d", err, store.tasks, len(forge.auths))
	}

	r, _, u, forge := agentdocRun(t, resultLog(t, staleLog, regeneration), 0)
	r.DocsToken = ""
	_, err = r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "agent-map", Trigger: TriggerRunNow, Due: time.Now()})
	if err == nil || err.Error() != "routine agent-map: the agentdoc pass commits as the docs writer, and this factoryd has no FORGEJO_DOCS_TOKEN (type: terminal, retryable: false)" ||
		len(podKube(u).created) != 0 || len(forge.auths) != 0 {
		t.Errorf("err %v, pods %d, calls %d", err, len(podKube(u).created), len(forge.auths))
	}

	r, store, u, _ = agentdocRun(t, resultLog(t, staleLog, regeneration), 0)
	v := r.cfg.Policy()
	v.Tree.Projects = maps.Clone(v.Tree.Projects)
	p := v.Tree.Projects[codeProject]
	p.Chat = nil
	v.Tree.Projects[codeProject] = p
	r.cfg.Policy = func() policy.Version { return v }
	_, err = r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "agent-map", Trigger: TriggerRunNow, Due: time.Now()})
	if err == nil || err.Error() != "routine agent-map: project ai-software-factory-code names no document repository to commit into: set chat.doc_repo (type: terminal, retryable: false)" ||
		len(store.tasks) != 0 || len(podKube(u).created) != 0 {
		t.Errorf("err %v, tasks %v, pods %d", err, store.tasks, len(podKube(u).created))
	}
}
