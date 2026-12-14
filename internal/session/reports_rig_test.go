package session_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/workertest"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"
)

// reportProcess is the maintenance process the report group's policy
// adds to the rig's pinned policy: the rig's own policy names no
// process, and a report session's TaskConfig needs one.
const reportProcess = `
tracks:
  direct: {class: coder}
merge: {queue: none}
stages:
  - {name: checks, on_findings: agent, enabled: true}
  - {name: policy, on_findings: fail, enabled: true}
  - {name: review, on_findings: agent, enabled: true}
  - {name: approval, on_findings: human, enabled: true}
  - {name: merge, on_findings: human, enabled: true}
`

// reportPolicyVersion is the rig's pinned policy with the maintenance
// process file added.
func reportPolicyVersion() policy.Version {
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
prices:
  max_output_tokens: {small: 32768, big: 32768, supervisor: 32768, operator: 32768, pulse: 32768}
risk:
  classes:
    - {name: forbidden, outcome: forbidden}
    - {name: migration, outcome: requires_approval, migration: true}
    - {name: high, outcome: requires_approval}
    - {name: normal, outcome: requires_approval}
  rules:
    - {class: forbidden, paths: [".forgejo/**", ".gitea/**", ".github/**"]}
    - {class: migration, paths: ["internal/*/migrations/**", "internal/policy/schema.sql"]}
    - {class: high, paths: ["k8s/**", "**/Dockerfile*", "go.mod", "go.sum"]}
  default: normal
envelope_default: {monthly_eur: 10, server_types: [cx23], max_count: 2, max_lease_hours: 4, volume_max_gb: 20}
`),
		"processes/maintenance.yaml": []byte(policy.Header("processes/maintenance.yaml") + "\n" + reportProcess),
		"projects/repo.yaml": []byte(policy.Header("projects/repo.yaml") +
			"\nrepository: sf/ai-software-factory-code\nmerge_rule: human\nobjects: seed\nagents: none\ntokens: {read: forgejo-config}\nchain: {mode: off}\n"),
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		panic(err)
	}
	return policy.Version{ID: 7, Commit: "c7", Tree: tree}
}

// reportWorld is the rig's world over a policy that carries the
// maintenance process: newWorld's policy names none, and a report
// session's TaskConfig refuses a task whose repository follows no
// process in the pinned version.
func reportWorld(t *testing.T) *world {
	t.Helper()
	ctx := context.Background()
	raw, err := factoryd.OpenStore(ctx, schematest.DSN(t, "session"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	pg := &rigStore{PGStore: raw}
	t.Cleanup(func() { pg.Close() })
	if err := truncate(pg.PGStore); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	kube := kubetest.New(t)
	seedPullSecret(t, kube)
	fj := forgetest.New(t)
	seedRepos(t, fj)
	store := objectstest.New(t)
	s3 := &objects.S3{Endpoint: store.URL, Region: store.Region, Bucket: store.Bucket,
		AccessKey: store.AccessKey, SecretKey: store.SecretKey, HTTP: store.Client()}
	gw := newGateway(t)
	flows := &flowBook{}
	cfg := factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-",
		WorkerImage:          "store.test/factory/worker@sha256:abc",
		SandboxBaseImage:     "store.test/factory/sandbox-base@sha256:bcd",
		RegistryHost:         "store.test",
		PullSecret:           "forgejo-registry",
		FactoryNamespace:     "factory",
		GatewayURL:           gw.url,
		GitBaseURL:           gitBase,
		Models:               factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens:         8192,
		HeadroomTokens:       16384,
		ChecksPoll:           time.Millisecond,
		EgressCanary:         "example.com:443",
		EgressDirectIP:       "192.0.2.7:443",
		Supervisor:           factoryd.SupervisorConfig{RepetitionEvents: 24},
		Policy:               reportPolicyVersion,
		PolicyVersion: func(_ context.Context, id int64) (policy.Version, bool, error) {
			v := reportPolicyVersion()
			return v, id == v.ID, nil
		},
		Leases:      leaseBook{},
		Gates:       &factoryd.GateWatch{},
		LastFailure: func(context.Context, string, string) (string, error) { return "", nil },
		Workflows:   flows,
		Timeline:    &factoryd.Timeline{Objects: s3, Store: pg, Events: pg},
	}
	runner, err := factoryd.NewRunner(cfg, pg, kubeFrom(t, kube), &forge.Forgejo{BaseURL: fj.URL, BotUser: fj.BotUser, BotPassword: fj.BotPassword},
		&factoryd.Completion{Store: pg, Forgejo: &forge.Forgejo{BaseURL: fj.URL, BotUser: fj.BotUser, BotPassword: fj.BotPassword},
			LiteLLM: &factoryd.LiteLLMAdmin{BaseURL: gw.litellm, MasterKey: "mk"}},
		s3, gw.sup)
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	worker := workertest.New(t)
	runner.SetTestEndpoints(worker.Port(), gitBase)
	return &world{t: t, pg: pg, runner: runner, kube: kube, fj: fj, worker: worker, flows: flows,
		gw: gw, sup: gw.sup, s3: s3, store: store}
}

// reportAudit opens the gateway's store on the rig's database, where the
// gateway writes the model-call rows a report session's end reads. A
// test opens it before its run and seeds it mid-run: a pool that a
// synctest bubble opens keeps its connection inside the bubble.
func reportAudit(t *testing.T) *gateway.PGStore {
	t.Helper()
	gs, err := gateway.OpenStore(context.Background(), schematest.DSN(t, "session"))
	if err != nil {
		t.Fatalf("gateway.OpenStore: %v", err)
	}
	return gs
}

// reportCall seeds one model-call row on the task, as the gateway's
// proxy writes it.
func reportCall(t *testing.T, gs *gateway.PGStore, row gateway.AuditRow) {
	t.Helper()
	if err := gs.InsertAudit(context.Background(), row); err != nil {
		t.Fatalf("InsertAudit: %v", err)
	}
}

// reportFinishedLine is the worker's word that its work ended, with its
// success and its summary.
func reportFinishedLine(success bool, summary string) string {
	return envLine(harness.Event{Kind: harness.EventFinished, Time: time.Now(),
		Detail: map[string]any{"success": success, "summary": summary}})
}

// reportRun drives one RunReport to its end, in a synctest bubble: the
// pod starts with head in its log; when the session's record stands, mid
// runs; then the test reveals tail and the session ends. With mid nil,
// the whole log is head and tail is empty.
func reportRun(w *world, taskID, model string, pin int64, answers []string, head, tail string, mid func(*world)) (factoryd.ReportResult, error) {
	w.t.Helper()
	if mid == nil {
		// no interjection: the whole log is there when the pod starts
		head, tail = head+tail, ""
	}
	var res factoryd.ReportResult
	var runErr error
	// a retry posts its task's kept report and runs no session, no pod
	watch := true
	if got, ok, _ := w.pg.Task(context.Background(), taskID); ok && got.AgentSummary != "" {
		watch = false
	}
	synctest.Test(w.t, func(t *testing.T) {
		done := make(chan error)
		bubble := make(chan struct{})
		defer close(bubble)
		if watch {
			go w.runPod(t, bubble, taskID, []string{head})
		}
		go func() {
			var suite testsuite.WorkflowTestSuite
			suite.SetLogger(log.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
			env := suite.NewTestActivityEnvironment()
			w.runner.RegisterActivities(env)
			val, err := env.ExecuteActivity(factoryd.ActivityRunReport, taskID, model, pin, answers, false)
			if err == nil {
				err = val.Get(&res)
			}
			done <- err
		}()
		if mid != nil {
			reportAwaitSession(w, taskID)
			mid(w)
		}
		if tail != "" {
			w.moreLog(taskID, tail)
		}
		runErr = <-done
		if runErr != nil {
			t.Logf("RunReport: %v", runErr)
		}
	})
	return res, runErr
}

// reportAwaitSession runs run until the task's session record stands, as
// a session that started leaves it.
func reportAwaitSession(w *world, taskID string) {
	w.t.Helper()
	ctx := context.Background()
	// the store stamps created_at by its own clock, not the bubble's
	before := time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; ; i++ {
		sessions, err := w.pg.RecentSessions(ctx, taskID, before, 1)
		if err != nil {
			w.t.Fatalf("RecentSessions %s: %v", taskID, err)
		}
		if len(sessions) == 1 {
			return
		}
		if i > 10000 {
			w.t.Fatalf("task %s started no session", taskID)
		}
		time.Sleep(time.Millisecond)
	}
}

// reportScreen drives one Screen to its end, in a synctest bubble. mid
// runs once, while the screening waits for its report task: a test that
// flips the report task in the store ends the wait with it.
func reportScreen(w *world, taskID string, mid func(*world)) (factoryd.ScreenResult, error) {
	w.t.Helper()
	var res factoryd.ScreenResult
	var runErr error
	synctest.Test(w.t, func(t *testing.T) {
		done := make(chan error, 1)
		go func() {
			var suite testsuite.WorkflowTestSuite
			suite.SetLogger(log.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
			env := suite.NewTestActivityEnvironment()
			w.runner.RegisterActivities(env)
			val, err := env.ExecuteActivity(factoryd.ActivityScreen, taskID)
			if err == nil {
				err = val.Get(&res)
			}
			done <- err
		}()
		if mid != nil {
			mid(w)
		}
		runErr = <-done
		if runErr != nil {
			t.Logf("Screen: %v", runErr)
		}
	})
	return res, runErr
}

// reportJudge judges the task's screening alerts.
func reportJudge(w *world, taskID, verdict string) error {
	w.t.Helper()
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(log.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	env := suite.NewTestActivityEnvironment()
	w.runner.RegisterActivities(env)
	_, err := env.ExecuteActivity(factoryd.ActivityJudgeScreening, taskID, verdict)
	return err
}

// reportScreenTask flips the report task to done with its summary, as a
// session that filed its answer leaves it.
func reportScreenTask(w *world, taskID, summary string) {
	w.t.Helper()
	ctx := context.Background()
	// the summary first, as the report activity stores it before the run
	// ends the task: the screening reads a done task's summary at once
	if err := w.pg.SetAgentSummary(ctx, taskID, summary); err != nil {
		w.t.Fatalf("SetAgentSummary %s: %v", taskID, err)
	}
	if err := w.pg.TransitionTask(ctx, taskID, []string{"queued"}, "done"); err != nil {
		w.t.Fatalf("TransitionTask %s: %v", taskID, err)
	}
}

// reportAwaitChild runs run until the parent's report task is queued, as
// a screening's wait sees it, and then flips it done with summary.
func reportAwaitChild(w *world, parent, summary string) {
	w.t.Helper()
	ctx := context.Background()
	for i := 0; ; i++ {
		tasks, err := w.pg.TasksByParent(ctx, parent)
		if err != nil {
			w.t.Fatalf("TasksByParent %s: %v", parent, err)
		}
		if len(tasks) == 1 {
			reportScreenTask(w, tasks[0].ID, summary)
			return
		}
		if i > 10000 {
			w.t.Fatalf("the screening opened no report task on %s", parent)
		}
		time.Sleep(time.Millisecond)
	}
}

// reportAwaitStatus runs run until the task stands in status, as a
// screening's wait sees its reopened report task.
func reportAwaitStatus(w *world, taskID, status string) {
	w.t.Helper()
	ctx := context.Background()
	for i := 0; ; i++ {
		got, ok, err := w.pg.Task(ctx, taskID)
		if err != nil {
			w.t.Fatalf("Task %s: %v", taskID, err)
		}
		if ok && got.Status == status {
			return
		}
		if i > 10000 {
			w.t.Fatalf("task %s never stood %s: it stands %q (present %v, closed for %q)", taskID, status, got.Status, ok, got.ClosingReason)
		}
		time.Sleep(time.Millisecond)
	}
}

// reportPodPath is the path of the session's pod as the fake Kubernetes
// server received it, while the pod still stands.
func reportPodPath(w *world, taskID string) string {
	w.t.Helper()
	ns := "factory-agents-" + taskID
	for _, r := range w.kube.Requests() {
		if r.Method == http.MethodPost && r.Path == "/api/v1/namespaces/"+ns+"/pods" {
			var meta struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
			}
			if err := json.Unmarshal(r.Body, &meta); err != nil || meta.Metadata.Name == "" {
				continue
			}
			return r.Path + "/" + meta.Metadata.Name
		}
	}
	w.t.Fatalf("task %s created no pod", taskID)
	return ""
}

// reportInitEnv is one init container's environment as the pod was
// created with it. A session's namespace dies with the session, so a
// test reads the pod inside its run.
func reportInitEnv(w *world, taskID, name string) map[string]string {
	w.t.Helper()
	pod, ok := w.kube.Object(reportPodPath(w, taskID))
	if !ok {
		w.t.Fatalf("no pod for task %s", taskID)
	}
	spec := pod["spec"].(map[string]any)
	for _, c := range spec["initContainers"].([]any) {
		container := c.(map[string]any)
		if container["name"] != name {
			continue
		}
		env := map[string]string{}
		for _, e := range container["env"].([]any) {
			entry := e.(map[string]any)
			if v, ok := entry["value"].(string); ok {
				env[entry["name"].(string)] = v
				continue
			}
			if ref, ok := entry["valueFrom"].(map[string]any)["secretKeyRef"].(map[string]any); ok {
				env[entry["name"].(string)] = "secret:" + ref["name"].(string) + "/" + ref["key"].(string)
			}
		}
		return env
	}
	w.t.Fatalf("the pod holds no %s init container", name)
	return nil
}

// reportSecret is the task's git secret's keys, while the pod stands.
func reportSecret(w *world, taskID string) map[string]string {
	w.t.Helper()
	sec, ok := w.kube.Object("/api/v1/namespaces/factory-agents-" + taskID + "/secrets/task-git")
	if !ok {
		w.t.Fatalf("the task's git secret is missing")
	}
	data, ok := sec["stringData"].(map[string]any)
	if !ok {
		if data, ok = sec["data"].(map[string]any); !ok {
			w.t.Fatalf("the task's git secret holds no data: %v", sec)
		}
	}
	out := map[string]string{}
	for k := range data {
		out[k] = "set"
	}
	return out
}

// reportComments is every comment the fake Forgejo received, as the
// issue posts that carried them.
func reportComments(fj *forgetest.Forgejo) []string {
	var out []string
	for _, r := range fj.Requests() {
		if r.Method == http.MethodPost && strings.Contains(r.Path, "/comments") {
			out = append(out, r.Path)
		}
	}
	return out
}

// reportVerdict is a screening's verdict answer as its session files it.
func reportVerdict(verdict string, reasons ...string) string {
	b, _ := json.Marshal(map[string]any{"verdict": verdict, "reasons": reasons})
	return string(b)
}
