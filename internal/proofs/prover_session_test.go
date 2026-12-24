package proofs_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The prover's session gets its guide and its role, and its filing is
// stored at once with no pod beside the session's: the session's run
// ends Filed. Once the session has ended, the run at main creates the
// runner pod, and a run whose tests fit stores the rows.
func TestTheProversFilingIsStoredInItsSessionAndRunsAtMainAfterIt(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.filingSeed()
	r.cardOf("c-base-"+r.task, "base", "done")
	s := r.filingSession()
	if got, want := r.file(filingValid()), (factoryd.ProofsFiled{Filing: 1, Filed: []string{"size_bound", "door", "reads_calm", "pages_ok", "key_log"}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("filing = %+v, want %+v", got, want)
	}
	if pods := r.cluster.created(); len(pods) != 1 {
		t.Fatalf("pods while the session lives = %v, want the session's alone", pods)
	}
	for id, pp := range r.filedRows() {
		if pp.State != gateresults.ProofFiled || pp.Result != "" {
			t.Fatalf("%s = %s %q, want filed with no result", id, pp.State, pp.Result)
		}
	}
	if err := s.end(); err != nil {
		t.Fatalf("the session's activity: %v", err)
	}
	var res activityio.ReportResult
	if err := s.val.Get(&res); err != nil || res != (activityio.ReportResult{Filed: true}) {
		t.Fatalf("the session's result = %+v, %v, want Filed", res, err)
	}
	if guide := r.podEnv(s.pod)["REPORT_GUIDE"]; !strings.HasPrefix(guide, "The plan's store holds none of its 5 proofs yet: each is owed and listed below.\n\n") ||
		!strings.Contains(guide, "- size_bound (test): ") || strings.Contains(guide, "You are the prover") ||
		!strings.Contains(guide, "The foundation card") || strings.Contains(guide, "kinds do not allow") {
		t.Fatalf("REPORT_GUIDE = %q", guide)
	}
	for _, step := range []string{"session_start", "session_end"} {
		if role := r.step(r.prover(), step)["role"]; role != "prover" {
			t.Errorf("%s role = %v, want prover", step, role)
		}
	}
	const summary = "filed 5 proofs for the run at main, 0 of the plan's 5 proofs stored"
	if tk, _, _ := r.pg.Task(ctx, r.prover()); tk.AgentSummary != summary {
		t.Fatalf("AgentSummary = %q, want %q", tk.AgentSummary, summary)
	}
	if got := r.step(r.prover(), "session_end")["summary"]; got != summary {
		t.Fatalf("session_end summary = %v, want %q", got, summary)
	}
	text, err := r.objects.Get(ctx, "sessions/"+r.prover()+"/timeline.jsonl")
	if err != nil || strings.Contains(string(text), `"step":"report"`) || strings.Contains(string(text), sessionWords) {
		t.Fatalf("the prover's timeline holds a report line or the model's words: %s, %v", text, err)
	}
	if events, err := r.pg.TaskEventsOfKind(ctx, r.plan(), kernel.EventProofsStored, 10); err != nil || len(events) != 0 {
		t.Fatalf("proofs_stored events before the run = %d, %v, want none", len(events), err)
	}

	calm := filingArtifact(t, "reads_calm", "TestReadsCalm", "reads_calm.html")
	r.cluster.script(runs(proofLines(filingRed(t, "size_bound", "TestSizeBound"), filingRed(t, "door", "TestDoor"), calm,
		filingArtifact(t, "pages_ok", "TestPagesOk", "pages_ok"), filingRed(t, "holdout-4", "TestKeyLog"))))
	if got := r.runFiled(); got != (activityio.FiledRun{}) {
		t.Fatalf("the run at main = %+v, want it to store", got)
	}
	if pods := r.cluster.created(); len(pods) != 2 || r.podEnv(pods[1])["MODE"] != "proofs" {
		t.Fatalf("pods = %v, want the session's and then the run's", pods)
	}
	if events, err := r.pg.TaskEventsOfKind(ctx, r.plan(), kernel.EventProofsStored, 10); err != nil || len(events) != 1 {
		t.Fatalf("proofs_stored events = %d, %v, want 1", len(events), err)
	}
	var rows []string
	for _, pp := range r.filedRows() {
		rows = append(rows, pp.ID+" "+pp.State+" "+pp.Result+" "+pp.Flag)
	}
	slices.Sort(rows)
	if want := []string{"door stored failed ", "key_log stored failed ", "pages_ok stored passed ", "reads_calm stored passed ", "size_bound stored failed "}; !slices.Equal(rows, want) {
		t.Fatalf("rows = %q, want %q", rows, want)
	}
}

// A run at main that does not fit every test stores those that fit and
// starts the prover's next session from the store: its guide opens with
// what the store holds, then each test sent back with its finding and its
// run's number, and lists only the proofs still owed; the clone gets each
// test sent back at its path, and no stored one.
func TestARunThatDoesNotFitStartsTheNextSessionWithItsFindingsAndItsTests(t *testing.T) {
	r, _ := newProverRig(t)
	r.filingSeed()
	r.cardOf("c-base-"+r.task, "base", "done")
	r.file(filingValid())
	r.cluster.script(runs(brokenRuns(t)))
	if got := r.runFiled(); got != (activityio.FiledRun{Again: true}) {
		t.Fatalf("the run at main = %+v, want the next session", got)
	}
	s := r.filingSession()
	defer s.end()
	head := "The plan's store holds 2 of its 5 proofs: size_bound and pages_ok. It owes the 3 listed below.\n\n" +
		"These filed tests ran at main abcdef0 with results their kinds do not allow:\n- Run 1 of 3. " + strings.Join(brokenFindings, "\n- Run 1 of 3. ") + "\n" +
		"These tests are back in your clone at their paths: proofs/door/door_test.go, proofs/reads_calm/reads_calm_test.go and proofs/key_log/key_log_test.go. " +
		"Correct each test a finding names, then file it again.\n\n"
	guide := r.podEnv(s.pod)["REPORT_GUIDE"]
	if !strings.HasPrefix(guide, head) || !strings.Contains(guide, "- door (test): ") || strings.Contains(guide, "- size_bound (test): ") || strings.Contains(guide, "- pages_ok (human): ") {
		t.Fatalf("REPORT_GUIDE = %q, want it to open with\n%s\nand list door and no stored proof", guide, head)
	}
	if findings := r.step(r.prover(), "session_start")["findings"]; findings != nil {
		t.Errorf("session_start findings = %v, want none: the timeline names no hold-out's test", findings)
	}
	await(t, "the session's brief", func() bool {
		r.worker.mu.Lock()
		defer r.worker.mu.Unlock()
		return len(r.worker.briefs) > 0
	})
	var push harness.BriefPush
	r.worker.mu.Lock()
	err := json.Unmarshal([]byte(r.worker.briefs[0]), &push)
	r.worker.mu.Unlock()
	if err != nil || len(push.Proofs) != 3 || push.Proofs[0].Path != "proofs/door/door_test.go" || push.Proofs[2] != (harness.ProofFile{Path: "proofs/key_log/key_log_test.go", Content: "package key_log"}) {
		t.Fatalf("the brief's proofs = %+v, %v, want the three tests sent back with their code", push.Proofs, err)
	}
}

// A prover's session that ends on its last message with no filing, while
// the plan owes its five proofs, ends the run Unproved: how it ended, five
// owed, none stored. It keeps no summary, so the next run starts a
// session, and it stores nothing.
func TestAProverSessionThatFilesNothingEndsUnproved(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.filingSeed()
	r.cardOf("c-base-"+r.task, "base", "done")
	s := r.filingSession()
	if err := s.end(); err != nil {
		t.Fatalf("the session's activity: %v", err)
	}
	var got activityio.ReportResult
	if err := s.val.Get(&got); err != nil {
		t.Fatal(err)
	}
	if want := (activityio.ReportResult{Unproved: &activityio.Unproved{Why: "the session ended with its last message and filed no tests", Owed: 5}}); !reflect.DeepEqual(got, want) {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
	if tk, _, _ := r.pg.Task(ctx, r.prover()); tk.AgentSummary != "" {
		t.Fatalf("AgentSummary = %q, want none", tk.AgentSummary)
	}
	if events, err := r.pg.TaskEventsOfKind(ctx, r.plan(), kernel.EventProofsStored, 10); err != nil || len(events) != 0 {
		t.Fatalf("proofs_stored events = %d, %v, want none", len(events), err)
	}
}

// A prover's own escalate ends its run Unproved with its question, its
// facts and its choices, the plan's five proofs owed.
func TestAProversEscalateEndsItsRunUnprovedWithItsAsk(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.filingSeed()
	r.cardOf("c-base-"+r.task, "base", "done")
	s := r.filingSession()
	const question = "Hold-out key_log expects three log rows; main's store logs one per key. Which holds?"
	ask := cases.AgentAsk{Kind: cases.AskEscalation, Question: question, Reason: "the store on main logs one row per key", Recommendation: "drop the hold-out",
		Choices: []string{"Prove it as written", "Drop the hold-out"}, Choice: 2}
	await(t, "the escalation", func() bool { return r.runner.EscalateSession(ctx, r.prover(), ask) == nil })
	if err := s.end(); err != nil {
		t.Fatalf("the session's activity: %v", err)
	}
	var got activityio.ReportResult
	if err := s.val.Get(&got); err != nil {
		t.Fatal(err)
	}
	u := got.Unproved
	if u == nil || u.Why != "The agent asks: "+question || u.Owed != 5 || u.Stored != 0 || !slices.Equal(u.Choices, ask.Choices) ||
		u.Asked == nil || u.Asked.Question != question || u.Asked.Why != ask.Reason || u.Asked.Recommendation != ask.Recommendation || u.Asked.Choice != 2 {
		t.Fatalf("result = %+v, want the prover's ask with five proofs owed", u)
	}
}

// A prover the pass opens again starts a new session: the summary its
// earlier run kept, there "the prover filed no proofs", is that run's
// answer, not the new run's.
func TestAProverOpenedAgainStartsANewSession(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.filingSeed()
	r.cardOf("c-base-"+r.task, "base", "done")
	r.cardOf("c-sizes-"+r.task, "sizes", "queued")
	r.cardOf("c-integ-"+r.task, "integ", "queued")
	if err := r.pg.SetAgentSummary(ctx, r.prover(), "the prover filed no proofs"); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"running"}, "failed"); err != nil {
		t.Fatal(err)
	}
	// its run was for no revision of the plan, which owes revision 1's
	if err := r.pg.SetTaskPlanRevision(ctx, r.prover(), 0); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	if tk, _, _ := r.pg.Task(ctx, r.prover()); tk.Status != "queued" || tk.AgentSummary != "" {
		t.Fatalf("prover = %s with summary %q, want queued with none", tk.Status, tk.AgentSummary)
	}
	s := r.filingSession()
	if err := s.end(); err != nil {
		t.Fatalf("the session's activity: %v", err)
	}
	if n := len(r.cluster.created()); n != 1 {
		t.Fatalf("pods = %d, want the new run's session", n)
	}
}

// A prover that escalates beside its stored filing still asks: the run
// ends Unproved with the prover's ask and the plan's five proofs owed,
// none stored, and the filing waits for its run, which the answer's run
// runs with no session.
func TestAProversEscalateBesideItsStoredFilingStillAsks(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.filingSeed()
	r.cardOf("c-base-"+r.task, "base", "done")
	s := r.filingSession()
	if got := r.file(filingValid()); len(got.Findings) != 0 {
		t.Fatalf("filing = %+v, want it stored", got)
	}
	const question = "Hold-out key_log expects three log rows; main's store logs one per key. Which holds?"
	ask := cases.AgentAsk{Kind: cases.AskEscalation, Question: question, Reason: "the store on main logs one row per key", Recommendation: "drop the hold-out",
		Choices: []string{"Prove it as written", "Drop the hold-out"}, Choice: 2}
	await(t, "the escalation", func() bool { return r.runner.EscalateSession(ctx, r.prover(), ask) == nil })
	if err := s.end(); err != nil {
		t.Fatalf("the session's activity: %v", err)
	}
	var got activityio.ReportResult
	if err := s.val.Get(&got); err != nil {
		t.Fatal(err)
	}
	u := got.Unproved
	if u == nil || u.Why != "The agent asks: "+question || u.Owed != 5 || u.Stored != 0 || !slices.Equal(u.Choices, ask.Choices) || u.Asked == nil || u.Asked.Question != question {
		t.Fatalf("result = %+v, want the prover's ask with five proofs owed and none stored", u)
	}
	if tk, _, _ := r.pg.Task(ctx, r.prover()); tk.AgentSummary != "" {
		t.Fatalf("AgentSummary = %q, want none", tk.AgentSummary)
	}
	pods := len(r.cluster.created())
	val, err := r.activity(ctx, stepnames.ActivityRunReport, r.prover(), "factory/small")
	if err != nil {
		t.Fatal(err)
	}
	var again activityio.ReportResult
	if err := val.Get(&again); err != nil || again != (activityio.ReportResult{Filed: true}) || len(r.cluster.created()) != pods {
		t.Fatalf("the answer's run = %+v, %v with %d new pods, want Filed and no session", again, err, len(r.cluster.created())-pods)
	}
}

// A filing that ran at main in its session, as before the run moved after
// it, and found nothing is stored by the prover's next run with no
// session and no pod.
func TestAFilingThatRanInItsSessionBeforeTheMoveIsStoredWithNoRun(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.filingSeed()
	r.cardOf("c-base-"+r.task, "base", "done")
	r.file(filingValid())
	rows, err := r.pg.PlanProofs(ctx, r.plan())
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		rows[i].Result = gateresults.ProofFailed
		if rows[i].Artifact != "" {
			rows[i].Result = gateresults.ProofPassed
		}
	}
	if err := r.pg.FilePlanProofs(ctx, r.plan(), rows); err != nil {
		t.Fatal(err)
	}
	val, err := r.activity(ctx, stepnames.ActivityRunReport, r.prover(), "factory/small")
	if err != nil {
		t.Fatal(err)
	}
	var got activityio.ReportResult
	if err := val.Get(&got); err != nil || got != (activityio.ReportResult{Filed: true}) {
		t.Fatalf("the run = %+v, %v, want Filed", got, err)
	}
	if ran := r.runFiled(); ran != (activityio.FiledRun{}) {
		t.Fatalf("the filing's run = %+v, want it to store", ran)
	}
	if n := len(r.cluster.created()); n != 0 {
		t.Fatalf("pods = %d, want none", n)
	}
	for id, pp := range r.filedRows() {
		if pp.State != gateresults.ProofStored {
			t.Errorf("%s = %s, want stored", id, pp.State)
		}
	}
}
