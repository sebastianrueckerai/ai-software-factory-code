package digest_test

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

const (
	boardFindingA = "metricDivideReplans lacks e.repository = $1"
	boardIDA      = "d13e822977d1"
)

func (b *boardBoard) boardadmitted(id string) {
	b.t.Helper()
	exec(b.t, b.pg, `UPDATE tasks SET admitted_at = $2 WHERE id = $1`, id, b.ago(20*time.Hour))
}

func TestTheBoardDigestRendersLiveCardsQueueSlotsPlansAndCaps(t *testing.T) {
	g := newU5Board(t, nil)
	g.boardPlan("session-metrics", plans.Plan{})
	g.boardPlanCard("t1300", 1300, "closed-plan", 0)
	if _, err := g.pg.Record(t.Context(), kernel.Event{At: g.ago(48 * time.Hour), Repository: "sf/app", TaskID: "t1300", Kind: kernel.EventPlanClosed, Actor: kernel.FactoryDecider}); err != nil {
		t.Fatal(err)
	}
	g.boardCard("t1440", 1440, "done", "", 1, boardChild("k1440"))
	g.boardCard("t1441", 1441, "done", "", 2, boardChild("k1441"))
	g.boardCard("t1451", 1451, "failed", "", 3, boardChild("k1451"))

	g.boardCard("t1410", 1410, "in-review", gateresults.GateApproval, 10, nil)
	g.boardadmitted("t1410")
	g.boardMoved("t1410", "in-review", gateresults.GateApproval, 9*time.Hour+40*time.Minute)
	g.boardLine("t1410", 10*time.Hour, "model_review", map[string]any{"verdict": "concerns", "findings": []string{boardFindingA}, "round": 1})
	for _, ago := range []time.Duration{9*time.Hour + 59*time.Minute, 9*time.Hour + 50*time.Minute} {
		g.boardLine("t1410", ago, "checkin", map[string]any{"round": 1, "decision": sessionfacts.CheckHandover,
			"verdicts": map[string]sessionfacts.CheckVerdict{boardFindingA: {State: sessionfacts.CheckConfirmed}},
			"record":   sessionfacts.CheckInRecord{Moment: sessionfacts.CheckInGate, Decision: sessionfacts.CheckHandover}})
	}
	floor := g.caseRow(cases.Case{TaskID: "t1410", Kind: casekinds.CaseBudgetFloor, StateKey: "k-floor", Status: cases.CaseAtHuman,
		Money: &cases.CaseMoney{Kind: string(casekinds.CaseBudgetFloor), BudgetEUR: 5, SpentEUR: 4.9}})
	g.caseStep(cases.CaseStep{CaseID: floor, Rung: 2, Outcome: cases.StepHandedUp})

	g.boardCard("t1452", 1452, "waiting-deps", "", 11, func(t *kernel.Task) { boardChild("k1452")(t) })
	g.boardadmitted("t1452")
	g.boardMoved("t1452", "waiting-deps", "", 3*time.Hour+2*time.Minute)
	g.boardCard("t1472", 1472, "running", gateresults.GateSession, 12, boardChild("k1472"))
	g.boardMoved("t1472", "queued", gateresults.GateIntake, 13*time.Minute)
	g.boardMoved("t1472", "running", gateresults.GateSession, 12*time.Minute)

	g.boardCard("t1414", 1414, "queued", gateresults.GateIntake, 20, nil)
	g.boardQueued("t1414", "work bound 3 of 3", 2*time.Hour)
	g.boardCard("t1453", 1453, "queued", gateresults.GateIntake, 21, boardChild("k1453"))
	g.boardQueued("t1453", "waits on #1451", 40*time.Minute)
	g.boardCard("t-noissue", 0, "queued", "", 22, boardChild("k-noissue"))
	g.depends("t1452", "t1451")
	g.depends("t1453", "t1451")
	g.boardLedger("t1472", time.Second, 12.4)

	d := g.boardDigestOf()
	type card struct {
		issue        int
		status, gate string
		age          time.Duration
		slot         bool
		flags        []carddigest.DigestFlag
	}
	var cards []card
	for _, c := range d.Cards {
		cards = append(cards, card{c.Issue, c.Status, c.Gate, c.Age.Truncate(time.Minute), c.SlotHeld, c.Flags})
	}
	wantCards := []card{
		{1410, "in-review", gateresults.GateApproval, 9*time.Hour + 40*time.Minute, false, []carddigest.DigestFlag{{Name: "finding_confirmed_twice", Detail: boardIDA}}},
		{1452, "waiting-deps", "", 3*time.Hour + 2*time.Minute, false, []carddigest.DigestFlag{{Name: "dependency_failed", Detail: "#1451"}}},
		{1472, "running", gateresults.GateSession, 12 * time.Minute, true, nil},
	}
	if !reflect.DeepEqual(cards, wantCards) {
		t.Errorf("cards =\n%+v\nwant\n%+v", cards, wantCards)
	}
	var queue []string
	for _, q := range d.Queue {
		queue = append(queue, fmt.Sprintf("%d %s %s %v", q.Issue, q.TaskID, q.Reason, q.Age.Truncate(time.Minute)))
	}
	if want := []string{"1414 t1414 work bound 3 of 3 2h0m0s", "1453 t1453 waits on #1451 40m0s", "0 t-noissue " + kernel.QueueNoIssue + " 0s"}; !slices.Equal(queue, want) {
		t.Errorf("queue = %q, want %q", queue, want)
	}
	if d.Slots != (cardfaces.BoardDigestSlots{Held: 1, Bound: 3}) {
		t.Errorf("slots = %+v, want 1 of 3", d.Slots)
	}
	if len(d.Plans) != 1 || d.Plans[0].Issue != 1344 || !maps.Equal(d.Plans[0].Children, map[string]int{"done": 2, "running": 1, "waiting-deps": 1, "queued": 2, "failed": 1}) {
		t.Errorf("plans = %+v, want the open plan #1344 with its cards by status", d.Plans)
	}
	var caps []string
	for _, c := range d.Caps {
		caps = append(caps, fmt.Sprintf("%s %.2f of %.2f", c.Name, c.SpentEUR, c.CapEUR))
	}
	if want := []string{"month 12.40 of 600.00", "day 12.40 of 150.00"}; !slices.Equal(caps, want) {
		t.Errorf("caps = %q, want %q", caps, want)
	}
}

// A card whose digest cannot be read gets a line that says why, and the
// board goes on to the next card, which has run without a step since its
// filing 23 h 59 m ago.
func TestTheBoardDigestNamesACardItCannotDigestAndGoesOn(t *testing.T) {
	g := newU5Board(t, nil)
	g.boardCard("t1410", 1410, "running", gateresults.GateSession, 0, nil)
	g.boardCard("t1472", 1472, "running", gateresults.GateSession, 1, nil)
	g.store.Fail(objectstest.Status(403))
	d := g.boardDigestOf()
	if len(d.Cards) != 2 || d.Cards[0].Issue != 1410 || d.Cards[0].Unreadable == "" {
		t.Fatalf("cards = %+v, want #1410 first, named unreadable", d.Cards)
	}
	if c := d.Cards[1]; c.Issue != 1472 || c.Unreadable != "" || !c.SlotHeld ||
		!slices.Equal(c.Flags, []carddigest.DigestFlag{{Name: "wait_over_bound", Detail: "run_quiet since " + carddigest.ClockText(g.base.Add(-24*time.Hour+time.Minute))}}) {
		t.Fatalf("the next card = %+v, want #1472 read whole with its quiet run flagged", c)
	}
}
