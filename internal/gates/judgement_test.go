package gates_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// proofSizes is the artifact a judged criterion's proof writes.
const proofSizes = "<main><h1>Sizes</h1></main>"

// proofJudged is a judgement criterion whose prompt pins the question.
func proofJudged(id, prompt string) factoryd.PlanCriterion {
	return factoryd.PlanCriterion{ID: id, Kind: factoryd.CriterionJudgement, Claim: "The page reads calm of " + id,
		Inputs: "the sizes page", Prompt: prompt}
}

// proofJudgeRig files the plan with a test criterion size_bound and the given
// judgement criteria, their proof rows stored, and makes t1 the
// integration card in review.
func proofJudgeRig(t *testing.T, judged ...factoryd.PlanCriterion) *gateRig {
	t.Helper()
	crit := []factoryd.PlanCriterion{testCriterion("size_bound")}
	crit = append(crit, judged...)
	rows := []factoryd.PlanProof{storedCriterion(1, "size_bound")}
	for i, c := range judged {
		row := storedCriterion(2+i, c.ID)
		row.Artifact = c.ID + ".html"
		rows = append(rows, row)
	}
	return newGateRig(t, gateRigCriteria(crit...), rows...)
}

// proofWrote is criterion id's green proof run that wrote its artifact.
func proofWrote(t *testing.T, id, file string, content []byte) harness.ProofRun {
	t.Helper()
	return harness.ProofRun{ID: id, Started: true, Report: proofGzip(t, proofJunit(fmt.Sprintf(`<testcase name="Test%s"></testcase>`, strings.Title(id)))),
		Artifacts: map[string][]byte{file: content}}
}

// g6artifact is the stored artifact object of criterion id.
func g6artifact(t *testing.T, g *gateRig, id string) factoryd.GateArtifact {
	t.Helper()
	b, err := g.objects.Get(g.t.Context(), factoryd.ArtifactKey("t1", id))
	if err != nil || len(b) == 0 {
		g.t.Fatalf("artifact %s is not stored: %v", id, err)
	}
	var a factoryd.GateArtifact
	if err := json.Unmarshal(b, &a); err != nil {
		g.t.Fatal(err)
	}
	return a
}

// proofVerdictsOf are the verdict rows of criterion id.
func proofVerdictsOf(t *testing.T, g *gateRig, id string) []factoryd.CriterionVerdict {
	t.Helper()
	var out []factoryd.CriterionVerdict
	for _, v := range g.verdicts("t1") {
		if v.Criterion == id {
			out = append(out, v)
		}
	}
	return out
}

// g6hash is the prompt hash a judgement line names.
func g6hash(prompt string) string {
	sum := sha256.Sum256([]byte(prompt))
	return hex.EncodeToString(sum[:])[:12]
}

// g6metLines are the judgement lines of the card's timeline.
func g6judgementLines(t *testing.T, g *gateRig) []map[string]any {
	t.Helper()
	var out []map[string]any
	b, err := g.objects.Get(g.t.Context(), "sessions/t1/timeline.jsonl")
	if err != nil {
		g.t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err == nil && m["step"] == "judgement" {
			out = append(out, m)
		}
	}
	return out
}

func TestG6TheCriteriaGateJudgesAProofsArtifact(t *testing.T) {
	prompt := "Does the page read calm? Answer met or unmet."
	g := proofJudgeRig(t, proofJudged("calm", prompt))
	// a human criterion's proof writes its artifact for the console: it
	// holds no row and makes no call
	row := storedCriterion(9, "page")
	row.Artifact = "page.txt"
	if _, err := g.pg.PutPlanProofs(t.Context(), gateRigPlan, 2, []factoryd.PlanProof{row}); err != nil {
		t.Fatal(err)
	}
	p, _, err := g.pg.PlanRevision(t.Context(), gateRigPlan, 0)
	if err != nil {
		t.Fatal(err)
	}
	var plan factoryd.Plan
	if err := json.Unmarshal(p.Plan, &plan); err != nil {
		t.Fatal(err)
	}
	plan.Cards = gateRigCards()
	plan.Criteria = append(plan.Criteria, factoryd.PlanCriterion{ID: "page", Kind: factoryd.CriterionHuman, Claim: "the pages read well"})
	b, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.pg.AddPlanRevision(t.Context(), gateRigPlan, b, "sha2"); err != nil {
		t.Fatal(err)
	}
	g.cluster.script(proofsRuns(proofLog(
		passCriterion(t, "size_bound", "Testsize_bound"),
		proofWrote(t, "calm", "calm.html", []byte(proofSizes)),
		harness.ProofRun{ID: "page", Started: true, Report: proofGzip(t, proofJunit(`<testcase name="TestPage"></testcase>`)),
			Artifacts: map[string][]byte{"page.txt": []byte("pages")}},
	)))
	g.gateway.answer(`{"verdict":"met","reason":"the page names every size"}`)
	res, err := g.gate()
	if err != nil {
		t.Fatal(err)
	}
	rows := proofVerdictsOf(t, g, "calm")
	if len(rows) != 1 || rows[0].Verdict != "met" || rows[0].Kind != factoryd.CriterionJudgement || rows[0].Source != factoryd.CriteriaSourceJudgement {
		t.Fatalf("calm rows = %+v, want the judgement's met", rows)
	}
	if got := g6artifact(t, g, "calm"); got != (factoryd.GateArtifact{Criterion: "calm", Name: "calm.html", Head: g.head, Content: proofSizes}) {
		t.Fatalf("artifact = %+v", got)
	}
	if got := g6artifact(t, g, "page"); got.Name != "page.txt" || got.Criterion != "page" {
		t.Fatalf("the human criterion's artifact = %+v", got)
	}
	if rows := proofVerdictsOf(t, g, "page"); len(rows) != 0 {
		t.Fatalf("page rows = %+v, want none for a human criterion", rows)
	}
	calls := g.gateway.asked()
	if len(calls) != 1 || calls[0].model != "big" || calls[0].purpose != "review" || calls[0].task != "t1" {
		t.Fatalf("calls = %+v, want the one judgement call on big", calls)
	}
	var in map[string]string
	if err := json.Unmarshal([]byte(calls[0].user), &in); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"artifact": "calm.html", "content": proofSizes}; !equalStringsMap(in, want) {
		t.Fatalf("input = %v, want %v", in, want)
	}
	if !strings.HasPrefix(calls[0].system, "You judge one criterion of a plan.") || !strings.HasSuffix(calls[0].system, "\n\n"+prompt) {
		t.Fatalf("system prompt = %q, want the paragraph alone and the pinned prompt", calls[0].system)
	}
	lines := g6judgementLines(t, g)
	if len(lines) != 1 || lines[0]["criterion"] != "calm" || lines[0]["verdict"] != "met" || lines[0]["model"] != "big" || lines[0]["prompt_hash"] != g6hash(prompt) {
		t.Fatalf("judgement lines = %v", lines)
	}
	if row := rows[0]; row.Evidence != "the page names every size (model big, prompt "+g6hash(prompt)+")" {
		t.Fatalf("row evidence = %q", row.Evidence)
	}
	for _, f := range res.Findings {
		if strings.Contains(f, "judgement over") {
			t.Fatalf("a met judgement is a finding: %q", f)
		}
	}
}

func equalStringsMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestG6AJudgementWithoutAVerdictLeavesNoRow(t *testing.T) {
	g := proofJudgeRig(t, proofJudged("calm", "Does it read calm?"))
	g.cluster.script(proofsRuns(proofLog(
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

// g6serveOnCluster puts a gateway of the test's own behind the cluster rig's
// runner, rebuilding it over the cluster's kube and a fresh worker.
func g6serveOnCluster(t *testing.T, g *gateRig, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	g.gateway.URL = srv.URL
	runner, err := factoryd.NewRunner(g.cfg, g.pg, g.cluster.kube, g.f, &factoryd.Completion{Store: g.pg, Forgejo: g.f, LiteLLM: g.gateway.litellm()}, g.objects, g.gateway.supervisor())
	if err != nil {
		t.Fatal(err)
	}
	g.rig.runner = runner
	g.worker = newProofsWorker(t, runner)
}

// g6toolAnswer is the chat completion body of an answer-tool call.
func g6toolAnswer(args string) string {
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{
		"content": "", "tool_calls": []any{map[string]any{"type": "function", "function": map[string]any{"name": "answer", "arguments": args}}}}}}})
	return string(b)
}
