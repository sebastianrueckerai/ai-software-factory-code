package proofs_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	proverSHA = "abcdef0123456789"
	atSHA     = "abcdef0" // ShortSHA of proverSHA, as a finding names it
	noSession = "file_proofs: the task has no session running in factoryd, so no test runs at main: end the session"
	redText   = "Failed\nwant 400, got 404"
)

// filingPlan owes the prover two tests, a judgement and a human proof, and
// a hold-out.
func filingPlan() factoryd.Plan {
	test := func(id string) factoryd.PlanCriterion {
		return factoryd.PlanCriterion{ID: id, Kind: factoryd.CriterionTest, Claim: "claim of " + id, Inputs: "inputs of " + id, Expected: "expected of " + id}
	}
	return factoryd.Plan{Summary: "s",
		Spec: &factoryd.Spec{Outcome: "Sizes over the bound are refused, and every key turn is logged.", Glossary: []string{"bound: the largest size a request may name"}},
		Criteria: []factoryd.PlanCriterion{test("size_bound"), test("door"),
			{ID: "reads_calm", Kind: factoryd.CriterionJudgement, Claim: "reads calm.", Inputs: "the page", Prompt: "Does the page read calm? Answer met or unmet."},
			{ID: "pages_ok", Kind: factoryd.CriterionHuman, Claim: "pages look right", Inputs: "the pages", Expected: "right", Evidence: "a screenshot of each page"},
			{ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."}},
		Cards: []factoryd.PlanCard{
			{Key: "base", Role: factoryd.RoleFoundation, Brief: "Lay out internal/server.New, the Store interface in internal/store and the user a handler reads from auth.User.", Acceptance: []factoryd.PlanItem{{Text: "the contracts compile"}}},
			{Key: "sizes", Role: factoryd.RoleFeature, Acceptance: []factoryd.PlanItem{{Criterion: "size_bound", Text: "sizes"}}},
			{Key: "integ", Role: factoryd.RoleIntegration, Acceptance: []factoryd.PlanItem{{Criterion: "door", Text: "doors"}}},
		}}
}

func filingKeyLog() factoryd.PlanProof {
	return factoryd.PlanProof{Idx: 4, Round: 1, ID: "key_log", Origin: factoryd.ProofOriginHoldout, Claim: "Every key turn lands in the log",
		Inputs: "three turns of key 7", Expected: "three log rows", State: factoryd.ProofOkayed}
}

func filingEntry(id, name string) factoryd.FiledProof {
	return factoryd.FiledProof{Criterion: id, Path: "proofs/" + id + "/" + id + "_test.go", Suite: "./proofs/" + id, Name: name, Code: "package " + id}
}

// filingValid is one valid entry per proof filingPlan owes.
func filingValid() []factoryd.FiledProof {
	calm := filingEntry("reads_calm", "TestReadsCalm")
	calm.Artifact = "reads_calm.html"
	pages := filingEntry("pages_ok", "TestPagesOk")
	pages.Artifact = "pages_ok"
	return []factoryd.FiledProof{filingEntry("size_bound", "TestSizeBound"), filingEntry("door", "TestDoor"), calm, pages, filingEntry("key_log", "TestKeyLog")}
}

// filingSeed files filingPlan with the hold-out and opens the prover task.
func (r *rig) filingSeed() {
	r.t.Helper()
	ctx := context.Background()
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: r.plan(), Kind: "agent", Track: policy.TrackPlan, Status: "running", Repository: r.repo}); err != nil {
		r.t.Fatal(err)
	}
	b, err := json.Marshal(filingPlan())
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.pg.AddPlanRevision(ctx, r.plan(), b, "sha1"); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.pg.PutPlanProofs(ctx, r.plan(), 1, []factoryd.PlanProof{filingKeyLog()}); err != nil {
		r.t.Fatal(err)
	}
	r.filingTask(r.prover(), "running")
}

// plan is the rig's plan task and prover its prover: a Postgres database
// holds every test of the package, so each rig names its own.
func (r *rig) plan() string   { return "p-" + r.task }
func (r *rig) prover() string { return "t-prove-" + r.task }

func (r *rig) filingTask(id, status string) {
	r.t.Helper()
	if err := r.pg.CreateTask(context.Background(), kernel.Task{ID: id, Kind: "agent", Track: policy.TrackDirect, Status: status, Repository: r.repo,
		Source: factoryd.SourceProver, Parent: r.plan(), Process: "maintenance", Objective: "size the doors", SHA: proverSHA, RequiredCapabilities: []string{policy.ClassProver}, BudgetEUR: 2}); err != nil {
		r.t.Fatal(err)
	}
}

// filingRed is a failing run of the test of entry id, which fits a test.
func filingRed(t *testing.T, id, name string) harness.ProofRun {
	return failedRun(t, id, name, "want 400, got 404")
}

// filingArtifact is a run to a verdict that wrote its artifact.
func filingArtifact(t *testing.T, id, name, artifact string) harness.ProofRun {
	run := passedRun(t, id, name)
	run.Artifacts = map[string][]byte{artifact: []byte("<p>")}
	return run
}

// filingFit is the run of filingValid's tests each in the state its kind
// shows at main: the tests red, the judgement and the human proof with
// their artifacts.
func filingFit(t *testing.T) string {
	return proofLines(filingRed(t, "size_bound", "TestSizeBound"), filingRed(t, "door", "TestDoor"),
		filingArtifact(t, "reads_calm", "TestReadsCalm", "reads_calm.html"), filingArtifact(t, "pages_ok", "TestPagesOk", "pages_ok"),
		filingRed(t, "holdout-4", "TestKeyLog"))
}

// podPath is the API path of the pod the runner created by name.
func (r *rig) podPath(name string) string {
	r.t.Helper()
	for _, rq := range r.cluster.api.Requests() {
		if rq.Method == "POST" && strings.HasSuffix(rq.Path, "/pods") && strings.Contains(string(rq.Body), `"name":"`+name+`"`) {
			return rq.Path + "/" + name
		}
	}
	r.t.Fatalf("no request created pod %s", name)
	return ""
}

// session is the prover's report session, running until the test ends it.
type session struct {
	r    *rig
	done chan error
	pod  string
}

// filingSession runs the prover's session: a worker pod that stays up.
func (r *rig) filingSession() *session {
	r.t.Helper()
	r.cluster.script(runs(""))
	s := &session{r: r, done: make(chan error, 1)}
	go func() {
		_, err := r.activity(context.Background(), factoryd.ActivityRunReport, r.prover(), "factory/small")
		s.done <- err
	}()
	r.t.Cleanup(func() {
		if s.done != nil {
			s.end()
		}
	})
	await(r.t, "the session's pod", func() bool { return len(r.cluster.created()) > 0 })
	return s
}

// end finishes the session's worker and waits for the session to end.
func (s *session) end() {
	s.r.t.Helper()
	if s.done == nil {
		return
	}
	if s.pod == "" {
		await(s.r.t, "the session's pod", func() bool {
			select {
			case err := <-s.done:
				s.r.t.Fatalf("the session ended before its pod: %v", err)
			default:
			}
			return len(s.r.cluster.created()) > 0
		})
		s.pod = s.r.cluster.created()[0]
	}
	finished, _ := json.Marshal(harness.WorkerEnvelope{Type: "event", Event: &harness.Event{Kind: harness.EventFinished, Time: time.Now(), Detail: map[string]any{"success": true, "summary": "filed"}}})
	result, _ := json.Marshal(harness.WorkerEnvelope{Type: "result", Result: &harness.Result{Success: true, Summary: "filed"}})
	s.r.cluster.api.SetLog(s.r.podPath(s.pod), string(finished)+"\n"+string(result)+"\n")
	select {
	case <-s.done:
	case <-time.After(20 * time.Second):
		s.r.t.Fatal("the session did not end")
	}
	s.done = nil
}

// file is one FileProofs call once the session is live in factoryd: a call
// before that is told the task has no session, and goes again.
func (r *rig) file(proofs []factoryd.FiledProof) factoryd.ProofsFiled {
	r.t.Helper()
	var got factoryd.ProofsFiled
	await(r.t, "the live session", func() bool {
		var err error
		if got, err = r.runner.FileProofs(context.Background(), r.prover(), proofs); err != nil {
			r.t.Fatal(err)
		}
		return len(got.Findings) != 1 || got.Findings[0] != noSession
	})
	return got
}

// filed is the rows the plan holds, by their id.
func (r *rig) filedRows() map[string]factoryd.PlanProof {
	r.t.Helper()
	rows, err := r.pg.PlanProofs(context.Background(), r.plan())
	if err != nil {
		r.t.Fatal(err)
	}
	out := map[string]factoryd.PlanProof{}
	for _, pp := range rows {
		out[pp.ID] = pp
	}
	return out
}

// filings are the plan's proofs_filed events, the first filing first.
func (r *rig) filings() []kernel.Event {
	r.t.Helper()
	events, err := r.pg.TaskEventsOfKind(context.Background(), r.plan(), factoryd.EventProofsFiled, 100)
	if err != nil {
		r.t.Fatal(err)
	}
	out := make([]kernel.Event, len(events))
	for _, e := range events {
		out[int(e.Detail["filing"].(float64))-1] = e
	}
	return out
}

func filingJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
