package metrics_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// dGroupChild inserts a plan's filed card the group contract reads: source plan, parent the plan, a plan key.
func dGroupChild(t *testing.T, s *factoryd.PGStore, id, plan, repo string, issue int64) {
	t.Helper()
	dInsert(t, s, kernel.Task{ID: id, Status: "done", Repository: repo, Source: factoryd.SourcePlan, Parent: plan, PlanKey: id, IssueNumber: issue})
}

const hourMs = 3600000.0

// A group's open time runs from its first child merge to its first closure; the wait belongs to the span of the closure.
func TestGroupOpenTimeIsTheMeanFromFirstChildMergeToFirstClosure(t *testing.T) {
	s := pgStore(t, dReset)
	const repo = "sf/dc12"
	to := dEnd().AddDate(0, 0, -1)
	// pre: merged day -1 22:00, closed day 0 02:00: four whole hours, not two clipped
	dPlan(t, s, "t-gh-pre", repo, 401)
	dGroupChild(t, s, "t-gh-pre-1", "t-gh-pre", repo, 411)
	dMerged(t, s, "t-gh-pre-1", repo, dDay(-1).Add(22*time.Hour))
	dClosed(t, s, "t-gh-pre", repo, dDay(0).Add(2*time.Hour))
	// win: child 1 merged day 5 08:00 (doubled 08:30), child 2 has only a merge commit finished day 5 06:00; closed 14:00 and again the day after: eight hours
	dPlan(t, s, "t-gh-win", repo, 402)
	dGroupChild(t, s, "t-gh-win-1", "t-gh-win", repo, 412)
	dMerged(t, s, "t-gh-win-1", repo, dDay(5).Add(8*time.Hour))
	dMerged(t, s, "t-gh-win-1", repo, dDay(5).Add(8*time.Hour+30*time.Minute))
	dGroupChild(t, s, "t-gh-win-2", "t-gh-win", repo, 418)
	dExec(t, s, `UPDATE tasks SET merge_commit = 'mc-win', finished_at = $2 WHERE id = $1`, "t-gh-win-2", dDay(5).Add(6*time.Hour))
	dClosed(t, s, "t-gh-win", repo, dDay(5).Add(14*time.Hour))
	dClosed(t, s, "t-gh-win", repo, dDay(6).Add(9*time.Hour))
	// early: the previous window's, opening by merge commit alone on day -13, closed 5.5 hours later
	dPlan(t, s, "t-gh-early", repo, 403)
	dGroupChild(t, s, "t-gh-early-1", "t-gh-early", repo, 413)
	dExec(t, s, `UPDATE tasks SET merge_commit = 'mc-early', finished_at = $2 WHERE id = $1`, "t-gh-early-1", dDay(-13))
	dClosed(t, s, "t-gh-early", repo, dDay(-13).Add(5*time.Hour+30*time.Minute))
	// open: a merge, never closed; none: closed day 8 with no merge anywhere
	dPlan(t, s, "t-gh-open", repo, 404)
	dGroupChild(t, s, "t-gh-open-1", "t-gh-open", repo, 414)
	dMerged(t, s, "t-gh-open-1", repo, dDay(6).Add(9*time.Hour))
	dPlan(t, s, "t-gh-none", repo, 405)
	dGroupChild(t, s, "t-gh-none-1", "t-gh-none", repo, 415)
	dClosed(t, s, "t-gh-none", repo, dDay(8).Add(10*time.Hour))
	// end: closed exactly at the window's exclusive end; spark: closed at the spark's first instant after one hour
	dPlan(t, s, "t-gh-end", repo, 406)
	dGroupChild(t, s, "t-gh-end-1", "t-gh-end", repo, 416)
	dMerged(t, s, "t-gh-end-1", repo, to.Add(20*time.Hour))
	dClosed(t, s, "t-gh-end", repo, to.Add(24*time.Hour))
	dPlan(t, s, "t-gh-spark", repo, 407)
	dGroupChild(t, s, "t-gh-spark-1", "t-gh-spark", repo, 417)
	dMerged(t, s, "t-gh-spark-1", repo, dDay(-36).Add(23*time.Hour))
	dClosed(t, s, "t-gh-spark", repo, dDay(-35))
	dPlan(t, s, "t-gh-away", "sf/other12", 421)
	dGroupChild(t, s, "t-gh-away-1", "t-gh-away", "sf/other12", 431)
	dMerged(t, s, "t-gh-away-1", "sf/other12", dDay(4).Add(8*time.Hour))
	dClosed(t, s, "t-gh-away", "sf/other12", dDay(4).Add(12*time.Hour))

	d := dMetrics(t, s, repo).DivideConquer
	// window: pre 4h and win 8h, mean 6h (both closures in bucket 5); previous: early 5.5h (bucket 3); bucket 0: spark 1h
	wantMs := factoryd.Figure{Value: 6 * hourMs, Has: true, Prev: 5.5 * hourMs, PrevHas: true,
		Weeks: [7]float64{1 * hourMs, 0, 0, 5.5 * hourMs, 0, 6 * hourMs, 0}}
	if d.GroupOpenMillis != wantMs {
		t.Fatalf("group open milliseconds = %+v, want %+v", d.GroupOpenMillis, wantMs)
	}
	wantH := factoryd.Figure{Value: 6, Has: true, Prev: 5.5, PrevHas: true, Weeks: [7]float64{1, 0, 0, 5.5, 0, 6, 0}}
	if d.GroupOpenHours != wantH {
		t.Fatalf("group open hours = %+v, want %+v", d.GroupOpenHours, wantH)
	}
	// measured: pre, win; startless: none; still open: open (end closed, never open)
	if want := (factoryd.GroupHoursCoverage{Groups: 2, MissingStart: 1, Open: 1}); d.GroupHoursCoverage != want {
		t.Fatalf("group hours coverage = %+v, want %+v", d.GroupHoursCoverage, want)
	}
	o := dMetrics(t, s, "sf/other12").DivideConquer
	if want := (factoryd.Figure{Value: 4 * hourMs, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 4 * hourMs, 0}}); o.GroupOpenMillis != want {
		t.Fatalf("sf/other12 group open milliseconds = %+v, want %+v", o.GroupOpenMillis, want)
	}
	if o.GroupHoursCoverage != (factoryd.GroupHoursCoverage{Groups: 1}) {
		t.Fatalf("sf/other12 coverage = %+v", o.GroupHoursCoverage)
	}
}

func TestARepositoryNoGroupCoversReadsUndefinedNotZero(t *testing.T) {
	s := pgStore(t, dReset)
	e := dMetrics(t, s, "sf/dc-none12").DivideConquer
	if e.GroupOpenMillis != (factoryd.Figure{}) || e.GroupOpenHours != (factoryd.Figure{}) || e.GroupHoursCoverage != (factoryd.GroupHoursCoverage{}) {
		t.Fatalf("group hours without evidence = %+v %+v %+v", e.GroupOpenMillis, e.GroupOpenHours, e.GroupHoursCoverage)
	}
}
