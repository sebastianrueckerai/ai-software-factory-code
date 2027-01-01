package freeze_test

import (
	"context"
	"reflect"
	"slices"

	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/freeze"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// outage is the provider outage watcher over Postgres, the
// fake Forgejo with the project acme on sf/acme, and a clock the test sets.
type outage struct {
	t     *testing.T
	s     *factoryd.PGStore
	f     *forgetest.Forgejo
	cards *freeze.ProviderOutageCards
	now   time.Time
}

// rungAnswer is how long a rung may take to answer a case step in the
// rig's policy: the due a re-armed step gets.
const rungAnswer = 35 * time.Minute

func newOutage(t *testing.T) *outage {
	t.Helper()
	s := factorydtest.Store(t, "freeze")
	projects(t, s, "acme")
	f, fj := newForge(t, "sf/acme")
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	tree.Projects = map[string]policy.ProjectConfig{"acme": {Repository: "sf/acme"}}
	tree.Document.Waits.RungAnswer = rungAnswer
	v := policy.Version{ID: 1, Commit: "c1", Tree: tree}
	o := &outage{t: t, s: s, f: f}
	o.cards = &freeze.ProviderOutageCards{Store: &freeze.Store{PGStore: s}, Forgejo: fj, Timeline: timeline(t, s), Policy: func() policy.Version { return v }, Now: func() time.Time { return o.now }}
	return o
}

// ask stores running agent card id with issue n on sf/acme and a case
// whose rung-2 step is in progress, and answers the case.
func (o *outage) ask(id string, n int64) cases.Case {
	o.t.Helper()
	ctx := context.Background()
	create(o.t, o.s, kernel.Task{ID: id, Kind: "agent", Status: "running", Objective: "x", Repository: "sf/acme", IssueNumber: n,
		Track: policy.TrackDirect, BudgetEUR: 3})
	c, _, err := o.s.OpenCase(ctx, cases.Case{TaskID: id, Repository: "sf/acme", Kind: casekinds.CaseOther, StateKey: id, Problem: "open problem of " + id})
	if err != nil {
		o.t.Fatal(err)
	}
	due := time.Now().Add(rungAnswer)
	if _, err := o.s.StartRungStep(ctx, cases.CaseStep{CaseID: c.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepInProgress, DueAt: &due}); err != nil {
		o.t.Fatal(err)
	}
	return c
}

// step is case c's one step.
func (o *outage) step(c cases.Case) cases.CaseStep {
	o.t.Helper()
	steps, err := o.s.CaseSteps(context.Background(), c.ID)
	if err != nil || len(steps) != 1 {
		o.t.Fatalf("case %d steps = %+v, %v; want one", c.ID, steps, err)
	}
	return steps[0]
}

// wait puts each case's rung-2 step on the provider's wait with said
// and answers when the wait began, as the store wrote it.
func (o *outage) wait(said string, waiting ...cases.Case) time.Time {
	o.t.Helper()
	ctx := context.Background()
	for _, c := range waiting {
		if err := o.s.WaitCaseStep(ctx, o.step(c).ID, "waits on the model provider: "+said); err != nil {
			o.t.Fatal(err)
		}
	}
	waits, err := o.cards.Store.ProviderWaits(ctx)
	if err != nil || len(waits) == 0 {
		o.t.Fatalf("waits = %+v, %v", waits, err)
	}
	return waits[0].Since
}

// answer stores the gateway's audit row of a call on big it allowed at at.
func (o *outage) answer(at time.Time) {
	exec(o.t, o.s, `INSERT INTO audit (ts, task_id, decision, reason, model_alias) VALUES ($1, 'caller', 'allowed', '', $2)`, at, policy.Big)
}

func (o *outage) check(at time.Time) {
	o.t.Helper()
	o.now = at
	if err := o.cards.Check(context.Background()); err != nil {
		o.t.Fatalf("Check at %s: %v", at, err)
	}
}

func (o *outage) open() []kernel.Task {
	o.t.Helper()
	cards, err := o.cards.Store.ProviderOutageCards(context.Background())
	if err != nil {
		o.t.Fatal(err)
	}
	return slices.DeleteFunc(cards, func(c kernel.Task) bool { return c.Status != "waiting-human" })
}

func inWords(at time.Time) string {
	return (kernel.Moment{At: at.UTC(), Layout: kernel.LayoutWords}).Words()
}

// Two cards' asks wait on the provider from one moment: a pass ten minutes
// in files no card, one seventeen minutes in files one card on the
// project's repository with the hand-derived ask, and a second pass files
// none. A call on big answered at eighteen minutes gives both steps their
// due and their case its wake back, writes a case_climbed row for each, and
// closes the card with its comment.
func TestAnOutagePastSixteenMinutesFilesOneCardThatBigsAnswerCloses(t *testing.T) {
	o := newOutage(t)
	a, b := o.ask("t-1", 12), o.ask("t-2", 14)
	since := o.wait("status 429: rate limited", a, b)

	o.check(since.Add(10 * time.Minute))
	if n := issues(o.f, "sf/acme"); n != 0 {
		t.Fatalf("ten minutes in the pass filed %d issues, want none before the bound", n)
	}
	o.check(since.Add(17 * time.Minute))
	o.check(since.Add(17 * time.Minute))
	open := o.open()
	if n := issues(o.f, "sf/acme"); n != 1 || len(open) != 1 || open[0].Source != kernel.SourceProviderOutage || open[0].Kind != "human" || open[0].Repository != "sf/acme" {
		t.Fatalf("after two passes at seventeen minutes: %d issues, open cards %+v; want one outage card on sf/acme", n, open)
	}
	card := open[0]
	want := cases.HumanQuestion{
		Ask:      "The model provider refuses the project agent's calls. Check the provider.",
		Why:      "While the provider refuses its calls, no stopped card of the project is judged, so the asks that wait on it come to you through this card alone.",
		Choices:  []cases.QuestionChoice{{Value: cases.ActClose, Label: "End the card"}, {Value: cases.AnswerPark, Label: "Not now"}},
		Happened: "The model provider refused the project agent's calls for 17 minutes; 2 asks wait on it.",
		Waits:    "The asks that wait on the provider come to you through this card alone, and are judged when it answers again.",
		Info: "The model provider has refused or not answered the project agent's calls since " + inWords(since) +
			", 17 minutes now. Its last words: status 429: rate limited\n\n2 asks of #12 and #14 wait on the provider and are judged when it answers again. " +
			"When a call on the big model class answers again, this card closes itself and those asks go to the factory agent at once. No agent works this card.",
		Moments: kernel.Moments{{At: since.UTC(), Layout: kernel.LayoutWords}},
	}
	if got := ask(t, o.s, card.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("the ask = %+v\nwant     %+v", got, want)
	}

	answered := since.Add(18 * time.Minute)
	o.answer(answered)
	now := since.Add(19 * time.Minute)
	o.check(now)
	if got := task(t, o.s, card.ID); got.Status != "done" {
		t.Fatalf("after big answered the card is %s, want done", got.Status)
	}
	msg := "A call on the big model class answered at " + inWords(answered) + ", so the asks that waited go to the factory agent again. The card closes."
	if got := comments(o.f, "sf/acme", card.IssueNumber); !slices.Equal(got, []string{msg}) || state(o.f, "sf/acme", card.IssueNumber) != "closed" {
		t.Fatalf("issue #%d: comments %q, state %s; want the close comment and closed", card.IssueNumber, got, state(o.f, "sf/acme", card.IssueNumber))
	}
	due := now.Add(rungAnswer)
	for _, c := range []cases.Case{a, b} {
		if st := o.step(c); st.DueAt == nil || !st.DueAt.Equal(due) {
			t.Fatalf("case %d's step is due at %v, want %s", c.ID, st.DueAt, due)
		}
		live, err := o.s.CaseByID(context.Background(), c.ID)
		if err != nil || live.NextWakeAt == nil || !live.NextWakeAt.Equal(due) {
			t.Fatalf("case %d wakes at %v (%v), want %s", c.ID, live.NextWakeAt, err, due)
		}
		climbed := events(t, o.s, c.TaskID, kernel.EventCaseClimbed)
		if len(climbed) != 1 || climbed[0].Detail["case_id"] != float64(c.ID) || climbed[0].Detail["rung"] != float64(2) {
			t.Fatalf("card %s's case_climbed rows = %+v, want one of case %d on rung 2", c.TaskID, climbed, c.ID)
		}
	}
	if waits, err := o.cards.Store.ProviderWaits(context.Background()); err != nil || len(waits) != 0 {
		t.Fatalf("waits after the answer = %+v, %v; want none", waits, err)
	}
}
