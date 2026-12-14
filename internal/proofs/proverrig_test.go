package proofs_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const proverClassYAML = `  prover:
    session: report
    models: [small, big]
    session_model: big
    supervisor_model: big
    time: {agent_time: 190m, check_in: 0s}
    tools: {file_proofs: {}, manual: {}}
`

// workflowLog records the workflows started and reopened, and starts none.
type workflowLog struct {
	factoryd.Workflows
	mu       sync.Mutex
	started  []string
	reopened []string
}

func (w *workflowLog) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

func (w *workflowLog) Reopen(_ context.Context, id, _ string, _ factoryd.TaskSignal) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reopened = append(w.reopened, id)
	return nil
}

func (w *workflowLog) reopens() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.reopened...)
}

func (w *workflowLog) starts() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.started...)
}

// newProverRig is a rig under a policy that has the prover class, its
// workflows recorded.
func newProverRig(t *testing.T) (*rig, *workflowLog) {
	t.Helper()
	r := newRig(t, false)
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	files[policy.FilePolicy] = []byte(strings.Replace(string(files[policy.FilePolicy]), "\nprices:", "\n"+proverClassYAML+"prices:", 1))
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	tree.Projects = map[string]policy.ProjectConfig{"repo": {Repository: repoFull, Objects: policy.ObjectsFactory}}
	v, _, err := r.pg.RecordPolicy(context.Background(), "prover", tree)
	if err != nil {
		t.Fatal(err)
	}
	wf := &workflowLog{}
	r.cfg.Policy = func() policy.Version { return v }
	r.cfg.PolicyVersion = func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil }
	r.cfg.Workflows = wf
	r.build()
	r.worker = newWorkerEndpoint(t, r.runner)
	return r, wf
}

// podPath is the REST path of the nth pod the runner created.
func (c *cluster) podPath(n int) string {
	i := 0
	for _, rq := range c.api.Requests() {
		if rq.Method == http.MethodPost && strings.HasSuffix(rq.Path, "/pods") {
			if i == n {
				var o struct{ Metadata struct{ Name string } }
				_ = json.Unmarshal(rq.Body, &o)
				return rq.Path + "/" + o.Metadata.Name
			}
			i++
		}
	}
	return ""
}

// pending is a pod that waits to run until release.
func pending() podScript { return podScript{status: `{"phase":"Pending"}`} }

// release runs the nth pod with log as its log.
func (c *cluster) release(n int, log string) {
	p := c.podPath(n)
	name := p[strings.LastIndex(p, "/")+1:]
	c.mu.Lock()
	labels := c.labels[p]
	c.mu.Unlock()
	c.api.Put(p, podObject(name, labels, `{"phase":"Running","podIP":"127.0.0.1"}`))
	c.api.SetLog(p, log)
}

func sessionEndLines(summary string) string {
	ev, _ := json.Marshal(harness.WorkerEnvelope{Type: "event", Event: &harness.Event{Kind: harness.EventFinished, Time: time.Now(), Detail: map[string]any{"success": true, "summary": summary}}})
	res, _ := json.Marshal(harness.WorkerEnvelope{Type: "result", Result: &harness.Result{Success: true, Summary: summary}})
	return string(ev) + "\n" + string(res) + "\n"
}

const proverTaskID = "t-prove"

// proverPlan is a plan of two test criteria, a judgement and an invariant,
// with a foundation, a feature and the integration card.
func proverPlan() factoryd.Plan {
	return factoryd.Plan{
		Spec:    &factoryd.Spec{Outcome: "Sizes over the bound are refused, and every key turn is logged.", Glossary: []string{"bound: the largest size a request may name"}},
		Summary: "s",
		Criteria: []factoryd.PlanCriterion{
			{ID: "size_bound", Kind: factoryd.CriterionTest, Claim: "A size over the bound is refused", Inputs: "POST /api/sizes with 3.75 against a bound of 3.5",
				Expected: "400 and no row in the store"},
			{ID: "door", Kind: factoryd.CriterionTest, Claim: "A door opens for its key", Inputs: "POST /doors/1/open with key 7", Expected: "200"},
			{ID: "reads_calm", Kind: factoryd.CriterionJudgement, Claim: "The sizes page reads calm", Inputs: "the sizes page with three sizes",
				Prompt: "Does the page read calm? Answer met or unmet."},
			{ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."},
		},
		Cards: []factoryd.PlanCard{
			{Key: "foundation", Role: factoryd.RoleFoundation, Title: "t",
				Brief: "Lay out internal/server.New, the Store interface in internal/store and the user a handler reads from auth.User."},
			{Key: "sizes", Role: factoryd.RoleFeature, Title: "t", Brief: "b"},
			{Key: "integration", Role: factoryd.RoleIntegration, Title: "t", Brief: "b"},
		},
	}
}

// keyLog is the plan's okayed hold-out.
func keyLog() factoryd.PlanProof {
	return factoryd.PlanProof{Idx: 4, Round: 1, ID: "key_log", Origin: factoryd.ProofOriginHoldout, Claim: "Every key turn lands in the log",
		Inputs: "three turns of key 7", Expected: "three log rows", State: factoryd.ProofOkayed}
}

// entry is a valid filing entry for id: its own file and package.
func entry(id, name string) factoryd.FiledProof {
	return factoryd.FiledProof{Criterion: id, Path: "proofs/" + id + "/" + id + "_test.go", Suite: "./proofs/" + id, Name: name, Code: "package " + id}
}

// validFiling is one entry per proof proverPlan with keyLog owes.
func validFiling() []factoryd.FiledProof {
	calm := entry("reads_calm", "TestReadsCalm")
	calm.Artifact = "reads_calm.html"
	return []factoryd.FiledProof{entry("size_bound", "TestSizeBound"), entry("door", "TestDoor"), calm, entry("key_log", "TestKeyLog")}
}

// fitLines are the runs at main of validFiling, each as its kind must be
// before the feature is built: the tests failing, the judgement passing
// with its artifact.
func fitLines(t *testing.T) string {
	calm := passedRun(t, "reads_calm", "TestReadsCalm")
	calm.Artifacts = map[string][]byte{"reads_calm.html": []byte("<p>no page yet</p>")}
	return proofLines(failedRun(t, "size_bound", "TestSizeBound", "want 400, got 404"), failedRun(t, "door", "TestDoor", "want 400, got 404"),
		calm, failedRun(t, "holdout-4", "TestKeyLog", "want 400, got 404"))
}

// redOutput is a failed run's output as a row keeps it.
const redOutput = "Failed\nwant 400, got 404"

// seedProver files p as plan1's revision 1 with rows. The plan task has
// status and the required capability caps.
func (r *rig) seedProver(p factoryd.Plan, status, caps string, rows ...factoryd.PlanProof) {
	r.t.Helper()
	ctx := context.Background()
	issue := r.fj.AddIssue(r.repo, "sebastian", "size the doors", "the plan")
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: plan1, Kind: "agent", Track: policy.TrackPlan, Status: status, Repository: r.repo, Objective: "size the doors",
		IssueNumber: issue.Number, Source: "webhook", RequiredCapabilities: []string{caps}}); err != nil {
		r.t.Fatal(err)
	}
	b, err := json.Marshal(p)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.pg.AddPlanRevision(ctx, plan1, b, "sha1"); err != nil {
		r.t.Fatal(err)
	}
	if len(rows) > 0 {
		if _, err := r.pg.PutPlanProofs(ctx, plan1, 1, rows); err != nil {
			r.t.Fatal(err)
		}
	}
}

// proverCard creates plan1's card key with status.
func (r *rig) proverCard(key, status string) {
	r.t.Helper()
	if err := r.pg.CreateTask(context.Background(), kernel.Task{ID: "c-" + key, Status: status, Repository: r.repo, Kind: "agent", Source: factoryd.SourcePlan,
		Parent: plan1, PlanKey: key, Track: policy.TrackDirect}); err != nil {
		r.t.Fatal(err)
	}
}

// newProver creates plan1's prover task, running, with summary on it.
func (r *rig) newProver(summary string) {
	r.t.Helper()
	ctx := context.Background()
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: proverTaskID, Status: "running", Objective: "size the doors", Repository: r.repo, SHA: "m0", Parent: plan1,
		Process: "maintenance", Source: factoryd.SourceProver, Track: policy.TrackDirect, Kind: "agent", RequiredCapabilities: []string{policy.ClassProver}, BudgetEUR: 2}); err != nil {
		r.t.Fatal(err)
	}
	if summary != "" {
		if err := r.pg.SetAgentSummary(ctx, proverTaskID, summary); err != nil {
			r.t.Fatal(err)
		}
	}
}

// reportProver runs the prover's report activity.
func (r *rig) reportProver() error {
	_, err := r.activity(context.Background(), factoryd.ActivityRunReport, proverTaskID, "factory/small")
	return err
}

// inSession runs the prover's report session with body in it, as the
// prover's own tool calls would be. The run at main of a filing that body
// makes prints runLog. It returns the activity's error.
func (r *rig) inSession(t *testing.T, runLog string, body func(file func([]factoryd.FiledProof) factoryd.ProofsFiled)) error {
	t.Helper()
	ctx := context.Background()
	r.cluster.script(runs(""), runs(runLog))
	done := make(chan error, 1)
	go func() { done <- r.reportProver() }()
	file := func(entries []factoryd.FiledProof) factoryd.ProofsFiled {
		t.Helper()
		for range 500 {
			select {
			case err := <-done:
				t.Fatalf("the activity ended before its session ran: %v", err)
			default:
			}
			got, err := r.runner.FileProofs(ctx, proverTaskID, entries)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Findings) != 1 || !strings.Contains(got.Findings[0], "has no session running") {
				return got
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the session never ran")
		return factoryd.ProofsFiled{}
	}
	body(file)
	r.cluster.release(0, sessionEndLines("filed everything"))
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the activity did not end")
		return nil
	}
}

// session files entries in the prover's session, whose run at main printed
// runLog, and returns the filing and the activity's error.
func (r *rig) session(t *testing.T, entries []factoryd.FiledProof, runLog string) (factoryd.ProofsFiled, error) {
	t.Helper()
	var got factoryd.ProofsFiled
	err := r.inSession(t, runLog, func(file func([]factoryd.FiledProof) factoryd.ProofsFiled) { got = file(entries) })
	return got, err
}
