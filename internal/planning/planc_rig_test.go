package planning_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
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
			plancCard("foundation", factoryd.RoleFoundation, "Foundation of layout", nil, []string{"cmd/server", "internal/"}, factoryd.PlanItem{Criterion: "all_green", Text: "go test ./... passes with TestEndToEndHealth"}),
			plancCard("links-api", factoryd.RoleFeature, "Links API", nil, []string{"internal/links"}, factoryd.PlanItem{Criterion: "links_crud", Text: "POST /api/links answers 201"}),
			plancCard("redirects", factoryd.RoleFeature, "Redirects", []string{"links-api"}, []string{"internal/links"}, factoryd.PlanItem{Criterion: "redirect_302", Text: "GET /abc answers 302"}),
			plancCard("integration", factoryd.RoleIntegration, "Integration through acceptance tests", nil, []string{"acceptance/", "internal/links"},
				factoryd.PlanItem{Criterion: "all_green", Text: "go test ./... passes"},
				factoryd.PlanItem{Criterion: "links_crud", Text: "TestCreateLink in internal/links: POST /api/links: 201"},
				factoryd.PlanItem{Criterion: "redirect_302", Text: "TestRedirect in internal/links: GET /abc: 302"}),
		},
	}
}

// plancCliCard is a fifth card, a feature after the spine.
func plancCliCard() factoryd.PlanCard {
	return plancCard("cli", factoryd.RoleFeature, "Add a command line", nil, []string{"cmd/cli"}, factoryd.PlanItem{Criterion: "links_crud", Text: "TestCLICreate in cmd/cli exits 0"})
}

// plancWithCli is p with the cli card before its integration card.
func plancWithCli(p factoryd.Plan) factoryd.Plan {
	p.Cards = slices.Insert(slices.Clone(p.Cards), 3, plancCliCard())
	return p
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

// plancCliKey is the key of the fifth card.
const plancCliKey = "cli"

// plancPolicy makes the world's runner run under v.
func (w *world) plancPolicy(v policy.Version) {
	w.t.Helper()
	w.version = v
	w.cfg.Policy = func() policy.Version { return v }
	w.cfg.PolicyVersion = func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil }
	w.plancBuild()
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

// plancBrowser is the world's policy with linkshort's browser image pinned.
func (w *world) plancBrowser() {
	w.t.Helper()
	v := w.version
	name, c, _ := v.ProjectOf(repo)
	c.Images = map[string]policy.ImagePin{"browser": {Digest: "sha256:" + strings.Repeat("b", 64), Key: "k-927695707916775c36d611ff", Tools: []string{"chromium"}}}
	v.Projects[name] = c
	w.plancPolicy(v)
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
	detail := map[string]any{"origin": factoryd.ReplanPerson, "by": "ana", "comment": comment, "revision": revision}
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

// plancStepFails fails the next puts of task's timeline that append step.
type plancStepFails struct {
	objects.ObjectStore
	task, step string
	fails      int
}

func (s *plancStepFails) Put(ctx context.Context, key string, body []byte) error {
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	var last struct{ Step string }
	if s.fails > 0 && key == "sessions/"+s.task+"/timeline.jsonl" && json.Unmarshal([]byte(lines[len(lines)-1]), &last) == nil && last.Step == s.step {
		s.fails--
		return errors.New("the object store is down")
	}
	return s.ObjectStore.Put(ctx, key, body)
}

// plancTimelineReads counts the reads of each task's timeline.
type plancTimelineReads struct {
	objects.ObjectStore
	mu sync.Mutex
	n  map[string]int
}

func (o *plancTimelineReads) Get(ctx context.Context, key string) ([]byte, error) {
	if id, ok := strings.CutSuffix(strings.TrimPrefix(key, "sessions/"), "/timeline.jsonl"); ok {
		o.mu.Lock()
		o.n[id]++
		o.mu.Unlock()
	}
	return o.ObjectStore.Get(ctx, key)
}

// plancRevisionReads counts the plan revision reads by number (0: the newest).
type plancRevisionReads struct {
	*factoryd.PGStore
	mu sync.Mutex
	n  map[int]int
}

func (s *plancRevisionReads) PlanRevision(ctx context.Context, id string, n int) (factoryd.PlanRevision, bool, error) {
	s.mu.Lock()
	s.n[n]++
	s.mu.Unlock()
	return s.PGStore.PlanRevision(ctx, id, n)
}

// plancReplanEnded is whether the plan's replan was ended by its replanned
// step: no replan is pending then.
func (w *world) plancReplanEnded() bool {
	w.t.Helper()
	b, err := w.objects.Get(context.Background(), "sessions/"+plancTask+"/timeline.jsonl")
	if err != nil {
		w.t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		var l struct{ Step string }
		if json.Unmarshal([]byte(lines[i]), &l) != nil {
			continue
		}
		switch l.Step {
		case "replanned":
			return true
		case "replan":
			return false
		}
	}
	return true
}

// plancComments are the comments on issue n.
func (w *world) plancComments(n int64) []string {
	var out []string
	for _, c := range w.f.Issue(repo, n).Comments {
		out = append(out, c.Body)
	}
	return out
}
