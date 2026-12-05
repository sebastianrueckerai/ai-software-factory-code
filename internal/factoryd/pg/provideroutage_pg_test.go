package pg

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The provider's wait keeps a case on its rung: its rung-2 step stays in
// progress with no due and the provider's words, its case open with no
// wake, so the monitor's expiry and its wake end nothing at the due that
// was; a second refusal keeps when the wait began and takes the newer
// words. The answer tool then ends the step as it ends any rung-2 step.
func TestWaitOnProviderKeepsTheCaseOnItsRungPG(t *testing.T) {
	g, id := refusedTrip(t)
	ctx := context.Background()
	if err := g.r.WaitOnProvider(ctx, []int64{id}, "status 429: rate limited"); err != nil {
		t.Fatalf("WaitOnProvider: %v", err)
	}
	two := g.stepsOfRung(t, id, 2)
	c := caseByID(t, g.s, id)
	if len(two) != 1 || two[0].Outcome != StepInProgress || two[0].DueAt != nil ||
		two[0].Found != "waits on the model provider: status 429: rate limited" || c.Status != CaseOpen || c.NextWakeAt != nil {
		t.Fatalf("rung 2 steps %+v, case %s with wake %v; want the step in progress with no due and the case open with no wake", two, c.Status, c.NextWakeAt)
	}
	waits, err := g.s.ProviderWaits(ctx)
	if err != nil || len(waits) != 1 || waits[0].StepID != two[0].ID || waits[0].CaseID != id || waits[0].TaskID != "t1" ||
		waits[0].Repository != "demo-app/demo-app" || waits[0].Issue != 12 || waits[0].Kind != c.Kind || waits[0].Problem != c.Problem || waits[0].Since.IsZero() {
		t.Fatalf("ProviderWaits = %+v, %v; want the one step of case %d on demo-app/demo-app#12 waiting since it was put there", waits, err, id)
	}
	if err := g.r.WaitOnProvider(ctx, []int64{id}, "status 503: upstream down"); err != nil {
		t.Fatalf("WaitOnProvider again: %v", err)
	}
	if again, err := g.s.ProviderWaits(ctx); err != nil || len(again) != 1 || !again[0].Since.Equal(waits[0].Since) ||
		again[0].Found != "waits on the model provider: status 503: upstream down" {
		t.Fatalf("ProviderWaits = %+v, %v; want the wait begun at %s with the newer words", again, err, waits[0].Since)
	}
	late := time.Now().Add(2 * time.Hour)
	if expired, err := g.s.ExpireSteps(ctx, late); err != nil || len(expired) != 0 {
		t.Fatalf("ExpireSteps two hours on = %+v, %v; want none: a waiting step has no due", expired, err)
	}
	if due, err := g.s.DueCases(ctx, late, 10); err != nil || slices.ContainsFunc(due, func(c Case) bool { return c.ID == id }) {
		t.Fatalf("DueCases two hours on = %+v, %v; want case %d among none", due, err, id)
	}
	if _, err := g.r.HandUpRung2(ctx, "t1", id, "the card's work is merged on main", RungTwoRecommendation{}, nil); err != nil {
		t.Fatalf("HandUpRung2: %v", err)
	}
	if got := caseByID(t, g.s, id); got.Status != CaseAtHuman || len(g.asks(t)) != 1 {
		t.Fatalf("case %s with %d asks; want it at the human with one face once the answer tool handed it up", got.Status, len(g.asks(t)))
	}
}

// The outage pass reads a project's wait: a rung-2 step still running to
// its due waits too, so none expires to a face of its own, and no card is
// filed before the bound. Once a call on big answers, both steps get a due
// a rung's answer bound ahead with their cases' wakes and a case_climbed
// row each, and the Waker wakes rung 2 on both cases.
func TestProviderOutagePassRearmsTheWaitsWhenBigAnswersPG(t *testing.T) {
	g, w, starter := rungTwoRig(t, policy.JudgmentAlways)
	ctx := context.Background()
	a := g.trip(t, tripCapStop)
	g.settle()
	if err := drainPass(t, w); err != nil || len(starter.recorded()) != 1 {
		t.Fatalf("the wake on the first climb = %+v, %v; want the one", starter.recorded(), err)
	}
	second, _, err := g.s.OpenCase(ctx, Case{TaskID: "t1", Repository: "demo-app/demo-app", Kind: CaseOther, StateKey: "second", Problem: "the second ask"})
	if err != nil {
		t.Fatal(err)
	}
	due := time.Now().Add(35 * time.Minute)
	if _, err := g.s.StartRungStep(ctx, CaseStep{CaseID: second.ID, Rung: 2, Actor: ChatUser, Outcome: StepInProgress, DueAt: &due}); err != nil {
		t.Fatal(err)
	}
	if err := g.r.WaitOnProvider(ctx, []int64{a.CaseID}, "status 429: rate limited"); err != nil {
		t.Fatalf("WaitOnProvider: %v", err)
	}
	now := time.Now()
	cards := &factoryd.ProviderOutageCards{Runner: g.r, Now: func() time.Time { return now }}
	if err := cards.Check(ctx); err != nil {
		t.Fatalf("Check before the bound: %v", err)
	}
	waits, err := g.s.ProviderWaits(ctx)
	if err != nil || len(waits) != 2 || waits[0].CaseID != a.CaseID || waits[0].Since.IsZero() || waits[1].CaseID != second.ID || waits[1].Since.IsZero() {
		t.Fatalf("ProviderWaits = %+v, %v; want the first case's wait, then the second's begun by the pass", waits, err)
	}
	if two := g.stepsOfRung(t, second.ID, 2); len(two) != 1 || two[0].DueAt != nil || !strings.HasPrefix(two[0].Found, "waits on the model provider") {
		t.Fatalf("the second case's rung 2 steps %+v; want the step waiting with no due", two)
	}
	g.bigAnswered(t)
	now = time.Now().Add(2 * time.Second)
	if err := cards.Check(ctx); err != nil {
		t.Fatalf("Check after big answered: %v", err)
	}
	want := now.Add(g.r.PgCfg().Policy().WaitsOf("demo-app/demo-app").RungAnswer).Truncate(time.Microsecond) // the store keeps microseconds
	for _, id := range []int64{a.CaseID, second.ID} {
		two := g.stepsOfRung(t, id, 2)
		if c := caseByID(t, g.s, id); len(two) != 1 || two[0].DueAt == nil || !two[0].DueAt.Equal(want) || c.NextWakeAt == nil || !c.NextWakeAt.Equal(want) {
			t.Fatalf("case %d: steps %+v, wake %v; want the step due at %s with the case's wake", id, two, c.NextWakeAt, want)
		}
	}
	if n := len(g.rows(t, EventCaseClimbed)); n != 3 {
		t.Fatalf("%d case_climbed rows, want the first climb and one per re-armed step", n)
	}
	// the Waker keeps two wakes of a project wakeTurnGap apart
	w.Now = func() time.Time { return time.Now().Add(20 * time.Second) }
	if err := drainPass(t, w); err != nil {
		t.Fatal(err)
	}
	calls := starter.recorded()
	if len(calls) != 2 || !slices.Equal(calls[1].cases, []int64{a.CaseID, second.ID}) {
		t.Fatalf("wakes = %+v, want the second on both re-armed cases", calls)
	}
	if waits, err := g.s.ProviderWaits(ctx); err != nil || len(waits) != 0 {
		t.Fatalf("ProviderWaits after the answer = %+v, %v; want none", waits, err)
	}
}
