package planning_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"

	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/fakemodel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

const (
	repo         = "linkshort/linkshort"
	botUser      = "factory-agent"
	projectToken = "projects-tok"
)

// workflows records the starts and signals of the task workflows.
type workflows struct {
	factoryd.Workflows
	mu         sync.Mutex
	started    []string
	signals    []string
	terminated []string
}

func (w *workflows) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

func (w *workflows) Signal(_ context.Context, id, name string, sig activityio.TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.signals = append(w.signals, fmt.Sprintf("%s %s %s", id, name, sig.Body))
	return nil
}

func (w *workflows) Reopen(_ context.Context, id, signal string, _ activityio.TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id+" reopen "+signal)
	return nil
}

func (w *workflows) Terminate(_ context.Context, id, _, reason string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.terminated = append(w.terminated, id+" "+reason)
	return nil
}

func (w *workflows) Alive(context.Context, string) (bool, error) { return false, nil }

func (w *workflows) startedIDs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.started...)
}

func (w *workflows) signalLines() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.signals...)
}

// world is the planning part's world: the real store on Postgres, a fake
// Forgejo holding linkshort/linkshort, the object store of the timelines,
// the cluster's API and the runner over them, under the fixture policy.
type world struct {
	t       *testing.T
	pg      *factoryd.PGStore
	f       *forgetest.Forgejo
	fj      *forge.Forgejo
	objects *objects.S3
	s3      *objectstest.Store
	kube    *kubetest.Server
	kubeC   *kube.InClusterKube
	wf      *workflows
	version policy.Version
	cfg     factoryd.RunnerConfig
	runner  *factoryd.Runner
	intent  *intentDoor
}

// intentDoor answers the intent check: the label door's label at p, and
// the review model's label (chat) below the label's bound, the calls each
// took counted.
type intentDoor struct {
	mu                  sync.Mutex
	label, chat         string
	p                   float64
	labelCalls, chatted int
	// offers are the labels of the plan's offered answers that differ from
	// label, by the answer; "away" fails the label model and the review
	// model on it
	offers map[string]string
	// flying are the label calls in flight, most the most there were
	flying, most atomic.Int32
	// inputs are the label calls' states and choices their labels with
	// what each means, means the descriptions of the review model's label
	// field, each call's in order
	inputs  []factoryd.IntentInput
	choices []string
	means   []string
}

// labelDoor is a model client whose gateway answers the intent check alone.
func (w *world) labelDoor() *factoryd.SupervisorModel {
	door := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		if !w.intent.serve(rw, req, false, "") {
			http.NotFound(rw, req)
		}
	}))
	w.t.Cleanup(door.Close)
	return &factoryd.SupervisorModel{GatewayURL: door.URL}
}

// set makes the door answer label at p, and chat below the bound.
func (d *intentDoor) set(label string, p float64, chat string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.label, d.p, d.chat = label, p, chat
}

// calls are the label calls and the review model's calls so far.
func (d *intentDoor) calls() (label, chat int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.labelCalls, d.chatted
}

// seen are the label calls' states, the label model's and the review
// model's label meanings so far.
func (d *intentDoor) seen() (inputs []factoryd.IntentInput, choices, means []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.inputs), slices.Clone(d.choices), slices.Clone(d.means)
}

// serve answers req when it is the intent check's, and says whether it was.
func (d *intentDoor) serve(rw http.ResponseWriter, req *http.Request, stream bool, tool string) bool {
	if req.URL.Path == "/v1/tools/label" {
		n := d.flying.Add(1)
		defer d.flying.Add(-1)
		for m := d.most.Load(); n > m && !d.most.CompareAndSwap(m, n); m = d.most.Load() {
		}
		time.Sleep(20 * time.Millisecond)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case req.URL.Path == "/v1/tools/label":
		d.labelCalls++
		label := d.label
		var in gateway.LabelIn
		var state factoryd.IntentInput
		if json.NewDecoder(req.Body).Decode(&in) == nil && json.Unmarshal(in.Input, &state) == nil {
			d.inputs = append(d.inputs, state)
			if len(state.Change) == 1 {
				answer, _, _ := strings.Cut(state.Change[0].After, "\n")
				if l, ok := d.offers[answer]; ok {
					label = l
				}
			}
			if label == "away" {
				http.Error(rw, "down", http.StatusServiceUnavailable)
				return true
			}
			var labels []string
			for _, c := range in.Choices {
				labels = append(labels, c.Name+": "+c.Means)
			}
			d.choices = append(d.choices, strings.Join(labels, "; "))
		}
		_ = json.NewEncoder(rw).Encode(map[string]any{"choice": label, "p": d.p})
	case req.Header.Get("X-Factory-Purpose") == policy.PurposeIntentCheck:
		d.chatted++
		var body struct {
			Tools []struct {
				Function struct {
					Parameters struct {
						Properties map[string]struct {
							Description string `json:"description"`
						} `json:"properties"`
					} `json:"parameters"`
				} `json:"function"`
			} `json:"tools"`
		}
		raw, _ := io.ReadAll(req.Body)
		for answer, l := range d.offers {
			if l == "away" && strings.Contains(string(raw), answer) {
				http.Error(rw, "down", http.StatusServiceUnavailable)
				return true
			}
		}
		if json.Unmarshal(raw, &body) == nil && len(body.Tools) > 0 {
			d.means = append(d.means, body.Tools[0].Function.Parameters.Properties["label"].Description)
		}
		fakemodel.Answer(rw, stream, 1, tool, map[string]any{"label": d.chat}, "")
	default:
		return false
	}
	return true
}

// newWorld is a world with an empty store.
func newWorld(t *testing.T) *world {
	t.Helper()
	ctx := context.Background()
	pg := factorydtest.Store(t, "planning")
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	tree.Document.Labels = map[string]policy.LabelStep{policy.PurposeIntentCheck: {LabelBounds: map[string]float64{policy.IntentInside: 0.9}}}
	v, _, err := pg.RecordPolicy(ctx, "planning", tree)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, pg: pg, version: v, wf: &workflows{}, f: forgetest.New(t), intent: &intentDoor{label: policy.IntentInside, p: 0.99}}
	w.f.AddUser("factory-projects", "pw")
	w.f.AddToken(projectToken, "factory-projects")
	w.f.AddRepo(repo, map[string]string{"README.md": "hi\n", "main.go": "package main\n"})
	w.f.Grant(repo, w.f.BotUser, "write")
	w.f.Grant(repo, "factory-projects", "write")
	w.fj = &forge.Forgejo{BaseURL: w.f.URL, PublicURL: "https://git.example", BotUser: w.f.BotUser, BotPassword: w.f.BotPassword, ProjectsToken: projectToken}

	w.kube = kubetest.New(t)
	old := kube.SaDirForTest(w.kube.Dir)
	t.Cleanup(func() { kube.SaDirForTest(old) })
	t.Setenv("KUBERNETES_SERVICE_HOST", w.kube.Host)
	t.Setenv("KUBERNETES_SERVICE_PORT", w.kube.Port)
	if w.kubeC, err = kube.NewInClusterKube(); err != nil {
		t.Fatal(err)
	}
	o := objectstest.New(t)
	w.s3 = o
	w.objects = &objects.S3{Endpoint: o.URL, Region: o.Region, Bucket: o.Bucket, AccessKey: o.AccessKey, SecretKey: o.SecretKey, HTTP: o.Client()}
	w.cfg = factorydtest.Config(func() policy.Version { return v })
	w.cfg.FactoryNamespace = "factory"
	w.cfg.Workflows = w.wf
	w.build()
	return w
}

// build makes the runner of the world's configuration.
func (w *world) build() {
	w.t.Helper()
	r, err := factoryd.NewRunner(w.cfg, w.pg, w.kubeC, w.fj, nil, w.objects, w.labelDoor())
	if err != nil {
		w.t.Fatal(err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	w.t.Cleanup(r.WaitRungs)
	w.runner = r
}

// litellmKeys is a LiteLLM admin over a server that holds no keys.
func litellmKeys(t *testing.T) *factoryd.LiteLLMAdmin {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		_, _ = rw.Write([]byte(`{"keys":[],"total_pages":1}`))
	}))
	t.Cleanup(srv.Close)
	return &factoryd.LiteLLMAdmin{BaseURL: srv.URL, MasterKey: "mk"}
}

// activity runs the runner's activity name and decodes its answer into out
// (nil for none).
func (w *world) activity(name string, out any, args ...any) error {
	w.t.Helper()
	var ts testsuite.WorkflowTestSuite
	env := ts.NewTestActivityEnvironment()
	env.SetTestTimeout(time.Minute)
	w.runner.RegisterActivities(env)
	val, err := env.ExecuteActivity(name, args...)
	if err != nil {
		return err
	}
	if out != nil {
		return val.(converter.EncodedValue).Get(out)
	}
	return nil
}

// create stores task t, failing the test when the store refuses it.
func (w *world) create(t kernel.Task) kernel.Task {
	w.t.Helper()
	if err := w.pg.CreateTask(context.Background(), t); err != nil {
		w.t.Fatal(err)
	}
	return t
}

// task reads task id back.
func (w *world) task(id string) kernel.Task {
	w.t.Helper()
	t, ok, err := w.pg.Task(context.Background(), id)
	if err != nil || !ok {
		w.t.Fatalf("Task(%s) = %v, %v", id, ok, err)
	}
	return t
}

// timeline reads task id's timeline rows in order; none for a timeline not yet written.
func (w *world) timeline(id string) []map[string]any {
	w.t.Helper()
	b, err := w.objects.Get(context.Background(), "sessions/"+id+"/timeline.jsonl")
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		var m map[string]any
		if json.Unmarshal(line, &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

// stepsOf are task id's timeline rows whose step is one of names.
func (w *world) stepsOf(id string, names ...string) []map[string]any {
	w.t.Helper()
	var out []map[string]any
	for _, m := range w.timeline(id) {
		if s, _ := m["step"].(string); slices.Contains(names, s) {
			out = append(out, m)
		}
	}
	return out
}

// confirmSpec has a human confirm the spec of revision n of plan task id, as the answer does.
func (w *world) confirmSpec(id string, n int) {
	w.t.Helper()
	ctx := context.Background()
	idx, _, err := w.pg.AppendPlanQuestion(ctx, id, n, plans.PlanQuestion{Text: "Confirmation of the spec", Kind: plans.QuestionConfirmation})
	if err != nil {
		w.t.Fatal(err)
	}
	if err := w.pg.AnswerPlanQuestions(ctx, id, n, []factoryd.PlanAnswer{{Idx: idx, Decision: plans.DecisionConfirm}}, "alice"); err != nil {
		w.t.Fatal(err)
	}
}

// ensureLabels creates the labels factoryd keeps on every project's repository for tracks.
func (w *world) ensureLabels(tracks policy.Tracks) {
	w.t.Helper()
	if _, err := w.fj.EnsureLabels(context.Background(), "linkshort", "linkshort", factoryd.ProjectIssueLabels(tracks)); err != nil {
		w.t.Fatal(err)
	}
}

// withCompletion rebuilds the runner with the completion that ends a card.
func (w *world) withCompletion() {
	w.t.Helper()
	c := &factoryd.Completion{Store: w.pg, Forgejo: w.fj, LiteLLM: litellmKeys(w.t)}
	r, err := factoryd.NewRunner(w.cfg, w.pg, w.kubeC, w.fj, c, w.objects, w.labelDoor())
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(r.WaitRungs)
	w.runner = r
}

// requestPlan runs RequestPlan of revision n of task id under the version in force.
func (w *world) requestPlan(id string, n int) (plans.PlanRef, error) {
	var ref plans.PlanRef
	err := w.activity(plans.ActivityRequestPlan, &ref, id, n, w.version.ID)
	return ref, err
}

func (w *world) mustRequest(id string, n int) plans.PlanRef {
	w.t.Helper()
	ref, err := w.requestPlan(id, n)
	if err != nil {
		w.t.Fatalf("RequestPlan: %v", err)
	}
	return ref
}

// withGateway rebuilds the runner with the completion that ends a card and a model gateway that answers "several: false".
func (w *world) withGateway() {
	w.t.Helper()
	done := &factoryd.Completion{Store: w.pg, Forgejo: w.fj, LiteLLM: litellmKeys(w.t)}
	gw := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		var body struct {
			Stream bool `json:"stream"`
			Tools  []struct {
				Function struct{ Name string } `json:"function"`
			} `json:"tools"`
		}
		raw, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(raw, &body)
		req.Body = io.NopCloser(bytes.NewReader(raw))
		tool := ""
		if len(body.Tools) > 0 {
			tool = body.Tools[0].Function.Name
		}
		if !w.intent.serve(rw, req, body.Stream, tool) {
			fakemodel.Answer(rw, body.Stream, 1, tool, map[string]any{"several": false}, "")
		}
	}))
	w.t.Cleanup(gw.Close)
	r, err := factoryd.NewRunner(w.cfg, w.pg, w.kubeC, w.fj, done, w.objects,
		&factoryd.SupervisorModel{GatewayURL: gw.URL, Budget: worker.TokenBudget{AnswerTokens: w.cfg.AnswerTokens, HeadroomTokens: w.cfg.HeadroomTokens}})
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(r.WaitRungs)
	w.runner = r
}

// exec runs a statement over the store, for a state the tests cannot reach through an activity.
func (w *world) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.pg.DB().ExecContext(context.Background(), query, args...); err != nil {
		w.t.Fatal(err)
	}
}

// setStatus puts task id in status, with the finish time a final one needs.
func (w *world) setStatus(id, status string) {
	w.t.Helper()
	w.exec(`UPDATE tasks SET status = $2, finished_at = CASE WHEN $2 IN ('done', 'failed', 'closed', 'merged') THEN now() ELSE NULL END WHERE id = $1`, id, status)
}

// putTimeline replaces task id's timeline with lines.
func (w *world) putTimeline(id, lines string) {
	w.t.Helper()
	if err := w.objects.Put(context.Background(), "sessions/"+id+"/timeline.jsonl", []byte(lines)); err != nil {
		w.t.Fatal(err)
	}
}

// startRun starts a planning run on task id: its draft, a copy of the
// newest revision, as RunPlan starts it before the run's first session.
func (w *world) startRun(id string) {
	w.t.Helper()
	if err := w.runner.StartPlanDraft(context.Background(), id); err != nil {
		w.t.Fatal(err)
	}
}

// filePart files part of step on task id as a run's session does, on the
// draft the run started (StartPlanDraft), part a step's whole answer as
// one call filed it before the draft: the spec's fields, the summary and
// order_why go by put_spec; a part's stages first drop each stage of the
// draft the part leaves out, then put each of the part's, and so do its
// criteria and its cards, each card's row by put_card and its brief,
// when it holds one, by write_brief; the rest of the part is handed in
// with the step's tool. A refused put or drop is the result.
func (w *world) filePart(id, step string, part json.RawMessage) (plans.PlanResult, error) {
	w.t.Helper()
	ctx := context.Background()
	w.startRun(id)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(part, &fields); err != nil {
		w.t.Fatal(err)
	}
	call := func(tool string, args json.RawMessage) []string {
		w.t.Helper()
		res, err := w.runner.FileAnswer(ctx, id, tool, args)
		if err != nil {
			w.t.Fatalf("%s: %v", tool, err)
		}
		return res.Findings
	}
	spec := map[string]json.RawMessage{}
	if raw, ok := fields["spec"]; ok {
		if err := json.Unmarshal(raw, &spec); err != nil {
			w.t.Fatal(err)
		}
	}
	for _, k := range []string{"summary", "order_why"} {
		if raw, ok := fields[k]; ok {
			spec[k] = raw
		}
	}
	_, given := fields["spec"]
	_, summary := fields["summary"]
	if _, why := fields["order_why"]; given || summary || why {
		args, _ := json.Marshal(spec)
		if found := call(policy.ToolPutSpec, args); len(found) > 0 {
			return plans.PlanResult{Findings: found}, nil
		}
	}
	delete(fields, "spec")
	delete(fields, "summary")
	delete(fields, "order_why")
	for _, list := range []struct{ key, kind, id, tool string }{{"stages", "stage", "id", policy.ToolPutStage}, {"criteria", "criterion", "id", policy.ToolPutCriterion}, {"cards", "card", "key", policy.ToolPutCard}} {
		raw, ok := fields[list.key]
		if !ok {
			continue
		}
		delete(fields, list.key)
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			w.t.Fatal(err)
		}
		keep := map[string]bool{}
		for _, it := range items {
			var k map[string]any
			if err := json.Unmarshal(it, &k); err != nil {
				w.t.Fatal(err)
			}
			keep[fmt.Sprint(k[list.id])] = true
		}
		d, _, err := w.pg.PlanDraft(ctx, id)
		if err != nil {
			w.t.Fatal(err)
		}
		for _, it := range d.Items {
			if it.Kind != list.kind || keep[it.ID] {
				continue
			}
			drop, _ := json.Marshal(answers.PlanDrop{Of: list.kind, ID: it.ID, Reason: "The part leaves it out."})
			if found := call(policy.ToolPlanDrop, drop); len(found) > 0 {
				return plans.PlanResult{Findings: found}, nil
			}
		}
		for _, it := range items {
			var brief string
			if list.tool == policy.ToolPutCard {
				var row map[string]json.RawMessage
				if err := json.Unmarshal(it, &row); err != nil {
					w.t.Fatal(err)
				}
				_ = json.Unmarshal(row["brief"], &brief)
				delete(row, "brief")
				delete(row, "brief_unchecked")
				// a planner names every card's rung
				if _, named := row["rung"]; !named {
					row["rung"] = json.RawMessage(`"cheap"`)
				}
				it, _ = json.Marshal(row)
			}
			if found := call(list.tool, it); len(found) > 0 {
				return plans.PlanResult{Findings: found}, nil
			}
			if brief == "" {
				continue
			}
			var key struct{ Key string }
			_ = json.Unmarshal(it, &key)
			text, _ := json.Marshal(answers.BriefWrite{Key: key.Key, Text: brief})
			if found := call(policy.ToolWriteBrief, text); len(found) > 0 {
				return plans.PlanResult{Findings: found}, nil
			}
		}
	}
	rest, err := json.Marshal(fields)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.runner.FilePart(ctx, id, step, rest)
}
