package console

import (
	"encoding/json"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// humanCriteria are humanBoard's plan's criteria.
var humanCriteria = []plans.PlanCriterion{
	{ID: "size_bound", Kind: plans.CriterionTest, Claim: "every size row stays under its bound", Inputs: "GET /sizes", Expected: "3 rows"},
	{ID: "reads_calm", Kind: plans.CriterionJudgement, Claim: "the sizes page reads calm", Prompt: "Judge whether the page names every size."},
	{ID: "all_green", Kind: plans.CriterionInvariant, Suite: "./..."},
	{ID: "pages_ok", Kind: plans.CriterionHuman, Claim: "The pages read well", Evidence: "Open /sizes and /doors at 390 px"},
	{ID: "page_links", Kind: plans.CriterionHuman, Claim: "Every page links home", Evidence: "the links on /help"},
}

// humanBoard is sf/code's board with plan t-plan's integration card t-int
// (#5) in review on merge request 31 (pull request #12): the gate's and
// the judgement's rows stand on it, the human criteria pages_ok and
// page_links have none, and pages_ok's proof wrote its artifact. The
// feature card t-sizes (#6) waits on merge request 32 (pull request #13).
func humanBoard() labScene {
	plan, _ := json.Marshal(plans.Plan{Summary: "The sizes and doors pages", Criteria: humanCriteria, Cards: []plans.PlanCard{
		{Key: "sizes", Role: kernel.RoleFeature, Title: "The sizes page"},
		{Key: "integration", Role: kernel.RoleIntegration, Title: "The pages together"},
	}})
	spec := json.RawMessage(`{"risk_class":"standard","head_sha":"8e3a1b0c"}`)
	return labScene{
		tasks: []cardfaces.BoardTask{
			{Task: kernel.Task{ID: "t-plan", Kind: "agent", Status: "done", Process: "spec", Objective: "Sizes and doors",
				Repository: "sf/code", IssueNumber: 3}},
			{Task: kernel.Task{ID: "t-sizes", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 6, PRNumber: 13,
				Parent: "t-plan", Source: kernel.SourcePlan, PlanKey: "sizes"}},
			{Task: kernel.Task{ID: "t-int", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 5, PRNumber: 12,
				Parent: "t-plan", Source: kernel.SourcePlan, PlanKey: "integration"}},
		},
		plans: map[string][]plans.PlanRevision{"t-plan": {{TaskID: "t-plan", Revision: 1, Plan: plan, SHA256: "sha-1"}}},
		criteria: map[string][]gateresults.CriterionVerdict{"t-int": {
			{Criterion: "size_bound", Verdict: "met", Evidence: "blind: criterion size_bound: TestSizeBound in ./proofs/size_bound passed",
				Kind: plans.CriterionTest, Source: factoryd.CriteriaSourceGate},
			{Criterion: "reads_calm", Verdict: "met", Evidence: "the page names every size (model big, prompt 6b2355d78a19)",
				Kind: plans.CriterionJudgement, Source: factoryd.CriteriaSourceJudgement},
			{Criterion: "all_green", Verdict: "unmet", Evidence: "criterion all_green: suite ./... failed: Failed boom",
				Kind: plans.CriterionInvariant, Source: factoryd.CriteriaSourceGate},
		}},
		objects: map[string]string{factoryd.ArtifactKey("t-int", "pages_ok"): pagesOK("sizes: 3 rows\ndoors: 2 rows")},
		approvals: []kernel.ApprovalRequest{
			{ID: 31, Kind: kernel.ApprovalMerge, TaskID: "t-int", Project: "sf/code", PRNumber: 12, Status: "pending",
				Reason: "the project's merge rule is human", Spec: spec},
			{ID: 32, Kind: kernel.ApprovalMerge, TaskID: "t-sizes", Project: "sf/code", PRNumber: 13, Status: "pending",
				Reason: "the project's merge rule is human", Spec: spec},
		},
	}
}

// pagesOK is the stored artifact pages_ok's proof wrote at 8e3a1b0c, its
// content content, an object stored before an artifact named its test.
func pagesOK(content string) string {
	b, _ := json.Marshal(map[string]string{"criterion": "pages_ok", "name": "pages_ok.txt", "head": "8e3a1b0c", "content": content})
	return string(b)
}
