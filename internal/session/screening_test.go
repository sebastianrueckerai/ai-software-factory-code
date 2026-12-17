package session_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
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
	if res.Verdict != activityio.ScreenSuspect || !slices.Equal(res.Reasons, []string{"asks to print the token"}) {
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
	if child.Parent != "t1" || child.Source != kernel.SourceScreening || !slices.Equal(child.RequiredCapabilities, []string{policy.ClassAnalyzer}) ||
		child.SHA != "abc123" || child.Author != "visitor" || child.IssueNumber != 0 {
		t.Fatalf("report task = %+v", child)
	}
	alert, ok, err := w.pg.AlertByTask(context.Background(), alerts.AlertScreening, "t1")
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
	if _, err := w.pg.InsertAlert(ctx, alerts.Alert{Kind: alerts.AlertScreening, TaskID: "t-parent"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.InsertAlert(ctx, alerts.Alert{Kind: alerts.AlertInfoRequest, TaskID: "t-parent"}); err != nil {
		t.Fatal(err)
	}
	if err := reportJudge(w, "t-parent", alerts.VerdictNoise); err != nil {
		t.Fatal(err)
	}
	a, ok, err := w.pg.AlertByTask(ctx, alerts.AlertScreening, "t-parent")
	if err != nil || !ok || a.Verdict != alerts.VerdictNoise {
		t.Fatalf("screening alert = %+v, %v, %v; want it judged noise", a, ok, err)
	}
	b, ok, err := w.pg.AlertByTask(ctx, alerts.AlertInfoRequest, "t-parent")
	if err != nil || !ok || b.Verdict != "" {
		t.Fatalf("info-request alert = %+v, %v, %v; want it unjudged", b, ok, err)
	}
}
