package proofs_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

func TestTheProversSessionGetsItsGuideAndRoleAndStoresItsFiling(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.filingSeed()
	r.cardOf("c-base-"+r.task, "base", "done")
	s := r.filingSession()
	calm := filingArtifact(t, "reads_calm", "TestReadsCalm", "reads_calm.html")
	r.cluster.script(runs(proofLines(filingRed(t, "size_bound", "TestSizeBound"), filingRed(t, "door", "TestDoor"), calm,
		filingArtifact(t, "pages_ok", "TestPagesOk", "pages_ok"), filingRed(t, "holdout-4", "TestKeyLog"))))
	if got := r.file(filingValid()); len(got.Findings) != 0 {
		t.Fatalf("filing = %+v, want it to stand", got)
	}
	if err := s.end(); err != nil {
		t.Fatalf("the session's activity: %v", err)
	}
	pods := r.cluster.created()
	if len(pods) != 2 {
		t.Fatalf("pods = %v, want the session's and its filing's run", pods)
	}
	if guide := r.podEnv(pods[0])["REPORT_GUIDE"]; !strings.Contains(guide, "- size_bound (test): ") || strings.Contains(guide, "You are the prover") ||
		!strings.Contains(guide, "The foundation card") {
		t.Fatalf("REPORT_GUIDE = %q", guide)
	}
	for _, step := range []string{"session_start", "session_end"} {
		if role := r.step(r.prover(), step)["role"]; role != "prover" {
			t.Errorf("%s role = %v, want prover", step, role)
		}
	}
	const summary = "filed 5 proofs, filing 1"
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
	if want := (activityio.ReportResult{Unproved: &activityio.Unproved{Why: "the session ended on its last message", Owed: 5}}); !reflect.DeepEqual(got, want) {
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

// A prover that escalates after its filing stood keeps its proofs stored,
// and its question still reaches a case: the run ends Unproved with the
// prover's ask, the plan's five proofs owed and five stored.
func TestAProversEscalateAfterItsFilingStoodStillAsks(t *testing.T) {
	r, _ := newProverRig(t)
	ctx := context.Background()
	r.filingSeed()
	r.cardOf("c-base-"+r.task, "base", "done")
	s := r.filingSession()
	r.cluster.script(runs(proofLines(filingRed(t, "size_bound", "TestSizeBound"), filingRed(t, "door", "TestDoor"),
		filingArtifact(t, "reads_calm", "TestReadsCalm", "reads_calm.html"), filingArtifact(t, "pages_ok", "TestPagesOk", "pages_ok"),
		filingRed(t, "holdout-4", "TestKeyLog"))))
	if got := r.file(filingValid()); len(got.Findings) != 0 {
		t.Fatalf("filing = %+v, want it to stand", got)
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
	if u == nil || u.Why != "The agent asks: "+question || u.Owed != 5 || u.Stored != 5 || !slices.Equal(u.Choices, ask.Choices) || u.Asked == nil || u.Asked.Question != question {
		t.Fatalf("result = %+v, want the prover's ask with five proofs owed and five stored", u)
	}
	if events, err := r.pg.TaskEventsOfKind(ctx, r.plan(), kernel.EventProofsStored, 10); err != nil || len(events) != 1 {
		t.Fatalf("proofs_stored events = %d, %v, want 1", len(events), err)
	}
	if tk, _, _ := r.pg.Task(ctx, r.prover()); tk.AgentSummary != "" {
		t.Fatalf("AgentSummary = %q, want none, so the answer's run starts a session", tk.AgentSummary)
	}
}
