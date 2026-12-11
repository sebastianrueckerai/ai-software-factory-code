package factoryd

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Verdict and plan-close helpers of other parts tests, moved unchanged from the deleted gates_verdict_test.go.
// closeRows counts t-plan's plan_closed event rows.
func closeRows(s *fakeStore) int {
	n := 0
	for _, e := range s.events {
		if e.TaskID == "t-plan" && e.Kind == EventPlanClosed {
			n++
		}
	}
	return n
}

func commentBodies(fj *planForgejo) []string {
	var out []string
	for _, c := range fj.comments {
		out = append(out, fmt.Sprintf("#%d %s", c.issue, c.body))
	}
	return out
}

// criteriaPlan is a plan with one revision holding three criteria (a test
// one, a human one, an invariant one) and two cards, foundation and
// integration, as the verdict tests seed it.
func criteriaPlan() Plan {
	return Plan{
		Summary: "the plan",
		Criteria: []PlanCriterion{
			{ID: "c1", Kind: CriterionTest, Claim: "a link is stored", Inputs: "POST /api/links with a url", Expected: "201"},
			{ID: "c2", Kind: CriterionHuman, Claim: "the feature reads well"},
			{ID: "c3", Kind: CriterionInvariant, Suite: "./..."},
		},
		Cards: []PlanCard{
			{Key: "foundation", Role: "feature", Title: "Foundation", Directories: []string{"a"}},
			{Key: "integration", Role: RoleIntegration, Title: "Integration", Directories: []string{"a"}},
		},
	}
}

// integrationAs sets t-int's status, pull request and merge commit; with
// no merge commit it holds no merge (unmergeCard).
func integrationAs(status string, pr int64, merge string) func(*fakeStore) {
	return func(s *fakeStore) {
		c := s.tasks["t-int"]
		c.Status, c.PRNumber, c.MergeCommit = status, pr, merge
		s.tasks["t-int"] = c
		if merge == "" {
			unmergeCard(s, "t-int")
		}
	}
}

// mainGatePlan is gatePlanOn over a main whose head is m1, its checks
// those of statuses, with the integration card set by card; calls lists
// each gate call as task#pr@commit:checked, and the gate answers each
// call with answer.
func mainGatePlan(t *testing.T, statuses []string, card func(*fakeStore), answer func(call int, s *fakeStore, taskID string) (CriteriaResult, error)) (*Runner, *fakeStore, *[]string) {
	t.Helper()
	fj := &prForgejo{pulls: map[int64]string{9: `{"number":9,"state":"closed","merged":true,"head":{"sha":"h9"},"base":{"ref_name":"main"}}`},
		mainHead: "m1", statusesBySHA: map[string][]string{"m1": statuses}}
	calls := new([]string)
	r, s := gatePlanOn(t, fj, 5, 5, func(s *fakeStore) func(context.Context, string, int64, string, string) (CriteriaResult, error) {
		return func(_ context.Context, taskID string, pr int64, commit, checked string) (CriteriaResult, error) {
			*calls = append(*calls, fmt.Sprintf("%s#%d@%s:%s", taskID, pr, commit, checked))
			return answer(len(*calls), s, taskID)
		}
	})
	card(s)
	return r, s, calls
}

// mergedAtJudgedHead records that card id's pull request merged at at, at
// the head h-<id> its criteria gate judged an hour before.
func mergedAtJudgedHead(s *fakeStore, id string, at time.Time) {
	s.events = append(s.events, Event{TaskID: id, Kind: EventCriteriaJudged, At: at.Add(-time.Hour), Detail: map[string]any{"head": "h-" + id}},
		Event{TaskID: id, Kind: EventPullRequestMerged, At: at, Detail: map[string]any{"by": MergeUser, "head": "h-" + id}})
}

// newRevision stores p as plan id's newest revision.
func newRevision(t *testing.T, s *fakeStore, id string, p Plan) {
	t.Helper()
	if _, err := s.AddPlanRevision(context.Background(), id, json.RawMessage(planJSON(t, p)), fmt.Sprint("sha-", len(s.plans[id])+1)); err != nil {
		t.Fatal(err)
	}
}

// planIssues is a Forgejo whose issues stand open until a close (prForgejo,
// sf/code among its repositories): seedVerdictPlan's plan #7 closes there.
func planIssues(t *testing.T) *Forgejo {
	t.Helper()
	return &Forgejo{BaseURL: (&prForgejo{}).srv(t).URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
}

// planWithoutCriteria stores a plan without criteria on task t-plan, issue
// #1 of linkshort/linkshort, with one card per status, card-1 first, and
// a runner whose comments land on the returned Forgejo.
func planWithoutCriteria(t *testing.T, statuses ...string) (*Runner, *fakeStore, *fakeObjectStore, *planForgejo) {
	t.Helper()
	s := newFakeStore()
	b, err := json.Marshal(Plan{Summary: "the plan"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddPlanRevision(context.Background(), "t-plan", b, "sha"); err != nil {
		t.Fatal(err)
	}
	s.tasks["t-plan"] = Task{ID: "t-plan", Repository: "linkshort/linkshort", IssueNumber: 1, Source: SourceChat, Status: "done"}
	for i, status := range statuses {
		id := fmt.Sprintf("card-%d", i+1)
		s.tasks[id] = Task{ID: id, Repository: "linkshort/linkshort", Parent: "t-plan", Source: SourcePlan, PlanKey: id, Status: status}
	}
	fj := &planForgejo{issues: map[int64]*planIssue{1: {state: "open"}}}
	objs := &fakeObjectStore{}
	r := assemble(&runnerBase{cfg: RunnerConfig{Policy: testPolicyVersion}, store: s, objects: objs, timeline: &Timeline{Objects: objs, Events: s, Store: s},
		forgejo: &Forgejo{BaseURL: fj.srv(t).URL, BotUser: "factory-agent", BotPassword: "bot-pw"}})
	return r, s, objs, fj
}

// sweep is one criteria pass followed by one criteria gate pass.
func sweep(ctx context.Context, r *Runner) {
	r.CriteriaPass(ctx)
	r.CriteriaGatePass(ctx)
}

// tenCriteriaPlan files a done plan of ten invariant criteria k1..k10 whose
// integration card card-1 is merged, under plan t-plan, on a runner.
func tenCriteriaPlan(t *testing.T, statuses ...string) (*Runner, *fakeStore, *planForgejo) {
	t.Helper()
	r, s, _, fj := planWithoutCriteria(t, statuses...)
	p := Plan{Summary: "the plan", Cards: []PlanCard{{Key: "card-1", Role: RoleIntegration, Title: "Integration", Directories: []string{"a"}}}}
	for i := 1; i <= 10; i++ {
		p.Criteria = append(p.Criteria, PlanCriterion{ID: fmt.Sprintf("k%d", i), Kind: CriterionInvariant, Suite: "./..."})
	}
	newRevision(t, s, "t-plan", p)
	plan := s.tasks["t-plan"]
	plan.Track = policy.TrackPlan
	s.tasks["t-plan"] = plan
	mergeCard(s, "card-1")
	return r, s, fj
}

// timelineReads counts the reads of each task's timeline, by task.
type timelineReads struct {
	*fakeObjectStore
	mu sync.Mutex
	n  map[string]int
}

// unmergeCard leaves card id of s with no merge: no merge commit and no
// pull_request_merged record.
func unmergeCard(s *fakeStore, id string) {
	card := s.tasks[id]
	card.MergeCommit = ""
	s.tasks[id] = card
	s.events = slices.DeleteFunc(s.events, func(e Event) bool { return e.TaskID == id && e.Kind == EventPullRequestMerged })
}

// gatePlanOn is gatePlan on forgejo fj.
func gatePlanOn(t *testing.T, fj *prForgejo, budget, spent float64, gate func(*fakeStore) func(context.Context, string, int64, string, string) (CriteriaResult, error)) (*Runner, *fakeStore) {
	t.Helper()
	ctx := context.Background()
	s := seedVerdictPlan(t, "t-plan", "t-int", "done")
	integration := s.tasks["t-int"]
	integration.IssueNumber, integration.PRNumber = 1380, 9
	integration.BudgetEUR, integration.SpentEUR, integration.CeilingEUR = budget, spent, 6
	s.tasks["t-int"] = integration
	mergeCard(s, "t-int")
	if err := s.PutCriteriaVerdicts(ctx, "t-int", "approver", "sebastian", []CriterionVerdict{{Criterion: "c2", Verdict: "met", Kind: CriterionHuman}}); err != nil {
		t.Fatal(err)
	}
	forgejo := &Forgejo{BaseURL: fj.srv(t).URL, BotUser: "factory-agent", BotPassword: "bot-pw"}
	r := assemble(&runnerBase{cfg: RunnerConfig{Policy: testPolicyVersion}, store: s, timeline: &Timeline{Objects: &fakeObjectStore{}, Events: s, Store: s}, forgejo: forgejo})
	r.criteriaGate = gate(s)
	return r, s
}

// mergeCard gives card id of s a merge commit and its finish, and the
// records of a pull request that merged then at the head its criteria gate
// judged (mergedAtJudgedHead).
func mergeCard(s *fakeStore, id string) {
	finished := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	card := s.tasks[id]
	card.MergeCommit, card.FinishedAt = "abc", &finished
	s.tasks[id] = card
	mergedAtJudgedHead(s, id, finished)
}

// seedCriteriaPlan stores a criteria plan on task plan with revision
// json, its integration card integrationID (status sets the card's, a done
// one's pull request merged, and every other card is done), and returns
// the store.
func seedVerdictPlan(t *testing.T, plan, integrationID, status string) *fakeStore {
	t.Helper()
	s := newFakeStore()
	b, err := json.Marshal(criteriaPlan())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddPlanRevision(context.Background(), plan, b, "sha"); err != nil {
		t.Fatal(err)
	}
	s.tasks[plan] = Task{ID: plan, Repository: "sf/code", IssueNumber: 7, Source: SourceChat, Status: "done"}
	s.tasks["card-foundation"] = Task{ID: "card-foundation", Repository: "sf/code", Parent: plan, Source: SourcePlan, PlanKey: "foundation", Status: "done"}
	s.tasks[integrationID] = Task{ID: integrationID, Repository: "sf/code", Parent: plan, Source: SourcePlan, PlanKey: "integration", Status: status}
	if status == "done" {
		mergeCard(s, integrationID)
	}
	return s
}
func (o *timelineReads) Get(ctx context.Context, key string) ([]byte, error) {
	if id, ok := strings.CutSuffix(strings.TrimPrefix(key, "sessions/"), "/timeline.jsonl"); ok {
		o.mu.Lock()
		o.n[id]++
		o.mu.Unlock()
	}
	return o.fakeObjectStore.Get(ctx, key)
}
