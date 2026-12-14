package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

// The case window: Nov 1 to Nov 7 inclusive, [Nov 1, Nov 8); the previous
// window is [Oct 25, Nov 1) and the last bucket spans Nov 1 to Nov 8.
func caseReport(t *testing.T, s *factoryd.PGStore, repo string) metrics.MetricsReport {
	t.Helper()
	r, err := s.ProjectMetrics(context.Background(), repo, utc(11, 1, 0, 0), utc(11, 7, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func caseStore(t *testing.T) *factoryd.PGStore {
	return pgStore(t, `TRUNCATE events, ledger, tasks, cases CASCADE`)
}

// caseRow writes one case of a task at exact instants; no exported writer
// takes them. A zero resolved is an open case.
func caseRow(t *testing.T, s *factoryd.PGStore, name, task, repo, kind, status string, opened, resolved time.Time, rung int) int64 {
	t.Helper()
	var id int64
	var res any
	if !resolved.IsZero() {
		res = resolved
	}
	if err := s.DB().QueryRowContext(context.Background(), `INSERT INTO cases (task_id, repository, kind, state_key, status, problem, opened_at, resolved_at, resolution)
		VALUES ($1, $2, $3, $4, $5, 'p', $6, $7, CASE WHEN $7::timestamptz IS NULL THEN NULL ELSE jsonb_build_object('by', 'x', 'rung', $8::int, 'action', 'a') END) RETURNING id`,
		task, repo, kind, name, status, opened, res, rung).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func caseStep(t *testing.T, s *factoryd.PGStore, id int64, rung int, started time.Time, cost float64) {
	t.Helper()
	exec(t, s, `INSERT INTO case_steps (case_id, rung, actor, started_at, cost_eur, outcome) VALUES ($1, $2, 'x', $3, $4, 'resolved')`, id, rung, started, cost)
}

func finished(t *testing.T, s *factoryd.PGStore, id, repo, status string, at time.Time) {
	t.Helper()
	put(t, s, card{id: id, repo: repo, status: status, created: utc(10, 30, 8, 0), finished: at})
}

// Cases per card counts every case of the cards that ended in the window,
// whatever the case's own state: done, failed and closed cards count, a
// running card, another project's card and another window's card do not.
func TestCasesPerCardCountsTheCasesOfEndedCards(t *testing.T) {
	s := caseStore(t)
	finished(t, s, "A", "sf/app", "done", utc(11, 3, 12, 0))
	finished(t, s, "B", "sf/app", "done", utc(11, 3, 12, 0))
	put(t, s, card{id: "C", repo: "sf/app", status: "running", created: utc(10, 30, 8, 0)})
	finished(t, s, "D", "sf/app", "done", utc(11, 5, 0, 0))
	finished(t, s, "E", "sf/app", "failed", utc(11, 4, 12, 0))
	finished(t, s, "F", "sf/app", "closed", utc(11, 4, 12, 0))
	finished(t, s, "O", "sf/other", "done", utc(11, 3, 12, 0))
	for i, task := range []string{"A", "A", "A", "B", "D", "D", "C", "O"} {
		caseRow(t, s, "k"+string(rune('a'+i)), task, map[bool]string{true: "sf/other", false: "sf/app"}[task == "O"], "gate_stop", "resolved", utc(11, 2, 8, 0), utc(11, 2, 9, 0), 0)
	}
	caseRow(t, s, "f1", "F", "sf/app", "monitor_flag", "open", utc(11, 4, 8, 0), time.Time{}, 0)
	caseRow(t, s, "f2", "F", "sf/app", "gate_stop", "open", utc(11, 4, 8, 0), time.Time{}, 0)
	r := caseReport(t, s, "sf/app")
	// A 3, B 1, D 2, E 0, F 2 = 8 cases over 5 cards, all ended in the last bucket
	wantFigure(t, "cases per card", r.CasesPerCard, metrics.Figure{Value: 8.0 / 5, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 8.0 / 5}})
	if e := caseReport(t, s, "sf/nothing"); e.CasesPerCard.Has {
		t.Fatalf("a project without ended cards = %+v", e.CasesPerCard)
	}
}

// Cases by rung is the share of the cases that ended in the window by the
// rung that resolved them, with the withdrawn beside; a case ending exactly at
// From is in, one ending exactly at To is out, and the previous window and the
// weeks answer by their own cases.
func TestCasesByRungSharesTheEndedCases(t *testing.T) {
	s := caseStore(t)
	finished(t, s, "T", "sf/app", "done", utc(11, 5, 0, 0))
	finished(t, s, "U", "sf/other", "done", utc(11, 5, 0, 0))
	one := time.Hour
	for _, c := range []struct {
		name   string
		status string
		end    time.Time
		rung   int
	}{
		{"r0a", "resolved", utc(11, 2, 10, 0), 0}, {"r0b", "resolved", utc(11, 2, 16, 0), 0},
		{"edge-from", "resolved", utc(11, 1, 0, 0), 0},
		{"r1a", "resolved", utc(11, 2, 9, 0), 1}, {"r1b", "resolved", utc(11, 4, 10, 0), 1},
		{"r2a", "resolved", utc(11, 4, 9, 0), 2}, {"r2b", "resolved", utc(11, 4, 12, 0), 2},
		{"r3a", "resolved", utc(11, 3, 8, 0), 3}, {"r3b", "resolved", utc(11, 5, 9, 0), 3}, {"r3c", "resolved", utc(11, 6, 9, 0), 3},
		{"withdrawn", "withdrawn", utc(11, 4, 11, 0), 0},
		{"edge-to", "resolved", utc(11, 8, 0, 0), 0},
		{"prev", "resolved", utc(10, 28, 9, 0), 0},
	} {
		caseRow(t, s, c.name, "T", "sf/app", "gate_stop", c.status, c.end.Add(-one), c.end, c.rung)
	}
	caseRow(t, s, "other", "U", "sf/other", "gate_stop", "resolved", utc(11, 2, 8, 0), utc(11, 2, 20, 0), 3)
	r := caseReport(t, s, "sf/app")
	// 11 ended in the window: rung 0 three, rung 1 two, rung 2 two, rung 3 three, one withdrawn;
	// below the human 7 of 11 in the last bucket; the previous window holds one rung-0 case in b5
	want := metrics.CasesByRung{Rung: [4]float64{3.0 / 11, 2.0 / 11, 2.0 / 11, 3.0 / 11}, Withdrawn: 1.0 / 11,
		Prev: [5]float64{1, 0, 0, 0, 0}, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 1, 7.0 / 11}}
	if r.CasesByRung != want {
		t.Fatalf("cases by rung = %+v, want %+v", r.CasesByRung, want)
	}
	if e := caseReport(t, s, "sf/nothing"); e.CasesByRung.Has {
		t.Fatalf("a project without cases = %+v", e.CasesByRung)
	}
}

// Human wait is the median time an ended case waited at the human, from its
// first rung-3 step to its end; a case without such a step is none.
func TestHumanWaitRunsFromTheFirstHumanStep(t *testing.T) {
	s := caseStore(t)
	finished(t, s, "T", "sf/app", "done", utc(11, 7, 0, 0))
	finished(t, s, "U", "sf/other", "done", utc(11, 7, 0, 0))
	a3 := caseRow(t, s, "a3", "T", "sf/app", "gate_stop", "resolved", utc(11, 2, 18, 0), utc(11, 3, 8, 0), 3)
	caseStep(t, s, a3, 3, utc(11, 3, 6, 0), 0)
	caseStep(t, s, a3, 3, utc(11, 3, 7, 50), 0) // the second step starts no wait
	c6 := caseRow(t, s, "c6", "T", "sf/app", "gate_stop", "resolved", utc(11, 5, 8, 0), utc(11, 5, 9, 0), 3)
	caseStep(t, s, c6, 3, utc(11, 5, 8, 50), 0)
	c7 := caseRow(t, s, "c7", "T", "sf/app", "gate_stop", "resolved", utc(11, 6, 8, 0), utc(11, 6, 9, 0), 3)
	caseStep(t, s, c7, 3, utc(11, 6, 8, 30), 0)
	a1 := caseRow(t, s, "a1", "T", "sf/app", "gate_stop", "resolved", utc(11, 2, 8, 0), utc(11, 2, 10, 0), 1)
	caseStep(t, s, a1, 2, utc(11, 2, 8, 20), 0)
	o1 := caseRow(t, s, "o1", "U", "sf/other", "gate_stop", "resolved", utc(11, 2, 8, 0), utc(11, 2, 20, 0), 3)
	caseStep(t, s, o1, 3, utc(11, 2, 8, 0), 0)
	r := caseReport(t, s, "sf/app")
	// 120 min, 10 min and 30 min: the median is 30 min
	wantFigure(t, "human wait", r.HumanWait, metrics.Figure{Value: 30 * minute, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 30 * minute}})
	if e := caseReport(t, s, "sf/nothing"); e.HumanWait.Has {
		t.Fatalf("a project without waits = %+v", e.HumanWait)
	}
}

func ledgerAt(t *testing.T, s *factoryd.PGStore, task, kind string, eur float64, at time.Time) {
	t.Helper()
	exec(t, s, `INSERT INTO ledger (task_id, kind, ref, eur, created_at) VALUES ($1, $2, 'big', $3, $4)`, task, kind, eur, at)
}

func draw(t *testing.T, s *factoryd.PGStore, repo, task, kind string, caseID int64, eur float64) {
	t.Helper()
	detail := map[string]any{"amount_eur": eur}
	if caseID != 0 {
		detail["case_id"] = caseID
	}
	event(t, s, repo, task, kind, kernel.ViaFactoryd, utc(11, 2, 9, 30), detail)
}

// Case money has two figures over the cases resolved in the window. Resolution
// cost: the cases' steps and the draws naming them. Spend after: the ledger
// rows a resolved case's card made after it, until the card's next case opened
// or the card ended.
//
//	A (done Nov 3 12:00): a1 08:00-10:00, a2 14:00-16:00, a3 18:00 to Nov 3 08:00, all Nov 2
//	D (done Nov 5 00:00): d1 08:00-10:00 and d2 09:00-12:00 on Nov 4, overlapping
//	C (running): c5 08:00-09:00 and c8 (withdrawn) 10:00-11:00 on Nov 4, c9 Oct 28 08:00-09:00, edge Oct 31 20:00 to Nov 1 00:00
func TestCaseMoneyCountsResolutionAndSpendAfter(t *testing.T) {
	s := caseStore(t)
	finished(t, s, "A", "sf/app", "done", utc(11, 3, 12, 0))
	finished(t, s, "D", "sf/app", "done", utc(11, 5, 0, 0))
	put(t, s, card{id: "C", repo: "sf/app", status: "running", created: utc(10, 30, 8, 0)})
	finished(t, s, "O", "sf/other", "done", utc(11, 3, 12, 0))
	a1 := caseRow(t, s, "a1", "A", "sf/app", "gate_stop", "resolved", utc(11, 2, 8, 0), utc(11, 2, 10, 0), 0)
	a2 := caseRow(t, s, "a2", "A", "sf/app", "gate_stop", "resolved", utc(11, 2, 14, 0), utc(11, 2, 16, 0), 0)
	caseRow(t, s, "a3", "A", "sf/app", "gate_stop", "resolved", utc(11, 2, 18, 0), utc(11, 3, 8, 0), 3)
	caseRow(t, s, "d1", "D", "sf/app", "gate_stop", "resolved", utc(11, 4, 8, 0), utc(11, 4, 10, 0), 1)
	caseRow(t, s, "d2", "D", "sf/app", "gate_stop", "resolved", utc(11, 4, 9, 0), utc(11, 4, 12, 0), 2)
	caseRow(t, s, "c5", "C", "sf/app", "gate_stop", "resolved", utc(11, 4, 8, 0), utc(11, 4, 9, 0), 2)
	c8 := caseRow(t, s, "c8", "C", "sf/app", "gate_stop", "withdrawn", utc(11, 4, 10, 0), utc(11, 4, 11, 0), 0)
	caseRow(t, s, "c9", "C", "sf/app", "gate_stop", "resolved", utc(10, 28, 8, 0), utc(10, 28, 9, 0), 0)
	caseRow(t, s, "edge", "C", "sf/app", "gate_stop", "resolved", utc(10, 31, 20, 0), utc(11, 1, 0, 0), 0)
	o1 := caseRow(t, s, "o1", "O", "sf/other", "gate_stop", "resolved", utc(11, 2, 8, 0), utc(11, 2, 20, 0), 3)
	caseStep(t, s, a1, 1, utc(11, 2, 8, 10), 0.12)
	caseStep(t, s, a1, 2, utc(11, 2, 8, 20), 0.30)
	caseStep(t, s, c8, 2, utc(11, 4, 10, 30), 0.50)
	caseStep(t, s, o1, 2, utc(11, 2, 8, 0), 9)
	draw(t, s, "sf/app", "A", kernel.EventCardFunded, a1, 1.5)
	draw(t, s, "sf/app", "A", kernel.EventCardExtended, a2, 0.25)
	draw(t, s, "sf/other", "O", kernel.EventCardFunded, o1, 7)
	draw(t, s, "sf/app", "A", kernel.EventCardFunded, 0, 7) // names no case
	ledgerAt(t, s, "A", "model", 5, utc(11, 2, 9, 0))       // before a1 resolved
	ledgerAt(t, s, "A", "model", 0.84, utc(11, 2, 11, 0))
	ledgerAt(t, s, "A", "tool", 0.10, utc(11, 2, 11, 10))
	ledgerAt(t, s, "A", "resource", 0.20, utc(11, 2, 11, 20))
	ledgerAt(t, s, "A", "standing", 0.40, utc(11, 2, 11, 30)) // no session spend
	ledgerAt(t, s, "A", "model", 6, utc(11, 2, 15, 0))        // inside a2
	ledgerAt(t, s, "A", "model", 0.60, utc(11, 2, 17, 0))
	ledgerAt(t, s, "A", "model", 8, utc(11, 3, 13, 0)) // after A ended
	ledgerAt(t, s, "C", "model", 0.30, utc(10, 28, 12, 0))
	ledgerAt(t, s, "C", "model", 4, utc(11, 4, 11, 30)) // after c8 opened, which cut c5's span
	ledgerAt(t, s, "D", "model", 0.5, utc(11, 4, 11, 0))
	ledgerAt(t, s, "D", "model", 0.7, utc(11, 4, 13, 0))
	ledgerAt(t, s, "O", "model", 3, utc(11, 2, 21, 0))
	r := caseReport(t, s, "sf/app")
	// resolved in the window: a1 a2 a3 d1 d2 c5 edge (c8 was withdrawn, c9 is earlier).
	// resolution cost: a1's steps 0.12 + 0.30, a1's fund 1.50, a2's extension 0.25 = 2.17.
	// after: A 0.84 + 0.10 + 0.20 after a1 before a2 = 1.14 and 0.60 after a2 before a3 = 1.74;
	// D 0.5 belongs to d1 and 0.7 to d2 = 1.2; C's 4 sits behind c8 and counts for none: 2.94.
	// previous window: c9's newest-case row 0.30 and no resolution cost.
	want := metrics.CaseMoneyFigure{AfterEUR: 2.94, ResolveEUR: 2.17, Prev: [2]float64{0.30, 0}, Has: true, PrevHas: true}
	got := r.CaseMoney
	if !got.Has || !got.PrevHas || !near(got.AfterEUR, want.AfterEUR) || !near(got.ResolveEUR, want.ResolveEUR) ||
		!near(got.Prev[0], want.Prev[0]) || !near(got.Prev[1], want.Prev[1]) {
		t.Fatalf("case money = %+v, want %+v", got, want)
	}
	if e := caseReport(t, s, "sf/nothing"); e.CaseMoney.Has {
		t.Fatalf("a project without cases = %+v", e.CaseMoney)
	}
}
