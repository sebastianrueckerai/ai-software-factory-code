package gates_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g1CriteriaPlan is the plan the merge gates read: a test, a human and an invariant criterion,
// a foundation and an integration card.
func g1CriteriaPlan() factoryd.Plan {
	return factoryd.Plan{
		Summary: "the plan",
		Criteria: []factoryd.PlanCriterion{
			{ID: "c1", Kind: factoryd.CriterionTest, Claim: "a link is stored", Inputs: "POST /api/links with a url", Expected: "201"},
			{ID: "c2", Kind: factoryd.CriterionHuman, Claim: "the feature reads well"},
			{ID: "c3", Kind: factoryd.CriterionInvariant, Suite: "./..."},
		},
		Cards: []factoryd.PlanCard{
			{Key: "foundation", Role: "feature", Title: "Foundation", Directories: []string{"a"}},
			{Key: "integration", Role: factoryd.RoleIntegration, Title: "Integration", Directories: []string{"a"}},
		},
	}
}

// g1Plan stores plan t-plan with plan and makes the card a plan card of key key.
func g1Plan(r *rig, p factoryd.Plan, key, source string) {
	r.t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.pg.CreateTask(r.t.Context(), kernel.Task{ID: "t-plan", Kind: "agent", Track: policy.TrackPlan, Status: "planned", Repository: repoFull, IssueNumber: 7, Source: factoryd.SourceChat, BudgetEUR: 5}); err != nil {
		r.t.Fatal(err)
	}
	rev, err := r.pg.AddPlanRevision(r.t.Context(), "t-plan", b, "sha1")
	if err != nil {
		r.t.Fatal(err)
	}
	r.card(func(k *kernel.Task) {
		k.Source, k.Parent, k.PlanKey, k.PlanRevision = source, "t-plan", key, rev
	})
}

// g1Verdicts stores rows the review recorded.
func g1Verdicts(r *rig, source, by string, rows ...factoryd.CriterionVerdict) {
	r.t.Helper()
	if err := r.pg.PutCriteriaVerdicts(r.t.Context(), r.task, source, by, rows); err != nil {
		r.t.Fatal(err)
	}
}

// g1Press opens the card's merge request and presses it as sebastian.
func g1Press(r *rig, spec factoryd.MergeSpec) {
	r.t.Helper()
	b, err := json.Marshal(spec)
	if err != nil {
		r.t.Fatal(err)
	}
	id, err := r.pg.OpenApproval(r.t.Context(), factoryd.ApprovalRequest{Kind: factoryd.ApprovalMerge, TaskID: r.task, Project: repoFull, PRNumber: r.pr,
		Spec: b, Reason: fmt.Sprintf("pull request #%d at %s at the card", r.pr, r.head) + " at " + r.head + " is on the card (risk class normal): a human decides the merge"})
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.pg.DecideApproval(r.t.Context(), id, factoryd.ApprovalMerge, "approved", "sebastian", factoryd.ConsoleApproved); err != nil {
		r.t.Fatal(err)
	}
}

// g1Green marks the card's head green.
func g1Green(r *rig) {
	r.t.Helper()
	r.fj.AddStatus(repoFull, r.head, "ci / check", "success")
}

func TestAMergeRequestAsksOnceHoweverOftenItIsRequested(t *testing.T) {
	r := newRig(t, g1Classes(0))
	in := factoryd.ApprovalInput{PR: factoryd.PullRequest{Number: r.pr, URL: r.pull().URL}, Commit: r.head,
		Gates:  factoryd.GateResults{Policy: factoryd.PolicyGate{Class: "high", PolicyVersion: r.v.ID}},
		Review: factoryd.Review{Note: "model review skipped"}}
	for range 2 {
		if _, err := r.activity(t.Context(), factoryd.ActivityRequestApproval, r.task, in); err != nil {
			t.Fatal(err)
		}
	}
	pending, _ := r.pg.ApprovalRequests(t.Context(), "pending")
	if len(pending) != 1 {
		t.Fatalf("pending = %d, want one, the retried one superseded", len(pending))
	}
	denied, _ := r.pg.ApprovalRequests(t.Context(), "denied")
	if len(denied) != 1 || denied[0].Status != "denied" || denied[0].DecidedBy != "factoryd" {
		t.Fatalf("superseded = %+v, want it denied by factoryd", denied)
	}
	a := pending[0]
	var spec factoryd.MergeSpec
	if err := json.Unmarshal(a.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	if a.Kind != "merge" || a.PRNumber != r.pr || a.Project != repoFull || !strings.Contains(a.Reason, "risk class high") ||
		spec.HeadSHA != r.head || spec.RiskClass != "high" || spec.Migration || spec.VerdictSummary != "model review skipped" ||
		spec.PRURL != in.PR.URL || spec.PolicyVersion != r.v.ID {
		t.Fatalf("approval = %+v, spec %+v", a, spec)
	}
	events, err := r.pg.TaskEventsOfKind(t.Context(), r.task, factoryd.EventApprovalRequested, 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("approval_requested events = %d, %v", len(events), err)
	}
	if !strings.Contains(r.timeline(), `"step":"approval_requested"`) {
		t.Fatal("no approval_requested step")
	}
}

func TestTheHeldMergeCommentsOnceAndAsksForThePressAgain(t *testing.T) {
	r := newRig(t, g1Classes(0))
	p := g1CriteriaPlan()
	p.Criteria[2].Kind = factoryd.CriterionHuman
	g1Plan(r, p, "integration", factoryd.SourcePlan)
	g1Verdicts(r, factoryd.CriteriaSourceReview, factoryd.FactoryDecider, factoryd.CriterionVerdict{Criterion: "c2", Evidence: "read it", Kind: factoryd.CriterionHuman})
	g1Press(r, factoryd.MergeSpec{RiskClass: "normal", HeadSHA: r.head})
	const refusal = "the merge is held: 2 criteria were never judged: c3 is yours to settle on this card. The criteria gate has not settled c1. Approving again runs it again."
	if _, err := r.activity(t.Context(), factoryd.ActivityHoldMerge, r.task, r.pr, r.head, "sebastian"); err != nil {
		t.Fatal(err)
	}
	c := r.comments()
	pending, _ := r.pg.ApprovalRequests(t.Context(), "pending")
	if len(c) != 1 || c[0] != "The merge is held: 2 criteria were never judged: c3 is yours to settle on this card. The criteria gate has not settled c1. Approving again runs it again." ||
		len(pending) != 1 || pending[0].DecisionNote != "waiting: "+refusal {
		t.Fatalf("comments %q, pending %+v: want the hold's comment and its note on the pressed ask", c, pending)
	}
	g1Verdicts(r, factoryd.CriteriaSourceReview, factoryd.FactoryDecider,
		factoryd.CriterionVerdict{Criterion: "c1", Verdict: "met", Kind: factoryd.CriterionTest},
		factoryd.CriterionVerdict{Criterion: "c3", Verdict: "met", Kind: factoryd.CriterionHuman})
	if _, err := r.activity(t.Context(), factoryd.ActivityHoldMerge, r.task, r.pr, r.head, "sebastian"); err != nil {
		t.Fatal(err)
	}
	pending, _ = r.pg.ApprovalRequests(t.Context(), "pending")
	if len(r.comments()) != 1 || len(pending) != 1 || pending[0].DecisionNote != "waiting: every criterion has a verdict row now: approve again to merge" {
		t.Fatalf("comments %q, pending %+v: want the ask asking for the press again", r.comments(), pending)
	}
}

func TestUnjudgedSplitsTheGatesCriteriaFromTheHumans(t *testing.T) {
	r := newRig(t, g1Classes(0))
	p := g1CriteriaPlan()
	p.Criteria = []factoryd.PlanCriterion{
		{ID: "size_bound", Kind: factoryd.CriterionTest, Claim: "a size over the bound is refused", Inputs: "3.75", Expected: "400"},
		{ID: "reads_calm", Kind: factoryd.CriterionJudgement, Claim: "the page reads calm", Inputs: "the page's text"},
		{ID: "pages_ok", Kind: factoryd.CriterionHuman, Claim: "the pages look right", Evidence: "a screenshot"},
		{ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."},
	}
	g1Plan(r, p, "integration", factoryd.SourcePlan)
	g1Verdicts(r, factoryd.CriteriaSourceGate, factoryd.FactoryDecider, factoryd.CriterionVerdict{Criterion: "all_green", Verdict: "met", Kind: factoryd.CriterionInvariant})
	got, err := run[factoryd.Unjudged](t, r, factoryd.ActivityUnjudged, r.task)
	if err != nil {
		t.Fatal(err)
	}
	want := factoryd.Unjudged{Gate: []string{"size_bound", "reads_calm"}, Human: []string{"pages_ok"}}
	if !slices.Equal(got.Gate, want.Gate) || !slices.Equal(got.Human, want.Human) {
		t.Fatalf("unjudged = %+v, want %+v", got, want)
	}
	// a feature card has none
	r.card(func(k *kernel.Task) {
		k.Source, k.Parent, k.PlanKey, k.PlanRevision = factoryd.SourcePlan, "t-plan", "foundation", 1
	})
	if got, err := run[factoryd.Unjudged](t, r, factoryd.ActivityUnjudged, r.task); err != nil {
		t.Fatal(err)
	} else if got.Gate != nil || got.Human != nil {
		t.Fatalf("a feature card's unjudged = %+v, want none", got)
	}
}

func TestTheMergeGuardHoldsWhileACriterionHasNoRowAndMergesOnceJudged(t *testing.T) {
	for name, rows := range map[string][]factoryd.CriterionVerdict{
		"held":                   nil,
		"every criterion judged": {{Criterion: "c2", Verdict: "met", Kind: factoryd.CriterionHuman}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, g1Classes(0))
			p := g1CriteriaPlan()
			p.Criteria = p.Criteria[1:2]
			g1Plan(r, p, "integration", factoryd.SourcePlan)
			if rows != nil {
				g1Verdicts(r, factoryd.CriteriaSourceReview, factoryd.FactoryDecider, rows...)
			}
			g1Green(r)
			g1Press(r, factoryd.MergeSpec{RiskClass: "normal", HeadSHA: r.head, Review: factoryd.Review{Verdict: "approve", Summary: "fine"}})
			res, err := run[factoryd.MergeResult](t, r, factoryd.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil))
			if err != nil {
				t.Fatal(err)
			}
			if name == "held" {
				if res.Merged || !strings.HasPrefix(res.Refusal, "the merge is held: 1 criterion was never judged: c2 is yours to settle on this card.") {
					t.Fatalf("result = %+v, want the hold", res)
				}
				return
			}
			if !res.Merged {
				t.Fatalf("result = %+v, want merged", res)
			}
			pull := r.fj.Issue(repoFull, r.pr).Pull
			if !pull.Merged || pull.MergedBy != factoryd.MergeUser {
				t.Fatalf("pull merged=%t by %q", pull.Merged, pull.MergedBy)
			}
		})
	}
}

func TestTheMergeNamesTheApproverAndItsTrailers(t *testing.T) {
	r := newRig(t, g1Classes(0))
	r.card(func(k *kernel.Task) { k.Author = "alice" })
	g1Green(r)
	g1Press(r, factoryd.MergeSpec{RiskClass: "normal", HeadSHA: r.head})
	g1InGate(r, factoryd.GateMerge)
	from := time.Now()
	res, err := run[factoryd.MergeResult](t, r, factoryd.ActivityMerge, r.task, r.pr, r.head, "sebastian", "", []string(nil))
	if err != nil || !res.Merged {
		t.Fatalf("result = %+v, %v", res, err)
	}
	pull := r.fj.Issue(repoFull, r.pr).Pull
	want := "factoryd task t1 (issue #4): approved by sebastian, merged by factory-merge\n\n" +
		"Factory-Role: merge\nFactory-Task: t1\nRequested-by: alice\nApproved-by: sebastian\n"
	if got := r.fj.Message(repoFull, pull.MergeCommit); !strings.HasSuffix(got, want) {
		t.Fatalf("merge message = %q, want it to end %q", got, want)
	}
	if pull.MergedBy != factoryd.MergeUser {
		t.Fatalf("merged by %q", pull.MergedBy)
	}
	if got, _, _ := r.pg.Task(t.Context(), r.task); got.MergeCommit != pull.MergeCommit {
		t.Fatalf("card's merge commit %q, want the merge's %q", got.MergeCommit, pull.MergeCommit)
	}
	if !strings.Contains(r.timeline(), `"step":"merged"`) {
		t.Fatal("no merged step")
	}
	events, err := r.pg.TaskEventsOfKind(t.Context(), r.task, factoryd.EventPullRequestMerged, 10)
	if err != nil || len(events) != 1 || events[0].Detail["head"] != r.head {
		t.Fatalf("events %+v, %v: want pull_request_merged naming the head it merged", events, err)
	}
	g1Started(r, "merged", from)
	for _, rv := range pull.Reviews {
		if rv.State == "APPROVED" {
			t.Fatalf("reviews = %+v, want none on a human's approval", pull.Reviews)
		}
	}
}

func TestCompanionPinsHoldAndReleaseTheMerge(t *testing.T) {
	yes := true
	normal := factoryd.PolicyGate{Class: policy.ClassNormal, Outcome: policy.OutcomeAuto, MergeRule: policy.MergeAuto, PolicyVersion: 7}
	pin, head := "82ab246"+strings.Repeat("0", 33), "fee3ff16"+strings.Repeat("1", 32)
	rv := factoryd.Review{Verdict: "approve", Summary: "does what the brief asks", StrictImprovement: &yes}
	green := func(cs ...factoryd.CompanionGate) factoryd.GateResults {
		return factoryd.GateResults{Policy: normal, ChecksPassed: true, Reproduction: factoryd.ReproResult{NotReproduced: "the cache key"}, Companions: cs}
	}
	ok, met, unmet := factoryd.AutoMerge(green(factoryd.CompanionGate{Repository: "sf/ai-software-factory-infra", Pin: pin, Head: head, Met: true}), rv, "api")
	if !ok || len(unmet) != 0 || !slices.Contains(met, "the companion sf/ai-software-factory-infra is at or after 82ab246") {
		t.Fatalf("met pin = %v, met %q, unmet %q; want merged with the companion's line", ok, met, unmet)
	}
	ok, _, unmet = factoryd.AutoMerge(green(factoryd.CompanionGate{Repository: "sf/ai-software-factory-infra", Pin: pin, Head: head}), rv, "api")
	if ok || len(unmet) != 1 || unmet[0] != "the companion sf/ai-software-factory-infra is still behind 82ab246, at fee3ff1" {
		t.Fatalf("behind pin = %v %q; want held on the one line", ok, unmet)
	}
	ok, _, unmet = factoryd.AutoMerge(green(factoryd.CompanionGate{Repository: "sf/ai-software-factory-infra", Pin: pin,
		Unread: "the companion sf/ai-software-factory-infra cannot be read; check its repository and the factory-config token"}), rv, "api")
	if ok || len(unmet) != 1 || !strings.Contains(unmet[0], "cannot be read") {
		t.Fatalf("unread companion = %v %q; want held on the unread line", ok, unmet)
	}
	ok, _, unmet = factoryd.AutoMerge(factoryd.GateResults{Policy: normal, ChecksPassed: true,
		Companions: []factoryd.CompanionGate{{Repository: "sf/ai-software-factory-infra", Pin: pin, Head: head}}}, factoryd.Review{}, "roll")
	if ok || len(unmet) != 1 {
		t.Fatalf("a roll behind its pin = %v %q; want held on the companion alone", ok, unmet)
	}
}
