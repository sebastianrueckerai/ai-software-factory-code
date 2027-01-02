package session_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/workertest"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/fakemodel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const (
	repo    = "sf/ai-software-factory-code"
	fork    = "factory-agent/ai-software-factory-code"
	gitBase = "http://forgejo-http.forgejo.svc.cluster.local:3000"
)

// policyVersion is the rig's pinned policy: the session limits, the
// classes and the risk rules of the whole plan's tests.
func policyVersion() policy.Version {
	files := map[string][]byte{
		"policy.yaml": []byte(policy.Header("policy.yaml") + `
version: 1
budget:
  task_default_eur: 2
  plan_eur: 2
  task_max_eur: 5
  day_eur: 20
  month_eur: 50
tracks: {direct: {line_bound: 600}, plan: {session_time: 20m}}
limits: {sessions: 3, agent_time: 10m, supervisor_timeout: 6m, stronger_after: 1}
classes:
  coder:
    session: code
    models: [small, big]
    tools: {}
    review_model: big
    supervisor_model: supervisor
  planner:
    session: plan
    models: [small, big]
    supervisor_model: supervisor
    time: {agent_time: 30m, check_in: 0s}
    tools: {file_spec: {}, file_criteria: {}, file_cards: {}, put_card: {}, plan_list: {}, plan_read: {}, plan_drop: {}}
prices:
  max_output_tokens: {small: 32768, big: 32768, supervisor: 32768, operator: 32768, pulse: 32768}
risk:
  classes:
    - {name: forbidden, outcome: forbidden}
    - {name: migration, outcome: requires_approval, migration: true}
    - {name: policy, outcome: requires_approval, human: true}
    - {name: cluster, outcome: requires_approval, second_audit: true}
    - {name: high, outcome: requires_approval}
    - {name: normal, outcome: requires_approval}
  rules:
    - {class: forbidden, paths: [".forgejo/**", ".gitea/**", ".github/**"]}
    - {class: migration, paths: ["internal/*/migrations/**", "internal/policy/schema.sql"]}
    - {class: high, paths: ["k8s/**", "**/Dockerfile*", "go.mod", "go.sum"]}
    - {class: forbidden, paths: ["elsewhere/**"]}
  default: normal
  objects:
    repository: sf/ai-software-factory-code
    root: clusters/sf
    store: store.example
    human: [a/ConfigMap/human]
    base: [/Namespace/*]
    base_files: [k8s/base/**]
    alerts: [a/ConfigMap/alerts]
    harmless: []
    rules:
      - {class: forbidden, paths: [".forgejo/**", "reserved/**"]}
      - {class: migration, paths: ["internal/*/migrations/**"]}
envelope_default: {monthly_eur: 10, server_types: [cx23], max_count: 2, max_lease_hours: 4, volume_max_gb: 20}
`),
		"processes/maintenance.yaml": []byte(policy.Header("processes/maintenance.yaml") + `
tracks:
  direct: {class: coder}
merge: {queue: none}
stages:
  - {name: checks, on_findings: agent, enabled: true}
  - {name: policy, on_findings: fail, enabled: true}
  - {name: review, on_findings: agent, enabled: true}
  - {name: approval, on_findings: human, enabled: true}
  - {name: merge, on_findings: human, enabled: true}
`),
		"processes/spec.yaml": []byte(policy.Header("processes/spec.yaml") + `
tracks:
  direct: {class: coder}
  plan: {class: planner, plan: {max_cards: 12, min_cards: 1, foundation: true, integration: true}}
dependencies: {wait_until: merged, on_failed: human}
merge: {queue: project}
stages:
  - {name: policy, on_findings: fail, enabled: true}
  - {name: checks, on_findings: agent, enabled: true}
  - {name: approval, on_findings: human, enabled: true}
  - {name: merge, on_findings: human, enabled: true}
`),
		"projects/repo.yaml": []byte(policy.Header("projects/repo.yaml") +
			"\nrepository: sf/ai-software-factory-code\nmerge_rule: human\nobjects: seed\nagents: none\ntokens: {read: forgejo-config}\nchain: {mode: off}\n"),
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		panic(err)
	}
	return policy.Version{ID: 7, Commit: "c7", Tree: tree}
}

// flowBook answers the runner's workflow calls with their record alone.
type flowBook struct {
	starts []string
	alive  bool
}

func (b *flowBook) Start(_ context.Context, taskID string) error {
	b.starts = append(b.starts, taskID)
	return nil
}

func (b *flowBook) Signal(context.Context, string, string, activityio.TaskSignal) error { return nil }

func (b *flowBook) Reopen(context.Context, string, string, activityio.TaskSignal) error { return nil }

func (b *flowBook) StartRoutineRun(context.Context, activityio.RoutineRunInput) error { return nil }

func (b *flowBook) Terminate(context.Context, string, string, string) error { return nil }

func (b *flowBook) RunningRuns(context.Context) ([]activityio.RunningRun, error) { return nil, nil }

func (b *flowBook) Alive(context.Context, string) (bool, error) { return b.alive, nil }

// rigStore is the Postgres store with the project the sessions run on:
// no project part registers one in a session test.
type rigStore struct {
	*factoryd.PGStore
	noProject bool
}

func (s rigStore) ProjectByRepository(_ context.Context, repository string) (kernel.Project, bool, error) {
	if s.noProject {
		return kernel.Project{}, false, nil
	}
	return kernel.Project{Name: strings.ReplaceAll(repository, "/", "-"), Repository: repository,
		MergeRule: "human", Objects: "seed", Agents: "coder", File: true,
		Tokens: policy.SeedTokens{Read: policy.SecretCIRegistrar, Actions: policy.SecretCIRegistrar,
			Merge: policy.SecretMerge, Gate: policy.SecretGate, Chat: policy.SecretChat},
		Process: "maintenance", Tracks: policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder}}}, true, nil
}

// world is the rig of one session test: the runner over a Postgres store,
// a fake Kubernetes API server, a fake Forgejo, a fake worker endpoint and
// a fake gateway, each reached through its real client.
type world struct {
	t      *testing.T
	pg     *rigStore
	runner *factoryd.Runner
	kube   *kubetest.Server
	fj     *forgetest.Forgejo
	worker *workertest.Server
	flows  *flowBook
	gw     *gatewayFake
	sup    *factoryd.SupervisorModel
	s3     *objects.S3
	store  *objectstest.Store

	pods     []string            // the pod paths RunSession created, in order
	podEnvs  []map[string]string // each pod's worker env, as it was created with
	podSpecs []map[string]any    // each pod's spec as it was created with
	nsPolicy []kubetest.Request  // every write of the namespace's objects, up to the pod's creation
	pending  bool                // the runs' pods stay Pending: runPod serves none of them
}

// newWorld builds the rig: one Postgres database (emptied), the fake
// Kubernetes server, the fake Forgejo with the task's repository and its
// fork, the fake object store, the fake gateway and the runner over them.
func newWorld(t *testing.T) *world { return newWorldStore(t, worldOpts{}) }

// worldOpts shape a world: with noProject its store's ProjectByRepository
// answers no project; with fakeGit its git base is the fake forge's
// loopback URL, for a git that runs as a subprocess and so reaches no
// cluster name the in-process clients rewrite; with architect the
// project has an architect for every structure rule.
type worldOpts struct{ noProject, fakeGit, architect, registered bool }

// newWorldStore builds the world o shapes.
func newWorldStore(t *testing.T, o worldOpts) *world {
	t.Helper()
	pg := &rigStore{PGStore: factorydtest.Store(t, "session"), noProject: o.noProject}
	kc := kubetest.New(t)
	seedPullSecret(t, kc)
	fj := forgetest.New(t)
	seedRepos(t, fj)
	store := objectstest.New(t)
	s3 := &objects.S3{Endpoint: store.URL, Region: store.Region, Bucket: store.Bucket,
		AccessKey: store.AccessKey, SecretKey: store.SecretKey, HTTP: store.Client()}
	gw := newGateway(t)
	flows := &flowBook{}
	version := policyVersion
	if o.architect {
		version = func() policy.Version {
			v := policyVersion()
			p := v.Projects["repo"]
			p.Architect = &policy.Architect{Rules: []string{"structure/*"}, File: "architecture/layers.json"}
			v.Projects["repo"] = p
			return v
		}
	}
	projectsToken := ""
	if o.registered {
		projectsToken = "projects-tok"
		of := version
		version = func() policy.Version {
			v := of()
			p := v.Projects["repo"]
			p.Objects = policy.ObjectsFactory
			v.Projects["repo"] = p
			return v
		}
	}
	cfg := factorydtest.Config(version)
	cfg.WorkerImage = "store.test/factory/worker@sha256:abc"
	cfg.PullSecret = "forgejo-registry"
	cfg.FactoryNamespace = "factory"
	cfg.GatewayURL = gw.url
	cfg.GitBaseURL = gitBase
	if o.fakeGit {
		cfg.GitBaseURL = fj.URL
	}
	worker := workertest.New(t)
	cfg.WorkerPort = worker.Port()
	cfg.ChecksPoll = time.Millisecond
	cfg.Health = codehealth.NewStore(pg.DB())
	cfg.Workflows = flows
	cfg.Timeline = &factoryd.Timeline{Objects: s3, Store: pg, Events: pg}
	runner, err := factoryd.NewRunner(cfg, pg, kubeFrom(t, kc), &forge.Forgejo{BaseURL: fj.URL, BotUser: fj.BotUser, BotPassword: fj.BotPassword, ProjectsToken: projectsToken, Seeded: map[string]string{policy.SecretMerge: "merge-tok"}},
		&factoryd.Completion{Store: pg, Forgejo: &forge.Forgejo{BaseURL: fj.URL, BotUser: fj.BotUser, BotPassword: fj.BotPassword},
			LiteLLM: &factoryd.LiteLLMAdmin{BaseURL: gw.litellm, MasterKey: "mk"}},
		s3, gw.sup)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	t.Cleanup(runner.WaitRungs)
	// the runner places each session's pod as main's factoryd does: one
	// big node serves every session a row runs, and a row that tests the
	// wait for room replaces it with a smaller one
	runner.Placer = &factoryd.Placer{Kube: kubeFrom(t, kc), Repos: chain.CIReposOf(pg),
		Need: runner.TrackNeed, Namespace: runner.SessionNamespace}
	kc.Put("/api/v1/nodes/sf-1", nodeJSON())
	return &world{t: t, pg: pg, runner: runner, kube: kc, fj: fj, worker: worker, flows: flows,
		gw: gw, sup: gw.sup, s3: s3, store: store}
}

// nodeJSON is the rig's one node, big enough for any session pod a row
// runs on it.
func nodeJSON() string {
	return `{"apiVersion":"v1","kind":"Node","metadata":{"name":"sf-1"},` +
		`"status":{"allocatable":{"cpu":"8000m","memory":"64Gi","ephemeral-storage":"1Ti"},` +
		`"capacity":{"cpu":"8000m","memory":"64Gi","ephemeral-storage":"1Ti"},` +
		`"conditions":[{"type":"Ready","status":"True"}]}}`
}

// seedPullSecret puts the registry pull secret the sandbox pods copy.
func seedPullSecret(t *testing.T, kc *kubetest.Server) {
	t.Helper()
	kc.Put("/api/v1/namespaces/factory/secrets/forgejo-registry",
		`{"data":{".dockerconfigjson":"e30="}}`)
}

// seedRepos makes the task's repository with a main branch and the bot's
// fork of it.
func seedRepos(t *testing.T, fj *forgetest.Forgejo) {
	t.Helper()
	fj.AddUser("sebastian", "")
	fj.AddOrg("sf", "sebastian")
	// the bot reads the task's repository: the factory's own repo, whose
	// branch heads and main every session's start and interim push read
	fj.AddRepo(repo, map[string]string{"README.md": "# repo\n"}).Private = false
	frk := fj.AddRepo(fork, nil)
	frk.Private, frk.Fork, frk.Parent, frk.HasActions = true, true, repo, false
}

// task seeds the rig's task row.
func (w *world) task(task kernel.Task) kernel.Task {
	if err := w.pg.CreateTask(context.Background(), task); err != nil {
		w.t.Fatalf("CreateTask: %v", err)
	}
	return task
}

// run drives one RunSession to its end with no hooks.
func (w *world) run(in activityio.SessionInput, parts ...string) (activityio.SessionResult, error) {
	return w.runWith(in, parts, nil, nil)
}

// actEnv is a Temporal test activity environment with the runner's
// activities registered.
func (w *world) actEnv() *testsuite.TestActivityEnvironment {
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(log.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	env := suite.NewTestActivityEnvironment()
	w.runner.RegisterActivities(env)
	return env
}

// runPod starts the session's pod as its namespace appears and serves its
// log's first part.
func (w *world) runPod(t *testing.T, done <-chan struct{}, taskID string, parts []string) {
	t.Helper()
	ns := "factory-agents-" + taskID
	for {
		select {
		case <-done:
			return
		default:
		}
		pods := w.podsOf(ns)
		if len(pods) > len(w.pods) {
			w.pods = pods
			pod := pods[len(pods)-1]
			w.podEnvs = append(w.podEnvs, podEnvOf(w.t, w.kube, pod))
			if podObj, ok := w.kube.Object(pod); ok {
				w.podSpecs = append(w.podSpecs, podObj["spec"].(map[string]any))
			}
			for _, r := range w.kube.Requests() {
				if (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch) &&
					strings.Contains(r.Path, "/namespaces/"+ns+"/") {
					w.nsPolicy = append(w.nsPolicy, r)
				}
			}
			if !w.pending {
				w.kube.SetPodStatus(pod, "Running", "127.0.0.1")
				w.kube.SetLog(pod, joinParts(parts, 0))
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// podEnvOf is the worker container's environment as the pod was created
// with it.
func podEnvOf(t *testing.T, kc *kubetest.Server, podPath string) map[string]string {
	t.Helper()
	pod, ok := kc.Object(podPath)
	if !ok {
		t.Fatalf("no pod at %s", podPath)
	}
	return envOf(pod["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any))
}

// envOf is a container's environment: a value, or a secret's name and key.
func envOf(container map[string]any) map[string]string {
	env := map[string]string{}
	for _, e := range container["env"].([]any) {
		entry := e.(map[string]any)
		if v, ok := entry["value"].(string); ok {
			env[entry["name"].(string)] = v
			continue
		}
		if ref, ok := entry["valueFrom"].(map[string]any)["secretKeyRef"].(map[string]any); ok {
			env[entry["name"].(string)] = fmt.Sprintf("secret:%v/%v", ref["name"], ref["key"])
		}
	}
	return env
}

// podsOf lists the pod paths of ns, in creation order.
func (w *world) podsOf(ns string) []string {
	var pods []string
	for _, r := range w.kube.Requests() {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.Path, "/pods") || !strings.HasPrefix(r.Path, "/api/v1/namespaces/"+ns+"/pods") {
			continue
		}
		var meta struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(r.Body, &meta); err != nil || meta.Metadata.Name == "" {
			continue
		}
		pods = append(pods, r.Path+"/"+meta.Metadata.Name)
	}
	return pods
}

// moreLog reveals the next part of the pod's log, as the worker prints it
// over its life.
func (w *world) moreLog(taskID string, text string) {
	w.kube.AppendLog(w.lastPod(taskID), text)
}

// lastPod is the newest pod of the task's namespace.
func (w *world) lastPod(taskID string) string {
	pods := w.podsOf("factory-agents-" + taskID)
	if len(pods) == 0 {
		w.t.Fatalf("task %s has no pod", taskID)
	}
	return pods[len(pods)-1]
}

// joinParts is the log up to part i.
func joinParts(parts []string, i int) string {
	var b strings.Builder
	for _, p := range parts[:min(i+1, len(parts))] {
		b.WriteString(p)
		if !strings.HasSuffix(p, "\n") {
			b.WriteString("\n")
		}
	}
	return b.String()
}

// kubeFrom joins the runner to the fake Kubernetes server through the
// production client: the service-account directory the server serves and
// its host and port in the environment.
func kubeFrom(t *testing.T, kc *kubetest.Server) kube.Kube {
	t.Helper()
	old := kube.SaDirForTest(kc.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", kc.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", kc.Port)
	k, err := kube.NewInClusterKube()
	if err != nil {
		t.Fatalf("NewInClusterKube: %v", err)
	}
	k.HTTP.Transport.(*http.Transport).DisableKeepAlives = true
	return k
}

// gatewayFake is the supervisor's gateway: it answers the several-asks
// check of every session with no, and a test scripts its other answers
// with gw.answer. It also serves the LiteLLM admin reads the runner's
// completion reads.
type gatewayFake struct {
	url     string
	litellm string
	calls   []string
	tasks   []string // each call's X-Factory-Task, the account the call books on
	sup     *factoryd.SupervisorModel
	answer  func(w http.ResponseWriter, r *http.Request)
}

func newGateway(t *testing.T) *gatewayFake {
	g := &gatewayFake{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		g.calls = append(g.calls, r.Header.Get(gateway.HeaderFactoryPurpose))
		g.tasks = append(g.tasks, r.Header.Get(gateway.HeaderFactoryTask))
		if r.Header.Get(gateway.HeaderFactoryPurpose) == policy.PurposeSeveralAsks {
			fakemodel.Answer(w, false, 1, prompts.AnswerToolName, map[string]any{"several": false}, "")
			return
		}
		if g.answer != nil {
			g.answer(w, r)
			return
		}
		http.Error(w, `{"error":{"message":"no answer scripted"}}`, http.StatusInternalServerError)
	})
	lm := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// No keep-alives: a session in a synctest bubble cannot carry a
		// connection's idle reader in an IO wait across a bubble wait.

		if r.URL.Path == "/key/info" {
			writeJSON(w, `{"data":[]}`)
			return
		}
		writeJSON(w, `{"data":[],"total_count":0,"total_pages":1}`)
	}))
	lm.Config.SetKeepAlivesEnabled(false)
	lm.Start()
	t.Cleanup(lm.Close)
	g.litellm = lm.URL
	srv := httptest.NewUnstartedServer(mux)
	// No keep-alives: a session in a synctest bubble cannot carry a
	// connection's idle reader in an IO wait across a bubble wait.
	srv.Config.SetKeepAlivesEnabled(false)
	srv.Start()
	t.Cleanup(srv.Close)
	g.url = srv.URL
	g.sup = &factoryd.SupervisorModel{GatewayURL: g.url, Token: "gw-token",
		Budget: worker.TokenBudget{AnswerTokens: 1000, HeadroomTokens: 8000}}
	return g
}

// writeJSON answers one JSON body.
func writeJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, body)
}

// envLine is one worker event line as the pod's log carries it.
func envLine(ev harness.Event) string {
	b, _ := json.Marshal(harness.WorkerEnvelope{Type: "event", Event: &ev})
	return string(b)
}

// resultLine is the worker's end line: its success and its summary.
func resultLine(success bool, summary string) string {
	b, _ := json.Marshal(harness.WorkerEnvelope{Type: "result", Result: &harness.Result{Success: success, Summary: summary}})
	return string(b)
}

// pushAskLine is the worker's push ask of commit with own as its own
// work's round.
func pushAskLine(commit string, own int) string {
	b, _ := json.Marshal(harness.WorkerEnvelope{Type: "push", Push: &harness.PushRequest{Commit: commit, Own: own}})
	return string(b)
}

// pushedLine is the worker's word that it pushed commit to its branch.
func pushedLine(taskID, commit string) string {
	return envLine(harness.Event{Kind: harness.EventPushed, Time: time.Now(),
		Detail: map[string]any{"branch": "factory/" + taskID, "commit": commit}})
}

// commands is n command events numbered from, as a busy worker prints.
func commands(from, n int) string {
	var b strings.Builder
	for i := from; i < from+n; i++ {
		fmt.Fprintf(&b, "%s\n", envLine(harness.Event{Kind: harness.EventCommand,
			Detail: map[string]any{"command": fmt.Sprint("ls ", i), "exit": 0}}))
	}
	return b.String()
}

// drive runs one RunSession to its end while do, inside the same synctest
// bubble, keeps pace with it in fake time: it sleeps, polls the worker
// fake and writes what the session's next tick reads. An error of do fails
// the run.
func (w *world) drive(in activityio.SessionInput, do func() error, parts ...string) (activityio.SessionResult, error) {
	var doErr error
	res, err := w.runWith(in, parts, nil, func(<-chan struct{}) { doErr = do() })
	if doErr != nil {
		err = doErr
	}
	return res, err
}

// tick is the session loop's pace: the pinned policy's 300 s no-progress
// detector over three.
const tick = 15 * time.Second

// waitNote polls the worker's posts in fake time until one from from on
// holds part, and returns its index. The session's wall clock ends it long
// before the polls do.
func waitNote(w *world, part string, from int) (int, error) {
	for i := 0; i < 200; i++ {
		posts := w.worker.Posts()
		for j := from; j < len(posts); j++ {
			if strings.Contains(posts[j], part) {
				return j, nil
			}
		}
		time.Sleep(tick)
	}
	return 0, fmt.Errorf("no message holding %q reached the worker", part)
}

// runWith drives one RunSession to its end through the Temporal test
// activity environment, in a synctest bubble: the session's production
// waits pass without real time. The pod starts with parts[0] in its log,
// and a test reveals the rest with moreLog. setup sees the environment
// before the activity starts, and mid
// runs in its own goroutine while the session runs, so a test stages the
// cluster's or the pod's next state as the session waits for it. mid sees
// done, which closes when the run has ended, and returns when it does.
func (w *world) runWith(in activityio.SessionInput, parts []string,
	setup func(*testsuite.TestActivityEnvironment), mid func(done <-chan struct{})) (activityio.SessionResult, error) {
	var res activityio.SessionResult
	var err error
	synctest.Test(w.t, func(t *testing.T) {
		done := make(chan struct{})
		var helpers sync.WaitGroup
		helpers.Add(2)
		go func() {
			defer helpers.Done()
			w.runPod(t, done, in.TaskID, parts)
		}()
		if mid != nil {
			go func() {
				defer helpers.Done()
				mid(done)
			}()
		} else {
			helpers.Done()
		}
		defer helpers.Wait()
		defer close(done)
		env := w.actEnv()
		// the activity's deadline is the session's wall-clock ceiling: a
		// run whose production waits are bubble seconds outlives the
		// environment's short default, so give every run a day of it
		env.SetTestTimeout(24 * time.Hour)
		if setup != nil {
			setup(env)
		}
		val, execErr := env.ExecuteActivity(stepnames.ActivityRunSession, in)
		if execErr == nil {
			execErr = val.Get(&res)
		}
		err = execErr
	})
	return res, err
}

// pollFor waits for cond on the bubble's clock, which passes while every
// goroutine of the run waits. It returns false when the run ended first, so
// the test reports the run's own error.
func pollFor(done <-chan struct{}, cond func() bool) bool {
	for {
		if cond() {
			return true
		}
		select {
		case <-done:
			return false
		default:
		}
		time.Sleep(10 * time.Millisecond)
	}
}
