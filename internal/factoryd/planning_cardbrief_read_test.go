package factoryd

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// pgBriefStore is a store emptied of tasks and plans for the brief's tests.
func pgBriefStore(t *testing.T) *PGStore {
	t.Helper()
	s := pgStore(t, "factoryd", `TRUNCATE tasks, task_deps, plan_revisions, plan_questions CASCADE`)
	return s
}

// A card that continues a plan's card belongs to the same plan at the same
// place. This holds for a successor, a retry's replacement and an agent card a
// human handed the card to.
func TestSuccessorKeepsThePlan(t *testing.T) {
	ctx := context.Background()
	// the plan as card t-a (#5, links-api) of testPlan holds it; its own
	// place in Cards names the card itself
	want := func(issue int) *BriefPlan {
		return &BriefPlan{Task: "t-plan", Issue: 1, Name: "Link shortener", Key: "links-api", Role: RoleFeature, Index: 2, Of: 4,
			Outcome: "A link shortener: links with slugs that redirect and count clicks.", Glossary: []string{"slug: the short key a link gets", "click: one redirect served"},
			Summary: "The foundation first, then links and redirects, then the acceptance tests.", Brief: BriefText{Title: "Link shortener", Body: "Build a link shortener."},
			Cards: []CardRef{{Issue: 4, Title: "Foundation", State: "done"}, {Issue: issue, Title: retryTitle, State: "queued"}, {Issue: 6, Title: "Redirects", State: "waiting-deps"},
				{Title: "Integration through acceptance tests"}}}
	}
	check := func(name string, store *fakeStore, id string) {
		t.Helper()
		c, ok := store.tasks[id]
		if !ok {
			t.Fatalf("%s: no card %s", name, id)
		}
		got, err := store.CardBrief(ctx, id)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		w := want(int(c.IssueNumber))
		if c.Status != "queued" {
			w.Cards[1].State = c.Status
		}
		if !reflect.DeepEqual(got.Plan, w) {
			t.Errorf("%s: plan = %+v\nwant %+v", name, got.Plan, w)
		}
	}

	r, store, _, _, _ := newRetryRig(t)
	check("the plan's card", store, "t-a")
	id := SuccessorID("t-a")
	_, err := r.Successor(ctx, SuccessorInput{TaskID: "t-a", PR: 9, Findings: "\n- one finding"})
	if err != nil {
		t.Fatal(err)
	}
	check("the successor", store, id)

	r, store, _, _, _ = newRetryRig(t)
	if _, err := r.RetryCard(ctx, "t-a", "alice"); err != nil {
		t.Fatal(err)
	}
	check("the retry's replacement", store, RetryID("t-a"))

	r, store, _ = handOverRig(t)
	if _, err := r.Go(ctx, "t-a", "sebastian"); err != nil {
		t.Fatal(err)
	}
	agent := cardsByKey(t, store)["links-api"]
	check("the hand-over", store, agent.ID)
	if agent.Source != SourcePlan || store.tasks["t-a"].PlanKey != "" {
		t.Errorf("the agent card %+v, the human card's key %q: want the plan's card of links-api in its place", agent, store.tasks["t-a"].PlanKey)
	}
	if !slices.Equal(store.deps[agent.ID], []string{"t-f"}) || !slices.Equal(store.deps["t-b"], []string{agent.ID}) {
		t.Errorf("edges: %s waits on %q, t-b on %q; want t-f and %s", agent.ID, store.deps[agent.ID], store.deps["t-b"], agent.ID)
	}
}

// handOverRig is links-api of testPlan as a card for a human, t-a (#5)
// of plan t-plan (#1) on the code repository: its project ran no agents
// when it was queued, and runs them again. It depends on the foundation
// t-f (#4), done, and redirects t-b (#6) waits on it; the issues depend
// on each other as the rows do.
func handOverRig(t *testing.T) (*Runner, *fakeStore, *codeIssues) {
	t.Helper()
	ctx := context.Background()
	r, store, issues, _ := routineRunner(t, routineTree(t))
	const repo = "sf/ai-software-factory-code"
	plan := Task{ID: "t-plan", Kind: "agent", Status: "running", Track: policy.TrackPlan, Repository: repo, IssueNumber: 1, Objective: "Link shortener\n\nBuild a link shortener."}
	card := func(id string, n int64, status, key, objective string) Task {
		return Task{ID: id, Kind: "agent", Status: status, Track: policy.TrackDirect, Repository: repo, IssueNumber: n, Source: SourcePlan, Parent: "t-plan",
			PlanKey: key, RiskClass: "standard", BudgetEUR: 2, Objective: objective}
	}
	human := card("t-a", 5, "waiting-human", "links-api", retryCard)
	human.Kind, human.Track = "human", ""
	for _, c := range []Task{plan, card("t-f", 4, "done", "foundation", "Foundation"), human, card("t-b", 6, "waiting-deps", "redirects", "Redirects")} {
		if err := store.CreateTask(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	raw, sha, err := planSHA(testPlan())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddPlanRevision(ctx, "t-plan", raw, sha); err != nil {
		t.Fatal(err)
	}
	store.AddTaskDeps(ctx, "t-a", []string{"t-f"})
	store.AddTaskDeps(ctx, "t-b", []string{"t-a"})
	issues.deps = map[int64][]int64{5: {4}, 6: {5}}
	return r, store, issues
}

// The agent card a human hands a plan's card to is filed as a retry files a
// replacement. It keeps the author, standing, priority and rung, follows
// the plan's process, and takes over the waits in Forgejo.
func TestHandOverCarriesWhatARetryCarries(t *testing.T) {
	ctx := context.Background()
	r, store, issues := handOverRig(t)
	h := store.tasks["t-a"]
	h.Author, h.AuthorWriter, h.Priority, h.Rung = "sebastian", true, 2, RungFrontier
	store.tasks["t-a"] = h
	plan := store.tasks["t-plan"]
	plan.Process = "spec"
	store.tasks["t-plan"] = plan
	n, err := r.Go(ctx, "t-a", "alice")
	if err != nil {
		t.Fatal(err)
	}
	agent := cardsByKey(t, store)["links-api"]
	// a direct card gets the policy's task_default_eur, 2 EUR; the
	// project's process is maintenance
	if agent.IssueNumber != n || agent.Author != "sebastian" || !agent.AuthorWriter || agent.Priority != 2 || agent.Rung != RungFrontier ||
		agent.Process != "spec" || agent.BudgetEUR != 2 {
		t.Errorf("the agent card = %+v", agent)
	}
	if got := issues.deps[n]; !slices.Equal(got, []int64{4}) {
		t.Errorf("#%d depends on %v, want the foundation's #4", n, got)
	}
	if got := issues.deps[6]; !slices.Equal(got, []int64{n}) {
		t.Errorf("redirects' #6 depends on %v, want the agent card's #%d alone", got, n)
	}

	// a plan no human approved files its cards as the factory's bot, an
	// outside author: the agent card keeps that standing, as the plan's
	// other cards, a retry and a successor do
	r, store, _ = handOverRig(t)
	h = store.tasks["t-a"]
	h.Author = "factory-agent"
	store.tasks["t-a"] = h
	if _, err := r.Go(ctx, "t-a", "alice"); err != nil {
		t.Fatal(err)
	}
	if agent := cardsByKey(t, store)["links-api"]; agent.Author != "factory-agent" || agent.AuthorWriter || agent.Standing() != harness.StandingOutside {
		t.Errorf("the bot-approved plan's agent card = %+v, want the bot as author, standing outside", agent)
	}
}

// An outside account's issue handed to the factory keeps its author and
// standing as a retry would, so its screening runs, and keeps the asked budget.
// A routine's card hands over with no author.
func TestGoKeepsTheOutsidersStandingAndTheAskedBudget(t *testing.T) {
	ctx := context.Background()
	r, store, _, _ := routineRunner(t, routineTree(t))
	if err := store.CreateTask(ctx, Task{ID: "t-out", Kind: "human", Status: "waiting-human", Repository: "sf/ai-software-factory-code", IssueNumber: 7,
		Source: SourceWebhook, RiskClass: "standard", Author: "mallory", Objective: "Fix the counter\n\nThe counter skips a row.\n\n```card\nbudget_eur: 3\n```"}); err != nil {
		t.Fatal(err)
	}
	n, err := r.Go(ctx, "t-out", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	var agent Task
	for _, c := range store.tasks {
		if c.IssueNumber == n {
			agent = c
		}
	}
	screening, _ := routineTree(t).Processes[agent.Process].Stage(policy.StageScreening)
	// the policy's task default is 2 EUR, its maximum 5
	if agent.Author != "mallory" || agent.AuthorWriter || agent.Standing() != harness.StandingOutside || agent.BudgetEUR != 3 {
		t.Errorf("the agent card = %+v, want mallory's outside standing and the asked 3 EUR", agent)
	}
	if why := (&taskRun{standing: agent.Standing()}).skipReason(screening); screening.When != policy.WhenOutsider || why != "" {
		t.Errorf("screening %+v skipped: %q, want it run on the outsider's card", screening, why)
	}
}

// An alert's card that waited on a human is the factory's bot's, and its
// text is telemetry: handed to the factory, it keeps that standing.
func TestGoKeepsAnAlertsTelemetryStanding(t *testing.T) {
	ctx := context.Background()
	r, store, _, _ := routineRunner(t, routineTree(t))
	if err := store.CreateTask(ctx, Task{ID: "t-alert", Kind: "human", Status: "waiting-human", Repository: "sf/ai-software-factory-code", IssueNumber: 8,
		Source: SourceAlert, RiskClass: "standard", Author: "factory-agent", Objective: "Disk full on the runner\n\nThe runner's disk is at 97 percent."}); err != nil {
		t.Fatal(err)
	}
	n, err := r.Go(ctx, "t-alert", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	var agent Task
	for _, c := range store.tasks {
		if c.IssueNumber == n {
			agent = c
		}
	}
	if agent.Author != "factory-agent" || agent.Standing() != harness.StandingTelemetry {
		t.Errorf("the alert's agent card = %+v, want the bot as author, standing telemetry", agent)
	}
}

// A card whose every file sits under a workflow directory goes to no
// agent: the worker's push refuses such changes. The go refuses it, a
// plan's card and a human's own issue alike, and files nothing.
func TestGoRefusesAWorkflowOnlyCard(t *testing.T) {
	ctx := context.Background()
	const repo = "sf/ai-software-factory-code"
	p := testPlan()
	p.Cards = append(p.Cards, PlanCard{Key: "ci", Role: RoleFeature, Title: "Pin the runner image", Brief: "Pin it.", Directories: []string{".forgejo/workflows"}})
	for name, c := range map[string]Task{
		"a plan's card": {ID: "t-wf", Kind: "human", Status: "waiting-human", Repository: repo, IssueNumber: 7, Source: SourcePlan, Parent: "t-plan", PlanKey: "ci",
			RiskClass: "standard", Objective: "Pin the runner image\n\nPin it."},
		"a human's issue": {ID: "t-wf", Kind: "human", Status: "waiting-human", Repository: repo, IssueNumber: 7, Source: SourceWebhook,
			RiskClass: "standard", Objective: "Pin the runner image\n\nPin it.\n\n```card\ndirectories: .forgejo/workflows\n```"},
	} {
		r, store, _, _ := routineRunner(t, routineTree(t))
		for _, k := range []Task{{ID: "t-plan", Kind: "agent", Status: "running", Track: policy.TrackPlan, Repository: repo, IssueNumber: 1, Objective: "Link shortener"}, c} {
			if err := store.CreateTask(ctx, k); err != nil {
				t.Fatal(err)
			}
		}
		raw, sha, err := planSHA(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AddPlanRevision(ctx, "t-plan", raw, sha); err != nil {
			t.Fatal(err)
		}
		var no ErrNoGo
		want := "Card #7 changes only files under a workflow directory (.forgejo/workflows), and the factory's push refuses changes to workflow files: make the change yourself and press Done."
		if _, err := r.Go(ctx, "t-wf", "sebastian"); !errors.As(err, &no) || err.Error() != want {
			t.Errorf("%s: Go = %v, want %q", name, err, want)
		}
		if len(store.tasks) != 2 {
			t.Errorf("%s: the refused hand-over filed a card: %d tasks", name, len(store.tasks))
		}
	}
}
