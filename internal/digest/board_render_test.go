package digest_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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
	g.boardPlan("session-metrics", factoryd.Plan{})
	g.boardPlanCard("t1300", 1300, "closed-plan", 0)
	if _, err := g.pg.Record(t.Context(), kernel.Event{At: g.ago(48 * time.Hour), Repository: "sf/app", TaskID: "t1300", Kind: factoryd.EventPlanClosed, Actor: factoryd.FactoryDecider}); err != nil {
		t.Fatal(err)
	}
	g.boardCard("t1440", 1440, "done", "", 1, boardChild("k1440"))
	g.boardCard("t1441", 1441, "done", "", 2, boardChild("k1441"))
	g.boardCard("t1451", 1451, "failed", "", 3, boardChild("k1451"))

	g.boardCard("t1410", 1410, "in-review", factoryd.GateApproval, 10, nil)
	g.boardadmitted("t1410")
	g.boardMoved("t1410", "in-review", factoryd.GateApproval, 9*time.Hour+40*time.Minute)
	g.boardLine("t1410", 10*time.Hour, "model_review", map[string]any{"verdict": "concerns", "findings": []string{boardFindingA}, "round": 1})
	for _, ago := range []time.Duration{9*time.Hour + 59*time.Minute, 9*time.Hour + 50*time.Minute} {
		g.boardLine("t1410", ago, "checkin", map[string]any{"round": 1, "decision": factoryd.CheckHandover,
			"verdicts": map[string]factoryd.CheckVerdict{boardFindingA: {State: factoryd.CheckConfirmed}},
			"record":   factoryd.CheckInRecord{Moment: factoryd.CheckInGate, Decision: factoryd.CheckHandover}})
	}
	floor := g.caseRow(factoryd.Case{TaskID: "t1410", Kind: factoryd.CaseBudgetFloor, StateKey: "k-floor", Status: factoryd.CaseAtHuman,
		Money: &factoryd.CaseMoney{Kind: string(factoryd.CaseBudgetFloor), BudgetEUR: 5, SpentEUR: 4.9}})
	g.caseStep(factoryd.CaseStep{CaseID: floor, Rung: 2, Outcome: factoryd.StepHandedUp})

	g.boardCard("t1452", 1452, "waiting-deps", "", 11, func(t *kernel.Task) { boardChild("k1452")(t) })
	g.boardadmitted("t1452")
	g.boardMoved("t1452", "waiting-deps", "", 3*time.Hour+2*time.Minute)
	g.boardCard("t1472", 1472, "running", factoryd.GateSession, 12, boardChild("k1472"))
	g.boardMoved("t1472", "queued", factoryd.GateIntake, 13*time.Minute)
	g.boardMoved("t1472", "running", factoryd.GateSession, 12*time.Minute)

	g.boardCard("t1414", 1414, "queued", factoryd.GateIntake, 20, nil)
	g.boardQueued("t1414", "work bound 3 of 3", 2*time.Hour)
	g.boardCard("t1453", 1453, "queued", factoryd.GateIntake, 21, boardChild("k1453"))
	g.boardQueued("t1453", "waits on #1451", 40*time.Minute)
	g.boardCard("t-noissue", 0, "queued", "", 22, boardChild("k-noissue"))
	g.depends("t1452", "t1451")
	g.depends("t1453", "t1451")
	g.boardLedger("t1472", time.Second, 12.4)

	want := "cards 6 live · slots 1 of 3 · queue 3\n" +
		"#1410  in-review, approval   9h40m          flags finding_confirmed_twice(" + boardIDA + ")\n" +
		"#1452  waiting-deps          3h02m          flags dependency_failed(#1451)\n" +
		"#1472  running, session      0h12m    slot\n" +
		"queue:\n" +
		"#1414  work bound 3 of 3 for 2h\n" +
		"#1453  waits on #1451 for 40m\n" +
		"#0 t-noissue  no issue\n" +
		"plans:\n" +
		"#1344 session-metrics  done 2 · running 1 · waiting-deps 1 · queued 2 · failed 1\n" +
		"caps:\n" +
		"month 12.40 of 600.00 EUR · day 12.40 of 150.00 EUR\n"
	if got := g.boardDigestOf().Render(); got != want {
		t.Fatalf("Render =\n%s\nwant\n%s", got, want)
	}
}

// The integration card's line counts its blind-met criteria of all the
// plan's; a feature card's line counts none.
func TestTheBoardDigestCountsTheBlindRows(t *testing.T) {
	g := newU5Board(t, nil)
	g.boardCard("plan1", 1340, "done", "", 0, func(t *kernel.Task) { t.Track = policy.TrackPlan })
	var criteria []factoryd.PlanCriterion
	for _, id := range []string{"t_a", "t_b", "t_c", "t_d", "t_e", "t_f", "group_open", "size_bound", "door"} {
		criteria = append(criteria, factoryd.PlanCriterion{ID: id, Kind: factoryd.CriterionTest})
	}
	if _, err := g.pg.AddPlanRevision(t.Context(), "plan1", mustJSON(factoryd.Plan{Criteria: criteria,
		Cards: []factoryd.PlanCard{{Key: "integ", Role: factoryd.RoleIntegration}, {Key: "sizes", Role: factoryd.RoleFeature}}}), "r1"); err != nil {
		t.Fatal(err)
	}
	of := func(key string) func(*kernel.Task) {
		return func(t *kernel.Task) { t.Source, t.Parent, t.PlanKey = factoryd.SourcePlan, "plan1", key }
	}
	g.boardCard("t1346", 1346, "in-review", factoryd.GateApproval, 5, of("integ"))
	g.boardMoved("t1346", "in-review", factoryd.GateApproval, 2*time.Hour)
	at := g.ago(3 * time.Hour)
	var rows []factoryd.CriterionVerdict
	for _, id := range []string{"t_a", "t_b", "t_c", "t_d", "t_e", "t_f"} {
		rows = append(rows, factoryd.CriterionVerdict{Criterion: id, Verdict: "met", Evidence: "blind: criterion " + id + " met", Kind: factoryd.CriterionTest, CreatedAt: at})
	}
	rows = append(rows,
		factoryd.CriterionVerdict{Criterion: "group_open", Verdict: "met", Evidence: "open: criterion group_open met", Kind: factoryd.CriterionTest, CreatedAt: at},
		factoryd.CriterionVerdict{Criterion: "size_bound", Verdict: "unmet", Evidence: "blind: criterion size_bound red", Kind: factoryd.CriterionTest, CreatedAt: at},
		factoryd.CriterionVerdict{Criterion: "door", Verdict: "unmet", Evidence: "open: criterion door red", Kind: factoryd.CriterionTest, CreatedAt: at})
	if err := g.pg.PutCriteriaVerdicts(t.Context(), "t1346", factoryd.CriteriaSourceGate, factoryd.FactoryDecider, rows); err != nil {
		t.Fatal(err)
	}
	g.boardCard("t1472", 1472, "running", factoryd.GateSession, 6, of("sizes"))
	g.boardMoved("t1472", "running", factoryd.GateSession, time.Hour)
	var integration, feature string
	for _, line := range strings.Split(g.boardDigestOf().Render(), "\n") {
		switch {
		case strings.HasPrefix(line, "#1346"):
			integration = line
		case strings.HasPrefix(line, "#1472"):
			feature = line
		}
	}
	if integration == "" || feature == "" {
		t.Fatalf("Render holds no lines for #1346 and #1472")
	}
	if !strings.Contains(integration, "blind 6 of 9") {
		t.Fatalf("#1346's line %q wants blind 6 of 9", integration)
	}
	if strings.Contains(integration, "slot") {
		t.Fatalf("#1346's line %q wants no slot at the approval wait", integration)
	}
	if strings.Contains(feature, "blind") {
		t.Fatalf("#1472's line %q wants no blind", feature)
	}
}

// A card whose digest cannot be read gets a line that says why, and the
// board goes on to the next card, which has run without a step since its
// filing 23 h 59 m ago.
func TestTheBoardDigestNamesACardItCannotDigestAndGoesOn(t *testing.T) {
	g := newU5Board(t, nil)
	g.boardCard("t1410", 1410, "running", factoryd.GateSession, 0, nil)
	g.boardCard("t1472", 1472, "running", factoryd.GateSession, 1, nil)
	g.store.Fail(objectstest.Status(403))
	got := g.boardDigestOf().Render()
	want := "cards 2 live · slots 2 of 3 · queue 0\n" +
		"#1410  running, session      digest unreadable: read the timeline: "
	rest := "\n#1472  running, session      23h59m   slot  flags wait_over_bound(run_quiet since +0:00)\n"
	if !strings.HasPrefix(got, want) || !strings.Contains(got, rest) {
		t.Fatalf("Render =\n%s\nwant it to start\n%s...\nand hold\n%s", got, want, rest)
	}
}
