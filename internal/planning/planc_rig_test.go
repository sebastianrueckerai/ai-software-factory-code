package planning_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const plancTask = "t-plan"

func plancCard(key, role, title string, deps []string, dirs []string, items ...factoryd.PlanItem) factoryd.PlanCard {
	return factoryd.PlanCard{Key: key, Role: role, Title: title, Why: "So the plan's feature gets built.",
		Summary: "It builds the card's part of the plan. Its acceptance tests check it.", Brief: title + ".",
		DependsOn: deps, Directories: dirs, Acceptance: items}
}

// plancPlan is a valid plan of four cards: foundation, links-api, redirects
// (after links-api) and integration, with the criteria they cite.
func plancPlan() factoryd.Plan {
	return factoryd.Plan{
		Spec:    &factoryd.Spec{Outcome: "A link shortener: links with slugs that redirect.", Glossary: []string{"slug: the short key a link gets"}},
		Summary: "Foundation, then links and redirects, then the acceptance tests.",
		Criteria: []factoryd.PlanCriterion{
			{ID: "links_crud", Kind: factoryd.CriterionTest, Promise: "A link made through the API is kept.", Claim: "a link is stored", Inputs: "POST /api/links", Expected: "201", Suite: "internal/links", Name: "TestCreateLink"},
			{ID: "redirect_302", Kind: factoryd.CriterionTest, Promise: "A short link sends its visitor on.", Claim: "a slug redirects", Inputs: "GET /abc", Expected: "302", Suite: "internal/links", Name: "TestRedirect"},
			{ID: "all_green", Kind: factoryd.CriterionInvariant, Promise: "The existing tests stay green.", Suite: "./..."},
		},
		Cards: []factoryd.PlanCard{
			plancCard("foundation", kernel.RoleFoundation, "Foundation of layout", nil, []string{"cmd/server", "internal/"}, factoryd.PlanItem{Criterion: "all_green", Text: "go test ./... passes with TestEndToEndHealth"}),
			plancCard("links-api", kernel.RoleFeature, "Links API", nil, []string{"internal/links"}, factoryd.PlanItem{Criterion: "links_crud", Text: "POST /api/links answers 201"}),
			plancCard("redirects", kernel.RoleFeature, "Redirects", []string{"links-api"}, []string{"internal/links"}, factoryd.PlanItem{Criterion: "redirect_302", Text: "GET /abc answers 302"}),
			plancCard("integration", kernel.RoleIntegration, "Integration through acceptance tests", nil, []string{"acceptance/", "internal/links"},
				factoryd.PlanItem{Criterion: "all_green", Text: "go test ./... passes"},
				factoryd.PlanItem{Criterion: "links_crud", Text: "TestCreateLink in internal/links: POST /api/links: 201"},
				factoryd.PlanItem{Criterion: "redirect_302", Text: "TestRedirect in internal/links: GET /abc: 302"}),
		},
	}
}

// plancWorld is a world holding the running plan card t-plan on issue 1 of
// linkshort.
func plancWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.plancBuild()
	if _, err := w.fj.EnsureLabels(context.Background(), "linkshort", "linkshort", factoryd.ProjectIssueLabels(policy.Tracks{})); err != nil {
		t.Fatal(err)
	}
	w.f.AddIssue(repo, "alice", "Link shortener", "Build a link shortener.")
	w.create(kernel.Task{ID: plancTask, Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: repo,
		IssueNumber: 1, Author: "alice", AuthorWriter: true, Priority: 2, Objective: "Link shortener\n\nBuild a link shortener."})
	return w
}

// plancParts are the filings a first path takes of p, in order: the keys of
// each step's answer, the cards without factoryd's stamps.
func plancParts(t *testing.T, p factoryd.Plan, steps ...string) []json.RawMessage {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	var cards []map[string]json.RawMessage
	if err := json.Unmarshal(all["cards"], &cards); err != nil {
		t.Fatal(err)
	}
	for _, c := range cards {
		delete(c, "round")
		delete(c, "companions")
	}
	all["cards"], _ = json.Marshal(cards)
	var out []json.RawMessage
	for _, step := range steps {
		keys := map[string][]string{
			"planner-spec":     {"spec", "summary", "questions"},
			"planner-criteria": {"criteria"},
			"planner-cards":    {"outline", "cards", "questions"},
			"planner-replan":   {"spec", "summary", "outline", "criteria", "cards", "questions"},
		}[step]
		part := map[string]json.RawMessage{}
		for _, k := range keys {
			if v, ok := all[k]; ok {
				part[k] = v
			}
		}
		b, _ := json.Marshal(part)
		out = append(out, b)
	}
	return out
}

// plancFile files p on a first path (spec, criteria, cards) and returns the
// last filing's result.
func (w *world) plancFile(p factoryd.Plan) (factoryd.PlanResult, error) {
	w.t.Helper()
	steps := []string{"planner-spec", "planner-criteria", "planner-cards"}
	return w.plancFileSteps(p, steps...)
}

func (w *world) plancFileSteps(p factoryd.Plan, steps ...string) (factoryd.PlanResult, error) {
	w.t.Helper()
	var res factoryd.PlanResult
	for i, part := range plancParts(w.t, p, steps...) {
		var err error
		if res, err = w.runner.FilePart(context.Background(), plancTask, steps[i], part); err != nil || len(res.Findings) > 0 {
			return res, err
		}
	}
	return res, nil
}

// plancRequest runs RequestPlan of a revision under version 7.
func (w *world) plancRequest(revision int) (factoryd.PlanRef, error) {
	var ref factoryd.PlanRef
	err := w.activity(factoryd.ActivityRequestPlan, &ref, plancTask, revision, w.version.ID)
	return ref, err
}

// plancConfirm is the writers' confirm of revision's spec.
func (w *world) plancConfirm(revision int) {
	w.t.Helper()
	ctx := context.Background()
	idx, _, err := w.pg.PutPlanConfirmation(ctx, plancTask, revision, factoryd.PlanQuestion{Text: "Confirmation of the spec"})
	if err != nil {
		w.t.Fatal(err)
	}
	if err := w.pg.AnswerPlanQuestion(ctx, plancTask, revision, idx, factoryd.DecisionConfirm, "", "alice"); err != nil {
		w.t.Fatal(err)
	}
}

// plancBuild rebuilds the runner with a completion, which a replan that
// stops running cards ends them with.
func (w *world) plancBuild() { w.plancBuildOver(w.pg, w.objects) }

// plancBuildOver is plancBuild over a store and an object store the test wraps.
func (w *world) plancBuildOver(store factoryd.Store, objs objects.ObjectStore) {
	w.t.Helper()
	r, err := factoryd.NewRunner(w.cfg, store, w.kubeC, w.fj, &factoryd.Completion{Store: w.pg, Forgejo: w.fj, LiteLLM: litellmKeys(w.t)}, objs, &factoryd.SupervisorModel{})
	if err != nil {
		w.t.Fatal(err)
	}
	w.runner = r
}

// plancCards are the plan's filed cards, by key.
func (w *world) plancCards() map[string]kernel.Task {
	w.t.Helper()
	cards, err := w.pg.PlanCards(context.Background(), plancTask)
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]kernel.Task{}
	for _, c := range cards {
		out[c.PlanKey] = c
	}
	return out
}

// plancSet changes the columns of task id by the SET clause set.
func (w *world) plancSet(id, set string, args ...any) {
	w.t.Helper()
	if _, err := w.pg.DB().ExecContext(context.Background(), "UPDATE tasks SET "+set+" WHERE id = $1", append([]any{id}, args...)...); err != nil {
		w.t.Fatal(err)
	}
}

// plancReplan records a person's replan of revision on the plan's timeline.
func (w *world) plancReplan(revision int, comment string, extra map[string]any) {
	w.t.Helper()
	detail := map[string]any{"origin": kernel.ReplanPerson, "by": "ana", "comment": comment, "revision": revision}
	for k, v := range extra {
		detail[k] = v
	}
	tl := &factoryd.Timeline{Objects: w.objects}
	if err := tl.Append(context.Background(), plancTask, "replan", detail); err != nil {
		w.t.Fatal(err)
	}
}

// plancFileReplan files p under the pending replan: a take-off first, through
// the revert step, when p names cards to take off main.
func (w *world) plancFileReplan(p factoryd.Plan) (factoryd.PlanResult, error) {
	w.t.Helper()
	ctx := context.Background()
	if len(p.TakeOffMain) > 0 {
		var cards []map[string]string
		for _, k := range p.TakeOffMain {
			cards = append(cards, map[string]string{"key": k, "reason": p.TakeOffReasons[k]})
		}
		part, _ := json.Marshal(map[string]any{"cards": cards})
		if res, err := w.runner.FilePart(ctx, plancTask, "planner-revert", part); err != nil || len(res.Findings) > 0 {
			return res, err
		}
	}
	return w.plancFileSteps(p, "planner-replan")
}

// plancFiled files p as revision 1 and its cards, the plan task running on.
func (w *world) plancFiled(p factoryd.Plan) factoryd.PlanRef {
	w.t.Helper()
	if res, err := w.plancFile(p); err != nil || res.Revision != 1 || len(res.Findings) != 0 {
		w.t.Fatalf("revision 1: %+v, %v", res, err)
	}
	w.plancConfirm(1)
	ref, err := w.plancRequest(1)
	if err != nil {
		w.t.Fatal(err)
	}
	return ref
}
