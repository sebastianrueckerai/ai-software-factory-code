package digest_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A case names its request by the request's id however its facts decode
// the number: a resource request's case as its merge and criteria
// siblings do, so an id of a million matches as it reads.
func TestACaseNamesItsRequestByItsID(t *testing.T) {
	q := factoryd.ApprovalRequest{ID: 1000000, Kind: factoryd.ApprovalResource}
	for _, id := range []any{int64(1000000), float64(1000000)} {
		if !factoryd.RequestAnswers(q, factoryd.Case{Kind: factoryd.CaseKind(factoryd.ApprovalResource), Facts: map[string]any{"approval": id}}) {
			t.Errorf("a resource case of approval %v does not name request 1000000", id)
		}
	}
	if factoryd.RequestAnswers(q, factoryd.Case{Kind: factoryd.CaseKind(factoryd.ApprovalResource), Facts: map[string]any{"approval": float64(7)}}) {
		t.Error("a resource case of approval 7 names request 1000000")
	}
}

// A plan request is answered by the plan cases of its own revision, read
// from the case's facts or its state key: a case of another revision and a
// case that names none answer no request.
func TestAPlanRequestIsAnsweredByItsRevisionsCases(t *testing.T) {
	q := factoryd.ApprovalRequest{ID: 4, Kind: factoryd.ApprovalPlan, Spec: []byte(`{"revision":2}`)}
	for _, tc := range []struct {
		name string
		c    factoryd.Case
		want bool
	}{
		{"a question whose facts name the revision", factoryd.Case{Kind: factoryd.CasePlanQuestion, Facts: map[string]any{"revision": 2.0}}, true},
		{"a confirmation whose state key names the revision", factoryd.Case{Kind: factoryd.CasePlanConfirmation, StateKey: "b2@r2"}, true},
		{"a question of the revision before", factoryd.Case{Kind: factoryd.CasePlanQuestion, Facts: map[string]any{"revision": 1.0}}, false},
		{"a question that names no revision", factoryd.Case{Kind: factoryd.CasePlanQuestion, StateKey: "a1"}, false},
	} {
		if got := factoryd.RequestAnswers(q, tc.c); got != tc.want {
			t.Errorf("%s: RequestAnswers = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// A plan case whose facts name no revision sorts by its state key's
// revision: the newest revision's facts-less question reads first, its
// confirmation after it, and the older revision's question last.
func TestAFactslessPlanCaseSortsInItsKeysRevision(t *testing.T) {
	live := []factoryd.Case{
		{ID: 7, Kind: factoryd.CasePlanConfirmation, StateKey: "b2@r2", Status: factoryd.CaseAtHuman, TaskID: cardID, Facts: map[string]any{"revision": 2.0, "index": 3.0}},
		{ID: 8, Kind: factoryd.CasePlanQuestion, StateKey: "a1@r2", Status: factoryd.CaseAtHuman, TaskID: cardID},
		{ID: 9, Kind: factoryd.CasePlanQuestion, StateKey: "c3@r1", Status: factoryd.CaseAtHuman, TaskID: cardID, Facts: map[string]any{"revision": 1.0, "index": 1.0}},
	}
	var got []int64
	for _, c := range factoryd.CardCases(factoryd.BoardTask{Task: kernel.Task{ID: cardID, Status: "running"}}, live) {
		got = append(got, c.ID)
	}
	if want := []int64{8, 7, 9}; !slices.Equal(got, want) {
		t.Errorf("the plan's cases read %v, want %v", got, want)
	}
}

// A plan case whose facts name no revision and no index takes both from its
// state key and its ask's place among the questions. An ask that matches none
// takes the first open question; a confirmation of no question and a case of
// another revision stay as they are.
func TestAFactslessPlanCaseTakesItsQuestionsSlot(t *testing.T) {
	plan := factoryd.ApprovalRequest{ID: 4, TaskID: cardID, Kind: factoryd.ApprovalPlan, Spec: []byte(`{"revision":2}`)}
	request := factoryd.Request{ApprovalRequest: plan, PlanSpec: factoryd.PlanSpec{Revision: 2},
		PlanQuestions: []factoryd.PlanQuestion{{Text: "Which store?", Choices: []string{"Postgres", "SQLite"}, Recommended: "Postgres"}, {Text: "Who may read  the feed?"}}}
	card := factoryd.BoardTask{Task: kernel.Task{ID: cardID, Status: "running"}}
	page := func(c factoryd.Case) factoryd.CardPage {
		t.Helper()
		c.ID, c.TaskID, c.Status = 1, cardID, factoryd.CaseAtHuman
		pages := factoryd.CardPages(card, []factoryd.Case{c}, nil, []factoryd.ApprovalRequest{plan}, func(factoryd.ApprovalRequest) factoryd.Request { return request })
		if len(pages) != 1 {
			t.Fatalf("a plan case shows %d pages, want 1", len(pages))
		}
		return pages[0]
	}
	got := page(factoryd.Case{Kind: factoryd.CasePlanQuestion, StateKey: "a1@r2", Problem: "Who may read the feed?"}).Case
	if factoryd.FactInt(got, "revision") != 2 || factoryd.FactInt(got, "index") != 2 || got.Facts["choices"] != nil {
		t.Errorf("the second question's case holds %v, want revision 2, index 2 and no choices", got.Facts)
	}
	got = page(factoryd.Case{Kind: factoryd.CasePlanQuestion, StateKey: "b2@r2", Problem: "Which store?"}).Case
	if choices, _ := got.Facts["choices"].([]any); factoryd.FactInt(got, "index") != 1 || len(choices) != 2 || choices[0] != "Postgres" || got.Facts["recommended"] != "Postgres" {
		t.Errorf("the first question's case holds %v, want index 1, its two choices and Postgres recommended", got.Facts)
	}
	got = page(factoryd.Case{Kind: factoryd.CasePlanQuestion, StateKey: "c3@r2", Problem: "Which region?"}).Case
	if choices, _ := got.Facts["choices"].([]any); got.Problem != "Which store?" || factoryd.FactInt(got, "revision") != 2 || factoryd.FactInt(got, "index") != 1 || len(choices) != 2 {
		t.Errorf("an ask of no question: the case asks %q with %v, want the first open question, index 1 with its two choices", got.Problem, got.Facts)
	}
	for name, c := range map[string]factoryd.Case{
		"a confirmation of no question": {Kind: factoryd.CasePlanConfirmation, StateKey: "c3@r2", Problem: "Does the plan match?"},
		"another revision":              {Kind: factoryd.CasePlanQuestion, StateKey: "d4@r1", Problem: "Which store?"},
	} {
		got := page(c).Case
		if factoryd.FactInt(got, "index") != 0 || got.Facts["choices"] != nil || got.Problem != c.Problem {
			t.Errorf("%s: the case asks %q with %v, want it as it is", name, got.Problem, got.Facts)
		}
	}
}
