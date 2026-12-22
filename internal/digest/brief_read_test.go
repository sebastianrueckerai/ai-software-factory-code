package digest_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const readDone = "I narrowed the refusal to plans with criteria. TestCloseRefusal covers both."

// readPlan is the seeded plan of three cards: the foundation k1, the feature k2 that depends on it, and the integration card k3.
func readPlan() plans.Plan {
	return plans.Plan{Summary: "The foundation narrows the refusal, the feature proves the parks, the integration card walks the head to its merge.",
		Spec: &plans.Spec{Outcome: "A settled park stays settled after a restart.", Glossary: []string{"park: a card that waits for a human", "settled: answered and closed"}},
		Criteria: []plans.PlanCriterion{
			{ID: "park_settled", Kind: plans.CriterionTest, Claim: "A settled park stays settled.", Suite: "./acceptance", Name: "TestParkSettled"},
			{ID: "all_green", Kind: plans.CriterionInvariant, Suite: "./..."},
		},
		Cards: []plans.PlanCard{
			{Key: "k1", Role: kernel.RoleFoundation, Title: "Narrow the close refusal", Brief: "Narrow the refusal."},
			{Key: "k2", Role: kernel.RoleFeature, Title: "Prove that settled parks stay settled", Why: "A park that wakes again asks a human twice.",
				Summary: "Tests under acceptance/ restart the factory and read the park.", Section: "docs/plan.md#parks",
				Brief: "Write the restart test for a settled park.", Directories: []string{"acceptance"},
				FollowUps:  []answers.FollowUp{{What: "count the parks it settles", Card: "k3"}, {What: "a card the plan dropped", Card: "k9"}},
				Acceptance: []plans.PlanItem{{Criterion: "park_settled", Text: "TestParkSettled passes after a restart"}}},
			{Key: "k3", Role: kernel.RoleIntegration, Title: "Walk the head to its merge press", Brief: "Walk it."},
		}}
}

func readRevision(t *testing.T, s *factoryd.PGStore, id string, p plans.Plan) int {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	rev, err := s.AddPlanRevision(t.Context(), id, raw, hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	return rev
}

func readCreate(t *testing.T, s *factoryd.PGStore, tasks ...kernel.Task) {
	t.Helper()
	for _, c := range tasks {
		if err := s.CreateTask(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
}

// readSeed stores plan t-bp (#1947, "criteria gate") with readPlan as its revision, its three cards (#2100 done with its agent's
// summary, #2101 and #2102 queued), their dependencies, one question answered and the decided confirmation.
func readSeed(t *testing.T, s *factoryd.PGStore) (plan kernel.Task, cards []kernel.Task) {
	t.Helper()
	ctx := t.Context()
	p := readPlan()
	plan = kernel.Task{ID: "t-bp", Kind: "agent", Status: "running", Track: policy.TrackPlan, Repository: "sf/code", IssueNumber: 1947, PlanName: "criteria gate",
		Objective: "Re-cut the criteria gate\n\nThe merge press runs the gate.", Why: "The gate never ran on a real change.", Author: "controller", AuthorWriter: true, BudgetEUR: 5}
	readCreate(t, s, plan)
	if err := s.SetPlanName(ctx, plan.ID, plan.PlanName); err != nil {
		t.Fatal(err)
	}
	rev := readRevision(t, s, plan.ID, p)
	if _, err := s.PutPlanQuestions(ctx, plan.ID, rev, []plans.PlanQuestion{{Text: "Does a park expire after a day?", Choices: []string{"yes", "no"}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AnswerPlanQuestions(ctx, plan.ID, rev, []factoryd.PlanAnswer{{Idx: 1, Text: "No, it stays settled until a human answers."}}, "sebastian"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AppendPlanQuestion(ctx, plan.ID, rev, plans.PlanQuestion{Text: "Confirm the plan?", Kind: plans.QuestionConfirmation}); err != nil {
		t.Fatal(err)
	}
	if err := s.AnswerPlanQuestions(ctx, plan.ID, rev, []factoryd.PlanAnswer{{Idx: 2, Decision: plans.DecisionConfirm}}, "sebastian"); err != nil {
		t.Fatal(err)
	}
	for i, c := range p.Cards {
		var deps []plans.Dependency
		if i > 0 {
			deps = []plans.Dependency{{Issue: 2100, Key: "k1"}}
		}
		card := kernel.Task{ID: "t-k" + c.Key[1:], Kind: "agent", Status: "queued", Track: policy.TrackDirect, Repository: "sf/code", IssueNumber: int64(2100 + i),
			Source: kernel.SourcePlan, Parent: plan.ID, PlanKey: c.Key, Objective: c.Title + "\n\n" + factoryd.CardBody(c, p.Criteria, "plan #1947", i+1, 3, "controller", deps, ""),
			Why: c.Why, Summary: c.Summary, Author: "controller", AuthorWriter: true, BudgetEUR: 2}
		if i == 0 {
			card.Status = "done"
		}
		readCreate(t, s, card)
		cards = append(cards, card)
	}
	if err := s.SetAgentSummary(ctx, cards[0].ID, readDone); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTaskDeps(ctx, cards[1].ID, []string{cards[0].ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddTaskDeps(ctx, cards[2].ID, []string{cards[0].ID, cards[1].ID}); err != nil {
		t.Fatal(err)
	}
	return plan, cards
}

// readReads reads a real store whose parents are the parent cards it reads for a card, whatever it holds.
type readReads struct {
	*factoryd.PGStore
	parents map[string]string
}

func (r readReads) Task(ctx context.Context, id string) (kernel.Task, bool, error) {
	t, ok, err := r.PGStore.Task(ctx, id)
	if p, bent := r.parents[id]; bent {
		t.Parent = p
	}
	return t, ok, err
}

// The brief of a plan's second card holds its place in the plan, the plan's outcome, its cards and what a human answered, and from
// the card's own place the criteria its acceptance cites, the cards it depends on and what they delivered.
func TestCardBriefOfAPlanChild(t *testing.T) {
	s := factorydtest.Store(t, "digest")
	_, cards := readSeed(t, s)
	got, err := s.CardBrief(t.Context(), cards[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	p := readPlan()
	if got.Text.Title != "Prove that settled parks stay settled" || got.Text.Why != "A park that wakes again asks a human twice." ||
		got.Text.Summary != "Tests under acceptance/ restart the factory and read the park." || !strings.Contains(got.Text.Body, "Write the restart test for a settled park.") {
		t.Errorf("text = %+v", got.Text)
	}
	k1 := factoryd.CardRef{Issue: 2100, Title: "Narrow the close refusal", State: "done"}
	k3 := factoryd.CardRef{Issue: 2102, Title: "Walk the head to its merge press", State: "queued"}
	if !reflect.DeepEqual(got.Acceptance, p.Cards[1].Acceptance) {
		t.Errorf("acceptance = %+v", got.Acceptance)
	}
	if !reflect.DeepEqual(got.Criteria, p.Criteria[:1]) {
		t.Errorf("criteria = %+v, want the one the item cites", got.Criteria)
	}
	if want := []factoryd.CardRef{k1}; !reflect.DeepEqual(got.DependsOn, want) {
		t.Errorf("depends on = %+v, want %+v", got.DependsOn, want)
	}
	if want := []factoryd.DeliveredCard{{Card: k1, Summary: readDone}}; !reflect.DeepEqual(got.Delivered, want) {
		t.Errorf("delivered = %+v, want %+v", got.Delivered, want)
	}
	want := &factoryd.BriefPlan{Task: "t-bp", Issue: 1947, Name: "criteria gate", Key: "k2", Role: kernel.RoleFeature, Index: 2, Of: 3,
		Outcome: "A settled park stays settled after a restart.", Glossary: []string{"park: a card that waits for a human", "settled: answered and closed"},
		Summary: p.Summary, Section: "docs/plan.md#parks",
		Brief:     brief.Text{Title: "Re-cut the criteria gate", Why: "The gate never ran on a real change.", Body: "The merge press runs the gate."},
		Cards:     []factoryd.CardRef{k1, {Issue: 2101, Title: "Prove that settled parks stay settled", State: "queued"}, k3},
		FollowUps: []factoryd.FollowUpRef{{What: "count the parks it settles", Card: k3}},
		Answers:   []factoryd.AnsweredQuestion{{Question: "Does a park expire after a day?", Answer: "No, it stays settled until a human answers."}}}
	if !reflect.DeepEqual(got.Plan, want) {
		t.Errorf("plan = %+v\nwant %+v", got.Plan, want)
	}

	left, err := s.CardBrief(t.Context(), cards[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []factoryd.FollowUpRef{{What: "count the parks it settles", Card: factoryd.CardRef{Issue: 2101, Title: "Prove that settled parks stay settled", State: "queued"}}}; !reflect.DeepEqual(left.Plan.LeftHere, want) {
		t.Errorf("work left to the integration card = %+v, want %+v", left.Plan.LeftHere, want)
	}
}

// A card of no plan reads no plan: a parent chain that holds no revision, one that ends at a card the store does not hold, and one
// that turns on itself.
func TestACardOfNoPlanReadsNoPlan(t *testing.T) {
	s := factorydtest.Store(t, "digest")
	readCreate(t, s, kernel.Task{ID: "t-q", Track: policy.TrackDirect, Objective: "Q"}, kernel.Task{ID: "t-p", Track: policy.TrackDirect, Parent: "t-q", Objective: "P"})
	for name, reads := range map[string]readReads{
		"no revision": {PGStore: s},
		"no parent":   {PGStore: s, parents: map[string]string{"t-q": "t-nowhere"}},
		"a turn":      {PGStore: s, parents: map[string]string{"t-q": "t-p"}},
	} {
		b, err := factoryd.ReadCardBrief(t.Context(), reads, "t-p")
		if err != nil || b.Plan != nil {
			t.Errorf("%s: plan %+v, %v; want none", name, b.Plan, err)
		}
	}
}

// The gateway's read of a session's brief answers the card's text as its agent reads it, and refuses a body that names no
// card and a card the store does not hold.
func TestTheBriefDoorAnswersTheAgentsText(t *testing.T) {
	s := factorydtest.Store(t, "digest")
	_, cards := readSeed(t, s)
	h := factoryd.CardBriefHandler(s)
	rr := briefServe(h, http.MethodPost, "/internal/brief", `{"task_id":"`+cards[1].ID+`"}`)
	var got struct{ Text string }
	if err := json.Unmarshal(rr.Body.Bytes(), &got); rr.Code != http.StatusOK || err != nil {
		t.Fatalf("the brief = %d %s (%v)", rr.Code, rr.Body, err)
	}
	for _, want := range []string{"Prove that settled parks stay settled\n\n", "A park that wakes again asks a human twice.",
		"Write the restart test for a settled park.", "#2100 Narrow the close refusal (done):\n" + readDone} {
		if !strings.Contains(got.Text, want) {
			t.Errorf("the brief's text lacks %q:\n%s", want, got.Text)
		}
	}
	for body, code := range map[string]int{`{}`: http.StatusBadRequest, `{"task_id":"t-gone"}`: http.StatusNotFound} {
		if rr := briefServe(h, http.MethodPost, "/internal/brief", body); rr.Code != code {
			t.Errorf("%s = %d, want %d", body, rr.Code, code)
		}
	}
}
