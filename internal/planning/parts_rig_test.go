package planning_test

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// partsWorld is a world holding running plan task t-plan on issue 1 and
// the empty timeline its run starts from.
func partsWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.create(kernel.Task{ID: "t-plan", Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: repo,
		SHA: "abc123", IssueNumber: 1, Author: "alice", AuthorWriter: true, RequiredCapabilities: []string{"planner"}, BudgetEUR: 5,
		Objective: "Link shortener\n\nBuild a link shortener."})
	if _, err := w.fj.EnsureLabels(context.Background(), "linkshort", "linkshort", factoryd.BootLabels); err != nil {
		t.Fatal(err)
	}
	w.f.AddIssue(repo, "alice", "Link shortener", "Build a link shortener.")
	if err := w.objects.Put(context.Background(), "sessions/t-plan/timeline.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	return w
}

// planParts are the three answers of a first path: file_spec, file_criteria
// and file_cards.
type planParts struct {
	spec     answers.SpecAnswer
	criteria answers.CriteriaAnswer
	cards    answers.CardsAnswer
}

// linkPlan is a sound first-path plan of four cards: the foundation, links-api,
// redirects (after links-api) and the integration card, with two test
// criteria and one invariant, every criterion cited by the card that works on it.
func linkPlan() planParts {
	return planParts{
		spec: answers.SpecAnswer{
			Spec:    answers.SpecBody{Outcome: "A link shortener: links with slugs that redirect and count clicks.", Glossary: []string{"slug: the short key a link gets"}},
			Summary: "The foundation first, then links and redirects, then the acceptance tests.",
		},
		criteria: answers.CriteriaAnswer{Criteria: []answers.Criterion{
			{ID: "links_crud", Kind: "test", Promise: "A link made through the API is kept.", Claim: "a link created through the API is stored", Inputs: "POST /api/links with a url", Expected: "201 and the row in the store", Suite: "internal/links", Name: "TestCreateLink"},
			{ID: "redirect_302", Kind: "test", Promise: "A short link sends its visitor on.", Claim: "a slug redirects", Inputs: "GET /abc", Expected: "302", Suite: "internal/links", Name: "TestRedirect"},
			{ID: "all_green", Kind: "invariant", Promise: "The existing tests stay green.", Suite: "./..."},
		}},
		cards: answers.CardsAnswer{Cards: []answers.Card{
			{Key: "foundation", Role: "foundation", Title: "Foundation of layout, contract and schema", Why: "So every card builds on one layout and one contract.",
				Summary: "It lays out the server, the store and one end-to-end test. The test passes on the empty server.", Brief: "Lay out cmd/server, the store and one end-to-end test.",
				Directories: []string{"cmd/server", "internal/"}, Acceptance: []answers.Item{{Criterion: "all_green", Text: "go test ./... passes with TestEndToEndHealth"}}},
			{Key: "links-api", Role: "feature", Title: "Links API", Why: "So a human can create, list and delete short links.",
				Summary: "It creates, lists and deletes links through the API. A test creates one.", Brief: "Create, list and delete links.",
				Directories: []string{"internal/links"}, Acceptance: []answers.Item{{Criterion: "links_crud", Text: "POST /api/links answers 201"}}},
			{Key: "redirects", Role: "feature", Title: "Redirects and clicks", Why: "So a short link takes its visitor to the long one.",
				Summary: "A slug answers 302 and counts a click. A test follows one redirect.", Brief: "GET /<slug> answers 302 and counts a click.",
				DependsOn: []string{"links-api"}, Directories: []string{"internal/links"}, Acceptance: []answers.Item{{Criterion: "redirect_302", Text: "GET /abc answers 302"}}},
			{Key: "integration", Role: "integration", Title: "Integration through acceptance tests", Why: "So the plan's criteria hold end to end.",
				Summary: "It turns A1 to A9 into tests under acceptance/. They pass against the built service.", Brief: "Turn A1 to A9 into acceptance/ tests.",
				Directories: []string{"acceptance/", "internal/links"}, Acceptance: []answers.Item{
					{Criterion: "all_green", Text: "go test ./... passes"},
					{Criterion: "links_crud", Text: "TestCreateLink in internal/links: POST /api/links with a url: 201 and the row in the store"},
					{Criterion: "redirect_302", Text: "TestRedirect in internal/links: GET /abc: 302"},
				}},
		}},
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The planner steps of a first path.
const (
	stepSpec     = "planner-spec"
	stepCriteria = "planner-criteria"
	stepCards    = "planner-cards"
	stepReplan   = "planner-replan"
)

// filePart files part as the session of step does.
func (w *world) filePart(step string, part any) (factoryd.PlanResult, error) {
	w.t.Helper()
	raw, ok := part.(json.RawMessage)
	if !ok {
		raw = mustJSON(w.t, part)
	}
	return w.runner.FilePart(context.Background(), "t-plan", step, raw)
}

// fileFirstPath files a whole first path and returns the last result.
func (w *world) fileFirstPath(p planParts) factoryd.PlanResult {
	w.t.Helper()
	var res factoryd.PlanResult
	for _, f := range []struct {
		step string
		part any
	}{{stepSpec, p.spec}, {stepCriteria, p.criteria}, {stepCards, p.cards}} {
		var err error
		if res, err = w.filePart(f.step, f.part); err != nil || len(res.Findings) != 0 {
			w.t.Fatalf("%s: %+v, %v", f.step, res, err)
		}
	}
	return res
}

// storedPlan is the newest stored revision of t-plan, decoded.
func (w *world) storedPlan() (factoryd.Plan, int) {
	w.t.Helper()
	rev, ok, err := w.pg.PlanRevision(context.Background(), "t-plan", 0)
	if err != nil || !ok {
		w.t.Fatalf("PlanRevision = %v, %v; want a stored revision", ok, err)
	}
	var p factoryd.Plan
	if err := json.Unmarshal(rev.Plan, &p); err != nil {
		w.t.Fatal(err)
	}
	return p, rev.Revision
}

// heldSteps are the steps whose part t-plan's draft holds, sorted.
func (w *world) heldSteps() []string {
	w.t.Helper()
	d, ok, err := w.pg.PlanDraft(context.Background(), "t-plan")
	if err != nil {
		w.t.Fatal(err)
	}
	if !ok {
		return nil
	}
	var parts map[string]json.RawMessage
	if err := json.Unmarshal(d.Plan, &parts); err != nil {
		w.t.Fatal(err)
	}
	return slices.Sorted(maps.Keys(parts))
}

// setIntegration changes the fixture policy's plan shape to hold an
// integration card, or none, and rebuilds the runner under it.
func (w *world) setIntegration(on bool) {
	w.t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		w.t.Fatal(err)
	}
	f := "processes/spec.yaml"
	old := "integration: true"
	if !on {
		files[f] = []byte(strings.Replace(string(files[f]), old, "integration: false", 1))
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		w.t.Fatal(err)
	}
	v, _, err := w.pg.RecordPolicy(context.Background(), "parts", tree)
	if err != nil {
		w.t.Fatal(err)
	}
	w.cfg.Policy = func() policy.Version { return v }
	w.cfg.PolicyVersion = func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil }
	w.build()
}

// askOnly has plan revision 1 asked: its questions and the confirmation.
func (w *world) askOnly() factoryd.PlanRef {
	w.t.Helper()
	var ref factoryd.PlanRef
	if err := w.activity("RequestPlan", &ref, "t-plan", 1, w.version.ID); err != nil || ref.Revision != 1 || len(ref.Filed) != 0 {
		w.t.Fatalf("RequestPlan = %+v, %v; want revision 1 asked, nothing filed", ref, err)
	}
	return ref
}

// confirmAt confirms revision 1 at question idx and files its cards, which
// it returns by plan key.
func (w *world) confirmAt(idx int) map[string]kernel.Task {
	w.t.Helper()
	ctx := context.Background()
	if err := w.pg.AnswerPlanQuestion(ctx, "t-plan", 1, idx, factoryd.DecisionConfirm, "", "sebastian"); err != nil {
		w.t.Fatal(err)
	}
	var ref factoryd.PlanRef
	if err := w.activity("RequestPlan", &ref, "t-plan", 1, w.version.ID); err != nil || !ref.Confirmed || len(ref.Filed) == 0 {
		w.t.Fatalf("RequestPlan after the confirmation = %+v, %v; want the cards filed", ref, err)
	}
	cards, err := w.pg.PlanCards(ctx, "t-plan")
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]kernel.Task{}
	for _, c := range cards {
		out[c.PlanKey] = c
	}
	return out
}

// confirmAndFile asks a plan without questions, confirms it and files its cards.
func (w *world) confirmAndFile() map[string]kernel.Task {
	w.t.Helper()
	w.askOnly()
	return w.confirmAt(1)
}
