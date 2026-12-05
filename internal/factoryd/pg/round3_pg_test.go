package pg

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// restart_plan's work closes the plan with the real store write: the request
// is decided there and Act resolves the case, once, as restart_plan.
func TestRestartPlanOnACriteriaCaseIsResolvedByAct(t *testing.T) {
	g, stub, c := criteriaRig(t)
	ctx := context.Background()
	if _, err := stub.act(g.r, ActInput{TaskID: "t1", CaseID: c.ID, By: "sebastian", Via: ViaConsole, Rung: 3,
		Res: Resolution{Action: ActRestartPlan, Note: "split it in two"}}); err != nil {
		t.Fatalf("restart_plan on the criteria case = %v", err)
	}
	got := caseByID(t, g.s, c.ID)
	if got.Status != CaseResolved || got.Resolution == nil || got.Resolution.Action != ActRestartPlan || got.Resolution.By != "sebastian" {
		t.Fatalf("case = %s %+v, want resolved by sebastian as restart_plan", got.Status, got.Resolution)
	}
	var status string
	if err := g.s.PgDB().QueryRowContext(ctx, `SELECT status FROM approval_requests WHERE task_id = 't1' AND kind = 'criteria'`).Scan(&status); err != nil || status != "approved" {
		t.Fatalf("the request is %q, %v; want approved by the close", status, err)
	}
}

// The plan card's own close, outside Act, still ends the request's case.
func TestAPlanCloseOutsideActEndsTheRequestsCase(t *testing.T) {
	g, _, c := criteriaRig(t)
	if err := g.s.ClosePlanWithWaivers(context.Background(), "t1", "sebastian", func(context.Context) (PlanClose, error) {
		return PlanClose{Home: "t1", Words: "Closed by sebastian"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := caseByID(t, g.s, c.ID); got.Status != CaseResolved {
		t.Fatalf("case = %s, want it resolved by the close", got.Status)
	}
}

// confirm_criteria resolves its case in Act and leaves the request pending
// until the criteria pass; the heal pass opens no case for that request again.
func TestAConfirmedCriteriaRequestGetsNoCaseFromTheHeal(t *testing.T) {
	g, stub, c := criteriaRig(t)
	ctx := context.Background()
	if _, err := stub.act(g.r, ActInput{TaskID: "t1", CaseID: c.ID, By: "sebastian", Via: ViaConsole, Rung: 3,
		Res: Resolution{Action: ActConfirmCriteria, Note: "the cards deliver it"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.s.PgDB().ExecContext(ctx, `UPDATE approval_requests SET created_at = now() - interval '5 minutes'`); err != nil {
		t.Fatal(err)
	}
	rep, err := g.s.ReconcileCases(ctx, "demo-app/demo-app")
	open, _ := g.s.OpenCasesOf(ctx, "t1")
	if err != nil || rep.Opened != 0 || slices.ContainsFunc(open, func(k Case) bool { return k.Kind == CasePlanCriteria }) {
		t.Fatalf("heal after the confirm = %+v, %v, live cases %+v; want none opened", rep, err, open)
	}
}

// The factory's month cap card opens a factory_month_cap case, which the
// door passes to the human at its opening by the kind's exception: no rung
// step, rung 3 and no wake. Its question's choices answer it through the
// real Act: "Noted" closes the card, "Not now" keeps its case open and the
// card keeps its wait.
func TestAMonthCapHumanCardIsAnsweredByItsChoices(t *testing.T) {
	for _, tc := range []struct {
		value  string
		status string
	}{{AnswerClose, CaseResolved}, {AnswerPark, CaseAtHuman}} {
		t.Run(tc.value, func(t *testing.T) {
			g := newTripRig(t, "success")
			ctx := context.Background()
			if err := g.s.CreateTask(ctx, Task{ID: "h1", Kind: "human", Status: "waiting-human", Objective: "x", Repository: "demo-app/demo-app", IssueNumber: 51, Source: SourceMonthCap}); err != nil {
				t.Fatal(err)
			}
			h, _, _ := g.r.PgTask(ctx, "h1")
			if err := recordAsk(ctx, g.r.PgTimeline(), h, MonthCapCardQuestion(100, MonthSpend{Month: "2026-11", EUR: 100}, "", time.Time{}), "factoryd", SourceMonthCap, ViaFactoryd, "", nil); err != nil {
				t.Fatal(err)
			}
			cases, _ := g.s.OpenCasesOf(ctx, "h1")
			if len(cases) != 1 || cases[0].Kind != CaseFactoryMonthCap || cases[0].Status != CaseAtHuman || cases[0].OwnerRung != 3 || cases[0].NextWakeAt != nil ||
				!ChoiceKind(cases[0].Kind) || AnswersByOffers(cases[0]) {
				t.Fatalf("cases %+v; want the factory's month cap at the human on rung 3 with no wake, answered by its choices and with no table offers", cases)
			}
			if steps, _ := g.s.CaseSteps(ctx, cases[0].ID); len(steps) != 1 || steps[0].Rung != 3 || steps[0].Actor != FactoryDecider {
				t.Fatalf("steps %+v; want the face's step of rung 3 alone", steps)
			}
			if _, err := g.r.Act(ctx, ActInput{TaskID: "h1", CaseID: cases[0].ID, By: "sebastian", Via: ViaButton, Rung: 3, Res: Resolution{Action: tc.value}}); err != nil {
				t.Fatalf("the choice %s = %v", tc.value, err)
			}
			if got := caseByID(t, g.s, cases[0].ID); got.Status != tc.status {
				t.Fatalf("after %s the case is %s, want %s", tc.value, got.Status, tc.status)
			}
		})
	}
}

// The face an ask stores is the live facts', not the case's stored ones:
// a case whose own facts have gone stale is faced anew on what is true now.
func TestAnAskStoresTheFaceOfTheLiveFacts(t *testing.T) {
	g := newTripRig(t, "success")
	ctx := context.Background()
	if _, err := g.r.PgFaceStop(ctx, "t1", Stop{Reason: CapReached + "\nlast: no session produced a result", Kind: CaseSessionCap}, nil); err != nil {
		t.Fatal(err)
	}
	cases, _ := g.s.OpenCasesOf(ctx, "t1")
	if len(cases) != 1 {
		t.Fatalf("cases = %+v, want one", cases)
	}
	stale := cases[0]
	stale.Facts = nil
	task, _, _ := g.r.PgTask(ctx, "t1")
	live, err := g.r.FactsAtCase(ctx, task, cases[0])
	if err != nil {
		t.Fatal(err)
	}
	liveFace, staleFace := FaceOf(stale, Facts{CaseFacts: live, Card: task}), FaceOf(stale, Facts{CaseFacts: FactsOf(stale), Card: task})
	if liveFace.Ask == staleFace.Ask {
		t.Fatalf("the live facts and the case's own ask the same %q: the test cannot tell them apart", liveFace.Ask)
	}
	if _, err := g.r.AskHuman(ctx, task, stale, CapReached, "", "next", nil, nil); err != nil {
		t.Fatal(err)
	}
	asks := g.asks(t)
	d := asks[len(asks)-1].Detail
	if d["ask"] != liveFace.Ask || !slices.Equal(offerValues(storedOffers(t, d)), offerValues(offersOfAnswers(liveFace.Answers))) {
		t.Fatalf("stored ask %q with offers %v, want the live facts' %q with %v (the stale case's own would ask %q)",
			d["ask"], offerValues(storedOffers(t, d)), liveFace.Ask, offerValues(offersOfAnswers(liveFace.Answers)), staleFace.Ask)
	}
}

// An error from the answer's own work refreshes the stored face as a
// table refusal does: the face then shows what fits the state.
func TestAFailedWorkRefreshesTheStoredOffers(t *testing.T) {
	g := newTripRig(t, "success")
	ctx := context.Background()
	if _, err := g.r.PgFaceStop(ctx, "t1", Stop{Reason: CapReached + "\nlast: no session produced a result", Kind: CaseSessionCap}, nil); err != nil {
		t.Fatal(err)
	}
	cases, _ := g.s.OpenCasesOf(ctx, "t1")
	if err := g.s.SetCaseFace(ctx, cases[0].ID, map[string]any{"offers": []AskOffer{}}); err != nil {
		t.Fatal(err)
	}
	_, err := g.r.Act(ctx, ActInput{TaskID: "t1", CaseID: cases[0].ID, By: "sebastian", Via: ViaConsole, Rung: 3,
		Res:  Resolution{Action: ActClose, Note: "done"},
		Work: func(context.Context) (int64, error) { return 0, errors.New("the forge refused") }})
	if err == nil {
		t.Fatal("Act took an answer whose work failed")
	}
	if got := storedOffers(t, g.asks(t)[0].Detail); len(got) == 0 {
		t.Fatal("the offers were not stored anew after the work's failure")
	}
}
