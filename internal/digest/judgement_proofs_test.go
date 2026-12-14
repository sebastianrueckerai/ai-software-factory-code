package digest_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// proofVerdict writes a human's verdict row of the card at minute m.
func (g *digestWorld) proofVerdict(m int, by string, v factoryd.CriterionVerdict) {
	g.t.Helper()
	if err := g.pg.PutCriteriaVerdicts(g.t.Context(), cardID, factoryd.CriteriaSourceApprover, by, []factoryd.CriterionVerdict{v}); err != nil {
		g.t.Fatal(err)
	}
	exec(g.t, g.pg, `UPDATE criteria_verdicts SET created_at = $2 WHERE task_id = $1 AND criterion_id = $3`, cardID, g.at(m), v.Criterion)
}

func TestTheDigestShowsTheJudgementTheProofsAtMainAndTheHumansNotMet(t *testing.T) {
	g := proofKeyCard(t, 60, "integ", nil)
	g.line(40, "judgement", map[string]any{"criterion": "reads_calm", "artifact": "reads_calm.html", "model": "factory/big",
		"prompt_hash": "6b2355d78a19", "verdict": "met", "reason": "the page names every panel's proof", "cost": 0.04})
	var atMain []map[string]string
	for _, id := range []string{"size_bound", "group_open", "door", "no_proof", "all_green", "judged", "pages_ok", "t_a", "t_b"} {
		atMain = append(atMain, map[string]string{"id": id, "outcome": "passed"})
	}
	g.line(41, "proofs_at_main", map[string]any{"head": "29b0d33aa", "criteria": atMain})
	g.event(42, kernel.EventCriterionDecided, "sebastian", map[string]any{"approval": 31, "criterion": "pages_ok", "verb": "not_met",
		"reason": "The help page has no links yet."})
	g.event(43, kernel.EventCriterionDecided, "sebastian", map[string]any{"approval": 32, "criterion": "pages_ok", "verb": "met"})
	g.proofVerdict(43, "sebastian", factoryd.CriterionVerdict{Criterion: "pages_ok", Verdict: "met", Evidence: "met (pages_ok.txt at 8e3a1b0)", Kind: factoryd.CriterionHuman})

	d := g.digest()
	if len(d.Steps) != 5 {
		t.Fatalf("Steps = %+v, want filed, judgement, proofs at main and the two criteria steps", d.Steps)
	}
	for i, w := range []factoryd.DigestStep{
		{Kind: "judgement", Actor: "big", Outcome: "met: the page names every panel's proof", CostEUR: 0.04},
		{Kind: "proofs", Actor: "runner", Outcome: "at main 29b0d33: 9 of 9 met"},
		{Kind: "criteria", Actor: "sebastian", Outcome: "pages_ok not met"},
		{Kind: "criteria", Actor: "sebastian", Outcome: "pages_ok met"},
	} {
		if s := d.Steps[i+1]; s.Kind != w.Kind || s.Actor != w.Actor || s.Outcome != w.Outcome || s.CostEUR != w.CostEUR {
			t.Fatalf("step %d = %+v, want %+v", i+2, s, w)
		}
	}
	pages, met := 0, 0
	for _, s := range d.Steps {
		if s.Kind != "criteria" || !strings.HasPrefix(s.Outcome, "pages_ok") {
			continue
		}
		pages++
		if s.Outcome == "pages_ok met" {
			met++
		}
	}
	if pages != 2 || met != 1 {
		t.Fatalf("pages_ok made %d criteria steps, %d of them met, want 2 with 1 met: the row and its event make one step", pages, met)
	}
	if judged := g.proofStep(2); !strings.Contains(judged, "criterion reads_calm, artifact reads_calm.html\nmodel big, prompt 6b2355d78a19, cost 0.04 EUR\n"+
		"reason: the page names every panel's proof\n") {
		t.Fatalf("CardStep(2) =\n%s\nwant the judgement's criterion, artifact, model, prompt, cost and reason", judged)
	}
	atMainStep := g.proofStep(3)
	for _, w := range []string{"main at 29b0d33aa\n", "size_bound passed\n"} {
		if !strings.Contains(atMainStep, w) {
			t.Fatalf("CardStep(3) =\n%s\nwant it to hold\n%s", atMainStep, w)
		}
	}
	if notMet := g.proofStep(4); !strings.Contains(notMet, "reason: The help page has no links yet.") {
		t.Fatalf("CardStep(4) =\n%s\nwant the human's reason", notMet)
	}
}
