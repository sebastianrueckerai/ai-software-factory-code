package proofs_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// eventsOf are plan1's events of kind.
func (r *rig) eventsOf(kind string) []kernel.Event {
	r.t.Helper()
	all, err := r.pg.TaskEvents(context.Background(), plan1, 500)
	if err != nil {
		r.t.Fatal(err)
	}
	var out []kernel.Event
	for _, e := range all {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// timeline is the steps of the prover's session timeline.
func (r *rig) timeline(t *testing.T) (string, []map[string]any) {
	t.Helper()
	b, err := r.objects.Get(context.Background(), "sessions/"+proverTaskID+"/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var steps []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil {
			steps = append(steps, m)
		}
	}
	return string(b), steps
}

// podEnvOf is the first container's env of pod name.
func (r *rig) podEnvOf(name string) map[string]string {
	env := map[string]string{}
	for _, c := range r.cluster.podSpec(name)["containers"].([]any) {
		for _, e := range c.(map[string]any)["env"].([]any) {
			m := e.(map[string]any)
			if v, ok := m["value"].(string); ok {
				env[m["name"].(string)] = v
			}
		}
		break
	}
	return env
}

func TestTheProversSessionGetsItsGuideAndRoleAndStoresItsFiling(t *testing.T) {
	r, _ := newProverRig(t)
	r.seedProver(proverPlan(), "running", policy.ClassCoder, keyLog())
	r.proverCard("foundation", "done")
	r.newProver("")
	got, err := r.session(t, validFiling(), fitLines(t))
	if err != nil || len(got.Findings) != 0 {
		t.Fatalf("filing = %+v, activity error %v", got, err)
	}
	pods := r.cluster.created()
	if len(pods) != 2 {
		t.Fatalf("pods = %v, want the session's and its filing's run", pods)
	}
	if guide := r.podEnvOf(pods[0])["REPORT_GUIDE"]; !strings.Contains(guide, "- size_bound (test): ") || strings.Contains(guide, "You are the prover") ||
		!strings.Contains(guide, "The foundation card") {
		t.Fatalf("REPORT_GUIDE = %q", guide)
	}
	text, steps := r.timeline(t)
	for _, step := range []string{"session_start", "session_end"} {
		var role any
		for _, m := range steps {
			if m["step"] == step {
				role = m["role"]
			}
		}
		if role != "prover" {
			t.Errorf("%s role = %v, want prover", step, role)
		}
	}
	const summary = "filed 4 proofs, filing 1"
	if tk, _, _ := r.pg.Task(context.Background(), proverTaskID); tk.AgentSummary != summary {
		t.Fatalf("AgentSummary = %q, want %q", tk.AgentSummary, summary)
	}
	for _, m := range steps {
		if m["step"] == "session_end" && m["summary"] != summary {
			t.Fatalf("session_end summary = %v, want %q", m["summary"], summary)
		}
	}
	if strings.Contains(text, `"step":"report"`) || strings.Contains(text, "filed everything") {
		t.Fatalf("the prover's timeline holds a report line or the model's words: %s", text)
	}
	if n := len(r.eventsOf(factoryd.EventProofsStored)); n != 1 {
		t.Fatalf("proofs_stored events = %d, want 1", n)
	}
	rows, _ := r.pg.PlanProofs(context.Background(), plan1)
	var got4 []string
	for _, pp := range rows {
		got4 = append(got4, pp.ID+" "+pp.State+" "+pp.Result+" "+pp.Flag)
	}
	want := []string{"door stored failed ", "key_log stored failed ", "reads_calm stored passed ", "size_bound stored failed "}
	slices.Sort(got4)
	if strings.Join(got4, "|") != strings.Join(want, "|") {
		t.Fatalf("rows = %q, want %q", got4, want)
	}
}

func TestAHoldoutACriterionShadowsIsNamedByItsEntry(t *testing.T) {
	r, _ := newProverRig(t)
	p := factoryd.Plan{Summary: "s", Criteria: []factoryd.PlanCriterion{{ID: "key_log", Kind: factoryd.CriterionTest, Claim: "A key turn is logged", Inputs: "one turn", Expected: "one row"}}}
	r.seedProver(p, "done", policy.ClassCoder, keyLog())
	r.newProver("")
	hold := entry("holdout-4", "TestHoldout4")
	hold.Path, hold.Suite = "proofs/holdout4/holdout4_test.go", "./proofs/holdout4"
	both := proofLines(failedRun(t, "key_log", "TestKeyLog", "want 400, got 404"), failedRun(t, "holdout-4", "TestHoldout4", "want 400, got 404"))
	var alone, together factoryd.ProofsFiled
	err := r.inSession(t, both, func(file func([]factoryd.FiledProof) factoryd.ProofsFiled) {
		alone = file([]factoryd.FiledProof{entry("key_log", "TestKeyLog")})
		together = file([]factoryd.FiledProof{entry("key_log", "TestKeyLog"), hold})
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(alone.Findings, []string{"file_proofs: no proof for holdout-4"}) {
		t.Fatalf("the criterion's test alone = %+v, want the hold-out missing", alone)
	}
	if len(together.Findings) != 0 {
		t.Fatalf("both = %+v", together)
	}
	guide := r.podEnvOf(r.cluster.created()[0])["REPORT_GUIDE"]
	if !strings.Contains(guide, "- holdout-4 (hold-out, kind test): Every key turn lands in the log.") {
		t.Fatalf("guide = %s", guide)
	}
	rows, _ := r.pg.PlanProofs(context.Background(), plan1)
	i := slices.IndexFunc(rows, func(pp factoryd.PlanProof) bool { return pp.Idx == 4 })
	if i < 0 || rows[i].ID != "key_log" || rows[i].Name != "TestHoldout4" || rows[i].State != factoryd.ProofStored {
		t.Fatalf("rows = %+v, want the hold-out's own test on idx 4", rows)
	}
}

func TestAClosedPlanTakesNoFilingAndNoStore(t *testing.T) {
	for name, closeIt := range map[string]func(r *rig){
		"plan_closed": func(r *rig) {
			err := r.pg.ClosePlanWithWaivers(context.Background(), plan1, "sebastian", func(context.Context) (factoryd.PlanClose, error) {
				return factoryd.PlanClose{Closed: &kernel.Event{TaskID: plan1, Repository: r.repo, Kind: factoryd.EventPlanClosed, Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd}}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
		},
		"a person's close": func(r *rig) { r.endClosed(plan1) },
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := newProverRig(t)
			r.seedProver(proverPlan(), "done", policy.ClassCoder)
			f := entry("size_bound", "TestSizeBound")
			if err := r.pg.FilePlanProofs(context.Background(), plan1, []factoryd.PlanProof{proverFiledRow(1, f)}); err != nil {
				t.Fatal(err)
			}
			r.newProver("filed 1 proof, filing 1")
			closeIt(r)
			got, err := r.runner.FileProofs(context.Background(), proverTaskID, []factoryd.FiledProof{f})
			if want := []string{"file_proofs: plan plan1 is closed, so no proof of it is filed: end the session"}; err != nil || !slices.Equal(got.Findings, want) {
				t.Fatalf("the filing = %+v, %v", got, err)
			}
			if err := r.reportProver(); err != nil {
				t.Fatalf("RunReport: %v", err)
			}
			_, steps := r.timeline(t)
			if i := slices.IndexFunc(steps, func(m map[string]any) bool { return m["step"] == "proofs_not_stored" }); i < 0 || steps[i]["reason"] != "plan plan1 is closed" {
				t.Fatalf("steps = %v, want proofs_not_stored for the closed plan", steps)
			}
			if len(r.cluster.created()) != 0 || len(r.eventsOf(factoryd.EventProofsFiled)) != 0 || len(r.eventsOf(factoryd.EventProofsStored)) != 0 {
				t.Fatalf("pods %v, filed %d, stored %d; want none", r.cluster.created(), len(r.eventsOf(factoryd.EventProofsFiled)), len(r.eventsOf(factoryd.EventProofsStored)))
			}
			if rows := r.rowsOf(); !slices.Equal(rows, []string{"size_bound filed failed "}) {
				t.Fatalf("rows = %q, want the filing as it was", rows)
			}
		})
	}
}

func TestAProverWhosePlanClosedBeforeItsSessionRunsNoSession(t *testing.T) {
	r, _ := newProverRig(t)
	r.seedProver(proverPlan(), "done", policy.ClassCoder, keyLog())
	r.newProver("")
	r.endClosed(plan1)
	if err := r.reportProver(); err != nil {
		t.Fatalf("RunReport: %v", err)
	}
	if tk, _, _ := r.pg.Task(context.Background(), proverTaskID); tk.AgentSummary != "plan plan1 is closed: no proof of it is stored" || len(r.cluster.created()) != 0 {
		t.Fatalf("AgentSummary %q, pods %v; want factoryd's words and no pod", tk.AgentSummary, r.cluster.created())
	}
	if _, steps := r.timeline(t); !slices.ContainsFunc(steps, func(m map[string]any) bool {
		return m["step"] == "proofs_not_stored" && m["reason"] == "plan plan1 is closed"
	}) {
		t.Fatalf("steps = %v, want proofs_not_stored", steps)
	}
}

func TestAStoredPlansRetryAfterItsCloseWritesNoNotStoredLine(t *testing.T) {
	r, _ := newProverRig(t)
	r.seedProver(proverPlan(), "done", policy.ClassCoder)
	r.storeProof(1, "size_bound", "failed", redOutput)
	r.newProver("filed 1 proof, filing 1")
	r.endClosed(plan1)
	if err := r.reportProver(); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if text, _ := r.timeline(t); strings.Contains(text, "proofs_not_stored") {
		t.Fatalf("a stored plan's retry wrote that nothing was stored: %s", text)
	}
}

// endClosed is a person's close of task id.
func (r *rig) endClosed(id string) {
	r.t.Helper()
	if err := r.pg.EndClosed(context.Background(), id, []string{"done"}, "closed by a person"); err != nil {
		r.t.Fatal(err)
	}
}
