package planning_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	roundsStepRepoMap = "repo-map"
	roundsStepSpec    = "planner-spec"
	roundsStepCrit    = "planner-criteria"
	roundsStepCards   = "planner-cards"
	roundsStepReplan  = "planner-replan"
	roundsReplanStep  = "replan"
)

// roundsCard is an answer card that works on criterion and depends on deps.
func roundsCard(key, role, criterion string, deps ...string) answers.Card {
	dir := "internal/" + key
	if key == "links-api" || key == "redirects" {
		dir = "internal/links"
	}
	return answers.Card{Key: key, Role: role, Title: "Card " + key, Why: "So the plan's feature gets built.",
		Summary: "It builds the card's part of the plan. Its acceptance tests check it.", Brief: "Build " + key + ".",
		DependsOn: deps, Directories: []string{dir},
		Acceptance: []answers.Item{{Criterion: criterion, Text: "TestOf" + key + " in " + dir + ": it works"}}}
}

func roundsIntegration() answers.Card {
	c := roundsCard("integration", "integration", "all_green")
	c.Directories = []string{"acceptance/", "internal/links"}
	c.Acceptance = []answers.Item{
		{Criterion: "all_green", Text: "go test ./... passes"},
		{Criterion: "links_crud", Text: "TestCreateLink in internal/links: POST /api/links with a url: 201 and the row in the store"},
		{Criterion: "redirect_302", Text: "TestRedirect in internal/links: GET /abc: 302"},
	}
	return c
}

// roundsFoundation is the first round's foundation card.
func roundsFoundation() answers.Card {
	c := roundsCard("foundation", "foundation", "all_green")
	c.Directories = []string{"cmd/server", "internal/"}
	return c
}

// roundsWorld is a world holding running plan t-plan (issue 1) whose
// first round, the foundation, links-api and redirects, is filed as
// revision 1 with the outline "click stats", "the acceptance tests".
func roundsWorld(t *testing.T) *world { return roundsWorldWith(t, nil, nil) }

// roundsWorldWith is roundsWorld with before run once t-plan exists and
// edit changing each first-path part, as a JSON object, before it is filed.
func roundsWorldWith(t *testing.T, before func(*world), edit func(step string, part map[string]any)) *world {
	t.Helper()
	w := roundsStart(t, before)
	if step, res := w.roundsFirstPath(edit); len(res.Findings) != 0 {
		t.Fatalf("%s: %+v", step, res)
	}
	return w
}

// roundsStart is a world with running plan t-plan (issue 1) and its
// empty timeline, before run once the task exists.
func roundsStart(t *testing.T, before func(*world)) *world {
	t.Helper()
	mustT = t
	w := newWorld(t)
	// the rig's truncate misses the planning tables; drop what other
	// tests of the package left behind
	for _, table := range []string{"approval_requests", "plan_questions", "plan_revisions", "plan_drafts", "plan_catches", "criteria_verdicts"} {
		if _, err := w.pg.DB().ExecContext(context.Background(), `DELETE FROM `+table); err != nil {
			t.Fatal(err)
		}
	}
	w.create(kernel.Task{ID: "t-plan", Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: repo,
		SHA: "abc123", IssueNumber: 1, Author: "alice", AuthorWriter: true, RequiredCapabilities: []string{"planner"}, BudgetEUR: 5,
		Objective: "Link shortener\n\nBuild a link shortener."})
	w.f.AddIssue(repo, "alice", "Link shortener", "Build a link shortener.")
	if _, err := w.fj.EnsureLabels(context.Background(), "linkshort", "linkshort", factoryd.ProjectIssueLabels(policy.Tracks{})); err != nil {
		t.Fatal(err)
	}
	if err := w.objects.Put(context.Background(), "sessions/t-plan/timeline.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	if before != nil {
		before(w)
	}
	return w
}

// roundsFirstPath files the first path's three parts, edit changing each
// as a JSON object first. It stops at the first refusal: the step and its
// result.
func (w *world) roundsFirstPath(edit func(step string, part map[string]any)) (string, factoryd.PlanResult) {
	w.t.Helper()
	t := w.t
	cards := []answers.Card{roundsFoundation(), roundsCard("links-api", "feature", "links_crud"), roundsCard("redirects", "feature", "redirect_302", "links-api")}
	for _, f := range []struct {
		step string
		part any
	}{
		{roundsStepSpec, answers.SpecAnswer{Spec: answers.SpecBody{Outcome: "A link shortener: links with slugs that redirect and count clicks.", Glossary: []string{"slug: the short key a link gets", "click: one redirect served"}},
			Summary: "The foundation first, then links and redirects, then the acceptance tests."}},
		{roundsStepCrit, answers.CriteriaAnswer{Criteria: []answers.Criterion{
			{ID: "links_crud", Kind: "test", Promise: "A link made through the API is kept.", Claim: "a link created through the API is stored", Inputs: "POST /api/links with a url", Expected: "201 and the row in the store", Suite: "internal/links", Name: "TestCreateLink"},
			{ID: "redirect_302", Kind: "test", Promise: "A short link sends its visitor on.", Claim: "a slug redirects", Inputs: "GET /abc", Expected: "302", Suite: "internal/links", Name: "TestRedirect"},
			{ID: "all_green", Kind: "invariant", Promise: "The existing tests stay green.", Suite: "./..."},
		}}},
		{roundsStepCards, answers.CardsAnswer{Outline: []string{"click stats", "the acceptance tests"}, Cards: cards}},
	} {
		raw, err := json.Marshal(f.part)
		if err != nil {
			t.Fatal(err)
		}
		if edit != nil {
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatal(err)
			}
			edit(f.step, m)
			f.part = m
		}
		res, err := w.roundsFile(f.step, f.part)
		if err != nil {
			t.Fatalf("%s: %v", f.step, err)
		}
		if len(res.Findings) != 0 {
			return f.step, res
		}
	}
	return "", factoryd.PlanResult{}
}

// roundsFile files part of step on t-plan as its session does.
func (w *world) roundsFile(step string, part any) (factoryd.PlanResult, error) {
	w.t.Helper()
	raw, err := json.Marshal(part)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.runner.FilePart(context.Background(), "t-plan", step, raw)
}

// roundsStored is t-plan's revision n (0: the newest) decoded, with its number.
func (w *world) roundsStored(n int) (factoryd.Plan, int) {
	w.t.Helper()
	rev, ok, err := w.pg.PlanRevision(context.Background(), "t-plan", n)
	if err != nil || !ok {
		w.t.Fatalf("PlanRevision(%d) = %v, %v; want a stored revision", n, ok, err)
	}
	var p factoryd.Plan
	if err := json.Unmarshal(rev.Plan, &p); err != nil {
		w.t.Fatal(err)
	}
	return p, rev.Revision
}

// roundsCardTask makes plan t-plan's card key a task of revision 1, in
// status, merged as merge when merge is set, on issue n.
func (w *world) roundsCardTask(key string, n int64, status, merge string) kernel.Task {
	w.t.Helper()
	task := w.create(kernel.Task{ID: "t-" + key, PlanKey: key, IssueNumber: n, Status: status, MergeCommit: merge, PlanRevision: 1, BudgetEUR: 2,
		Objective: "Card " + key + "\n\nBuild " + key + ".", Kind: "agent", Track: policy.TrackDirect, Source: factoryd.SourcePlan, Parent: "t-plan",
		Repository: repo, SHA: "abc123"})
	if merge != "" {
		if err := w.pg.SetTaskMergeCommit(context.Background(), task.ID, merge); err != nil {
			w.t.Fatal(err)
		}
		task.MergeCommit = merge
	}
	return task
}

// roundsMergeFirstRound makes the three cards of round 1 merged tasks.
func (w *world) roundsMergeFirstRound() {
	w.t.Helper()
	for i, k := range []string{"foundation", "links-api", "redirects"} {
		w.roundsCardTask(k, int64(10+i), "done", "m-"+k)
	}
}

// roundsAsk writes the replan step of a round on t-plan's timeline.
func (w *world) roundsAsk(step map[string]any) {
	w.t.Helper()
	if err := w.runner.Timeline().Append(context.Background(), "t-plan", roundsReplanStep, step); err != nil {
		w.t.Fatal(err)
	}
}

// roundsKeys are the keys of cards.
func roundsKeys(cards []factoryd.PlanCard) []string {
	var out []string
	for _, c := range cards {
		out = append(out, c.Key)
	}
	return out
}

// roundsStatsCard is the second round's feature card.
func roundsStatsCard() answers.Card {
	c := roundsCard("stats", "feature", "redirect_302", "redirects")
	c.Directories = []string{"internal/stats"}
	return c
}

// roundsReplanAnswer is the replan step's answer for a round whose new
// cards are cards: the first round's spec and criteria again.
func (w *world) roundsReplanAnswer(cards ...answers.Card) answers.ReplanAnswer {
	w.t.Helper()
	p, _ := w.roundsStored(0)
	a := answers.ReplanAnswer{Spec: answers.SpecBody{Outcome: p.Spec.Outcome, Glossary: p.Spec.Glossary}, Summary: p.Summary, Cards: cards}
	for _, c := range p.Criteria {
		a.Criteria = append(a.Criteria, answers.Criterion{ID: c.ID, Kind: string(c.Kind), Promise: c.Promise, Claim: c.Claim, Inputs: c.Inputs, Expected: c.Expected, Suite: c.Suite, Name: c.Name})
	}
	return a
}

// roundsFileSecondRound files round 2, the stats and integration cards, as
// its cards step.
func (w *world) roundsFileSecondRound() factoryd.PlanResult {
	w.t.Helper()
	w.roundsAsk(map[string]any{"origin": factoryd.ReplanRound, "revision": 1, "round": 2})
	res, err := w.roundsFile(roundsStepCards, answers.CardsAnswer{Cards: []answers.Card{roundsStatsCard(), roundsIntegration()}})
	if err != nil {
		w.t.Fatal(err)
	}
	return res
}

// roundsLastRoundWorld is roundsWorld whose cards part has no outline and
// holds the integration card: the plan is one round, its last.
func roundsLastRoundWorld(t *testing.T) *world {
	t.Helper()
	w := roundsStart(t, nil)
	edit := func(step string, part map[string]any) {
		if step != roundsStepCards {
			return
		}
		delete(part, "outline")
		cards := part["cards"].([]any)
		integ, err := json.Marshal(roundsIntegration())
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(integ, &m); err != nil {
			t.Fatal(err)
		}
		part["cards"] = append(cards, m)
	}
	if step, res := w.roundsFirstPath(edit); len(res.Findings) != 0 {
		t.Fatalf("%s: %+v", step, res)
	}
	return w
}

// roundsMergeAll makes every card of revision 1 a merged task and the
// plan done, with sebastian the only writer.
func (w *world) roundsMergeAll() {
	w.t.Helper()
	p, _ := w.roundsStored(1)
	for i, c := range p.Cards {
		w.roundsCardTask(c.Key, int64(10+i), "done", "m-"+c.Key)
	}
	w.runner.Writes = func(_ context.Context, repository, login string) (bool, error) {
		return repository == repo && login == "sebastian", nil
	}
	w.roundsSet("t-plan", "done")
}

// roundsSplitWorld is roundsWorld whose revision 1 is round one only: the
// foundation, links-api and redirects, with the outline still naming two
// parts to plan. Its confirmation is answered, so RequestPlan files.
func roundsSplitWorld(t *testing.T) *world {
	t.Helper()
	edit := func(step string, part map[string]any) {
		if step != roundsStepCards {
			return
		}
		part["cards"] = part["cards"].([]any)[:3]
	}
	w := roundsWorldWith(t, nil, edit)
	return w
}

// roundsConfirm answers revision's confirmation as the writers' confirm.
func (w *world) roundsConfirm(revision int) {
	w.t.Helper()
	idx, ok, err := w.pg.ConfirmationIndex(context.Background(), "t-plan", revision)
	if err != nil {
		t := w.t
		t.Fatal(err)
	}
	if !ok {
		return
	}
	if err := w.pg.AnswerPlanQuestion(context.Background(), "t-plan", revision, idx, factoryd.DecisionConfirm, "", "alice"); err != nil {
		w.t.Fatal(err)
	}
}

// roundsRequest runs RequestPlan of a revision under the version in force.
func (w *world) roundsRequest(revision int) (factoryd.PlanRef, error) {
	var ref factoryd.PlanRef
	err := w.activity(factoryd.ActivityRequestPlan, &ref, "t-plan", revision, w.version.ID)
	return ref, err
}

// roundsFiled is roundsSplitWorld whose three cards the RequestPlan filed
// (issues 2, 3 and 4) and merged, the plan card done: a plan between
// rounds.
func roundsFiled(t *testing.T) *world {
	t.Helper()
	w := roundsSplitWorld(t)
	if _, err := w.roundsRequest(1); err != nil {
		w.t.Fatal(err)
	}
	w.roundsConfirm(1)
	ref, err := w.roundsRequest(1)
	if err != nil {
		w.t.Fatal(err)
	}
	if !slices.Equal(ref.Filed, []int64{2, 3, 4}) {
		w.t.Fatalf("the children: %+v", ref)
	}
	w.roundsMergeByKeys([]string{"foundation", "links-api", "redirects"})
	w.roundsSet("t-plan", "done")
	return w
}

// roundsMergeByKeys marks the plan's cards of keys done and merged: the
// filing names each card's task after its key's hash, not its key.
func (w *world) roundsMergeByKeys(keys []string) {
	w.t.Helper()
	for _, k := range keys {
		if _, err := w.pg.DB().ExecContext(context.Background(),
			`UPDATE tasks SET status = 'done', merge_commit = $2, finished_at = now() WHERE parent_task = 't-plan' AND plan_key = $1`, k, "m-"+k); err != nil {
			w.t.Fatal(err)
		}
	}
}

// roundsRoundTwo stores revision 2, the stats and integration cards, on
// roundsFiled under the round's pending replan step.
func (w *world) roundsRoundTwo() factoryd.PlanResult {
	w.t.Helper()
	w.roundsSet("t-plan", "running")
	w.roundsAsk(map[string]any{"origin": factoryd.ReplanRound, "revision": 1, "round": 2})
	res, err := w.roundsFile(roundsStepCards, answers.CardsAnswer{Cards: []answers.Card{roundsStatsCard(), roundsIntegration()}})
	if err != nil || len(res.Findings) != 0 || res.Revision != 2 {
		w.t.Fatalf("the round's filing: %+v, %v; want revision 2", res, err)
	}
	return res
}

// roundsStartedSince are the workflow starts after the snapshot s.
func (w *world) roundsStartedSince(s []string) []string {
	all := w.wf.startedIDs()
	return all[len(s):]
}

// roundsFiledDeploy is roundsFiled whose spec deploys and whose
// foundation owns deploy/ in both revisions.
func roundsFiledDeploy(t *testing.T) *world {
	t.Helper()
	edit := func(step string, part map[string]any) {
		switch step {
		case roundsStepSpec:
			part["spec"].(map[string]any)["deploy"] = true
		case roundsStepCards:
			part["cards"] = part["cards"].([]any)[:3]
			part["cards"].([]any)[0].(map[string]any)["directories"] = []string{"cmd/server", "internal/", "deploy/"}
		}
	}
	w := roundsWorldWith(t, nil, edit)
	if _, err := w.roundsRequest(1); err != nil {
		w.t.Fatal(err)
	}
	w.roundsConfirm(1)
	ref, err := w.roundsRequest(1)
	if err != nil {
		w.t.Fatal(err)
	}
	if !slices.Equal(ref.Filed, []int64{2, 3, 4}) {
		w.t.Fatalf("the children: %+v", ref)
	}
	w.roundsMergeByKeys([]string{"foundation", "links-api", "redirects"})
	w.roundsSet("t-plan", "done")
	return w
}

// mustT is the test that built the current world, for helpers without one.
var mustT *testing.T

// roundsReplanStep is the planner's replan step in the run's path.
const roundsStepRevert = "planner-revert"
