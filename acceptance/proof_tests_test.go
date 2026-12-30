package acceptance

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	workerharness "github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// The carried tests of plan #1931, driven through the production Runner
// over the real store: a kind test criterion names its suite and its
// test's name, the citing card's directories carry it at the filing, the
// gate runs the named test from the head's tree, and a missing test asks
// the ordinary unmet-work question, never a proof gap.

// proofPolicy is the version the runner validates under: a process with
// a plan track, its project sf/code, and the prover class, so a proof
// gap would open a prover if one were owed.
func proofPolicy(t *testing.T) policy.Version {
	t.Helper()
	files := map[string][]byte{
		"policy.yaml": []byte(policy.Header("policy.yaml") + `
version: 1
budget: {task_default_eur: 2, plan_eur: 2, task_max_eur: 5, day_eur: 20, month_eur: 50}
tracks: {direct: {line_bound: 600}, plan: {session_time: 20m}}
limits: {sessions: 3, agent_time: 10m, supervisor_timeout: 6m, stronger_after: 1}
classes:
  coder: {session: code, models: [small, big], tools: {}, review_model: big, supervisor_model: supervisor}
  planner: {session: plan, models: [small, big], tools: {}, review_model: big, supervisor_model: supervisor}
  prover: {session: report, models: [small, big], session_model: big, supervisor_model: big, time: {agent_time: 190m, check_in: 0s}, tools: {file_proofs: {}, manual: {}}}
prices:
  max_output_tokens: {small: 32768, big: 32768, supervisor: 32768}
risk:
  classes: [{name: normal, outcome: auto}]
  rules: []
  default: normal
envelope_default: {monthly_eur: 10, server_types: [cx23], max_count: 2, max_lease_hours: 4, volume_max_gb: 20}
`),
		"processes/spec.yaml": []byte(policy.Header("processes/spec.yaml") + `
tracks:
  direct: {class: coder}
  plan:
    class: planner
    plan: {max_cards: 12, min_cards: 1, foundation: true, integration: true}
dependencies: {wait_until: merged, on_failed: human}
merge: {queue: project}
stages:
  - {name: checks, on_findings: agent, enabled: true}
  - {name: policy, on_findings: fail, enabled: true}
  - {name: review, on_findings: agent, enabled: true}
  - {name: approval, on_findings: human, enabled: true}
  - {name: merge, on_findings: human, enabled: true}
`),
		"projects/sf-code.yaml": []byte(policy.Header("projects/sf-code.yaml") + `
repository: sf/code
merge_rule: human
objects: seed
agents: coder
process: spec
tokens: {read: forgejo-config, actions: forgejo-ci-registrar, merge: forgejo-merge}
`),
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	return policy.Version{ID: 9, Commit: "c9", Tree: tree}
}

// proofStore answers the sf-code card's project, whose file the rig's
// policy version holds but the store's empty policy table does not; every
// other read is the real store's.
type proofStore struct{ *factoryd.PGStore }

func (proofStore) ProjectByRepository(_ context.Context, repository string) (kernel.Project, bool, error) {
	return kernel.Project{Name: "sf-code", Repository: repository, File: true, Objects: policy.ObjectsSeed}, true, nil
}

// proofRunner wires the real Runner over the real store, its timeline
// recording beside it, the scripted Forgejo and the completion of
// production, over the kube the test hands it.
func proofRunner(t *testing.T, s *factoryd.PGStore, fj string, objects *stubObjects, kube kube.Kube, workerPort int) *factoryd.Runner {
	t.Helper()
	version := proofPolicy(t)
	litellm := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/key/list" {
			_, _ = w.Write([]byte(`{"keys":[],"total_pages":0}`))
		}
	}))
	cfg := factorydtest.Config(func() policy.Version { return version })
	cfg.GitBaseURL = "http://forgejo.forgejo.svc.cluster.local:3000"
	cfg.WorkerPort = workerPort
	cfg.ChecksPoll = time.Millisecond
	cfg.Workflows = &acceptanceWorkflows{}
	cfg.Timeline = &factoryd.Timeline{Objects: objects, Events: s, Store: s}
	forgejo := &forge.Forgejo{BaseURL: fj, BotUser: "factory-agent", BotPassword: "bot-pw"}
	completion := &factoryd.Completion{Store: s, Forgejo: forgejo,
		LiteLLM: &factoryd.LiteLLMAdmin{BaseURL: litellm, MasterKey: "mk"}}
	r, err := factoryd.NewRunner(cfg, proofStore{s}, kube, forgejo, completion, objects, &factoryd.SupervisorModel{GatewayURL: "http://127.0.0.1:1", Token: "gw-token",
		Budget: worker.TokenBudget{AnswerTokens: 1000, HeadroomTokens: 8000}})
	if err != nil {
		t.Fatal(err)
	}
	// the next test empties the database and restarts its ids: work left
	// running here would write into that test's cases
	t.Cleanup(r.WaitRungs)
	return r
}

// proofForgejo is the scripted forge: it mints tokens, takes comments
// (the criteria gate's and the plan's) and mirrors the plan card's state.
type proofForgejo struct {
	mu       sync.Mutex
	comments []string
	tokens   int
}

func (f *proofForgejo) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/tokens"):
		_, _ = io.WriteString(w, `[]`)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/tokens"):
		f.tokens++
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":1,"sha1":"read-token"}`)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/comments"):
		_, _ = io.WriteString(w, `[]`)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
		body, _ := io.ReadAll(r.Body)
		f.comments = append(f.comments, string(body))
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":1}`)
	case r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/issues/"):
		_ = json.NewEncoder(w).Encode(map[string]any{})
	default:
		http.NotFound(w, r)
	}
}

// proofKube is the runner's Kubernetes seam for the one proofs pod: the
// pod starts running at loopback the moment it is created, and its log
// answers the scripted body.
type proofKube struct {
	accKube
	mu   sync.Mutex
	log  string
	pods []string
}

func (k *proofKube) CreatePod(_ context.Context, namespace, name string, _ map[string]any) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.pods = append(k.pods, namespace+"/"+name)
	return nil
}

func (k *proofKube) PodDiagnosis(context.Context, string, string) (kube.PodDiagnosis, error) {
	return kube.PodDiagnosis{Phase: "Running"}, nil
}

func (k *proofKube) PodIP(context.Context, string, string) (string, error) { return "127.0.0.1", nil }

func (k *proofKube) PodLog(context.Context, string, string) (io.ReadCloser, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return io.NopCloser(strings.NewReader(k.log)), nil
}

// proofWorker is the worker's message endpoint: it takes the proofs list
// under its bearer and records it.
type proofWorker struct {
	mu    sync.Mutex
	lists []string
	auth  []string
}

// start serves the worker on a free port and answers the port.
func (w *proofWorker) start(t *testing.T) int {
	t.Helper()
	u, err := url.Parse(serve(t, http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		w.mu.Lock()
		w.lists = append(w.lists, string(body))
		w.auth = append(w.auth, req.Header.Get("Authorization"))
		w.mu.Unlock()
		rw.WriteHeader(http.StatusNoContent)
	})))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// proofJunit is a JUnit report as the worker returns it: gzipped.
func proofJunit(t *testing.T, cases string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write([]byte(`<testsuites><testsuite name="p">` + cases + `</testsuite></testsuites>`)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// proofPodLog is what the proofs pod prints: the one run, then the
// closing line.
func proofPodLog(t *testing.T, run workerharness.ProofRun) string {
	t.Helper()
	runJSON, err := json.Marshal(workerharness.WorkerEnvelope{Type: "proof", Proof: &run})
	if err != nil {
		t.Fatal(err)
	}
	closing, err := json.Marshal(workerharness.WorkerEnvelope{Type: "proofs", Proofs: &workerharness.Proofs{}})
	if err != nil {
		t.Fatal(err)
	}
	return string(runJSON) + "\n" + string(closing) + "\n"
}

// seedProofPlan seeds the plan card, its integration card and the plan's
// one revision: a kind test criterion naming its suite and its test's
// name, carried by the integration card of its one-card stage.
func seedProofPlan(ctx context.Context, t *testing.T, s *factoryd.PGStore) {
	t.Helper()
	if _, err := s.EnsureProjectRows(ctx, []string{"sf-code"}); err != nil {
		t.Fatal(err)
	}
	plan := plans.Plan{Summary: "Doors",
		Criteria: []plans.PlanCriterion{{ID: "door_open", Kind: plans.CriterionTest, Claim: "a door opens for its key",
			Inputs: "POST /doors/1/open with key 7", Expected: "200", Suite: "internal/doors", Name: "TestDoorOpen"}},
		Cards: []plans.PlanCard{{Key: "integ", Role: kernel.RoleIntegration, Title: "Doors"}}}
	b, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range []kernel.Task{
		{ID: "t-plan", Repository: "sf/code", IssueNumber: 7, Track: policy.TrackPlan, Kind: "agent",
			Source: kernel.SourceChat, Status: "done", Process: "spec"},
		{ID: "t-int", Repository: "sf/code", Parent: "t-plan", Source: kernel.SourcePlan, PlanKey: "integ",
			Kind: "agent", Track: policy.TrackDirect, Status: "done", IssueNumber: 8},
	} {
		if err := s.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AddPlanRevision(ctx, "t-plan", b, "sha"); err != nil {
		t.Fatal(err)
	}
}

// The gate runs a carried test criterion's named test from the head's tree of the
// integration card's pull request, with no proof row: green it meets its criterion, and
// absent it is a builder finding naming the test, never a held row or the prover's wait.
func TestGateRunsCarriedTest(t *testing.T) {
	ctx := context.Background()
	const absent = "criterion door_open: no test TestDoorOpen in ./internal/doors"
	const absentFinding = "criterion door_open: no test TestDoorOpen in ./internal/doors. The runner of this suite found no test of that name. " +
		"Write a test with exactly the name TestDoorOpen where the runner of ./internal/doors finds it, to the criterion's inputs and expected numbers, and make it pass. " +
		"If that runner can never find such a name there, the criterion is at fault and not your work: say so with `escalate`, and the card's judge can send the plan back to the planner.\n" +
		"The criterion: a door opens for its key. Inputs: POST /doors/1/open with key 7. Expected: 200."
	cases := []struct {
		name     string
		report   string
		exit     int
		verdict  string
		evidence string
		findings []string
	}{
		{"present and green", `<testcase name="TestDoorOpen"></testcase>`, 0, "met",
			"criterion door_open: TestDoorOpen in ./internal/doors passed", nil},
		{"absent at the head", `<testcase name="TestOther"></testcase>`, 1, "unmet", absent, []string{absentFinding}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, db := accStore(t, fmt.Sprintf("gate_carried_%d", i))
			seedProofPlan(ctx, t, s)
			if _, err := db.ExecContext(ctx, `UPDATE tasks SET status = 'in-review', finished_at = NULL WHERE id = 't-int'`); err != nil {
				t.Fatal(err)
			}
			kube := &proofKube{log: proofPodLog(t, workerharness.ProofRun{ID: "door_open", Started: true,
				Exit: tc.exit, Report: proofJunit(t, tc.report)})}
			fj := &proofForgejo{}
			worker := &proofWorker{}
			r := proofRunner(t, s, serve(t, fj), &stubObjects{}, kube, worker.start(t))
			res, err := r.GateCriteria(ctx, "t-int", 9, "c1", "", time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			if res.Skipped != "" || res.Escalate != "" || len(res.Card) != 0 || !slices.Equal(res.Findings, tc.findings) {
				t.Fatalf("result = %+v; want the findings %q, no card line and no ask", res, tc.findings)
			}
			if len(kube.pods) != 1 || fj.tokens != 1 {
				t.Fatalf("pods = %v, tokens = %d; want the one proofs pod and its read token", kube.pods, fj.tokens)
			}
			var list []workerharness.Proof
			if len(worker.lists) != 1 || json.Unmarshal([]byte(worker.lists[0]), &list) != nil ||
				!slices.Equal(list, []workerharness.Proof{{ID: "door_open", Suite: "./internal/doors", Name: "TestDoorOpen"}}) {
				t.Fatalf("the worker took = %q; want the one carried test, its suite and its name, with no file", worker.lists)
			}
			rows, err := s.CriteriaVerdicts(ctx, "t-int")
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0].Criterion != "door_open" || rows[0].Verdict != tc.verdict ||
				rows[0].Evidence != tc.evidence || rows[0].Kind != plans.CriterionTest ||
				rows[0].Source != factoryd.CriteriaSourceGate || rows[0].DecidedBy != kernel.FactoryDecider {
				t.Fatalf("rows = %+v; want the one %s row, its evidence %q", rows, tc.verdict, tc.evidence)
			}
			if proofs, err := s.PlanProofs(ctx, "t-plan"); err != nil || len(proofs) != 0 {
				t.Fatalf("proof rows = %+v, %v; want none: nothing is stored or opened", proofs, err)
			}
			met := "0"
			if tc.verdict == "met" {
				met = "1"
			}
			fj.mu.Lock()
			comments := slices.Clone(fj.comments)
			fj.mu.Unlock()
			if !slices.ContainsFunc(comments, func(c string) bool {
				return strings.Contains(c, "The criteria gate on c1: "+met+" of 1 criteria met")
			}) {
				t.Fatalf("comments = %q; want the "+met+" of 1 line on the pull request", comments)
			}
		})
	}
}
