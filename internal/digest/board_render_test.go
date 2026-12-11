package digest_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objectstest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	u5FindingA = "metricDivideReplans lacks e.repository = $1"
	u5IDA      = "d13e822977d1"
)

func (b *u5Board) u5admitted(id string) {
	b.t.Helper()
	exec(b.t, b.pg, `UPDATE tasks SET admitted_at = $2 WHERE id = $1`, id, b.ago(20*time.Hour))
}

func TestTheBoardDigestRendersLiveCardsQueueSlotsPlansAndCaps(t *testing.T) {
	g := newU5Board(t, nil)
	g.u5plan("session-metrics", factoryd.Plan{})
	g.u5planCard("t1300", 1300, "closed-plan", 0)
	if _, err := g.pg.Record(t.Context(), factoryd.Event{At: g.ago(48 * time.Hour), Repository: "sf/app", TaskID: "t1300", Kind: factoryd.EventPlanClosed, Actor: factoryd.FactoryDecider}); err != nil {
		t.Fatal(err)
	}
	g.u5card("t1440", 1440, "done", "", 1, u5child("k1440"))
	g.u5card("t1441", 1441, "done", "", 2, u5child("k1441"))
	g.u5card("t1451", 1451, "failed", "", 3, u5child("k1451"))

	g.u5card("t1410", 1410, "in-review", factoryd.GateApproval, 10, nil)
	g.u5admitted("t1410")
	g.u5moved("t1410", "in-review", factoryd.GateApproval, 9*time.Hour+40*time.Minute)
	g.u5line("t1410", 10*time.Hour, "model_review", map[string]any{"verdict": "concerns", "findings": []string{u5FindingA}, "round": 1})
	for _, ago := range []time.Duration{9*time.Hour + 59*time.Minute, 9*time.Hour + 50*time.Minute} {
		g.u5line("t1410", ago, "checkin", map[string]any{"round": 1, "decision": factoryd.CheckHandover,
			"verdicts": map[string]factoryd.CheckVerdict{u5FindingA: {State: factoryd.CheckConfirmed}},
			"record":   factoryd.CheckInRecord{Moment: factoryd.CheckInGate, Decision: factoryd.CheckHandover}})
	}
	floor := g.caseRow(factoryd.Case{TaskID: "t1410", Kind: factoryd.CaseBudgetFloor, StateKey: "k-floor", Status: factoryd.CaseAtHuman,
		Money: &factoryd.CaseMoney{Kind: string(factoryd.CaseBudgetFloor), BudgetEUR: 5, SpentEUR: 4.9}})
	g.caseStep(factoryd.CaseStep{CaseID: floor, Rung: 2, Outcome: factoryd.StepHandedUp})

	g.u5card("t1452", 1452, "waiting-deps", "", 11, func(t *factoryd.Task) { u5child("k1452")(t) })
	g.u5admitted("t1452")
	g.u5moved("t1452", "waiting-deps", "", 3*time.Hour+2*time.Minute)
	g.u5card("t1472", 1472, "running", factoryd.GateSession, 12, u5child("k1472"))
	g.u5moved("t1472", "queued", factoryd.GateIntake, 13*time.Minute)
	g.u5moved("t1472", "running", factoryd.GateSession, 12*time.Minute)

	g.u5card("t1414", 1414, "queued", factoryd.GateIntake, 20, nil)
	g.u5queued("t1414", "work bound 3 of 3", 2*time.Hour)
	g.u5card("t1453", 1453, "queued", factoryd.GateIntake, 21, u5child("k1453"))
	g.u5queued("t1453", "waits on #1451", 40*time.Minute)
	g.u5card("t-noissue", 0, "queued", "", 22, u5child("k-noissue"))
	g.depends("t1452", "t1451")
	g.depends("t1453", "t1451")
	g.u5ledger("t1472", time.Second, 12.4)

	want := "cards 6 live · slots 1 of 3 · queue 3\n" +
		"#1410  in-review, approval   9h40m          flags finding_confirmed_twice(" + u5IDA + ")\n" +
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
	if got := g.u5digest().Render(); got != want {
		t.Fatalf("Render =\n%s\nwant\n%s", got, want)
	}
}

// The integration card's line counts its blind-met criteria of all the
// plan's; a feature card's line counts none.
func TestTheBoardDigestCountsTheBlindRows(t *testing.T) {
	g := newU5Board(t, nil)
	g.u5card("plan1", 1340, "done", "", 0, func(t *factoryd.Task) { t.Track = policy.TrackPlan })
	var criteria []factoryd.PlanCriterion
	for _, id := range []string{"t_a", "t_b", "t_c", "t_d", "t_e", "t_f", "group_open", "size_bound", "door"} {
		criteria = append(criteria, factoryd.PlanCriterion{ID: id, Kind: factoryd.CriterionTest})
	}
	if _, err := g.pg.AddPlanRevision(t.Context(), "plan1", mustJSON(factoryd.Plan{Criteria: criteria,
		Cards: []factoryd.PlanCard{{Key: "integ", Role: factoryd.RoleIntegration}, {Key: "sizes", Role: factoryd.RoleFeature}}}), "r1"); err != nil {
		t.Fatal(err)
	}
	of := func(key string) func(*factoryd.Task) {
		return func(t *factoryd.Task) { t.Source, t.Parent, t.PlanKey = factoryd.SourcePlan, "plan1", key }
	}
	g.u5card("t1346", 1346, "in-review", factoryd.GateApproval, 5, of("integ"))
	g.u5moved("t1346", "in-review", factoryd.GateApproval, 2*time.Hour)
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
	g.u5card("t1472", 1472, "running", factoryd.GateSession, 6, of("sizes"))
	g.u5moved("t1472", "running", factoryd.GateSession, time.Hour)
	var integration, feature string
	for _, line := range strings.Split(g.u5digest().Render(), "\n") {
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
	g.u5card("t1410", 1410, "running", factoryd.GateSession, 0, nil)
	g.u5card("t1472", 1472, "running", factoryd.GateSession, 1, nil)
	g.store.Fail(objectstest.Status(403))
	got := g.u5digest().Render()
	want := "cards 2 live · slots 2 of 3 · queue 0\n" +
		"#1410  running, session      digest unreadable: read the timeline: "
	rest := "\n#1472  running, session      23h59m   slot  flags wait_over_bound(run_quiet since +0:00)\n"
	if !strings.HasPrefix(got, want) || !strings.Contains(got, rest) {
		t.Fatalf("Render =\n%s\nwant it to start\n%s...\nand hold\n%s", got, want, rest)
	}
}
