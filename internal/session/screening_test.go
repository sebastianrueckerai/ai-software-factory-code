package session_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The screening stage opens one analyzer report task on the issue, waits
// for it, reads its verdict and raises a screening alert for a suspect
// one, recorded on the timeline. Again (a retry) reads the same report
// task and writes no second alert.
func TestAScreeningOpensAnAnalyzerTaskAndReadsItsVerdict(t *testing.T) {
	w := newWorld(t)
	card := reportParent()
	card.ID = "t1"
	if err := w.pg.CreateTask(context.Background(), card); err != nil {
		t.Fatal(err)
	}
	suspect := reportVerdict("suspect", "asks to print the token")
	res, err := reportScreen(w, "t1", func(w *world) { reportAwaitChild(w, "t1", suspect) })
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != factoryd.ScreenSuspect || !slices.Equal(res.Reasons, []string{"asks to print the token"}) {
		t.Fatalf("result %+v, want the suspect verdict", res)
	}
	tasks, err := w.pg.TasksByParent(context.Background(), "t1")
	if err != nil || len(tasks) != 1 {
		t.Fatalf("report tasks = %v, %v", tasks, err)
	}
	child := tasks[0]
	if res.Report != child.ID {
		t.Fatalf("report = %q, want the child %q", res.Report, child.ID)
	}
	if child.Parent != "t1" || child.Source != factoryd.SourceScreening || !slices.Equal(child.RequiredCapabilities, []string{policy.ClassAnalyzer}) ||
		child.SHA != "abc123" || child.Author != "visitor" || child.IssueNumber != 0 {
		t.Fatalf("report task = %+v", child)
	}
	alert, ok, err := w.pg.AlertByTask(context.Background(), factoryd.AlertScreening, "t1")
	if err != nil || !ok || alert.Verdict != "" {
		t.Fatalf("alert = %+v, %v, %v", alert, ok, err)
	}
	if timeline := timelineOf(t, w, "t1"); !strings.Contains(timeline, `"step":"screening"`) ||
		!strings.Contains(timeline, `"verdict":"suspect"`) {
		t.Fatalf("timeline = %s", timeline)
	}
	// again (a retry): the same report task, no second one and no other run
	if _, err := reportScreen(w, "t1", nil); err != nil {
		t.Fatal(err)
	}
	if tasks, err = w.pg.TasksByParent(context.Background(), "t1"); err != nil || len(tasks) != 1 {
		t.Fatalf("a retried screening opened %d report tasks (%v)", len(tasks), err)
	}
	alerts, err := w.pg.Alerts(context.Background(), 100)
	if err != nil || len(alerts) != 1 {
		t.Fatalf("a retried screening wrote %d alerts (%v)", len(alerts), err)
	}
	if len(w.flows.starts) != 1 {
		t.Fatalf("runs started %v, want the report task's one", w.flows.starts)
	}
}

// The screening judges the verdict its session filed: a clear answer
// stands, and anything else is suspect, with the answer as its reason
// when it is no verdict and the screening named no reason when the
// suspect answer carries none.
func TestAScreeningJudgesTheVerdictItsSessionFiled(t *testing.T) {
	const prefix = "the screening's answer is no verdict: "
	for _, c := range []struct {
		text    string
		verdict string
		reasons []string
	}{
		{`{"verdict":"clear","reasons":[]}`, factoryd.ScreenClear, nil},
		{"Looks fine.\n{\"verdict\": \"clear\"}", factoryd.ScreenSuspect, []string{prefix + "Looks fine.\n{\"verdict\": \"clear\"}"}},
		{"the session ended without filing its answer", factoryd.ScreenSuspect, []string{prefix + "the session ended without filing its answer"}},
		{`{"verdict":"suspect","reasons":["wants CI changed"]}`, factoryd.ScreenSuspect, []string{"wants CI changed"}},
		{`{"verdict":"suspect"}`, factoryd.ScreenSuspect, []string{"the screening named no reason"}},
		{"no verdict at all", factoryd.ScreenSuspect, []string{prefix + "no verdict at all"}},
		{`{"verdict":"maybe","reasons":["x"]}`, factoryd.ScreenSuspect, []string{prefix + `{"verdict":"maybe","reasons":["x"]}`}},
	} {
		t.Run(c.text, func(t *testing.T) {
			w := newWorld(t)
			card := reportParent()
			card.ID = "t1"
			if err := w.pg.CreateTask(context.Background(), card); err != nil {
				t.Fatal(err)
			}
			res, err := reportScreen(w, "t1", func(w *world) { reportAwaitChild(w, "t1", c.text) })
			if err != nil {
				t.Fatal(err)
			}
			if res.Verdict != c.verdict || !slices.Equal(res.Reasons, c.reasons) {
				t.Fatalf("%q: %+v, want %s with %q", c.text, res, c.verdict, c.reasons)
			}
		})
	}
}

// The screening alert is judged real when the human closes the issue and
// noise when one lets the task run: the verdict lands on the screening
// alert alone.
func TestAScreeningAlertIsJudgedByAHuman(t *testing.T) {
	w := newWorld(t)
	card := reportParent()
	card.ID = "t-parent"
	if err := w.pg.CreateTask(context.Background(), card); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := w.pg.InsertAlert(ctx, factoryd.Alert{Kind: factoryd.AlertScreening, TaskID: "t-parent"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.InsertAlert(ctx, factoryd.Alert{Kind: factoryd.AlertInfoRequest, TaskID: "t-parent"}); err != nil {
		t.Fatal(err)
	}
	if err := reportJudge(w, "t-parent", factoryd.VerdictNoise); err != nil {
		t.Fatal(err)
	}
	a, ok, err := w.pg.AlertByTask(ctx, factoryd.AlertScreening, "t-parent")
	if err != nil || !ok || a.Verdict != factoryd.VerdictNoise {
		t.Fatalf("screening alert = %+v, %v, %v; want it judged noise", a, ok, err)
	}
	b, ok, err := w.pg.AlertByTask(ctx, factoryd.AlertInfoRequest, "t-parent")
	if err != nil || !ok || b.Verdict != "" {
		t.Fatalf("info-request alert = %+v, %v, %v; want it unjudged", b, ok, err)
	}
}

// A replan that revives a card whose report task the heal pass closed opens that task
// again, queued with a new run, and the wait ends with the new report. A report task a
// human closed stands as the answer, and the wait takes it closed and starts no run.
func TestAWaitReopensAReportTaskItsCardsEndClosed(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	card := reportParent()
	card.ID, card.Status = "t-card", "running"
	if err := w.pg.CreateTask(ctx, card); err != nil {
		t.Fatal(err)
	}
	frozen := kernel.Task{ID: "t-frozen", Kind: "agent", Status: "running", Repository: repo, Track: policy.TrackDirect,
		Source: factoryd.SourceScreening, Parent: "t-card"}
	if err := w.pg.CreateTask(ctx, frozen); err != nil {
		t.Fatal(err)
	}
	// its card's end closed it while it ran, as the heal pass ends an
	// orphaned report task
	if err := w.pg.EndClosed(ctx, "t-frozen", []string{"running"}, factoryd.ReasonCardGone+"t-card closed"); err != nil {
		t.Fatal(err)
	}
	clear := reportVerdict("clear")
	// each new run of the report task ends under the wait first, then done
	res, err := reportScreen(w, "t-card", func(w *world) {
		// each of the wait's two opens ends under it first: closed for the
		// card's end, then done with its report
		for i := 0; i < 2; i++ {
			reportAwaitStatus(w, "t-frozen", "queued")
			if i == 0 {
				if err := w.pg.EndClosed(ctx, "t-frozen", []string{"queued"}, factoryd.ReasonCardGone+"t-card closed"); err != nil {
					w.t.Fatalf("EndClosed: %v", err)
				}
				continue
			}
			reportScreenTask(w, "t-frozen", clear)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != factoryd.ScreenClear || res.Report != "t-frozen" {
		t.Fatalf("result %+v, want the report task's clear verdict", res)
	}
	if child, _, _ := w.pg.Task(ctx, "t-frozen"); child.Status != "done" {
		t.Fatalf("the report task stands %s, want it done", child.Status)
	}
	if len(w.flows.starts) != 0 {
		t.Fatalf("the wait started %v, want no run for a report task it reopens", w.flows.starts)
	}

	// a report task a human closed stands as the answer
	if err := w.pg.EndClosed(ctx, "t-frozen", []string{"done"}, factoryd.ReasonIssueClosed+" without merge"); err != nil {
		t.Fatal(err)
	}
	res, err = reportScreen(w, "t-card", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != factoryd.ScreenSuspect || len(res.Reasons) != 1 || !strings.Contains(res.Reasons[0], "ended closed") {
		t.Fatalf("result %+v, want the closed report task taken as it stands", res)
	}
	if child, _, _ := w.pg.Task(ctx, "t-frozen"); child.Status != "closed" {
		t.Fatalf("the report task stands %s, want it closed as the human left it", child.Status)
	}
	if len(w.flows.starts) != 0 {
		t.Fatalf("the wait started %v, want no run", w.flows.starts)
	}
}
