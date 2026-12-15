package acceptance

// The provider-limit wait's acceptance proof at the compiled factoryd: the
// real TaskWorkflow in Temporal's test environment, every activity the
// real runner's over the real store and the git-target Forgejo, the
// session activity alone scripted as the gateway's refusal reaches it.
// Workflow time skips, so the holds to the resets cost no wall clock.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	sandbox "github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
	"go.temporal.io/sdk/interceptor"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
)

// plWaitPolicy is wipPolicy with the coder class's models as the gateway
// names them; moved runs the class on big alone, a later version.
func plWaitPolicy(moved bool) policy.Version {
	v := wipPolicy()
	models := []string{"small", "big"}
	if moved {
		v.ID, v.Commit, models = v.ID+1, "c-moved", []string{"big"}
	}
	c := v.Tree.Document.Classes[policy.ClassCoder]
	c.Models = models
	v.Tree.Document.Classes[policy.ClassCoder] = c
	return v
}

// plWaitEnv is a Temporal test environment whose clock starts at start,
// with the real runner's activities over store, its timelines in objects,
// and TaskWorkflow registered on it: every activity but the session, which
// the caller scripts, behind the gate watch that moves a card's gate as
// factoryd's worker does. move puts plWaitPolicy's moved version in force.
func plWaitEnv(t *testing.T, store *factoryd.PGStore, objects *stubObjects, start time.Time) (env *testsuite.TestWorkflowEnvironment, move func()) {
	t.Helper()
	git := &gitForgejo{base: wipBase}
	srv := git.server(t)
	quiet := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotImplemented)
	}))
	t.Cleanup(quiet.Close)
	litellm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/key/list"):
			io.WriteString(w, `{"keys":[],"total_pages":1}`)
		case r.Method == http.MethodPost && r.URL.Path == "/key/block":
		default:
			t.Errorf("unexpected litellm call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotImplemented)
		}
	}))
	t.Cleanup(litellm.Close)
	var mu sync.Mutex
	current := plWaitPolicy(false)
	versions := map[int64]policy.Version{current.ID: current}
	forgejo := &forge.Forgejo{BaseURL: srv.URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	cfg := factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-", WorkerImage: "reg/worker@sha256:abc", SandboxBaseImage: "reg/sandbox-base@sha256:bcd", RegistryHost: "store.test",
		PullSecret: "forgejo-registry", FactoryNamespace: "factory",
		GatewayURL: "http://factory-gateway.factory.svc.cluster.local:8081", GitBaseURL: "http://forgejo-http.forgejo.svc.cluster.local:3000",
		Models:       factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens: 8192, HeadroomTokens: 16384, ChecksPoll: time.Millisecond,
		EgressCanary: "example.com:443", EgressDirectIP: "192.0.2.7:443",
		Supervisor: factoryd.SupervisorConfig{RepetitionEvents: 24},
		Policy: func() policy.Version {
			mu.Lock()
			defer mu.Unlock()
			return current
		},
		PolicyVersion: func(_ context.Context, id int64) (policy.Version, bool, error) {
			mu.Lock()
			defer mu.Unlock()
			v, ok := versions[id]
			return v, ok, nil
		},
		Leases:      &acceptanceLeases{},
		LastFailure: func(context.Context, string, string) (string, error) { return "", nil },
		Workflows:   &acceptanceWorkflows{},
	}
	gates := &factoryd.GateWatch{Store: store, Bound: factoryd.PinnedBound(cfg.Policy, cfg.PolicyVersion)}
	cfg.Gates = gates
	completion := &factoryd.Completion{Store: store, Forgejo: forgejo, LiteLLM: &factoryd.LiteLLMAdmin{BaseURL: litellm.URL, MasterKey: "mk"}}
	runner, err := factoryd.NewRunner(cfg, mergeProject{store}, &acceptanceKube{}, forgejo, completion, objects,
		&factoryd.SupervisorModel{GatewayURL: quiet.URL, Token: "gw-token", Budget: sandbox.TokenBudget{AnswerTokens: 1000, HeadroomTokens: 8000}})
	if err != nil {
		t.Fatal(err)
	}
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	env = suite.NewTestWorkflowEnvironment()
	env.SetStartTime(start)
	env.SetWorkerOptions(worker.Options{Interceptors: []interceptor.WorkerInterceptor{gates}})
	runner.RegisterActivities(skipping{env: env, skip: factoryd.ActivityRunSession})
	env.RegisterWorkflowWithOptions(factoryd.TaskWorkflow{Config: runner.WorkflowConfig}.Run, workflow.RegisterOptions{Name: "TaskWorkflow"})
	return env, func() {
		mu.Lock()
		defer mu.Unlock()
		current = plWaitPolicy(true)
		versions[current.ID] = current
	}
}

// plWaitHolds are the provider_refused lines of card id's timeline in
// objects, oldest first: the holds its run waited.
func plWaitHolds(t *testing.T, objects *stubObjects, id string) []map[string]any {
	t.Helper()
	body, err := objects.Get(context.Background(), "sessions/"+id+"/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var holds []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("timeline line %q: %v", line, err)
		}
		if m["step"] == factoryd.StepProviderRefused {
			holds = append(holds, m)
		}
	}
	return holds
}
