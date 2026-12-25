package gates_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// proofSizes is the artifact a judged criterion's proof writes.
const proofSizes = "<main><h1>Sizes</h1></main>"

// proofJudged is a judgement criterion whose prompt pins the question.
func proofJudged(id, prompt string) plans.PlanCriterion {
	return plans.PlanCriterion{ID: id, Kind: plans.CriterionJudgement, Claim: "The page reads calm of " + id,
		Inputs: "the sizes page", Prompt: prompt}
}

// proofJudgeRig files the plan with a test criterion size_bound and the given
// judgement criteria, their proof rows stored, and makes t1 the
// integration card in review.
func proofJudgeRig(t *testing.T, judged ...plans.PlanCriterion) *gateRig {
	t.Helper()
	crit := []plans.PlanCriterion{testCriterion("size_bound")}
	crit = append(crit, judged...)
	rows := []gateresults.PlanProof{storedCriterion(1, "size_bound")}
	for i, c := range judged {
		row := storedCriterion(2+i, c.ID)
		row.Artifact, row.Claim, row.Inputs, row.Expected = c.ID+".html", c.Claim, c.Inputs, c.Expected
		rows = append(rows, row)
	}
	return newGateRig(t, gateRigCriteria(crit...), rows...)
}

// proofWrote is criterion id's green proof run that wrote its artifact.
func proofWrote(t *testing.T, id, file string, content []byte) harness.ProofRun {
	t.Helper()
	return harness.ProofRun{ID: id, Started: true, Report: proofGzip(t, proofJunit(fmt.Sprintf(`<testcase name="Test%s"></testcase>`, strings.ToUpper(id[:1])+id[1:]))),
		Artifacts: map[string][]byte{file: content}}
}

// proofVerdictsOf are the verdict rows of criterion id.
func proofVerdictsOf(t *testing.T, g *gateRig, id string) []gateresults.CriterionVerdict {
	t.Helper()
	var out []gateresults.CriterionVerdict
	for _, v := range g.verdicts("t1") {
		if v.Criterion == id {
			out = append(out, v)
		}
	}
	return out
}

// A judged criterion's proof that runs green and writes no artifact opens
// to the builder with the path the gate reads, $CHECK_ARTIFACTS/<name>:
// the builder's brief names that directory nowhere else.
func TestG6AProofWithoutItsArtifactNamesThePathTheGateReads(t *testing.T) {
	g := proofJudgeRig(t, proofJudged("calm", "Does it read calm?"))
	g.cluster.script(podRuns(proofLog(
		passCriterion(t, "size_bound", "Testsize_bound"),
		harness.ProofRun{ID: "calm", Started: true, Report: proofGzip(t, proofJunit(`<testcase name="TestCalm"></testcase>`))},
	)))
	res, err := g.gate()
	if err != nil {
		t.Fatal(err)
	}
	want := "its blind proof wrote no artifact $CHECK_ARTIFACTS/calm.html at " + textutil.ShortSHA(g.head)
	if !slices.ContainsFunc(res.Findings, func(f string) bool { return strings.Contains(f, want) }) {
		t.Fatalf("findings = %q, want one with %q", res.Findings, want)
	}
}

func TestG6AJudgementWithoutAVerdictLeavesNoRow(t *testing.T) {
	g := proofJudgeRig(t, proofJudged("calm", "Does it read calm?"))
	g.cluster.script(podRuns(proofLog(
		passCriterion(t, "size_bound", "Testsize_bound"),
		proofWrote(t, "calm", "calm.html", []byte(proofSizes)),
	)))
	g.gateway.reply(reply{content: "it reads calm"}, reply{content: "it reads calm"}, reply{content: "it reads calm"})
	res, err := g.gate()
	if err != nil {
		t.Fatal(err)
	}
	if rows := proofVerdictsOf(t, g, "calm"); len(rows) != 0 {
		t.Fatalf("calm rows = %+v, want none", rows)
	}
	var card string
	for _, l := range res.Card {
		if strings.HasPrefix(l, "criterion calm: the judgement over calm.html at "+textutil.ShortSHA(g.head)+" gave no verdict: ") {
			card = l
		}
	}
	if card == "" || !strings.Contains(card, "answered in text, not through the answer tool") {
		t.Fatalf("card = %q, want the failed call's line", res.Card)
	}
	if res.Stand == nil || !slices.Contains(res.Stand.Open, "calm") {
		t.Fatalf("stand = %+v, want calm open", res.Stand)
	}
	if findings := slices.ContainsFunc(res.Findings, func(f string) bool { return strings.Contains(f, "judgement over") }); findings {
		t.Fatal("the failed call is the builder's finding")
	}
}
