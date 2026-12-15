package acceptance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	gwhdr "github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// accDriveReviews drives the Runner's ModelReview over s and checks the rows it leaves. It writes one model_review row per attempt at a head and
// round: a replay of an attempt is one row, a second genuine round of
// the head and a round of another head each their own; a refused row
// is the review's error and its retry lands. A refused or unreadable
// answer is a row that never judged the head, a concerns verdict one
// that did.
func accDriveReviews(t *testing.T, s *factoryd.PGStore, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	accCard(t, s, "t-rev-1", "sf/code", "c1", 81)
	accCard(t, s, "t-rev-2", "sf/other", "o1", 82)
	fj, gw := &accForgejo{}, &accGateway{}
	ledger := &accLedger{PGStore: s}
	r := newLedgerRunner(t, ledger, serve(t, fj), serve(t, gw), accKube{})
	review := func(task, head string, round int, answer accReply) error {
		fj.setHead(head)
		gw.answer(answer)
		_, err := r.ModelReview(ctx, task, factoryd.PullRequest{Number: 9}, head, factoryd.GateResults{}, nil, round)
		return err
	}
	concerns := accReply{content: `{"verdict":"concerns","summary":"the target skips vet","findings":["Makefile: check does not run go vet"],"strict_improvement":false}`}
	approve := accReply{content: `{"verdict":"approve","summary":"fine","findings":[],"strict_improvement":false}`}
	refused := accReply{status: http.StatusPaymentRequired, decision: "refused_budget"}
	failed := accReply{status: http.StatusInternalServerError}
	invalid := accReply{content: "LGTM"}
	for round, answer := range []accReply{concerns, refused, invalid, failed} {
		if err := review("t-rev-1", "c1", round+1, answer); err != nil {
			t.Fatal(err)
		}
	}
	four := accRows(t, db, kernel.EventModelReview)
	time.Sleep(20 * time.Millisecond)
	// the activity retried round 1: the model is asked again, the row stays
	if err := review("t-rev-1", "c1", 1, approve); err != nil {
		t.Fatal(err)
	}
	if again := accRows(t, db, kernel.EventModelReview); len(again) != 4 || !again[0].At.Equal(four[0].At) || again[0].Detail["verdict"] != "concerns" {
		t.Fatalf("rows %+v after the replay of round 1, want the four attempts as first written", again)
	}
	for i, want := range []struct {
		reviewed bool
		verdict  string
		reason   string
	}{{true, "concerns", ""}, {false, "", "refused_budget"}, {false, "", "answer invalid"}, {false, "", "model review failed: status 500"}} {
		row := four[i]
		if row.Identity != "model_review t-rev-1 c1 "+string('1'+rune(i)) || row.Detail["round"] != float64(i+1) || row.Detail["pr"] != float64(9) ||
			row.Detail["reviewed"] != want.reviewed || row.Detail["verdict"] != want.verdict || (row.Detail["reason"] != nil) == want.reviewed {
			t.Errorf("round %d row %+v, want reviewed %v with verdict %q", i+1, row, want.reviewed, want.verdict)
		}
		if want.reason != "" && !strings.Contains(fmt.Sprint(row.Detail["reason"]), want.reason) {
			t.Errorf("round %d reason %v, want it to say %q", i+1, row.Detail["reason"], want.reason)
		}
	}
	// another head: its first round, refused by the store once
	ledger.refuse(kernel.EventModelReview, errors.New("the store is gone"))
	if err := review("t-rev-1", "c2", 1, approve); err == nil || !strings.Contains(err.Error(), "the store is gone") {
		t.Fatalf("review over a refused row = %v, want it as the review's error", err)
	}
	if n := len(accRows(t, db, kernel.EventModelReview)); n != 4 {
		t.Fatalf("%d rows after the refused write, want four", n)
	}
	if err := review("t-rev-1", "c2", 1, approve); err != nil {
		t.Fatal(err)
	}
	// another repository's review answers its own panel
	if err := review("t-rev-2", "o1", 1, invalid); err != nil {
		t.Fatal(err)
	}
	// a keyed row with no classification: unknown evidence
	accRecord(t, s, kernel.Event{Repository: "sf/code", TaskID: "t-rev-1", IssueNumber: 81, Kind: kernel.EventModelReview,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, IdentityKey: "model_review t-rev-1 c3 1"}, time.Now().UTC())

}

// accObjects is the object store the timeline appends its steps to.
type accObjects struct {
	mu    sync.Mutex
	files map[string][]byte
}

func (o *accObjects) Put(_ context.Context, key string, body []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.files[key] = body
	return nil
}

func (o *accObjects) Get(_ context.Context, key string) ([]byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.files[key], nil
}

func (o *accObjects) Delete(_ context.Context, key string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.files, key)
	return nil
}

// accLeases and accWorkflows stand for collaborators NewRunner insists
// on; no fact this test drives touches them.
type accLeases struct{}

func (accLeases) LiveAddresses(context.Context) (map[string][]string, error) { return nil, nil }
func (accLeases) ClaimCommissioned(context.Context) ([]cloudres.Commissioned, error) {
	return nil, nil
}

type accWorkflows struct{}

func (accWorkflows) Start(context.Context, string) error { return nil }
func (accWorkflows) Signal(context.Context, string, string, factoryd.TaskSignal) error {
	return nil
}
func (accWorkflows) Reopen(context.Context, string, string, factoryd.TaskSignal) error {
	return nil
}
func (accWorkflows) StartRoutineRun(context.Context, factoryd.RoutineRunInput) error { return nil }

// accKube is the runner's Kubernetes seam as a fake: nothing this test
// drives touches a pod, so every write succeeds and every read answers
// that nothing exists — the fake collaborator NewRunner insists on
// having, not a nil port.
type accKube struct{}

func (accKube) CreateNamespace(context.Context, string, map[string]string) error { return nil }
func (accKube) DeleteNamespace(context.Context, string) error                    { return nil }
func (accKube) NamespacesByLabel(context.Context, string, string) ([]string, error) {
	return nil, nil
}
func (accKube) ListNamespacesByLabel(context.Context, string, string) ([]kube.NamespaceInfo, error) {
	return nil, nil
}
func (accKube) CreateServiceAccount(context.Context, string, string) error { return nil }
func (accKube) CreateSecret(context.Context, string, string, string, map[string]string) error {
	return nil
}
func (accKube) GetSecretData(context.Context, string, string) (map[string]string, error) {
	return nil, kernel.ErrNotFound
}
func (accKube) CreateCiliumNetworkPolicy(context.Context, string, string, map[string]any) error {
	return nil
}
func (accKube) ApplyCiliumNetworkPolicy(context.Context, string, string, map[string]any) error {
	return nil
}
func (accKube) CiliumNetworkPolicySpec(context.Context, string, string) (map[string]any, error) {
	return nil, kernel.ErrNotFound
}
func (accKube) Create(context.Context, string, map[string]any) error { return nil }
func (accKube) CreatePod(context.Context, string, string, map[string]any) error {
	return nil
}
func (accKube) DeletePod(context.Context, string, string) error { return nil }
func (accKube) PodStatus(context.Context, string, string) (string, int32, kube.PodWait, error) {
	return "", -1, kube.PodWait{}, kernel.ErrNotFound
}
func (accKube) PodIP(context.Context, string, string) (string, error) {
	return "", kernel.ErrNotFound
}
func (accKube) PodEnv(context.Context, string, string, string) (map[string]string, error) {
	return nil, kernel.ErrNotFound
}
func (accKube) NodeStorage(context.Context) ([]kube.NodeStorage, []kube.UnplacedPod, error) {
	return nil, nil, nil
}
func (accKube) PodInitFinished(context.Context, string, string) (time.Time, bool, error) {
	return time.Time{}, false, kernel.ErrNotFound
}
func (accKube) PodLog(context.Context, string, string) (io.ReadCloser, error) {
	return nil, kernel.ErrNotFound
}
func (accKube) PodDiagnosis(context.Context, string, string) (kube.PodDiagnosis, error) {
	return kube.PodDiagnosis{}, kernel.ErrNotFound
}
func (accKube) PodLogTail(context.Context, string, string, int) (string, error) {
	return "", kernel.ErrNotFound
}
func (accKube) NewestPodEvent(context.Context, string, string) (string, error) {
	return "", kernel.ErrNotFound
}
func (accKube) PodEvents(context.Context, string, string) ([]kube.PodEvent, error) {
	return nil, nil
}
func (accKube) NodeState(context.Context, string) (kube.NodeState, error) {
	return kube.NodeState{}, kernel.ErrNotFound
}
func (accKube) Nodes(context.Context) ([]kube.NodeState, error) { return nil, nil }
func (accKube) ServicePods(context.Context, string, string) ([]kube.ServicePod, error) {
	return nil, nil
}
func (accKube) PersistentVolumes(context.Context) ([]kube.PersistentVolume, error) {
	return nil, nil
}
func (accKube) DeletePersistentVolume(context.Context, string) error             { return nil }
func (accKube) VolumeClaims(context.Context, string) ([]kube.VolumeClaim, error) { return nil, nil }
func (accKube) CronJobs(context.Context, string) ([]kube.CronJobState, error) {
	return nil, nil
}
func (accKube) ScheduledBackups(context.Context, string) ([]kube.CronJobState, error) {
	return nil, nil
}
func (accKube) Deployment(context.Context, string, string) (kube.Deployment, error) {
	return kube.Deployment{}, kernel.ErrNotFound
}

// accPolicyTree is the tree the runner validates, its limits the agent
// time the supervisor's wall clock needs.
func accPolicyTree(t *testing.T) policy.Tree {
	t.Helper()
	files := map[string][]byte{"policy.yaml": []byte(policy.Header("policy.yaml") + `
version: 1
budget: {task_default_eur: 2, plan_eur: 2, task_max_eur: 5, day_eur: 20, month_eur: 50}
tracks: {direct: {line_bound: 600}, plan: {session_time: 20m}}
limits: {sessions: 3, agent_time: 10m, supervisor_timeout: 6m, stronger_after: 1}
classes:
  coder: {session: code, models: [small, big], tools: {}, review_model: big, supervisor_model: supervisor}
prices:
  max_output_tokens: {small: 32768, big: 32768, supervisor: 32768}
risk:
  classes: [{name: normal, outcome: auto}]
  rules: []
  default: normal
envelope_default: {monthly_eur: 10, server_types: [cx23], max_count: 2, max_lease_hours: 4, volume_max_gb: 20}
`)}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// newLedgerRunner wires the real Runner over the ledger with a fake Kube
// and a fake completion beside its fake Forgejo and model gateway — no
// port nil, the collaborators production wires. The timeline records
// into the ledger itself; the gateway serves at gatewayURL.
func newLedgerRunner(t *testing.T, ledger *accLedger, forgejoURL, gatewayURL string, kube kube.Kube) *factoryd.Runner {
	t.Helper()
	objects := &accObjects{files: map[string][]byte{}}
	version := policy.Version{ID: 7, Commit: "c7", Tree: accPolicyTree(t)}
	fj := forgejoURL
	if fj == "" {
		fj = serve(t, &accForgejo{})
	}
	litellm := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/key/list" {
			_, _ = w.Write([]byte(`{"keys":[],"total_pages":0}`))
		}
	}))
	cfg := factoryd.RunnerConfig{
		AgentNamespacePrefix: "factory-agents-", WorkerImage: "reg/worker@sha256:abc",
		SandboxBaseImage: "reg/sandbox-base@sha256:bcd", RegistryHost: "store.test", FactoryNamespace: "factory",
		GatewayURL: "http://gateway.factory.svc.cluster.local:8081", GitBaseURL: "http://forgejo.forgejo.svc.cluster.local:3000",
		Models:       factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		AnswerTokens: 8192, HeadroomTokens: 16384, ChecksPoll: time.Millisecond,
		EgressCanary: "example.com:443", EgressDirectIP: "192.0.2.7:443",
		Supervisor:    factoryd.SupervisorConfig{RepetitionEvents: 24},
		Policy:        func() policy.Version { return version },
		PolicyVersion: func(context.Context, int64) (policy.Version, bool, error) { return version, true, nil },
		Leases:        accLeases{}, Gates: &factoryd.GateWatch{}, Workflows: accWorkflows{},
		LastFailure: func(context.Context, string, string) (string, error) { return "", nil },
		Timeline:    &factoryd.Timeline{Objects: objects, Events: ledger, Store: ledger},
	}
	forgejo := &forge.Forgejo{BaseURL: fj, BotUser: "factory-agent", BotPassword: "bot-pw"}
	completion := &factoryd.Completion{Store: ledger, Forgejo: forgejo,
		LiteLLM: &factoryd.LiteLLMAdmin{BaseURL: litellm, MasterKey: "mk"}}
	if gatewayURL == "" {
		gatewayURL = "http://127.0.0.1:1"
	}
	r, err := factoryd.NewRunner(cfg, ledger, kube, forgejo, completion, objects, &factoryd.SupervisorModel{
		GatewayURL: gatewayURL, Token: "gw-token",
		Budget: worker.TokenBudget{AnswerTokens: 1000, HeadroomTokens: 8000}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// serve starts h as a test server and answers its URL.
func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// accRow is one events row as PostgreSQL holds it.
type accRow struct {
	At                                     time.Time
	Task, Repository, Actor, Via, Identity string
	Issue                                  int64
	Detail                                 map[string]any
}

// accRows reads the events of kind in the order they landed.
func accRows(t *testing.T, db *sql.DB, kind string) []accRow {
	t.Helper()
	rows, err := db.Query(`SELECT at, COALESCE(task_id, ''), repository, COALESCE(issue_number, 0), actor, via,
		COALESCE(identity_key, ''), detail FROM events WHERE kind = $1 ORDER BY id`, kind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []accRow
	for rows.Next() {
		var r accRow
		var detail []byte
		if err := rows.Scan(&r.At, &r.Task, &r.Repository, &r.Issue, &r.Actor, &r.Via, &r.Identity, &detail); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(detail, &r.Detail); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// accLedger is the real store the producers write to, a write of one
// kind refusable once, and the audit's answer to a session fixed.
type accLedger struct {
	*factoryd.PGStore
	mu      sync.Mutex
	refused map[string]error
}

func (l *accLedger) refuse(kind string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.refused == nil {
		l.refused = map[string]error{}
	}
	l.refused[kind] = err
}

func (l *accLedger) Record(ctx context.Context, e kernel.Event) (int64, error) {
	l.mu.Lock()
	err := l.refused[e.Kind]
	delete(l.refused, e.Kind)
	l.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return l.PGStore.Record(ctx, e)
}

func (l *accLedger) ModelAnswered(context.Context, string, time.Time) (bool, error) { return true, nil }

// ProjectByRepository answers the one project any test's repository
// names, as the project file would: the reproduction sandbox a review's
// settling runs need asks for it.
func (l *accLedger) ProjectByRepository(context.Context, string) (kernel.Project, bool, error) {
	return kernel.Project{Name: "code", File: true}, true, nil
}

// accForgejo serves pull request 9 of any repository at the head the test
// sets, with a one-file diff, and takes its comments; it also answers the
// reproduction sandbox's token minting and the head's combined status.
type accForgejo struct {
	mu       sync.Mutex
	head     string
	comments []string // the bodies posted on issue 9
}

func (f *accForgejo) setHead(head string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.head = head
}

func (f *accForgejo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/users/factory-agent/tokens":
		_, _ = io.WriteString(w, `[]`)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/users/factory-agent/tokens/"):
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && r.URL.Path == "/api/v1/users/factory-agent/tokens":
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":1,"sha1":"acc-mint-secret"}`)
	case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/commits/") && strings.HasSuffix(r.URL.Path, "/status"):
		_, _ = io.WriteString(w, `{"state":"success","statuses":[{"context":"ci / check","status":"success"}]}`)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls/9.diff"):
		_, _ = io.WriteString(w, "diff --git a/Makefile b/Makefile\n+check:\n")
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls/9"):
		_ = json.NewEncoder(w).Encode(map[string]any{"number": 9, "state": "open", "merged": false, "mergeable": true,
			"head": map[string]any{"sha": f.head}, "base": map[string]any{"ref": "main"}})
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issues/9/comments"):
		body, _ := io.ReadAll(r.Body)
		f.comments = append(f.comments, string(body))
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":1}`)
	case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/git/commits/"):
		_, _ = io.WriteString(w, `{"commit":{"committer":{"email":"factory-agent@factory.local"}},"parents":[]}`)
	default:
		http.NotFound(w, r)
	}
}

// accReply is the model gateway's answer: a refusal when status is set.
type accReply struct {
	status   int
	decision string
	content  string
}

// accGateway answers every chat call with the reply the test set last, as
// the forced tool's arguments when the call forces one.
type accGateway struct {
	mu     sync.Mutex
	reply  accReply
	inputs []string // each call's user message
}

func (g *accGateway) answer(r accReply) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reply = r
}

func (g *accGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/chat/completions" {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
		ToolChoice *struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		} `json:"tool_choice"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	g.mu.Lock()
	reply := g.reply
	if n := len(body.Messages); n > 0 {
		g.inputs = append(g.inputs, body.Messages[n-1].Content)
	}
	g.mu.Unlock()
	if reply.status != 0 {
		w.Header().Set(gwhdr.HeaderDecision, reply.decision)
		w.WriteHeader(reply.status)
		_, _ = io.WriteString(w, `{"error":{"message":"task headroom 0.00 EUR","type":"budget_exceeded"}}`)
		return
	}
	message := map[string]any{"content": reply.content}
	if body.ToolChoice != nil {
		message = map[string]any{"content": nil, "tool_calls": []any{map[string]any{"function": map[string]any{"name": body.ToolChoice.Function.Name, "arguments": reply.content}}}}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": message}}})
}

func (accWorkflows) Terminate(context.Context, string, string, string) error { return nil }

func (accWorkflows) Alive(context.Context, string) (bool, error) { return true, nil }
func (accWorkflows) ExecutionStatus(context.Context, string, string) (string, error) {
	return factoryd.ExecutionRunning, nil
}
func (accWorkflows) RunningRuns(context.Context) ([]factoryd.RunningRun, error) { return nil, nil }
