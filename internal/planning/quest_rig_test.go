package planning_test

import (
	"context"
	"encoding/json"

	"net/http"
	"net/http/httptest"

	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/fakemodel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// questPlan is a three-card plan with the foundation and the integration
// card, as the fixture shape asks.
func questPlan() factoryd.Plan {
	return factoryd.Plan{
		Spec:    &factoryd.Spec{Outcome: "A link shortener: links with slugs that redirect and count clicks.", Glossary: []string{"slug: the short key a link gets", "click: one redirect served"}},
		Summary: "The foundation first, then links and redirects, then the acceptance tests.",
		Criteria: []factoryd.PlanCriterion{
			{ID: "links_crud", Kind: factoryd.CriterionTest, Promise: "A link made through the API is kept.", Claim: "a link created through the API is stored", Inputs: "POST /api/links with a url", Expected: "201 and the row in the store", Suite: "internal/links", Name: "TestCreateLink"},
			{ID: "redirect_302", Kind: factoryd.CriterionTest, Promise: "A short link sends its visitor on.", Claim: "a slug redirects", Inputs: "GET /abc", Expected: "302", Suite: "internal/links", Name: "TestRedirect"},
			{ID: "all_green", Kind: factoryd.CriterionInvariant, Promise: "The existing tests stay green.", Suite: "./..."},
		},
		Cards: []factoryd.PlanCard{
			{Key: "foundation", Role: kernel.RoleFoundation, Title: "Foundation of layout, contract and schema", Why: "So every card builds on one layout and one contract.",
				Summary: "It lays out the server, the store and one end-to-end test. The test passes on the empty server.", Brief: "Lay out cmd/server, the store and one end-to-end test.",
				Directories: []string{"cmd/server", "internal/"}, Acceptance: []factoryd.PlanItem{{Criterion: "all_green", Text: "go test ./... passes with TestEndToEndHealth"}}},
			{Key: "links-api", Role: kernel.RoleFeature, Title: "Links API", Why: "So a human can create, list and delete short links.",
				Summary: "It creates, lists and deletes links through the API. A test creates one.", Brief: "Create, list and delete links.",
				Directories: []string{"internal/links"}, Acceptance: []factoryd.PlanItem{{Criterion: "links_crud", Text: "POST /api/links answers 201"}}},
			{Key: "redirects", Role: kernel.RoleFeature, Title: "Redirects and clicks", Why: "So a short link takes its visitor to the long one.",
				Summary: "A slug answers 302 and counts a click. A test follows one redirect.", Brief: "GET /<slug> answers 302 and counts a click.",
				DependsOn: []string{"links-api"}, Directories: []string{"internal/links"}, Acceptance: []factoryd.PlanItem{{Criterion: "redirect_302", Text: "GET /abc answers 302"}}},
			{Key: "integration", Role: kernel.RoleIntegration, Title: "Integration through acceptance tests", Why: "So the plan's criteria hold end to end.",
				Summary: "It turns A1 to A9 into tests under acceptance/. They pass against the built service.", Brief: "Turn A1 to A9 into acceptance/ tests.",
				Directories: []string{"acceptance/", "internal/links"}, Acceptance: []factoryd.PlanItem{
					{Criterion: "all_green", Text: "go test ./... passes"},
					{Criterion: "links_crud", Text: "TestCreateLink in internal/links: POST /api/links with a url: 201 and the row in the store"},
					{Criterion: "redirect_302", Text: "TestRedirect in internal/links: GET /abc: 302"},
				}},
		},
	}
}

// questQuestions are two open questions, of two and three choices.
func questQuestions() []factoryd.PlanQuestion {
	return []factoryd.PlanQuestion{
		{Text: "How often does the checker probe a site?", Choices: []string{"60 seconds", "5 minutes", "1 hour"}, Recommended: "60 seconds",
			Grounds: "a minute catches an outage soon enough", Changes: []string{"A probe a minute.", "A probe every five minutes.", "A probe an hour."}},
		{Text: "How long are the results kept?", Choices: []string{"7 days", "30 days"}, Recommended: "30 days",
			Grounds: "a month shows a trend", Changes: []string{"A week of history.", "A month of history."}},
	}
}

// questParts is the parts of plan p a first filing's three steps take, by step.
func questParts(t *testing.T, p factoryd.Plan) map[string]json.RawMessage {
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
		delete(c, "brief_unchecked")
	}
	all["cards"], _ = json.Marshal(cards)
	pick := func(keys ...string) json.RawMessage {
		m := map[string]json.RawMessage{}
		for _, k := range keys {
			if v, ok := all[k]; ok {
				m[k] = v
			}
		}
		out, _ := json.Marshal(m)
		return out
	}
	return map[string]json.RawMessage{
		"planner-replan":   pick("spec", "summary", "outline", "criteria", "cards", "questions"),
		"planner-spec":     pick("spec", "summary"),
		"planner-criteria": pick("criteria"),
		"planner-cards":    pick("outline", "cards", "questions"),
	}
}

// questTask stores the running plan card t-plan on issue 1 of the project,
// with its empty timeline.
func questTask(w *world) kernel.Task {
	w.t.Helper()
	questClean(w)
	for i, name := range []string{factoryd.LabelAgent, factoryd.LabelHuman, "plan", "state/queued", "state/running", "state/done", "state/failed", "state/waiting-human", "state/closed", "state/waiting-agent"} {
		w.f.Repo("linkshort/linkshort").Labels = append(w.f.Repo("linkshort/linkshort").Labels, forgetest.Label{ID: int64(100 + i), Name: name})
	}
	w.f.AddIssue("linkshort/linkshort", "alice", "Link shortener", "Build a link shortener.")
	if err := w.objects.Put(context.Background(), "sessions/t-plan/timeline.jsonl", []byte("\n")); err != nil {
		w.t.Fatal(err)
	}
	questBuild(w)
	return w.create(kernel.Task{ID: "t-plan", Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: "linkshort/linkshort",
		IssueNumber: 1, Author: "alice", AuthorWriter: true, Priority: 2, BudgetEUR: 2, Objective: "Link shortener\n\nBuild a link shortener."})
}

// questFile files p through the three parts of the first path, as a
// planner's sessions file them, and returns the first refusal or the stored
// revision.
func questFile(w *world, p factoryd.Plan) (factoryd.PlanResult, error) {
	w.t.Helper()
	parts := questParts(w.t, p)
	questRun(w)
	var res factoryd.PlanResult
	steps := []string{"planner-spec", "planner-criteria", "planner-cards"}
	if _, ok, err := w.pg.PlanRevision(context.Background(), "t-plan", 0); err != nil {
		w.t.Fatal(err)
	} else if ok {
		steps = []string{"planner-replan"}
	}
	for _, step := range steps {
		var err error
		if res, err = w.runner.FilePart(context.Background(), "t-plan", step, parts[step]); err != nil || len(res.Findings) > 0 {
			return res, err
		}
	}
	return res, nil
}

// questFiled files p as revision 1 of t-plan and runs RequestPlan on it.
func questRequest(w *world, p factoryd.Plan) factoryd.PlanRef {
	w.t.Helper()
	questTask(w)
	if res, err := questFile(w, p); err != nil || len(res.Findings) > 0 || res.Revision != 1 {
		w.t.Fatalf("filing: %+v (%v)", res, err)
	}
	var ref factoryd.PlanRef
	if err := w.activity(factoryd.ActivityRequestPlan, &ref, "t-plan", 1, int64(7)); err != nil {
		w.t.Fatal(err)
	}
	return ref
}

// questClean empties the approval requests, which the shared rig's truncate
// leaves, so a test finds only its own.
func questClean(w *world) {
	w.t.Helper()
	if _, err := w.pg.DB().ExecContext(context.Background(), `TRUNCATE approval_requests RESTART IDENTITY`); err != nil {
		w.t.Fatal(err)
	}
}

// questRun puts a waiting plan t-plan back to running, as the planner's
// next session finds it.
func questRun(w *world) {
	w.t.Helper()
	if _, err := w.pg.DB().ExecContext(context.Background(), `UPDATE tasks SET status = 'running' WHERE id = 't-plan' AND status = 'waiting-human'`); err != nil {
		w.t.Fatal(err)
	}
}

// questBuild makes the runner of the world's configuration with the
// completion that ends a card.
func questBuild(w *world) {
	w.t.Helper()
	done := &factoryd.Completion{Store: w.pg, Forgejo: w.fj, LiteLLM: litellmKeys(w.t)}
	gw := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		var body struct {
			Stream bool `json:"stream"`
			Tools  []struct {
				Function struct{ Name string } `json:"function"`
			} `json:"tools"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		tool := ""
		if len(body.Tools) > 0 {
			tool = body.Tools[0].Function.Name
		}
		fakemodel.Answer(rw, body.Stream, 1, tool, map[string]any{"several": false}, "")
	}))
	w.t.Cleanup(gw.Close)
	r, err := factoryd.NewRunner(w.cfg, w.pg, w.kubeC, w.fj, done, w.objects,
		&factoryd.SupervisorModel{GatewayURL: gw.URL, Budget: worker.TokenBudget{AnswerTokens: w.cfg.AnswerTokens, HeadroomTokens: w.cfg.HeadroomTokens}})
	if err != nil {
		w.t.Fatal(err)
	}
	w.runner = r
}
