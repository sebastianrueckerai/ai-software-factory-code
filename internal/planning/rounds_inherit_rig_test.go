package planning_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// roundsContinuing is a world whose plan t-plan filed the foundation, the
// ui and the integration cards (the ui card closed, with the raises of
// its own replan), and whose cut's replan of the plan waits for its
// planner: the run's path is the replan.
func roundsContinuing(t *testing.T, ceiling float64) *world {
	t.Helper()
	edit := func(step string, part map[string]any) {
		if step != roundsStepCards {
			return
		}
		cards := part["cards"].([]any)
		ui := roundsCardMap(t, roundsCard("ui", "feature", "links_crud"))
		delete(part, "outline")
		part["cards"] = append([]any{cards[0], ui}, append(cards[1:], roundsCardMap(t, roundsIntegration()))...)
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
	if len(ref.Filed) != 5 {
		w.t.Fatalf("the children: %+v, want four cards", ref)
	}
	cards := w.cardsByKey()
	ui := cards["ui"]
	if _, err := w.pg.DB().ExecContext(context.Background(),
		`UPDATE tasks SET status = 'closed', finished_at = now(), ceiling_eur = $2, raised_sessions = 1, raised_time_s = 1800, issue_number = 31 WHERE id = $1`,
		ui.ID, ceiling); err != nil {
		w.t.Fatal(err)
	}
	w.roundsMergeByKeys([]string{"foundation", "integration"})
	w.roundsSet("t-plan", "running")
	if err := w.runner.Timeline().Append(context.Background(), "t-plan", roundsReplanStep,
		map[string]any{"origin": kernel.ReplanCut, "card": "t-plan", "work": "the half", "revision": 1}); err != nil {
		w.t.Fatal(err)
	}
	return w
}

// roundsContinueFromUi files the replan whose ui2 card continues the ui
// card, and answers whether it filed.
func (w *world) roundsContinueFromUi(t *testing.T, dirs []string) kernel.Task {
	t.Helper()
	w.t.Helper()
	rev, _ := w.roundsStored(0)
	a := answers.ReplanAnswer{Spec: answers.SpecBody{Outcome: rev.Spec.Outcome, Glossary: rev.Spec.Glossary}, Summary: rev.Summary}
	for _, c := range rev.Criteria {
		a.Criteria = append(a.Criteria, answers.Criterion{ID: c.ID, Kind: string(c.Kind), Promise: c.Promise, Claim: c.Claim, Inputs: c.Inputs, Expected: c.Expected, Suite: c.Suite, Name: c.Name})
	}
	for _, c := range rev.Cards {
		if c.Key == "ui" || c.Role == kernel.RoleIntegration {
			continue
		}
		var items []answers.Item
		for _, it := range c.Acceptance {
			items = append(items, answers.Item{Criterion: it.Criterion, Text: it.Text})
		}
		a.Cards = append(a.Cards, answers.Card{Key: c.Key, Role: string(c.Role), Title: c.Title, Why: c.Why, Summary: c.Summary, Brief: c.Brief,
			Directories: c.Directories, DependsOn: c.DependsOn, Acceptance: items})
	}
	a.Cards = append(a.Cards,
		answers.Card{
			Key: "ui2", Role: "feature", Title: "UI again", Why: "So the ui gets finished.", Brief: "Finish the ui.",
			Summary: "It finishes the ui. A test renders the page.", Directories: dirs,
			Acceptance: []answers.Item{{Criterion: "links_crud", Text: "TestCreateLink in internal/links: POST /api/links: 201"}},
			From:       "ui",
		},
		// the merged integration card is left out: a new one checks the
		// whole feature again
		answers.Card{
			Key: "checks-again", Role: "integration", Title: "Checks again", Why: "So the plan's criteria hold end to end.",
			Summary: "It turns the criteria into tests.", Brief: "Turn the criteria into tests.",
			Directories: []string{"acceptance/", "internal/links"}, Acceptance: []answers.Item{
				{Criterion: "all_green", Text: "go test ./... passes"},
				{Criterion: "links_crud", Text: "TestCreateLink in internal/links: POST /api/links: 201"},
				{Criterion: "redirect_302", Text: "TestRedirect in internal/links: GET /abc: 302"},
			},
		})
	g := roundsNewGateway([]string{`{"several": false}`}, nil, 0)
	w.roundsWithCompletionSupervisor(&factoryd.SupervisorModel{GatewayURL: g.srv.URL, Budget: worker.TokenBudget{AnswerTokens: 1000, HeadroomTokens: 8000}})
	res, err := w.roundsFile(roundsStepReplan, a)
	if err != nil || res.Revision != 2 || len(res.Findings) != 0 {
		w.t.Fatalf("the replan's filing: %+v, %v; want revision 2", res, err)
	}
	w.roundsConfirm(2)
	ref, err := w.roundsRequest(2)
	if err != nil {
		w.t.Fatal(err)
	}
	if len(ref.Refused) != 0 {
		w.t.Fatalf("the filing refused: %q", ref.Refused)
	}
	cards := w.cardsByKey()
	ui2, ok := cards["ui2"]
	if !ok {
		w.t.Fatalf("the cards %+v, want ui2 filed", keysOf(cards))
	}
	return ui2
}

func keysOf(cards map[string]kernel.Task) []string {
	var out []string
	for k := range cards {
		out = append(out, k)
	}
	return out
}
