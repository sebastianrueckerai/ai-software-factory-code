package gates_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g3FeaturePlan is a plan with the judgement criteria c1 and c2 and three cards: A cites c1,
// B cites c2, and I, the integration card, cites both.
func g3FeaturePlan() factoryd.Plan {
	return factoryd.Plan{
		Summary: "the feature",
		Criteria: []factoryd.PlanCriterion{
			{ID: "c1", Kind: factoryd.CriterionJudgement, Claim: "a answers"},
			{ID: "c2", Kind: factoryd.CriterionJudgement, Claim: "b answers"},
		},
		Cards: []factoryd.PlanCard{
			{Key: "A", Role: factoryd.RoleFeature, Title: "Card A title", Brief: "build a", Acceptance: []factoryd.PlanItem{{Criterion: "c1", Text: "go test ./a"}}},
			{Key: "B", Role: factoryd.RoleFeature, Title: "Card B title", Brief: "build b", Acceptance: []factoryd.PlanItem{{Criterion: "c2", Text: "go test ./b"}}},
			{Key: "I", Role: factoryd.RoleIntegration, Title: "Card I title", Brief: "wire a and b",
				Acceptance: []factoryd.PlanItem{{Criterion: "c1", Text: "go test ./a"}, {Text: "an extra check"}, {Criterion: "c2", Text: "go test ./b"}}},
		},
	}
}

const g3Approve = `{"verdict":"approve","summary":"the wiring is sound","strict_improvement":true,"findings":[]}`

// g3FeatureRig is the rig whose card t1 is the integration card I of plan t-plan, in review on
// the rig's pull request; the plan's cards A and B are done on pull requests that change a.go
// and b.go. files are further files the card's pull request adds.
func g3FeatureRig(t *testing.T, files map[string]string) *rig {
	t.Helper()
	r := newRig(t, nil)
	g3Seed(r, g3FeaturePlan(), "in-progress")
	for _, k := range []string{"A", "B"} {
		lower := strings.ToLower(k)
		r.fj.Commit(repoFull, "card-"+lower, "card "+k, map[string]string{lower + ".go": "package x\n// MARK-" + k + "\n"})
		pr := r.fj.AddPull(repoFull, repoFull, "card-"+lower, "main", r.fj.BotUser, "card "+k).Number
		g3Task(r, kernel.Task{ID: "t-" + k, Status: "done", Source: factoryd.SourcePlan, Parent: g3Plan, PlanKey: k, PRNumber: pr,
			Objective: "Card " + k + " title\n\nthe card's body"})
	}
	if len(files) > 0 {
		r.head = r.fj.Commit(repoFull, "card", "more", files)
	}
	r.card(func(c *kernel.Task) {
		c.Source, c.Parent, c.PlanKey, c.Status = factoryd.SourcePlan, g3Plan, "I", "in-review"
	})
	return r
}

func g3Review(t *testing.T, r *rig) (factoryd.Review, error) {
	t.Helper()
	return run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), r.head, factoryd.GateResults{}, []factoryd.Review(nil), 1)
}

// g3Refusing puts a proxy of the gateway fake between the rig and the model that sets the
// gateway's decision header on every refused call, as the gateway does, and rebuilds the runner.
func g3Refusing(r *rig, decision string) {
	r.t.Helper()
	target, err := url.Parse(r.gateway.URL)
	if err != nil {
		r.t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(res *http.Response) error {
		if res.StatusCode >= 400 && res.StatusCode < 500 {
			res.Header.Set(gateway.HeaderDecision, decision)
		}
		return nil
	}
	srv := httptest.NewServer(proxy)
	r.t.Cleanup(srv.Close)
	r.gateway.URL = srv.URL
	r.build()
}

func g3Chat(t *testing.T, r *rig) []string {
	t.Helper()
	var users []string
	for _, c := range r.gateway.asked() {
		users = append(users, c.user)
	}
	return users
}

func TestTheReviewOfAnIntegrationCardReadsItsOwnDiffInOneCallAndJudgesNoCriterion(t *testing.T) {
	r := g3FeatureRig(t, nil)
	r.gateway.answer(g3Approve)
	rv, err := g3Review(t, r)
	if err != nil {
		t.Fatal(err)
	}
	if rv.Verdict != "approve" || len(rv.Findings) != 0 {
		t.Fatalf("review = %+v, want approve with no finding", rv)
	}
	users := g3Chat(t, r)
	if len(users) != 1 {
		t.Fatalf("%d calls, want the own review alone", len(users))
	}
	for _, banned := range []string{"MARK-A", "MARK-B", "+++ b/a.go", `"criteria"`} {
		if strings.Contains(users[0], banned) {
			t.Errorf("the own review reads %q beyond its own diff: %s", banned, users[0])
		}
	}
	if !strings.Contains(users[0], "+++ b/x.go") {
		t.Errorf("the own review lacks its diff: %s", users[0])
	}
	if rows := g3Rows(r, r.task); len(rows) != 0 {
		t.Errorf("rows = %+v, want none: the gate and the approver settle the criteria", rows)
	}
	if c := r.comments(); len(c) != 1 || !strings.HasSuffix(c[0], "Read in 1 part, 2 files, 1 KiB.") {
		t.Errorf("comments = %q, want one ending Read in 1 part, 2 files, 1 KiB.", c)
	}
}

func TestAReviewTheMonthCapRefusesLeavesItsTraceOnThePullRequestTheTimelineAndTheFactsAndWritesNoRow(t *testing.T) {
	r := g3FeatureRig(t, nil)
	g3Refusing(r, policy.RefusedMonthCap)
	refusal := reply{status: http.StatusTooManyRequests, body: `{"error":{"message":"month cap"}}`}
	r.gateway.reply(refusal, refusal, refusal, refusal)
	rv, err := g3Review(t, r)
	if err != nil {
		t.Fatal(err)
	}
	const opening = "model review refused by the gateway (refused_month_cap)"
	if rv.Verdict != "" || !strings.HasPrefix(rv.Note, opening) {
		t.Fatalf("review = %+v, want a note opening %q", rv, opening)
	}
	if c := r.comments(); len(c) != 1 || !strings.Contains(c[0], rv.Note) {
		t.Errorf("comments = %q, want one naming the note", c)
	}
	if step := r.timelineStep("model_review"); step["note"] != rv.Note {
		t.Errorf("model_review step = %v, want the note", step)
	}
	facts, err := r.pg.TaskEventsOfKind(t.Context(), r.task, factoryd.EventModelReview, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 || facts[0].Detail["reviewed"] != false || !strings.HasPrefix(fmt.Sprint(facts[0].Detail["reason"]), opening) {
		t.Errorf("fact rows = %+v, want one attempt unreviewed with the note", facts)
	}
	if rows := g3Rows(r, r.task); len(rows) != 0 {
		t.Errorf("rows = %+v, want none", rows)
	}
}

// g3Dues are the delta dues the review filed for the plan, each with its finder.
func g3Dues(r *rig) (dues []string, finders []string) {
	r.t.Helper()
	cs, err := r.pg.PlanCatches(r.t.Context(), g3Plan)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, c := range cs {
		if c.Kind == factoryd.CatchDelta {
			dues, finders = append(dues, c.Detail), append(finders, c.Finder)
		}
	}
	return dues, finders
}

func TestTheReviewOfTheIntegrationCardHandsAnUnmetUncitedCriterionToThePlannerAsADueAndStoresNoRowOfItsOwn(t *testing.T) {
	for name, tc := range map[string]struct {
		more []factoryd.CriterionVerdict
		dues []string
	}{
		"unmet":  {nil, []string{"c3 at I round 1"}},
		"met":    {[]factoryd.CriterionVerdict{g3Verdict("c3", factoryd.CriteriaSourceGate, "met", factoryd.CriterionJudgement)}, nil},
		"waived": {[]factoryd.CriterionVerdict{g3Verdict("c3", factoryd.CriteriaSourceApprover, "waived", factoryd.CriterionJudgement)}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := g3FeatureRig(t, nil)
			p := g3FeaturePlan()
			p.Criteria = append(p.Criteria, factoryd.PlanCriterion{ID: "c3", Kind: factoryd.CriterionJudgement, Claim: "the list reads calm", Inputs: "the list page", Prompt: "Calm?"})
			b, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.pg.AddPlanRevision(t.Context(), g3Plan, b, "sha-2"); err != nil {
				t.Fatal(err)
			}
			g3Put(r, r.task, factoryd.CriteriaSourceGate, factoryd.FactoryDecider, g3Verdict("c1", factoryd.CriteriaSourceGate, "unmet", factoryd.CriterionJudgement))
			g3Put(r, r.task, factoryd.CriteriaSourceJudgement, factoryd.FactoryDecider, g3Verdict("c3", factoryd.CriteriaSourceJudgement, "unmet", factoryd.CriterionJudgement))
			for _, v := range tc.more {
				g3Put(r, r.task, v.Source, factoryd.FactoryDecider, v)
			}
			r.gateway.answer(g3Approve)
			if _, err := g3Review(t, r); err != nil {
				t.Fatal(err)
			}
			dues, finders := g3Dues(r)
			if !slices.Equal(dues, tc.dues) {
				t.Errorf("dues = %q, want %q: c1 is unmet but cited by A and I", dues, tc.dues)
			}
			for _, f := range finders {
				if f != factoryd.FinderReview {
					t.Errorf("a due found by %q, want the review", f)
				}
			}
			for _, row := range g3Rows(r, r.task) {
				if row.Source == factoryd.CriteriaSourceReview {
					t.Errorf("the review wrote the row %+v", row)
				}
			}
			step := r.timelineStep("criteria_verdicts")
			if got, _ := step["dues"].([]any); len(got) != len(tc.dues) {
				t.Errorf("criteria_verdicts step = %v, want %d dues", step, len(tc.dues))
			}
		})
	}
}
