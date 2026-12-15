package proofs_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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
