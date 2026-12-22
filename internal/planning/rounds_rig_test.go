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
	roundsStepSpec   = "planner-spec"
	roundsStepCrit   = "planner-criteria"
	roundsStepCards  = "planner-cards"
	roundsStepReplan = "planner-replan"
	roundsReplanStep = "replan"
)

// draftCard is a card as the planner stores it: its row through put_card,
// which is what it marshals to, and its brief through write_brief.
type draftCard struct {
	answers.Card
	Brief string `json:"-"`
}

// roundsCard is an answer card that works on criterion and depends on deps.
func roundsCard(key, role, criterion string, deps ...string) draftCard {
	dir := "internal/" + key
	if key == "links-api" || key == "redirects" {
		dir = "internal/links"
	}
	return draftCard{Card: answers.Card{Key: key, Role: role, Title: "Card " + key, Why: "So the plan's feature gets built.",
		Summary:   "It builds the card's part of the plan. Its acceptance tests check it.",
		DependsOn: deps, Directories: []string{dir},
		Acceptance: []answers.Item{{Criterion: criterion, Text: "TestOf" + key + " in " + dir + ": it works"}}}, Brief: "Build " + key + "."}
}

func roundsIntegration() draftCard {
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
func roundsFoundation() draftCard {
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

// roundsFirstPath files the first path's three parts, edit changing each
// as a JSON object first. It stops at the first refusal: the step and its
// result.
func (w *world) roundsFirstPath(edit func(step string, part map[string]any)) (string, plans.PlanResult) {
	w.t.Helper()
	t := w.t
	cards := []map[string]any{roundsCardMap(t, roundsFoundation()), roundsCardMap(t, roundsCard("links-api", "feature", "links_crud")),
		roundsCardMap(t, roundsCard("redirects", "feature", "redirect_302", "links-api"))}
	for _, f := range []struct {
		step string
		part any
	}{
		{roundsStepSpec, roundsSpec()},
		{roundsStepCrit, roundsCriteria()},
		{roundsStepCards, map[string]any{"outline": []string{"click stats", "the acceptance tests"}, "cards": cards}},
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

// roundsSpec is the link shortener's spec part.
func roundsSpec() specPart {
	return specPart{Spec: answers.SpecBody{Outcome: "A link shortener: links with slugs that redirect and count clicks.", Glossary: []string{"slug: the short key a link gets", "click: one redirect served"}, RulesOff: []string{}},
		Summary: "The foundation first, then links and redirects, then the acceptance tests."}
}

// roundsCriteria is the link shortener's criteria part: two tests in
// internal/links and the invariant over every package.
func roundsCriteria() criteriaPart {
	return criteriaPart{Criteria: []answers.Criterion{
		{ID: "links_crud", Kind: "test", Promise: "A link made through the API is kept.", Claim: "a link created through the API is stored", Inputs: "POST /api/links with a url", Expected: "201 and the row in the store", Suite: "internal/links", Name: "TestCreateLink"},
		{ID: "redirect_302", Kind: "test", Promise: "A short link sends its visitor on.", Claim: "a slug redirects", Inputs: "GET /abc", Expected: "302", Suite: "internal/links", Name: "TestRedirect"},
		{ID: "all_green", Kind: "invariant", Promise: "The existing tests stay green.", Suite: "./..."},
	}}
}

// roundsFile files part of step on t-plan as its session does.
func (w *world) roundsFile(step string, part any) (plans.PlanResult, error) {
	w.t.Helper()
	raw, err := json.Marshal(part)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.filePart("t-plan", step, raw)
}

// roundsStored is t-plan's revision n (0: the newest) decoded, with its number.
func (w *world) roundsStored(n int) (plans.Plan, int) {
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

// roundsCardTask makes plan t-plan's card key a task of revision 1, in
// status, merged as merge when merge is set, on issue n.
func (w *world) roundsCardTask(key string, n int64, status, merge string) kernel.Task {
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

// roundsMergeFirstRound makes the three cards of round 1 merged tasks.
func (w *world) roundsMergeFirstRound() {
	w.t.Helper()
	for i, k := range []string{"foundation", "links-api", "redirects"} {
		w.roundsCardTask(k, int64(10+i), "done", "m-"+k)
	}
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
	if err := w.pg.AnswerPlanQuestion(context.Background(), "t-plan", revision, idx, plans.DecisionConfirm, "", "alice"); err != nil {
		w.t.Fatal(err)
	}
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

// roundsCardMap is card as its answer carries it, without factoryd's stamps.
func roundsCardMap(t *testing.T, c any) map[string]any {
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
	w := roundsStart(t, before)
	for _, f := range []struct {
		step string
		part any
	}{{roundsStepSpec, roundsSpec()}, {roundsStepCrit, roundsCriteria()}} {
		if res, err := w.roundsFile(f.step, f.part); err != nil || len(res.Findings) > 0 {
			t.Fatalf("%s: %+v, %v", f.step, res, err)
		}
	}
	return w
}
