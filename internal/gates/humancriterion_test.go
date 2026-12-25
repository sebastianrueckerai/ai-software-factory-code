package gates_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// proofHuman is a human criterion whose evidence names what its artifact shows.
func proofHuman(id string) plans.PlanCriterion {
	return plans.PlanCriterion{ID: id, Kind: plans.CriterionHuman, Claim: "The page reads calm", Evidence: "the sizes page"}
}

// humanRig is judgeRigAt with the human criterion calm.
func humanRig(t *testing.T, autonomy string) *gateRig {
	t.Helper()
	return judgeRigAt(t, autonomy, proofHuman("calm"))
}

// judgeRigAt is proofJudgeRig with criterion c, its project at autonomy:
// full auto is autonomous with the merge rule auto.
func judgeRigAt(t *testing.T, autonomy string, c plans.PlanCriterion) *gateRig {
	t.Helper()
	g := proofJudgeRig(t, c)
	p := g.tree.Projects["repo"]
	p.Autonomy, p.MergeRule = autonomy, policy.MergeHuman
	if autonomy == policy.AutonomyFullAuto {
		p.Autonomy, p.MergeRule = policy.AutonomyAutonomous, policy.MergeAuto
	}
	g.tree.Projects["repo"] = p
	g.record()
	return g
}

// At full auto the gate judges a human criterion's artifact as a
// judgement one's: one call over the artifact alone, its prompt the claim
// with the evidence line, and the verdict row the gate's. A met one asks
// no human; an unmet one is the builder's finding.
func TestAtFullAutoTheGateJudgesAHumanCriterionsArtifact(t *testing.T) {
	for _, c := range []struct {
		verdict, reason string
		finding         bool
	}{
		{"met", "The page reads calm.", false},
		{"unmet", "The page shouts in red.", true},
	} {
		t.Run(c.verdict, func(t *testing.T) {
			g := humanRig(t, policy.AutonomyFullAuto)
			g.cluster.script(podRuns(proofLog(
				passCriterion(t, "size_bound", "Testsize_bound"),
				proofWrote(t, "calm", "calm.html", []byte(proofSizes)),
			)))
			g.gateway.answer(`{"verdict":"` + c.verdict + `","reason":"` + c.reason + `"}`)
			res, err := g.gate()
			if err != nil {
				t.Fatal(err)
			}
			calls := g.gateway.asked()
			if len(calls) != 1 || !strings.HasSuffix(calls[0].system, "\n\nThe criterion: The page reads calm. The plan says a human sees: the sizes page.") ||
				!strings.HasPrefix(calls[0].user, `{"artifact":"calm.html","test":"Testcalm",`) {
				t.Fatalf("calls = %+v, want one judgement call with the claim and the artifact", calls)
			}
			rows := proofVerdictsOf(t, g, "calm")
			if len(rows) != 1 || rows[0].Verdict != c.verdict || rows[0].Kind != plans.CriterionHuman || rows[0].Source != factoryd.CriteriaSourceJudgement ||
				!strings.HasPrefix(rows[0].Evidence, c.reason+" (model ") {
				t.Fatalf("calm rows = %+v, want one %s row of kind human by the judgement, its evidence the reason", rows, c.verdict)
			}
			want := "criterion calm: the judgement over calm.html at " + textutil.ShortSHA(g.head) + " is unmet: " + c.reason
			if got := slices.Contains(res.Findings, want); got != c.finding {
				t.Fatalf("findings = %q, want %q among them: %v", res.Findings, want, c.finding)
			}
			if res.Stand == nil || len(res.Stand.Human) != 0 || slices.Contains(res.Stand.Open, "calm") == (c.verdict == "met") {
				t.Fatalf("stand = %+v, want no criterion left to a human, calm open when unmet", res.Stand)
			}
		})
	}
}

// The judge reads only the artifact of a test that passed, with the test
// that wrote it, for a judgement criterion as for a human one at full
// auto, and the artifact stored on the card reads back with how it ended.
// A red test is a red test criterion's: its blind proof opens to the
// builder, its row is unmet, and no call judges what it wrote.
func TestOnlyAGreenTestsArtifactIsJudged(t *testing.T) {
	for _, c := range []plans.PlanCriterion{proofJudged("calm", "Does it read calm?"), proofHuman("calm")} {
		for outcome, testcase := range map[string]string{
			gateresults.ProofPassed: `<testcase name="Testcalm"></testcase>`,
			gateresults.ProofFailed: `<testcase name="Testcalm"><failure message="Failed">want calm</failure></testcase>`,
		} {
			t.Run(c.Kind+" "+outcome, func(t *testing.T) {
				g := judgeRigAt(t, policy.AutonomyFullAuto, c)
				g.cluster.script(podRuns(proofLog(
					passCriterion(t, "size_bound", "Testsize_bound"),
					harness.ProofRun{ID: "calm", Started: true, Report: proofGzip(t, proofJunit(testcase)), Artifacts: map[string][]byte{"calm.html": []byte(proofSizes)}},
				)))
				g.gateway.answer(`{"verdict":"met","reason":"The page reads calm."}`)
				res, err := g.gate()
				if err != nil {
					t.Fatal(err)
				}
				calls := g.gateway.asked()
				b, err := g.objects.Get(g.t.Context(), factoryd.ArtifactKey("t1", "calm"))
				if err != nil {
					t.Fatal(err)
				}
				if outcome == gateresults.ProofFailed {
					want := "criterion calm: its blind proof ran red at " + textutil.ShortSHA(g.head)
					if len(calls) != 0 || b != nil || !slices.ContainsFunc(res.Findings, func(f string) bool { return strings.HasPrefix(f, want) }) {
						t.Fatalf("%d calls, the stored artifact %q, findings %q; want no call, none stored and one finding from %q", len(calls), b, res.Findings, want)
					}
					rows := proofVerdictsOf(t, g, "calm")
					if len(rows) != 1 || rows[0].Verdict != "unmet" || !strings.HasPrefix(rows[0].Evidence, "no verdict: Testcalm in ./proofs/calm failed") {
						t.Fatalf("calm rows = %+v, want one unmet row of the red test", rows)
					}
					return
				}
				want := `{"artifact":"calm.html","test":"Testcalm","content":"\u003cmain\u003e\u003ch1\u003eSizes\u003c/h1\u003e\u003c/main\u003e"}`
				if len(calls) != 1 || calls[0].user != want {
					t.Fatalf("calls = %+v, want one judgement call over %s", calls, want)
				}
				var got factoryd.GateArtifact
				if err := json.Unmarshal(b, &got); err != nil {
					t.Fatal(err)
				}
				if stored := (factoryd.GateArtifact{Criterion: "calm", Name: "calm.html", Head: g.head, Test: "Testcalm", Suite: "./proofs/calm", Outcome: outcome, Content: proofSizes}); got != stored {
					t.Fatalf("stored artifact = %+v, want %+v", got, stored)
				}
			})
		}
	}
}

// At full auto a human criterion's proof that wrote no artifact gets no
// verdict: an unmet row that says so, the opened proof the builder's
// finding, and no model call.
func TestAtFullAutoAHumanCriterionWithoutItsArtifactHasNoVerdict(t *testing.T) {
	g := humanRig(t, policy.AutonomyFullAuto)
	g.cluster.script(podRuns(proofLog(
		passCriterion(t, "size_bound", "Testsize_bound"),
		harness.ProofRun{ID: "calm", Started: true, Report: proofGzip(t, proofJunit(`<testcase name="Testcalm"></testcase>`))},
	)))
	res, err := g.gate()
	if err != nil {
		t.Fatal(err)
	}
	if calls := g.gateway.asked(); len(calls) != 0 {
		t.Fatalf("%d model calls, want none", len(calls))
	}
	want := "its blind proof wrote no artifact $CHECK_ARTIFACTS/calm.html at " + textutil.ShortSHA(g.head)
	if !slices.ContainsFunc(res.Findings, func(f string) bool { return strings.Contains(f, want) }) {
		t.Fatalf("findings = %q, want one with %q", res.Findings, want)
	}
	rows := proofVerdictsOf(t, g, "calm")
	if len(rows) != 1 || rows[0].Verdict != "unmet" || rows[0].Kind != plans.CriterionHuman || !strings.HasPrefix(rows[0].Evidence, "no verdict: ") {
		t.Fatalf("calm rows = %+v, want one unmet row of no verdict", rows)
	}
	if res.Stand == nil || len(res.Stand.Human) != 0 {
		t.Fatalf("stand = %+v, want no criterion left to a human", res.Stand)
	}
}

// Below full auto the gate stores a human criterion's artifact for the
// human and judges nothing: no call, no row, the criterion the human's.
func TestBelowFullAutoAHumanCriterionWaitsForTheHuman(t *testing.T) {
	g := humanRig(t, policy.AutonomyAutonomous)
	g.cluster.script(podRuns(proofLog(
		passCriterion(t, "size_bound", "Testsize_bound"),
		proofWrote(t, "calm", "calm.html", []byte(proofSizes)),
	)))
	res, err := g.gate()
	if err != nil {
		t.Fatal(err)
	}
	if calls := g.gateway.asked(); len(calls) != 0 {
		t.Fatalf("%d model calls, want none", len(calls))
	}
	if rows := proofVerdictsOf(t, g, "calm"); len(rows) != 0 {
		t.Fatalf("calm rows = %+v, want none", rows)
	}
	if res.Stand == nil || !slices.Equal(res.Stand.Human, []string{"calm"}) {
		t.Fatalf("stand = %+v, want calm the human's", res.Stand)
	}
}
