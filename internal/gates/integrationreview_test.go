package gates_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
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
			{Key: "A", Role: kernel.RoleFeature, Title: "Card A title", Brief: "build a", Acceptance: []factoryd.PlanItem{{Criterion: "c1", Text: "go test ./a"}}},
			{Key: "B", Role: kernel.RoleFeature, Title: "Card B title", Brief: "build b", Acceptance: []factoryd.PlanItem{{Criterion: "c2", Text: "go test ./b"}}},
			{Key: "I", Role: kernel.RoleIntegration, Title: "Card I title", Brief: "wire a and b",
				Acceptance: []factoryd.PlanItem{{Criterion: "c1", Text: "go test ./a"}, {Text: "an extra check"}, {Criterion: "c2", Text: "go test ./b"}}},
		},
	}
}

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
		g3Task(r, kernel.Task{ID: "t-" + k, Status: "done", Source: kernel.SourcePlan, Parent: g3Plan, PlanKey: k, PRNumber: pr,
			Objective: "Card " + k + " title\n\nthe card's body"})
	}
	if len(files) > 0 {
		r.head = r.fj.Commit(repoFull, "card", "more", files)
	}
	r.card(func(c *kernel.Task) {
		c.Source, c.Parent, c.PlanKey, c.Status = kernel.SourcePlan, g3Plan, "I", "in-review"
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
	facts, err := r.pg.TaskEventsOfKind(t.Context(), r.task, kernel.EventModelReview, 10)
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
