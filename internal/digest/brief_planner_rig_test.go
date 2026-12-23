package digest_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const briefPlanID = "t-plan"

// briefPlanner is plan t-plan running on project plans (process spec, documents in sf/docs) before its first revision, its
// spec confirmed. Its repository and its documents repository sit on the world's Forgejo.
type briefPlanner struct {
	*digestWorld
}

// briefNewPlanner builds the planner world.
func briefNewPlanner(t *testing.T) *briefPlanner {
	t.Helper()
	g := bareDigest(t, 0)
	g.setTree(func(tr *policy.Tree) {
		tr.Projects["plans"] = policy.ProjectConfig{Repository: "sf/plans", Process: "spec", Objects: policy.ObjectsFactory, Chat: &policy.ChatConfig{DocRepo: "sf/docs"}}
		tr.Document.Labels = map[string]policy.LabelStep{policy.PurposeIntentCheck: {}}
	})
	g.fj.AddOrg("sf", g.fj.BotUser)
	g.fj.AddRepo("sf/plans", map[string]string{"README.md": "plans\n"})
	g.fj.AddRepo("sf/docs", nil)
	briefLabels(g, "plans")
	briefDependencies(g)
	g.fj.AddIssue("sf/plans", "alice", "Link shortener", "Build a link shortener.")
	g.task(kernel.Task{ID: briefPlanID, Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: "sf/plans", IssueNumber: 1,
		Author: "alice", AuthorWriter: true, Priority: 2, RequiredCapabilities: []string{"planner"}, BudgetEUR: 2,
		Objective: "Link shortener\n\nBuild a link shortener."})
	g.lineOf(briefPlanID, g.at(0), "session_start", map[string]any{"session": "s-1", "model": "factory/small", "attempt": 1})
	// the intent check's label door finds every revision inside what was asked
	inside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"choice": policy.IntentInside, "p": 0.99})
	}))
	t.Cleanup(inside.Close)
	g.r = briefRunner(g, &briefWorkflows{}, &factoryd.SupervisorModel{GatewayURL: inside.URL})
	return &briefPlanner{digestWorld: g}
}

// briefPart is the part of plan p that step's tool takes: the plan's keys the step holds, a card without the stamps the factory adds,
// the integration card's acceptance items among them.
func briefPart(t *testing.T, step string, p plans.Plan) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	part := map[string]any{}
	for _, k := range map[string][]string{
		"planner-spec":     {"spec", "summary", "questions"},
		"planner-criteria": {"criteria"},
		"planner-cards":    {"cards", "questions"},
	}[step] {
		raw, ok := all[k]
		if !ok {
			continue
		}
		if k == "cards" {
			var cards []map[string]json.RawMessage
			if err := json.Unmarshal(raw, &cards); err != nil {
				t.Fatal(err)
			}
			for _, c := range cards {
				if string(c["role"]) == `"integration"` {
					delete(c, "acceptance")
				}
				delete(c, "stage")
				delete(c, "companions")
				delete(c, "brief_unchecked")
			}
			part[k] = cards
			continue
		}
		part[k] = raw
	}
	out, err := json.Marshal(part)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// filePlanCard files the test plan with its links-api card under brief b through the first run's three steps, as
// the planner does: the findings of a refusal, else the card the plan's first revision files.
func (p *briefPlanner) filePlanCard(b brief.Text) (string, kernel.Task) {
	p.t.Helper()
	plan := briefPlan()
	for i := range plan.Cards {
		plan.Cards[i].Rung = "cheap" // a planner names every card's rung
	}
	c := &plan.Cards[1]
	c.Title, c.Why, c.Summary = b.Title, b.Why, b.Summary
	var res plans.PlanResult
	for _, step := range []string{"planner-spec", "planner-criteria", "planner-cards"} {
		part := briefPart(p.t, step, plan)
		// each step puts its items, then hands the rest in
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(part, &fields); err != nil {
			p.t.Fatal(err)
		}
		var puts []json.RawMessage
		tool := policy.ToolPutCard
		switch step {
		case "planner-spec":
			spec := map[string]json.RawMessage{}
			if err := json.Unmarshal(fields["spec"], &spec); err != nil {
				p.t.Fatal(err)
			}
			spec["summary"] = fields["summary"]
			args, _ := json.Marshal(spec)
			puts, tool = []json.RawMessage{args}, policy.ToolPutSpec
			delete(fields, "spec")
			delete(fields, "summary")
		case "planner-criteria":
			if err := json.Unmarshal(fields["criteria"], &puts); err != nil {
				p.t.Fatal(err)
			}
			tool = policy.ToolPutCriterion
			delete(fields, "criteria")
		default:
			if err := json.Unmarshal(fields["cards"], &puts); err != nil {
				p.t.Fatal(err)
			}
			delete(fields, "cards")
		}
		for _, args := range puts {
			calls := []struct {
				tool string
				args json.RawMessage
			}{{tool, args}}
			// a card's row and its brief are stored by their own calls
			if tool == policy.ToolPutCard {
				var row map[string]json.RawMessage
				if err := json.Unmarshal(args, &row); err != nil {
					p.t.Fatal(err)
				}
				text, _ := json.Marshal(map[string]json.RawMessage{"key": row["key"], "text": row["brief"]})
				delete(row, "brief")
				calls[0].args, _ = json.Marshal(row)
				calls = append(calls, struct {
					tool string
					args json.RawMessage
				}{policy.ToolWriteBrief, text})
			}
			for _, c := range calls {
				put, err := p.r.FileAnswer(p.t.Context(), briefPlanID, c.tool, c.args)
				if err != nil || len(put.Findings) > 0 {
					p.t.Fatalf("%s: %+v, %v", c.tool, put, err)
				}
			}
		}
		part, _ = json.Marshal(fields)
		var err error
		if res, err = p.r.FilePart(p.t.Context(), briefPlanID, step, part); err != nil {
			p.t.Fatalf("%s: %v", step, err)
		}
		if len(res.Findings) > 0 {
			return strings.Join(res.Findings, "\n"), kernel.Task{}
		}
	}
	if res.Gate {
		if _, _, err := p.pg.AppendPlanQuestion(p.t.Context(), briefPlanID, res.Revision, plans.PlanQuestion{Text: "Confirmation of the spec", Kind: plans.QuestionConfirmation}); err != nil {
			p.t.Fatal(err)
		}
		if err := p.pg.AnswerPlanQuestions(p.t.Context(), briefPlanID, res.Revision, []factoryd.PlanAnswer{{Idx: 1, Decision: plans.DecisionConfirm}}, "alice"); err != nil {
			p.t.Fatal(err)
		}
	}
	ref, err := p.r.RequestPlan(p.t.Context(), briefPlanID, res.Revision, p.v.ID)
	if err != nil {
		p.t.Fatal(err)
	}
	if len(ref.Refused) > 0 {
		p.t.Fatalf("the plan's filing was refused: %v", ref.Refused)
	}
	cards, err := p.pg.PlanCards(p.t.Context(), briefPlanID)
	if err != nil {
		p.t.Fatal(err)
	}
	for _, c := range cards {
		if c.PlanKey == "links-api" {
			return "", c
		}
	}
	p.t.Fatal("the plan filed no links-api card")
	return "", kernel.Task{}
}

// briefPlan is a plan of a foundation, two feature cards and an integration card.
func briefPlan() plans.Plan {
	return plans.Plan{Spec: &plans.Spec{Outcome: "A link shortener: links with slugs that redirect and count clicks.",
		Glossary: []string{"slug: the short key a link gets", "click: one redirect served"}, RulesOff: []string{}},
		Summary: "The foundation first, then links and redirects, then the acceptance tests.", Criteria: []plans.PlanCriterion{
			{ID: "links_crud", Kind: plans.CriterionTest, Promise: "A link made through the API is kept.", Claim: "a link created through the API is stored", Inputs: "POST /api/links with a url", Expected: "201 and the row in the store", Suite: "internal/links", Name: "TestCreateLink"},
			{ID: "redirect_302", Kind: plans.CriterionTest, Promise: "A short link sends its visitor on.", Claim: "a slug redirects", Inputs: "GET /abc", Expected: "302", Suite: "internal/links", Name: "TestRedirect"},
			{ID: "all_green", Kind: plans.CriterionInvariant, Promise: "The existing tests stay green.", Suite: "./..."},
		}, Cards: []plans.PlanCard{
			{Key: "foundation", Role: kernel.RoleFoundation, Title: "Foundation of layout, contract and schema", Why: "So every card builds on one layout and one contract.",
				Summary: "It lays out the server, the store and one end-to-end test. The test passes on the empty server.", Brief: "Lay out cmd/server, the store and one end-to-end test.",
				Directories: []string{"cmd/server", "internal/"}, Acceptance: []plans.PlanItem{{Criterion: "all_green", Text: "go test ./... passes with TestEndToEndHealth"}}},
			{Key: "links-api", Role: kernel.RoleFeature, Title: "Links API", Why: "So a human can create, list and delete short links.",
				Summary: "It creates, lists and deletes links through the API. A test creates one.", Brief: "Create, list and delete links.",
				Directories: []string{"internal/links"}, Acceptance: []plans.PlanItem{{Criterion: "links_crud", Text: "POST /api/links answers 201"}}},
			{Key: "redirects", Role: kernel.RoleFeature, Title: "Redirects and clicks", Why: "So a short link takes its visitor to the long one.",
				Summary: "A slug answers 302 and counts a click. A test follows one redirect.", Brief: "GET /<slug> answers 302 and counts a click.",
				DependsOn: []string{"links-api"}, Directories: []string{"internal/links"}, Acceptance: []plans.PlanItem{{Criterion: "redirect_302", Text: "GET /abc answers 302"}}},
			{Key: "integration", Role: kernel.RoleIntegration, Title: "Integration through acceptance tests", Why: "So the plan's criteria hold end to end.",
				Summary: "It turns A1 to A9 into tests under acceptance/. They pass against the built service.", Brief: "Turn A1 to A9 into acceptance/ tests.",
				Directories: []string{"acceptance/", "internal/links"}, Acceptance: []plans.PlanItem{
					{Criterion: "all_green", Text: "go test ./... passes"},
					{Criterion: "links_crud", Text: "TestCreateLink in internal/links: POST /api/links with a url: 201 and the row in the store"},
					{Criterion: "redirect_302", Text: "TestRedirect in internal/links: GET /abc: 302"},
				}},
		}}
}
