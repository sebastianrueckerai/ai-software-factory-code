package ladder_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const queuedFlag = "queued_over_bound"

func (w *world) monitor() *factoryd.Monitor {
	return &factoryd.Monitor{Store: w.pg, Runner: w.r, Now: time.Now, Policy: func() policy.Tree { return w.tree }}
}

func (w *world) pass(m *factoryd.Monitor) {
	w.t.Helper()
	if err := m.Pass(w.t.Context()); err != nil {
		w.t.Fatalf("Pass: %v", err)
	}
}

// aged files card id on issue, created four hours ago.
func (w *world) aged(id string, issue int64, status string) {
	w.t.Helper()
	w.card(id, status, func(t *kernel.Task) { t.IssueNumber = issue; t.BudgetEUR = 3 })
	w.exec(`UPDATE tasks SET created_at = now() - interval '4 hours' WHERE id = $1`, id)
}

// queuedCard files a queued card held for three hours and passed over by a
// card filed after it and admitted while it waited.
func (w *world) queuedCard(id string, issue int64) {
	w.t.Helper()
	w.aged(id, issue, "queued")
	if err := w.pg.SetQueueReason(w.t.Context(), id, "work bound 3 of 3", time.Now().Add(-3*time.Hour)); err != nil {
		w.t.Fatal(err)
	}
	w.aged(id+"-ahead", issue+100, "merged")
	w.exec(`UPDATE tasks SET created_at = now() - interval '2 hours', admitted_at = now() - interval '1 hour' WHERE id = $1`, id+"-ahead")
}

func (w *world) filed(id string, issue int64) int64 {
	w.t.Helper()
	res, err := w.pg.Record(w.t.Context(), kernel.Event{Repository: demoRepo, TaskID: id, IssueNumber: issue, Kind: kernel.EventCardCreated,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"budget_eur": 3.0}})
	if err != nil {
		w.t.Fatal(err)
	}
	return res
}

func (w *world) cursor() int64 {
	w.t.Helper()
	var id int64
	if err := w.queryRow(`SELECT event_id FROM monitor_cursor`).Scan(&id); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// flags are card id's monitor cases by flag, any status.
func (w *world) flags(id string) map[string]factoryd.Case {
	w.t.Helper()
	cs, err := w.pg.CasesOf(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]factoryd.Case{}
	for _, c := range cs {
		if c.Kind != factoryd.CaseMonitorFlag {
			continue
		}
		flag, _ := c.Facts["flag"].(string)
		if _, twice := out[c.StateKey]; twice {
			w.t.Fatalf("%s has two flag cases on %s", id, c.StateKey)
		}
		out[c.StateKey] = c
		out[flag] = c
	}
	return out
}

// faceUp waits for rung 1 to hand each of card id's live cases up (the
// gateway fake refuses its call) and takes rung 2's hand-up, as rung 2's
// turn does, so each faces the human.
func (w *world) faceUp(id string) {
	w.t.Helper()
	for _, c := range w.openCases(id) {
		if c.Status != factoryd.CaseOpen {
			continue
		}
		await(w.t, "rung 2's step", func() bool {
			for _, s := range w.steps(c.ID) {
				if s.Rung == 2 && s.Outcome == factoryd.StepInProgress {
					return true
				}
			}
			return false
		})
		if _, err := w.r.HandUpRung2(w.t.Context(), id, c.ID, "", factoryd.RungTwoRecommendation{}, nil); err != nil {
			w.t.Fatalf("rung 2's hand-up of case %d: %v", c.ID, err)
		}
	}
}

func (w *world) rows(taskID, kind string) []kernel.Event {
	w.t.Helper()
	evs, err := w.pg.TaskEvents(w.t.Context(), taskID, 500)
	if err != nil {
		w.t.Fatal(err)
	}
	return slices.DeleteFunc(evs, func(e kernel.Event) bool { return e.Kind != kind })
}

func (w *world) commentCount(issue int64) int { return len(w.fj.Issue(demoRepo, issue).Comments) }

func (w *world) issueFor(id string) int64 {
	w.t.Helper()
	return w.fj.AddIssue(demoRepo, "sebastian", "the card of "+id, "work").Number
}

// A new flag opens one case, keyed by flag and state, whichever pass reads
// it: the first pass reads no history, a later event, a batch past a
// hundred and the sweep open nothing twice, the face goes up once and the
// card stays as it is. A face that failed is finished by the next pass.
func TestTheMonitorOpensOneCasePerNewFlagAndFacesItOnce(t *testing.T) {
	w := newWorld(t)
	m := w.monitor()
	issue := w.issueFor("t-q")
	w.queuedCard("t-q", issue)
	w.pass(m)
	if len(w.flags("t-q")) != 0 {
		t.Fatal("the first pass read history")
	}
	for range 100 {
		w.record("t-q", kernel.EventTaskStatus, kernel.FactoryDecider, kernel.ViaFactoryd, nil)
	}
	filed := w.filed("t-q", issue)
	w.pass(m)
	flags := w.flags("t-q")
	c, ok := flags[queuedFlag]
	if !ok || c.Status != factoryd.CaseOpen || c.Facts["wait"] != "queued" || c.Facts["bound"] == nil {
		t.Fatalf("flag cases = %+v, want the queue's case open on its wait", flags)
	}
	if w.cursor() != filed {
		t.Fatalf("cursor = %d, want at the filing %d the second batch read", w.cursor(), filed)
	}
	if w.commentCount(issue) != 0 {
		t.Fatal("a face was posted before rung 2 handed the case up")
	}

	w.fj.FailTimes("POST /api/v1/repos/"+demoRepo+"/issues/"+fmt.Sprint(issue)+"/comments", 1, 500, "{}")
	if _, err := w.r.HandUpRung2(t.Context(), "t-q", c.ID, "", factoryd.RungTwoRecommendation{}, nil); err == nil {
		t.Fatal("HandUpRung2 succeeded with the face's comment refused")
	}
	if got := w.caseByID(c.ID); got.Status != factoryd.CaseOpen || w.commentCount(issue) != 0 {
		t.Fatalf("after the failed face the case is %s with %d comments, want open with none", got.Status, w.commentCount(issue))
	}
	w.record("t-q", kernel.EventMergeDenied, kernel.FactoryDecider, kernel.ViaFactoryd, nil)
	w.pass(m)
	if got := w.caseByID(c.ID); got.Status != factoryd.CaseAtHuman || w.commentCount(issue) != 1 {
		t.Fatalf("after the next pass the case is %s with %d comments, want at the human with one face", got.Status, w.commentCount(issue))
	}

	w.record("t-q", kernel.EventTaskStatus, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"status": "queued"})
	w.pass(m)
	if err := m.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.ReconcileCases(t.Context(), demoRepo); err != nil {
		t.Fatal(err)
	}
	if got := w.caseByID(c.ID); len(w.flags("t-q")) != 2 || got.Status != factoryd.CaseAtHuman || w.commentCount(issue) != 1 {
		t.Fatalf("later passes left %+v with %d comments, want the one case at the human and its one face", w.flags("t-q"), w.commentCount(issue))
	}
	if task, _, _ := w.pg.Task(t.Context(), "t-q"); task.Status != "queued" {
		t.Fatalf("the card is %s, want it queued still", task.Status)
	}
	if intake, err := w.pg.IntakeEvents(t.Context(), "t-q"); err != nil || len(intake) != 0 {
		t.Fatalf("intake rows = %+v, %v; want none: the card asked nothing", intake, err)
	}
}

// An ended card whose issue Finish closed and that still has a live case
// raises issue_open_after_end, and rung 0 closes the issue through Act with
// a note, signalling no run. An issue that stands closed already, and a card
// that failed, has no issue or merged, raise no case; another event opens no
// second case.
func TestTheMonitorsRungZeroClosesTheIssueOfAnEndedCard(t *testing.T) {
	w := newWorld(t)
	m := w.monitor()
	cards := []struct {
		id, status, state string
		noIssue           bool
	}{{"t-closed", "closed", "closed", false}, {"t-done", "done", "done", false}, {"t-failed", "failed", "failed", false}, {"t-noissue", "closed", "closed", true}}
	issues := map[string]int64{}
	for _, c := range cards {
		n := w.issueFor(c.id)
		w.aged(c.id, n, c.status)
		if c.noIssue {
			w.exec(`UPDATE tasks SET issue_number = 0 WHERE id = $1`, c.id)
			n = 0
		}
		issues[c.id] = n
		w.humanCase(c.id, factoryd.CaseSessionCap, "Card used its sessions")
	}
	w.fj.Close(demoRepo, issues["t-done"], "sebastian")
	w.pass(m)
	for _, c := range cards {
		w.record(c.id, kernel.EventTaskEnded, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"state": c.state})
	}
	w.pass(m)

	for id, result := range map[string]string{"t-closed": fmt.Sprintf("Closed #%d.", issues["t-closed"]), "t-done": fmt.Sprintf("#%d was closed already.", issues["t-done"])} {
		c, ok := w.flags(id)["issue_open_after_end"]
		if !ok || c.Status != factoryd.CaseResolved || c.Resolution == nil || c.Resolution.By != kernel.FactoryDecider || c.Resolution.Rung != 0 || c.Resolution.Action != factoryd.ActClose {
			t.Fatalf("%s's flag case = %+v, want issue_open_after_end resolved by the factory on rung 0 with close", id, c)
		}
		steps := w.steps(c.ID)
		if len(steps) != 1 || steps[0].Rung != 0 || len(steps[0].Did) != 1 || steps[0].Did[0].Result != result {
			t.Fatalf("%s's steps = %+v, want rung 0's close: %q", id, steps, result)
		}
	}
	if is := w.fj.Issue(demoRepo, issues["t-closed"]); is.State != "closed" || len(is.Comments) != 1 || is.Comments[0].Body != "This card ended closed, so its issue closes." {
		t.Fatalf("issue #%d = %+v, want closed with the factory's note", issues["t-closed"], is)
	}
	if n := w.commentCount(issues["t-done"]); n != 0 {
		t.Fatalf("an issue closed already got %d comments, want none", n)
	}
	for _, id := range []string{"t-failed", "t-noissue"} {
		if got := w.flags(id); len(got) != 0 {
			t.Fatalf("%s's flag cases = %+v, want none", id, got)
		}
	}
	if len(w.wf.signalled) != 0 {
		t.Fatalf("signals %+v, want none: a flag's case signals no run", w.wf.signalled)
	}
	w.record("t-closed", kernel.EventTaskStatus, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"status": "closed"})
	w.pass(m)
	if len(w.flags("t-closed")) != 2 || w.fj.Issue(demoRepo, issues["t-closed"]).State != "closed" || w.commentCount(issues["t-closed"]) != 1 {
		t.Fatalf("another event opened or closed again: %+v", w.flags("t-closed"))
	}
}

// A queued card with no issue ages into one queued_over_bound case that a
// human may close, and the close tells its run; a queued card with an issue
// is offered no close.
func TestAQueuedCardWithNoIssueIsOfferedTheCloseAndTheCloseTellsItsRun(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	w.pass(m)
	since := time.Now().Add(-2*time.Hour - time.Minute)
	w.aged("t-none", 0, "queued")
	issue := w.issueFor("t-has")
	w.aged("t-has", issue, "queued")
	for id, reason := range map[string]string{"t-none": "no issue", "t-has": "work bound 3 of 3"} {
		if err := w.pg.SetQueueReason(ctx, id, reason, since); err != nil {
			t.Fatal(err)
		}
	}
	w.aged("t-has-ahead", issue+100, "merged")
	w.exec(`UPDATE tasks SET created_at = now() - interval '1 hour 30 minutes', admitted_at = now() - interval '1 hour' WHERE id = 't-has-ahead'`)
	w.filed("t-none", 0)
	w.filed("t-has", issue)
	w.pass(m)
	offered := func(id string) ([]string, factoryd.Case) {
		t.Helper()
		w.faceUp(id)
		c, ok := w.flags(id)[queuedFlag]
		if !ok {
			t.Fatalf("%s: no queued_over_bound case in %+v", id, w.flags(id))
		}
		task, _, err := w.pg.Task(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		f, err := w.r.FactsAtCase(ctx, task, c)
		if err != nil {
			t.Fatal(err)
		}
		return offeredNames(f, 3), c
	}
	names, c := offered("t-none")
	if !slices.Contains(names, factoryd.ActClose) {
		t.Fatalf("the card with no issue is offered %v, want close", names)
	}
	if names, _ := offered("t-has"); slices.Contains(names, factoryd.ActClose) {
		t.Fatalf("a queued card with an issue is offered %v, want no close", names)
	}
	res, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-none", CaseID: c.ID, By: "sebastian", Rung: 3, Res: factoryd.Resolution{Action: factoryd.ActClose}})
	if err != nil || len(res.Did) != 1 || res.Did[0].Result != "Card t-none was told to close." {
		t.Fatalf("the close = %+v, %v; want t-none told to close", res.Did, err)
	}
	if !slices.Contains(w.wf.signalled, "t-none "+factoryd.SignalIssueClosed) {
		t.Fatalf("signals %v, want the close sent to t-none's run", w.wf.signalled)
	}
}

// A card waiting on a plan that has waited at the human past the dependency
// bound opens one case naming the plan, its ask and since when; the plan's
// own wait opens none of the card's.
func TestACardWaitingOnAPlanAtTheHumanOpensOneCaseNamingThePlansAsk(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	w.aged("p-dep", w.issueFor("p-dep"), "waiting-human")
	w.exec(`UPDATE tasks SET track = 'plan' WHERE id = 'p-dep'`)
	issue := w.issueFor("t-dep")
	w.aged("t-dep", issue, "waiting-deps")
	if err := w.pg.AddTaskDeps(ctx, "t-dep", []string{"p-dep"}); err != nil {
		t.Fatal(err)
	}
	plan := w.humanCase("p-dep", factoryd.CasePlanConfirmation, "Confirm the plan?")
	w.exec(`UPDATE cases SET opened_at = now() - interval '51 hours' WHERE id = $1`, plan.ID)
	w.pass(m)
	since := time.Now().Add(-50 * time.Hour)
	for _, e := range []struct {
		kind   string
		detail map[string]any
	}{{kernel.EventCardCreated, map[string]any{"budget_eur": 3.0}}, {kernel.EventTaskStatus, map[string]any{"status": "waiting-deps"}}} {
		if _, err := w.pg.Record(ctx, kernel.Event{Repository: demoRepo, TaskID: "t-dep", IssueNumber: issue, Kind: e.kind,
			Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: e.detail, At: since}); err != nil {
			t.Fatal(err)
		}
	}
	w.pass(m)
	w.pass(m)
	w.pass(m)
	var flags []factoryd.Case
	for _, c := range w.flags("t-dep") {
		if c.Facts["flag"] == "wait_over_bound" {
			flags = append(flags, c)
		}
	}
	if len(flags) == 0 || flags[0].Facts["wait"] != "dependency" {
		t.Fatalf("t-dep's flag cases = %+v, want a wait_over_bound on the dependency wait", flags)
	}
	task, _, _ := w.pg.Task(ctx, "t-dep")
	pl, _, _ := w.pg.Task(ctx, "p-dep")
	want := fmt.Sprintf(`The card waits on plan #%d, which waits on a human to answer "Confirm the plan?" since `, pl.IssueNumber)
	if left := factoryd.CaseFace(flags[0], task, factoryd.CaseAsk{}).Story.Left; !strings.HasPrefix(left, want) {
		t.Fatalf("what is left on the face = %q, want it to begin %q", left, want)
	}
	if got := w.flags("p-dep"); len(got) != 0 {
		t.Fatalf("p-dep's flag cases = %+v, want none", got)
	}
}

// The wake pass climbs a due open case of a live card once, rung 0 first;
// the case of a card that ended and a case at the human it keeps are left to
// the heal and the human.
func TestTheWakePassClimbsADueOpenCaseOnce(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	w.aged("t-live", w.issueFor("t-live"), "running")
	w.aged("t-ended", w.issueFor("t-ended"), "done")
	live := w.openCase(factoryd.CaseOther, "t-live", "the stop")
	ended := w.openCase(factoryd.CaseOther, "t-ended", "the stop")
	human := w.humanCase("t-live", factoryd.CaseSessionCap, "the cap")
	past := time.Now().Add(-time.Minute)
	for _, id := range []int64{live.ID, ended.ID, human.ID} {
		if err := w.pg.SetCaseWake(ctx, id, 0, nil, &past); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := m.WakeCases(ctx); err != nil {
			t.Fatal(err)
		}
	}
	rung0 := func(id int64) int {
		n := 0
		for _, s := range w.steps(id) {
			if s.Rung == 0 {
				n++
			}
		}
		return n
	}
	if n := rung0(live.ID); n != 1 {
		t.Fatalf("the live card's case has %d rung 0 steps after two wake passes, want its one", n)
	}
	if got := w.steps(ended.ID); len(got) != 0 {
		t.Fatalf("the ended card's case = %+v, want it left to the heal", got)
	}
	if got := w.caseByID(human.ID); got.Status != factoryd.CaseAtHuman {
		t.Fatalf("the case at the human = %s, want it kept there", got.Status)
	}
}
