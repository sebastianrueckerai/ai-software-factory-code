package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// forgejoHub mints, lists and revokes like the live admin API: minted
// tokens show up in the list until they are revoked.
type forgejoHub struct {
	mu          sync.Mutex
	tokens      []TokenRef // live list, emptied by revocation
	mintedNames []string   // everything ever minted
	revoked     []int64
	nextID      int64
	calls       []string
	branchHead  string            // the task branch's head; empty = no branch yet
	committers  map[string]string // commit → its committer email; unlisted commits are a worker's
	parents     map[string]string // commit → its first parent; unlisted commits are root commits
	mainHead    string            // the task repository's main head
	comments    []string
	failWrites  int    // write-token mints to answer 502 before succeeding
	prFiles     string // a pull request's files, as Forgejo lists them
	// pulls are GET /pulls/{n} bodies, unlisted: 404; pullStatus answers
	// a number with its status instead
	pulls      map[int64]string
	pullStatus map[int64]int
	// branches are the heads of the fork's branches by name, which answer
	// before branchHead
	branches map[string]string
	// files are the raw files by "<ref>:<path>", unlisted: 404
	files map[string]string
	// statuses are combined-status bodies by commit, unlisted: no check
	// reported; statusReads are the commits read, in order
	statuses    map[string]string
	statusReads []string
	// mergeBases are the merge bases with main of the fork's commits by
	// commit, each one main reaches; the compare of an unlisted commit
	// fails
	mergeBases map[string]string
	// issue is the GET of the card's issue, "" for none; attachments are
	// its attachments' bytes by uuid
	issue       string
	attachments map[string][]byte
}

func (h *forgejoHub) minted() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.mintedNames...)
}

func (h *forgejoHub) srv(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(firstPage(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/tokens"):
			var body struct {
				Name         string
				Scopes       []string
				Repositories []Repo
			}
			json.NewDecoder(r.Body).Decode(&body)
			if slices.Contains(body.Scopes, "write:repository") && h.failWrites > 0 {
				h.failWrites--
				h.calls = append(h.calls, fmt.Sprintf("mint %s %s failed", body.Name, strings.Join(body.Scopes, ",")))
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			h.nextID++
			h.tokens = append(h.tokens, TokenRef{ID: h.nextID, Name: body.Name})
			h.mintedNames = append(h.mintedNames, body.Name)
			repos := []string{}
			for _, repo := range body.Repositories {
				repos = append(repos, repo.String())
			}
			h.calls = append(h.calls, fmt.Sprintf("mint %s %s %s", body.Name, strings.Join(body.Scopes, ","), strings.Join(repos, ",")))
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%d,"sha1":"tok-%s"}`, h.nextID, body.Name)
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/raw/"):
			_, file, _ := strings.Cut(r.URL.Path, "/raw/")
			body, ok := h.files[r.URL.Query().Get("ref")+":"+file]
			if !ok {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, body)
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/commits/") && strings.HasSuffix(r.URL.Path, "/status"):
			_, sha, _ := strings.Cut(r.URL.Path, "/commits/")
			sha = strings.TrimSuffix(sha, "/status")
			h.statusReads = append(h.statusReads, sha)
			io.WriteString(w, cmp.Or(h.statuses[sha], statusBody("")))
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/repos/sf/") && strings.Count(r.URL.Path, "/") == 5:
			fmt.Fprint(w, `{"default_branch":"main"}`)
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/repos/factory-agent/") && strings.Count(r.URL.Path, "/") == 5:
			h.calls = append(h.calls, "fork")
			name := path.Base(r.URL.Path)
			fmt.Fprintf(w, `{"full_name":"factory-agent/%s","fork":true,"private":true,"parent":{"full_name":"sf/%s"}}`, name, name)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/tokens"):
			h.calls = append(h.calls, "list")
			list, _ := json.Marshal(h.tokens)
			w.Write(list)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/comments"):
			var list []map[string]any
			for i, c := range h.comments {
				list = append(list, map[string]any{"id": 501 + i, "body": c, "user": map[string]string{"login": "factory-agent"}})
			}
			b, _ := json.Marshal(list)
			w.Write(b)
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/comments"):
			var body struct{ Body string }
			json.NewDecoder(r.Body).Decode(&body)
			h.comments = append(h.comments, body.Body)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%d}`, 500+len(h.comments))
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/git/commits/"):
			_, sha, _ := strings.Cut(r.URL.Path, "/git/commits/")
			parents := []map[string]string{}
			if p := h.parents[sha]; p != "" {
				parents = append(parents, map[string]string{"sha": p})
			}
			json.NewEncoder(w).Encode(map[string]any{"commit": map[string]any{"committer": map[string]string{"email": cmp.Or(h.committers[sha], "factory-agent@factory.local")}}, "parents": parents})
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/branches/"):
			if strings.HasPrefix(r.URL.Path, "/api/v1/repos/sf/") && strings.HasSuffix(r.URL.Path, "/branches/main") {
				fmt.Fprintf(w, `{"commit":{"id":%q}}`, h.mainHead)
				return
			}
			// task branches live on the fork only
			_, name, _ := strings.Cut(r.URL.Path, "/branches/")
			if head, ok := h.branches[name]; ok && strings.HasPrefix(r.URL.Path, "/api/v1/repos/factory-agent/") {
				fmt.Fprintf(w, `{"commit":{"id":%q}}`, head)
				return
			}
			if h.branchHead == "" || !strings.HasPrefix(r.URL.Path, "/api/v1/repos/factory-agent/") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			fmt.Fprintf(w, `{"commit":{"id":%q}}`, h.branchHead)
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/repos/sf/repo/compare/main...factory-agent:"):
			head := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/sf/repo/compare/main...factory-agent:")
			switch base, ok := h.mergeBases[head]; {
			case !ok:
				http.Error(w, "failed", http.StatusInternalServerError)
			case base == head:
				io.WriteString(w, `{"total_commits":0,"commits":[]}`)
			default:
				fmt.Fprintf(w, `{"total_commits":1,"commits":[{"sha":%q,"parents":[{"sha":%q}]}]}`, head, base)
			}
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/api/v1/repos/factory-agent/") && strings.HasSuffix(r.URL.Path, "/commits") && r.URL.Query().Get("not") != "":
			// the commits of sha past not: none when not reaches sha
			// through the parents
			sha := r.URL.Query().Get("sha")
			for c, i := r.URL.Query().Get("not"), 0; c != "" && i < 64; c, i = h.parents[c], i+1 {
				if c == sha {
					io.WriteString(w, `[]`)
					return
				}
			}
			fmt.Fprintf(w, `[{"sha":%q}]`, sha)
		case r.Method == "GET" && r.URL.Path == "/api/v1/repos/sf/repo/commits" && r.URL.Query().Get("not") == "main":
			// main reaches every merge base: none lies past main
			io.WriteString(w, `[]`)
		case r.Method == "DELETE":
			var id int64
			fmt.Sscanf(r.URL.Path, "/api/v1/users/factory-agent/tokens/%d", &id)
			kept := h.tokens[:0]
			for _, tok := range h.tokens {
				if tok.ID != id {
					kept = append(kept, tok)
				}
			}
			h.tokens = kept
			h.revoked = append(h.revoked, id)
			h.calls = append(h.calls, fmt.Sprintf("revoke %d", id))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "GET" && path.Base(path.Dir(r.URL.Path)) == "pulls":
			h.calls = append(h.calls, "pull "+path.Base(r.URL.Path))
			var n int64
			fmt.Sscanf(path.Base(r.URL.Path), "%d", &n)
			body, ok := h.pulls[n]
			switch {
			case h.pullStatus[n] != 0:
				w.WriteHeader(h.pullStatus[n])
			case !ok:
				http.NotFound(w, r)
			default:
				io.WriteString(w, body)
			}
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/files") && h.prFiles != "":
			io.WriteString(w, h.prFiles)
		case r.Method == "GET" && path.Base(path.Dir(r.URL.Path)) == "issues" && h.issue != "":
			io.WriteString(w, h.issue)
		case strings.HasSuffix(r.URL.Path, "/labels") && (r.Method == "GET" || r.Method == "PUT"):
			// a state label mirror: the card's issue takes the state/* label
			io.WriteString(w, "[]")
		case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/attachments/") && h.attachments != nil:
			w.Write(h.attachments[strings.TrimPrefix(r.URL.Path, "/attachments/")])
		case r.Method == "GET" && r.URL.Path == "/api/v1/repos/sf/repo/contents/"+imagesPath:
			// the repository declares no images: a request_tool's check finds none
			http.NotFound(w, r)
		default:
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func envLine(ev harness.Event) string {
	b, _ := json.Marshal(harness.WorkerEnvelope{Type: "event", Event: &ev})
	return string(b)
}

func resultLine(success bool, summary string) string {
	b, _ := json.Marshal(harness.WorkerEnvelope{Type: "result", Result: &harness.Result{Success: success, Summary: summary}})
	return string(b)
}

func testRunnerConfig() RunnerConfig {
	return RunnerConfig{
		AgentNamespacePrefix: "factory-agents-",
		WorkerImage:          "reg/worker@sha256:abc",
		SandboxBaseImage:     "reg/sandbox-base@sha256:bcd",
		RegistryHost:         "store.test",
		PullSecret:           "forgejo-registry",
		FactoryNamespace:     "factory",
		GatewayURL:           "http://factory-gateway.factory.svc.cluster.local:8081",
		GitBaseURL:           "http://forgejo-http.forgejo.svc.cluster.local:3000",
		Models:               ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens:         8192,
		HeadroomTokens:       16384,
		ChecksPoll:           time.Millisecond,
		EgressCanary:         "example.com:443",
		EgressDirectIP:       "192.0.2.7:443",
		Supervisor:           SupervisorConfig{RepetitionEvents: 24},
		Policy:               testPolicyVersion,
		PolicyVersion: func(_ context.Context, id int64) (policy.Version, bool, error) {
			return testPolicyVersion(), id == testPolicyVersion().ID, nil
		},
		Leases:      &fakeLeases{},
		Gates:       &GateWatch{},
		LastFailure: func(context.Context, string, string) (string, error) { return "", nil },
		Workflows:   &fakeWorkflows{},
	}
}

// setLimits changes the limits of the runner's policy version.
// setDetectors sets the supervisor detectors, in seconds, of the version r
// runs.
func setDetectors(r *Runner, seconds map[string]int) {
	v := r.cfg.Policy()
	v.Document.Supervisor = seconds
	r.cfg.Policy = func() policy.Version { return v }
}

func setLimits(r *Runner, change func(*policy.Limits)) {
	v := r.cfg.Policy()
	change(&v.Document.Limits)
	r.cfg.Policy = func() policy.Version { return v }
}

// testPolicyVersion is version 7 of testPolicyYAML.
func testPolicyVersion() policy.Version {
	files := testFiles(testPolicyYAML)
	files["projects/repo.yaml"] = []byte(policy.Header("projects/repo.yaml") +
		"\nrepository: sf/repo\nmerge_rule: human\nobjects: seed\nagents: none\ntokens: {read: forgejo-config}\nchain: {mode: off}\n")
	tree, err := policy.ParseTree(files)
	if err != nil {
		panic(err)
	}
	return policy.Version{ID: 7, Commit: "c7", Tree: tree}
}

// fakeLeases is the registry's live leased addresses by task.
type fakeLeases struct {
	mu           sync.Mutex
	byID         map[string][]string
	commissioned []cloudres.Commissioned // what the next claim returns
}

func (f *fakeLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.commissioned
	f.commissioned = nil
	return out, nil
}

func (f *fakeLeases) LiveAddresses(context.Context) (map[string][]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string][]string{}
	for k, v := range f.byID {
		out[k] = v
	}
	return out, nil
}

// unexpectedSupervisor is a supervisor model whose gateway answers no to
// the fact whether an ask names several things and reports every other
// call, with the source that names a stray: the request line, the
// User-Agent, the remote address and the first 12 characters of the
// bearer token.
func unexpectedSupervisor(t *testing.T, report func(format string, args ...any)) *SupervisorModel {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if r.URL.Path == "/v1/chat/completions" && r.Header.Get(gateway.HeaderFactoryPurpose) == policy.PurposeSeveralAsks {
			io.WriteString(w, answerReply(`{"several":false}`))
			return
		}
		report("unexpected supervisor call %s %s from %s, User-Agent %q, token %q",
			r.Method, r.URL.Path, r.RemoteAddr, r.UserAgent(), token[:min(12, len(token))])
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return testSupervisorModel(srv.URL)
}

// newTestRunner wires a runner against scripted backends and a queued task.
func newTestRunner(t *testing.T, task Task, kube *fakeKube, objects objects.ObjectStore) (*Runner, *forgejoHub, *fakeStore) {
	t.Helper()
	// main is where the task was filed unless a test moves it
	hub := &forgejoHub{nextID: 100, mainHead: cmp.Or(task.SHA, "m0")}
	fjSrv := hub.srv(t)
	ll := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/key/list" {
			io.WriteString(w, `{"keys":[],"total_pages":0}`)
			return
		}
		w.WriteHeader(200)
	}))
	t.Cleanup(ll.Close)
	store := newFakeStore()
	if err := store.CreateTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	kube.sourceData["factory/forgejo-registry"] = map[string]string{".dockerconfigjson": "{}"}
	completion := &Completion{
		Store:   store,
		Forgejo: &Forgejo{BaseURL: fjSrv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"},
		LiteLLM: &LiteLLMAdmin{BaseURL: ll.URL, MasterKey: "mk"},
	}
	// a test that expects a supervisor call replaces this with a fakeLiteLLM
	sup := unexpectedSupervisor(t, t.Errorf)
	runner, err := NewRunner(testRunnerConfig(), store, kube, completion.Forgejo, completion, objects, sup)
	if err != nil {
		t.Fatal(err)
	}
	runner.stopWait = 500 * time.Millisecond
	runner.endpointWait = 50 * time.Millisecond
	runner.startPoll = 10 * time.Millisecond
	runner.newOwner = func() string { return "own" }
	return runner, hub, store
}

// soloRig is a test runner on a fresh kube and object store.
func soloRig(t *testing.T, task Task) (*Runner, *fakeKube, *forgejoHub, *fakeStore) {
	t.Helper()
	kube := newFakeKube()
	runner, hub, store := newTestRunner(t, task, kube, &fakeObjectStore{})
	return runner, kube, hub, store
}

// runSession executes the RunSession activity in a Temporal test activity
// environment rooted at ctx (nil: background), with heartbeat details from
// a previous attempt when dead is set; the pods the session creates take
// bodies as their logs at their creation, in order.
func runSession(t *testing.T, ctx context.Context, r *Runner, in SessionInput, dead *sessionProgress, bodies ...string) (SessionResult, error) {
	t.Helper()
	return runSessionIn(t, r, in, bodies, func(env *testsuite.TestActivityEnvironment) {
		if ctx != nil {
			env.SetWorkerOptions(worker.Options{BackgroundActivityContext: ctx})
		}
		if dead != nil {
			env.SetHeartbeatDetails(*dead)
		}
	})
}

func runSessionIn(t *testing.T, r *Runner, in SessionInput, bodies []string, setup func(*testsuite.TestActivityEnvironment)) (SessionResult, error) {
	t.Helper()
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	env := suite.NewTestActivityEnvironment()
	r.RegisterActivities(env)
	setup(env)
	kube := r.kube.(*fakeKube)
	kube.mu.Lock()
	kube.nextLogs = bodies
	kube.mu.Unlock()
	defer func() {
		kube.mu.Lock()
		kube.nextLogs = nil
		kube.mu.Unlock()
	}()
	var res SessionResult
	val, err := env.ExecuteActivity(ActivityRunSession, in)
	if err == nil {
		err = val.Get(&res)
	}
	return res, err
}

func pushedLine(commit string) string {
	return envLine(harness.Event{Kind: harness.EventPushed, Time: time.Now(), Detail: map[string]any{"branch": "factory/t1", "commit": commit}})
}

// initContainer is the pod spec's init container name.
func initContainer(t *testing.T, spec map[string]any, name string) map[string]any {
	t.Helper()
	for _, ic := range spec["initContainers"].([]any) {
		if ic.(map[string]any)["name"] == name {
			return ic.(map[string]any)
		}
	}
	t.Fatalf("no init container %s in %v", name, spec["initContainers"])
	return nil
}

// podEnv flattens a pod's worker container env into name → value.
func podEnv(p *fakePod) map[string]string {
	return containerEnv(p.spec["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any))
}

// containerEnv flattens a container's env into name → value, a secret
// reference into secret:<name>/<key>.
func containerEnv(container map[string]any) map[string]string {
	env := map[string]string{}
	for _, e := range container["env"].([]map[string]any) {
		if v, ok := e["value"].(string); ok {
			env[e["name"].(string)] = v
		} else if ref, ok := e["valueFrom"].(map[string]any)["secretKeyRef"].(map[string]any); ok {
			env[e["name"].(string)] = fmt.Sprintf("secret:%s/%s", ref["name"], ref["key"])
		}
	}
	return env
}

// loopFailure is one turn of "edit, test, same failure".
func loopFailure(i int) string {
	return envLine(harness.Event{Kind: harness.EventFileChange, Time: time.Now(), Detail: map[string]any{"path": "notes.md", "sha256": fmt.Sprint("h", i)}}) + "\n" +
		envLine(harness.Event{Kind: harness.EventCommand, Time: time.Now(), Detail: map[string]any{
			"command": "sh scripts/loopcheck.sh", "exit": 1, "output": fmt.Sprintf("loopcheck: FAIL at 10:00:%02d", i)}}) + "\n"
}

func supervisedTask(id string) Task {
	return Task{ID: id, Status: "running", Objective: "make loopcheck pass", Repository: "sf/repo", BudgetEUR: 0.3, SpentEUR: 0.05, IssueNumber: 7,
		RequiredCapabilities: []string{policy.ClassCoder}, Track: "direct"}
}

// stalled is a live session on node sf-1 whose log hangs, so the
// no_progress detector trips after a second; asks are the worker's /wip
// asks so far, the interim push's.
type stalled struct {
	runner *Runner
	kube   *fakeKube
	worker *fakeWorkerEndpoint
	chat   *scriptedChat
	spy    *placeSpy
}

func (g stalled) asks() int {
	g.worker.mu.Lock()
	defer g.worker.mu.Unlock()
	return len(slices.DeleteFunc(slices.Clone(g.worker.texts), func(s string) bool { return !strings.HasPrefix(s, "POST /wip") }))
}

func objGet(s *fakeObjectStore, key string) []byte {
	b, _ := s.Get(context.Background(), key)
	return b
}

// zaiFilterSummary is z.ai's refusal of filtered content as LiteLLM passes
// it on: business code 1301 inside the provider's error body, HTTP 400.
const zaiFilterSummary = `AI_APICallError: litellm.BadRequestError: ZaiException - {"error":{"code":"1301","message":"System detected potentially unsafe or sensitive content in input or generation. Please avoid prompts that may produce sensitive content."}} (status 400)`

// closeAsk is an agent's request_close.
var closeAsk = AgentAsk{Kind: AskClose, Reason: "the upstream failed for a minute", Evidence: "the gateway's log holds no error since 04:09"}
