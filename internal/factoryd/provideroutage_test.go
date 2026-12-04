package factoryd

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Hand-derived for the asks of cards #12 and #14 of sf/acme, which the
// provider's wait took at 10:00: at 10:10 the pass files no card, at 10:17
// one card on the project's repository, asking at once, its face naming
// the 17 minutes, the provider's last words and the two cards; a second
// pass files none. A call on big allowed at 10:18, read at 10:19, gives
// both steps a due at 10:54 with their cases' wakes and a case_climbed row
// each, and closes the card with the call's time: one issue filed, one
// closed.
func TestProviderOutageCards(t *testing.T) {
	words := func(at time.Time) string { return (Moment{At: at.UTC(), Layout: LayoutWords}).Words() }
	ctx := context.Background()
	forgejo, fj := newAlertForgejo(t)
	runner, _, store := newTestRunner(t, Task{ID: "t-1", Kind: "agent", Status: "running", Objective: "x", Repository: "sf/acme", IssueNumber: 12,
		Track: policy.TrackDirect, Size: "small", BudgetEUR: 3}, newFakeKube(), &fakeObjectStore{})
	runner.forgejo = forgejo
	store.projects = []Project{{Name: "acme", Repository: "sf/acme", MergeRule: "human", Agents: "coder"}}
	if err := store.CreateTask(ctx, Task{ID: "t-2", Kind: "agent", Status: "running", Objective: "y", Repository: "sf/acme", IssueNumber: 14,
		Track: policy.TrackDirect, Size: "small", BudgetEUR: 3}); err != nil {
		t.Fatal(err)
	}
	var cases []Case
	for _, taskID := range []string{"t-1", "t-2"} {
		c, _, err := store.OpenCase(ctx, Case{TaskID: taskID, Repository: "sf/acme", Kind: CaseOther, StateKey: taskID, Problem: "open problem of " + taskID})
		if err != nil {
			t.Fatal(err)
		}
		due := time.Now().Add(35 * time.Minute)
		if _, err := store.StartRungStep(ctx, CaseStep{CaseID: c.ID, Rung: 2, Actor: ChatUser, Outcome: StepInProgress, DueAt: &due}); err != nil {
			t.Fatal(err)
		}
		cases = append(cases, c)
	}
	if err := runner.WaitOnProvider(ctx, []int64{cases[0].ID, cases[1].ID}, "status 429: rate limited"); err != nil {
		t.Fatal(err)
	}
	stepIDs := []int64{store.caseSteps[cases[0].ID][0].ID, store.caseSteps[cases[1].ID][0].ID}
	since := store.waitingSince[stepIDs[0]]
	now := since.Add(10 * time.Minute)
	cards := &ProviderOutageCards{Runner: runner, Now: func() time.Time { return now }}
	if err := cards.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fj.issues) != 0 {
		t.Fatalf("ten minutes in the pass filed %q, want no card before the bound", fj.issues)
	}
	for range 2 {
		now = since.Add(17 * time.Minute)
		if err := cards.Check(ctx); err != nil {
			t.Fatalf("Check at seventeen minutes: %v", err)
		}
	}
	if len(fj.issues) != 1 || !slices.Equal(fj.repos, []string{"sf/acme"}) {
		t.Fatalf("issues %q on %q, want one on sf/acme", fj.issues, fj.repos)
	}
	open, err := store.ProviderOutageCards(ctx)
	if err != nil || len(open) != 1 || open[0].Status != "waiting-human" || open[0].Source != SourceProviderOutage || open[0].Kind != "human" {
		t.Fatalf("cards = %+v, %v; want one provider outage card waiting on the human", open, err)
	}
	card := open[0]
	asked := askedQuestion(t, store, card.ID)
	want := HumanQuestion{
		Ask:      "The model provider refuses the project agent's calls. Check the provider.",
		Why:      "While the provider refuses its calls, no stopped card of the project is judged, so the asks that wait on it come to you through this card alone.",
		Choices:  []QuestionChoice{{AnswerNoted, "Noted"}, {AnswerPark, "Not now"}},
		Happened: "The model provider refused the project agent's calls for 17 minutes; 2 asks wait on it.",
		Waits:    "The asks that wait on the provider come to you through this card alone, and are judged when it answers again.",
		Info: "The model provider has refused or not answered the project agent's calls since " + words(since) +
			", 17 minutes now. Its last words: status 429: rate limited\n\n2 asks of #12 and #14 wait on the provider and are judged when it answers again. " +
			"When a call on the big model class answers again, this card closes itself and those asks go to the factory agent at once. No agent works this card.",
		Moments: Moments{{At: since.UTC(), Layout: LayoutWords}},
	}
	if !reflect.DeepEqual(asked, want) {
		t.Fatalf("the ask = %+v, want %+v", asked, want)
	}

	answered := since.Add(18 * time.Minute)
	store.answeredCalls = append(store.answeredCalls, fakeCall{alias: policy.Big, at: answered})
	now = since.Add(19 * time.Minute)
	if err := cards.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := store.Task(ctx, card.ID); got.Status != "done" {
		t.Fatalf("after big answered the card is %s, want done", got.Status)
	}
	if got := closeComments(t, store, card.ID); !slices.Equal(got, []string{"A call on the big model class answered at " + words(answered) +
		", so the asks that waited go to the factory agent again. The card closes."}) || !slices.Equal(fj.closed, []int64{card.IssueNumber}) {
		t.Fatalf("close comments %q, closed %v, card #%d", got, fj.closed, card.IssueNumber)
	}
	for i, c := range cases {
		steps, err := store.CaseSteps(ctx, c.ID)
		if err != nil || len(steps) != 1 || steps[0].DueAt == nil || !steps[0].DueAt.Equal(now.Add(35*time.Minute)) || !store.waitingSince[stepIDs[i]].IsZero() {
			t.Fatalf("case %d steps %+v, waiting since %v; want its step due at %s and no wait", c.ID, steps, store.waitingSince[stepIDs[i]], now.Add(35*time.Minute))
		}
		live := store.cases[slices.IndexFunc(store.cases, func(o Case) bool { return o.ID == c.ID })]
		if live.NextWakeAt == nil || !live.NextWakeAt.Equal(now.Add(35*time.Minute)) {
			t.Fatalf("case %d wakes at %v, want %s", c.ID, live.NextWakeAt, now.Add(35*time.Minute))
		}
		if !slices.ContainsFunc(store.events, func(e Event) bool {
			return e.TaskID == c.TaskID && e.Kind == EventCaseClimbed && e.Detail["case_id"] == c.ID
		}) {
			t.Fatalf("card %s has no case_climbed row for case %d: %+v", c.TaskID, c.ID, store.events)
		}
	}
}
