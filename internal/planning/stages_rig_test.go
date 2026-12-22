package planning_test

import (
	"context"
	"encoding/json"

	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const (
	stagesStepSpec   = "planner-spec"
	stagesStepCrit   = "planner-criteria"
	stagesStepCards  = "planner-cards"
	stagesStepReplan = "planner-replan"
	stagesReplanStep = "replan"
)

// draftCard is a card as the planner stores it: its row through put_card,
// which is what it marshals to, and its brief through write_brief.
type draftCard struct {
	answers.Card
	Brief string `json:"-"`
}

// stagesCard is an answer card that works on criterion and depends on deps.
func stagesCard(key, role, criterion string, deps ...string) draftCard {
	dir := "internal/" + key
	if key == "links-api" || key == "redirects" {
		dir = "internal/links"
	}
	return draftCard{Card: answers.Card{Key: key, Role: role, Title: "Card " + key, Why: "So the plan's feature gets built.",
		Summary:   "It builds the card's part of the plan. Its acceptance tests check it.",
		DependsOn: deps, Directories: []string{dir},
		Acceptance: []answers.Item{{Criterion: criterion, Text: "TestOf" + key + " in " + dir + ": it works"}}}, Brief: "Build " + key + "."}
}

func stagesIntegration() draftCard {
	c := stagesCard("integration", "integration", "all_green")
	c.Directories = []string{"acceptance/", "internal/links"}
	c.Acceptance = []answers.Item{
		{Criterion: "all_green", Text: "go test ./... passes"},
		{Criterion: "links_crud", Text: "TestCreateLink in internal/links: POST /api/links with a url: 201 and the row in the store"},
		{Criterion: "redirect_302", Text: "TestRedirect in internal/links: GET /abc: 302"},
	}
	return c
}

// stagesFoundation is the plan's foundation card.
func stagesFoundation() draftCard {
	c := stagesCard("foundation", "foundation", "all_green")
	c.Directories = []string{"cmd/server", "internal/"}
	return c
}

// stagesWorld is a world holding running plan t-plan (issue 1), a plan of
// one stage whose cards, the foundation, links-api, redirects and the
// integration card, are filed as revision 1.
func stagesWorld(t *testing.T) *world { return stagesWorldWith(t, nil, nil) }

// stagesWorldWith is stagesWorld with before run once t-plan exists and
// edit changing each first-path part, as a JSON object, before it is filed.
func stagesWorldWith(t *testing.T, before func(*world), edit func(step string, part map[string]any)) *world {
	t.Helper()
	w := stagesStart(t, before)
	if step, res := w.stagesFirstPath(edit); len(res.Findings) != 0 {
		t.Fatalf("%s: %+v", step, res)
	}
	return w
}

// stagesStart is a world with running plan t-plan (issue 1) and its
// empty timeline, before run once the task exists.
func stagesStart(t *testing.T, before func(*world)) *world {
	t.Helper()
	w := newWorld(t)
	w.create(kernel.Task{ID: "t-plan", Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: repo,
		SHA: "abc123", IssueNumber: 1, Author: "alice", AuthorWriter: true, RequiredCapabilities: []string{"planner"}, BudgetEUR: 5,
		Objective: "Link shortener\n\nBuild a link shortener."})
	w.f.AddIssue(repo, "alice", "Link shortener", "Build a link shortener.")
	w.ensureLabels(policy.Tracks{})
	if err := w.objects.Put(context.Background(), "sessions/t-plan/timeline.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	if before != nil {
		before(w)
	}
	return w
}

// stagesFirstPath files the first path's three parts, edit changing each
// as a JSON object first. It stops at the first refusal: the step and its
// result.
func (w *world) stagesFirstPath(edit func(step string, part map[string]any)) (string, plans.PlanResult) {
	w.t.Helper()
	t := w.t
	cards := []map[string]any{stagesCardMap(t, stagesFoundation()), stagesCardMap(t, stagesCard("links-api", "feature", "links_crud")),
		stagesCardMap(t, stagesCard("redirects", "feature", "redirect_302", "links-api")), stagesCardMap(t, stagesIntegration())}
	for _, f := range []struct {
		step string
		part any
	}{
		{stagesStepSpec, stagesSpec()},
		{stagesStepCrit, stagesCriteria()},
		{stagesStepCards, map[string]any{"cards": cards}},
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
		res, err := w.stagesFile(f.step, f.part)
		if err != nil {
			t.Fatalf("%s: %v", f.step, err)
		}
		if len(res.Findings) != 0 {
			return f.step, res
		}
	}
	return "", plans.PlanResult{}
}

// specPart is the spec step's whole part as one call filed it before
// the draft: filePart puts its fields by put_spec and hands its
// questions in.
type specPart struct {
	Spec      answers.SpecBody   `json:"spec"`
	Summary   string             `json:"summary"`
	Questions []answers.Question `json:"questions,omitempty"`
}

// criteriaPart is the criteria step's whole part: filePart puts each
// criterion by put_criterion and hands them in.
type criteriaPart struct {
	Criteria []answers.Criterion `json:"criteria"`
}

// stagesSpec is the link shortener's spec part.
func stagesSpec() specPart {
	return specPart{Spec: answers.SpecBody{Outcome: "A link shortener: links with slugs that redirect and count clicks.", Glossary: []string{"slug: the short key a link gets", "click: one redirect served"}, RulesOff: []string{}},
		Summary: "The foundation first, then links and redirects, then the acceptance tests."}
}

// stagesCriteria is the link shortener's criteria part: two tests in
// internal/links and the invariant over every package.
func stagesCriteria() criteriaPart {
	return criteriaPart{Criteria: []answers.Criterion{
		{ID: "links_crud", Kind: "test", Promise: "A link made through the API is kept.", Claim: "a link created through the API is stored", Inputs: "POST /api/links with a url", Expected: "201 and the row in the store", Suite: "internal/links", Name: "TestCreateLink"},
		{ID: "redirect_302", Kind: "test", Promise: "A short link sends its visitor on.", Claim: "a slug redirects", Inputs: "GET /abc", Expected: "302", Suite: "internal/links", Name: "TestRedirect"},
		{ID: "all_green", Kind: "invariant", Promise: "The existing tests stay green.", Suite: "./..."},
	}}
}

// stagesFile files part of step on t-plan as its session does.
func (w *world) stagesFile(step string, part any) (plans.PlanResult, error) {
	w.t.Helper()
	raw, err := json.Marshal(part)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.filePart("t-plan", step, raw)
}

// stagesStored is t-plan's revision n (0: the newest) decoded, with its number.
func (w *world) stagesStored(n int) (plans.Plan, int) {
	w.t.Helper()
	rev, ok, err := w.pg.PlanRevision(context.Background(), "t-plan", n)
	if err != nil || !ok {
		w.t.Fatalf("PlanRevision(%d) = %v, %v; want a stored revision", n, ok, err)
	}
	var p plans.Plan
	if err := json.Unmarshal(rev.Plan, &p); err != nil {
		w.t.Fatal(err)
	}
	return p, rev.Revision
}

// stagesCardTask makes plan t-plan's card key a task of revision 1, in
// status, merged as merge when merge is set, on issue n.
func (w *world) stagesCardTask(key string, n int64, status, merge string) kernel.Task {
	w.t.Helper()
	task := w.create(kernel.Task{ID: "t-" + key, PlanKey: key, IssueNumber: n, Status: status, MergeCommit: merge, PlanRevision: 1, BudgetEUR: 2,
		Objective: "Card " + key + "\n\nBuild " + key + ".", Kind: "agent", Track: policy.TrackDirect, Source: kernel.SourcePlan, Parent: "t-plan",
		Repository: repo, SHA: "abc123"})
	if merge != "" {
		if err := w.pg.SetTaskMergeCommit(context.Background(), task.ID, merge); err != nil {
			w.t.Fatal(err)
		}
		task.MergeCommit = merge
	}
	return task
}

// stagesMergeFirstStage makes the four cards of the first stage merged
// tasks.
func (w *world) stagesMergeFirstStage() {
	w.t.Helper()
	for i, k := range []string{"foundation", "links-api", "redirects", "integration"} {
		w.stagesCardTask(k, int64(10+i), "done", "m-"+k)
	}
}

// stagesConfirm answers revision's confirmation as the writers' confirm.
func (w *world) stagesConfirm(revision int) {
	w.t.Helper()
	idx, ok, err := w.pg.ConfirmationIndex(context.Background(), "t-plan", revision)
	if err != nil {
		t := w.t
		t.Fatal(err)
	}
	if !ok {
		return
	}
	if err := w.pg.AnswerPlanQuestion(context.Background(), "t-plan", revision, idx, plans.DecisionConfirm, "", "alice"); err != nil {
		w.t.Fatal(err)
	}
}

// stagesMergeByKeys marks the plan's cards of keys done and merged: the
// filing names each card's task after its key's hash, not its key.
func (w *world) stagesMergeByKeys(keys []string) {
	w.t.Helper()
	for _, k := range keys {
		if _, err := w.pg.DB().ExecContext(context.Background(),
			`UPDATE tasks SET status = 'done', merge_commit = $2, finished_at = now() WHERE parent_task = 't-plan' AND plan_key = $1`, k, "m-"+k); err != nil {
			w.t.Fatal(err)
		}
	}
}

// stagesCardMap is card as its answer carries it, without factoryd's stamps.
func stagesCardMap(t *testing.T, c any) map[string]any {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if d, ok := c.(draftCard); ok {
		m["brief"] = d.Brief
	}
	return m
}

// cardsStepWorld is a world whose running plan t-plan holds the link
// shortener's spec and criteria, its run at the cards step, before run
// once t-plan exists.
func cardsStepWorld(t *testing.T, before func(*world)) *world {
	t.Helper()
	w := stagesStart(t, before)
	for _, f := range []struct {
		step string
		part any
	}{{stagesStepSpec, stagesSpec()}, {stagesStepCrit, stagesCriteria()}} {
		if res, err := w.stagesFile(f.step, f.part); err != nil || len(res.Findings) > 0 {
			t.Fatalf("%s: %+v, %v", f.step, res, err)
		}
	}
	return w
}
