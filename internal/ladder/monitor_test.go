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
	res, err := w.pg.Record(w.t.Context(), kernel.Event{Repository: demoRepo, TaskID: id, IssueNumber: issue, Kind: factoryd.EventCardCreated,
		Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd, Detail: map[string]any{"budget_eur": 3.0}})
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

func (w *world) taskIssue(id string) int64 {
	w.t.Helper()
	return w.issueOf(id)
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
		w.record("t-q", factoryd.EventTaskStatus, factoryd.FactoryDecider, factoryd.ViaFactoryd, nil)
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
	w.record("t-q", factoryd.EventMergeDenied, factoryd.FactoryDecider, factoryd.ViaFactoryd, nil)
	w.pass(m)
	if got := w.caseByID(c.ID); got.Status != factoryd.CaseAtHuman || w.commentCount(issue) != 1 {
		t.Fatalf("after the next pass the case is %s with %d comments, want at the human with one face", got.Status, w.commentCount(issue))
	}

	w.record("t-q", factoryd.EventTaskStatus, factoryd.FactoryDecider, factoryd.ViaFactoryd, map[string]any{"status": "queued"})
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

// A card whose timeline cannot be read is logged and skipped, and the pass
// goes on to the next card and past both events.
func TestTheMonitorGoesOnPastACardItCannotRead(t *testing.T) {
	w := newWorld(t)
	m := w.monitor()
	w.pass(m)
	bad := w.issueFor("t-bad")
	w.aged("t-bad", bad, "running")
	good := w.issueFor("t-good")
	w.queuedCard("t-good", good)
	w.fj.Fail("GET /api/v1/repos/"+demoRepo+"/issues/"+fmt.Sprint(bad), 500, "{}")
	w.filed("t-bad", bad)
	last := w.filed("t-good", good)
	w.pass(m)
	if _, ok := w.flags("t-good")[queuedFlag]; !ok {
		t.Fatal("the card after the unreadable one opened no case")
	}
	if w.cursor() != last {
		t.Fatalf("cursor = %d, want %d past both cards' events", w.cursor(), last)
	}
}

// A running card quiet since its filing raises one case beside its run: the
// run stays running and a later event opens nothing.
func TestTheMonitorFacesAQuietRunBesideIt(t *testing.T) {
	w := newWorld(t)
	m := w.monitor()
	issue := w.issueFor("t-quiet")
	w.aged("t-quiet", issue, "running")
	w.pass(m)
	w.filed("t-quiet", issue)
	w.pass(m)
	w.faceUp("t-quiet")
	c, ok := w.flags("t-quiet")["wait_over_bound"]
	if !ok || c.Status != factoryd.CaseAtHuman || c.Facts["wait"] != "run_quiet" {
		t.Fatalf("flag cases = %+v, want wait_over_bound on run_quiet at the human", w.flags("t-quiet"))
	}
	if task, _, _ := w.pg.Task(t.Context(), "t-quiet"); task.Status != "running" || w.commentCount(issue) != 1 {
		t.Fatalf("the card is %s with %d comments, want it running with one face", task.Status, w.commentCount(issue))
	}
	w.record("t-quiet", factoryd.EventMergeDenied, factoryd.FactoryDecider, factoryd.ViaFactoryd, nil)
	w.pass(m)
	if len(w.flags("t-quiet")) != 2 || w.commentCount(issue) != 1 {
		t.Fatalf("a later event left %d flag keys and %d comments, want the one case and its face", len(w.flags("t-quiet")), w.commentCount(issue))
	}
}

// A flag's case is withdrawn once its flag no longer holds, by a withdrawal
// row naming it where it was faced: a stale flag, the queue's wait ended, an
// issue closed on the forge alone or by its own row.
func TestTheMonitorWithdrawsACaseWhoseFlagNoLongerHolds(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	w.pass(m)
	issue := w.issueFor("t-q")
	w.queuedCard("t-q", issue)
	staleLine := "Monitor flag: checkin_cut(+0:20)"
	stale := w.humanCase("t-q", factoryd.CaseMonitorFlag, staleLine)
	w.exec(`UPDATE cases SET state_key = 'checkin_cut|+0:20', facts = facts || '{"flag":"checkin_cut","state":"+0:20"}' WHERE id = $1`, stale.ID)
	run := w.humanCase("t-q", factoryd.CaseAgentEscalate, "Which file?")
	w.filed("t-q", issue)
	w.pass(m)
	w.faceUp("t-q")
	queue := w.flags("t-q")[queuedFlag]
	if queue.Status != factoryd.CaseAtHuman {
		t.Fatalf("the queue's case = %+v, want it at the human", queue)
	}
	w.wantState(stale, factoryd.CaseWithdrawn, "the flag no longer holds")
	if err := w.pg.SetAdmitted(ctx, "t-q"); err != nil {
		t.Fatal(err)
	}
	w.record("t-q", factoryd.EventMergeDenied, factoryd.FactoryDecider, factoryd.ViaFactoryd, nil)
	w.pass(m)
	w.wantState(queue, factoryd.CaseWithdrawn, "the wait ended")
	if got := w.caseByID(run.ID); got.Status != factoryd.CaseAtHuman {
		t.Fatalf("the run's own case = %s, want it at the human", got.Status)
	}
	if n := w.commentCount(issue); n != 2 {
		t.Fatalf("comments = %d, want the queue's face and its withdrawal", n)
	}
	rows := w.rows("t-q", factoryd.EventQuestionWithdrawn)
	if len(rows) != 2 || rows[0].Detail["case_id"] != float64(queue.ID) || rows[0].Detail["reason"] != "the wait ended" || rows[0].Detail["withdrawal"] == nil {
		t.Fatalf("withdrawal rows = %+v, want the stale flag's, then the queue's naming its comment", rows)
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
		w.record(c.id, factoryd.EventTaskEnded, factoryd.FactoryDecider, factoryd.ViaFactoryd, map[string]any{"state": c.state})
	}
	w.pass(m)

	for id, result := range map[string]string{"t-closed": fmt.Sprintf("Closed #%d.", issues["t-closed"]), "t-done": fmt.Sprintf("#%d was closed already.", issues["t-done"])} {
		c, ok := w.flags(id)["issue_open_after_end"]
		if !ok || c.Status != factoryd.CaseResolved || c.Resolution == nil || c.Resolution.By != factoryd.FactoryDecider || c.Resolution.Rung != 0 || c.Resolution.Action != factoryd.ActClose {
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
	w.record("t-closed", factoryd.EventTaskStatus, factoryd.FactoryDecider, factoryd.ViaFactoryd, map[string]any{"status": "closed"})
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

// A flag that fires after a push whose checks have not reported opens its
// case on the branch head the pull request shows, not the head judged last.
func TestAFlagsCaseJudgesTheBranchHeadNotTheHeadJudgedLast(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	issue := w.issueFor("t-br")
	w.aged("t-br", issue, "running")
	fork := w.fj.BotUser + "/demo-app"
	w.fj.AddRepo(fork, map[string]string{"README.md": "# app\n"})
	w.fj.Commit(fork, "factory/t-br", "the push", map[string]string{"a.go": "package a"})
	h2 := w.fj.Branch(fork, "factory/t-br")
	tl := `{"step":"checks","time":"2026-11-04T10:00:00Z","commit":"h1","state":"failure"}
{"step":"pushed","time":"2026-11-04T10:30:00Z","session":"s2","commit":"` + h2 + `"}
{"step":"checkin","time":"2026-11-04T11:00:00Z","moment":"session"}
`
	if err := w.obj.Put(ctx, "sessions/t-br/timeline.jsonl", []byte(tl)); err != nil {
		t.Fatal(err)
	}
	w.pass(m)
	w.record("t-br", factoryd.EventSessionEnd, factoryd.FactoryDecider, factoryd.ViaFactoryd, map[string]any{"session": "s3"})
	w.pass(m)
	var cut []factoryd.Case
	for _, c := range w.flags("t-br") {
		if c.Facts["flag"] == "checkin_cut" {
			cut = append(cut, c)
		}
	}
	if len(cut) == 0 || cut[0].Facts["head"] != h2 {
		t.Fatalf("checkin_cut cases = %+v, want one on the branch's head %s", cut, h2)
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
	}{{factoryd.EventCardCreated, map[string]any{"budget_eur": 3.0}}, {factoryd.EventTaskStatus, map[string]any{"status": "waiting-deps"}}} {
		if _, err := w.pg.Record(ctx, kernel.Event{Repository: demoRepo, TaskID: "t-dep", IssueNumber: issue, Kind: e.kind,
			Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd, Detail: e.detail, At: since}); err != nil {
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

// A human's close of an ended card keeps the human's note: on the open issue
// as the close's comment, on a closed issue as a comment of its own, and a
// flag's case signals no run.
func TestAHumansCloseOfAnEndedCardKeepsTheirNote(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	note := "sebastian answered with “End the card”.\n\n```\nnot worth it\n```"
	open, shut := w.issueFor("t-n1"), w.issueFor("t-n2")
	w.aged("t-n1", open, "closed")
	w.aged("t-n2", shut, "done")
	w.fj.Close(demoRepo, shut, "sebastian")
	for id, result := range map[string]string{"t-n1": fmt.Sprintf("Closed #%d.", open), "t-n2": fmt.Sprintf("#%d was closed already.", shut)} {
		c := w.humanCase(id, factoryd.CaseSessionCap, "p")
		out, err := w.r.Act(ctx, factoryd.ActInput{TaskID: id, CaseID: c.ID, By: "sebastian", Rung: 3, Res: factoryd.Resolution{Action: factoryd.ActClose, Note: "not worth it"}})
		if err != nil || len(out.Did) != 1 || out.Did[0].Result != result {
			t.Fatalf("%s: Act = %+v, %v; want the close: %q", id, out.Did, err, result)
		}
	}
	for _, n := range []int64{open, shut} {
		if got := w.commentsOn(n); len(got) != 1 || got[0] != note {
			t.Fatalf("issue #%d comments = %q, want the note once", n, got)
		}
	}
	if w.fj.Issue(demoRepo, open).State != "closed" || len(w.wf.signalled) != 0 {
		t.Fatalf("#%d is %s, signals %v; want it closed and no signal", open, w.fj.Issue(demoRepo, open).State, w.wf.signalled)
	}
}

// A rung's step past its due on a live case raises wait_over_bound, which
// rung 0 ends through Act with no face, so the case climbs to the human; a
// step of another card is left to its own pass, and the next pass opens
// nothing.
func TestARungsStepPastItsBoundIsEndedAndTheCaseClimbs(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	overdue := func(id string) factoryd.Case {
		t.Helper()
		w.aged(id, w.issueFor(id), "waiting-human")
		held := w.openCase(factoryd.CaseOther, id, "p")
		due := time.Now().Add(-5 * time.Minute)
		step, err := w.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: held.ID, Rung: 1, Actor: "rung 1", DueAt: &due})
		if err != nil {
			t.Fatal(err)
		}
		w.exec(`UPDATE case_steps SET started_at = now() - interval '40 minutes' WHERE id = $1`, step)
		return held
	}
	held := overdue("t-over")
	other := overdue("t-other")
	w.pass(m)
	w.filed("t-over", w.issueOf("t-over"))
	w.pass(m)
	w.faceUp("t-over")
	flag, ok := w.flags("t-over")["wait_over_bound"]
	if !ok {
		t.Fatalf("t-over's flag cases = %+v, want wait_over_bound", w.flags("t-over"))
	}
	const ended = "ended the overdue step: the check-in did not answer within 35m"
	if flag.Status != factoryd.CaseWithdrawn || flag.Facts["wait"] != "rung_answer" || flag.Facts["owner_rung"] != 1.0 ||
		flag.Resolution == nil || flag.Resolution.By != factoryd.FactoryDecider || flag.Resolution.Rung != 0 || flag.Resolution.Reason != ended {
		t.Fatalf("t-over's flag case = %+v, want it ended by factoryd on rung 0 naming the step it ended", flag)
	}
	if steps := w.steps(flag.ID); len(steps) != 1 || steps[0].Rung != 0 || steps[0].Grounds != ended || steps[0].Outcome != factoryd.StepWithdrawn {
		t.Fatalf("the flag's steps = %+v, want rung 0's one step", steps)
	}
	if n := w.commentCount(w.issueOf("t-over")); n != 1 {
		t.Fatalf("t-over's issue has %d comments, want the one face of the case whose rung did not answer and none for the flag", n)
	}
	var rungs []int
	for _, s := range w.steps(held.ID) {
		rungs = append(rungs, s.Rung)
	}
	if got := w.steps(held.ID); len(got) != 3 || got[0].Outcome != factoryd.StepHandedUp || got[0].Found != "the rung did not answer within 35m" || !slices.Equal(rungs, []int{1, 2, 3}) {
		t.Fatalf("the held case's steps = %+v, want rung 1's handed up as unanswered, rung 2's, then the human's", got)
	}
	if left := w.steps(other.ID); len(left) != 1 || left[0].Outcome != factoryd.StepInProgress {
		t.Fatalf("the other card's step = %+v, want it in progress", left)
	}
	w.record("t-over", factoryd.EventMergeDenied, factoryd.FactoryDecider, factoryd.ViaFactoryd, nil)
	w.pass(m)
	if n := len(w.flags("t-over")); n != 2 {
		t.Fatalf("another pass left %d flag keys, want the one case", n)
	}
}

// The monitor reads its own event kinds past a cursor that moves forward
// only, oldest first, in batches of the limit; the first read plants the
// cursor at the newest event and answers nothing.
func TestTheMonitorsFirstReadPlantsItsCursorAndTheCursorOnlyMovesForward(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	record := func(kind string) int64 {
		t.Helper()
		id, err := w.pg.Record(ctx, kernel.Event{Repository: demoRepo, TaskID: "t1", Kind: kind, Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	newest := record(factoryd.EventSessionEnd)
	w.pass(m)
	if got := w.cursor(); got != newest {
		t.Fatalf("the first pass planted the cursor at %d, want the newest event %d", got, newest)
	}
	review := record(factoryd.EventModelReview)
	record(factoryd.EventSessionStarted)
	audit := record(factoryd.EventGateAudit)
	read := func(after int64, limit int) []int64 {
		t.Helper()
		evs, err := w.pg.MonitorEvents(ctx, after, []string{factoryd.EventSessionEnd, factoryd.EventModelReview, factoryd.EventGateAudit}, limit)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for _, e := range evs {
			ids = append(ids, e.ID)
		}
		return ids
	}
	if got := read(newest, 100); !slices.Equal(got, []int64{review, audit}) {
		t.Fatalf("read = %v, want the review %d and the audit %d, not the session's start", got, review, audit)
	}
	if got := read(newest, 1); !slices.Equal(got, []int64{review}) {
		t.Fatalf("read of one = %v, want the review", got)
	}
	for _, id := range []int64{audit, review} {
		if err := w.pg.SetMonitorCursor(ctx, id); err != nil {
			t.Fatal(err)
		}
		if got := w.cursor(); got != audit {
			t.Fatalf("after setting the cursor to %d it stands at %d, want %d: it moves forward only", id, got, audit)
		}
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

// A monitor flag is no ask: the card's newest ask stays the case its answer
// ends, though the flag opened after it.
func TestTheNewestAskLeavesAMonitorFlagOut(t *testing.T) {
	w := newWorld(t)
	w.card("t-flagask", "waiting-human")
	ask := w.humanCase("t-flagask", factoryd.CaseSessionCap, "the cap")
	w.humanCase("t-flagask", factoryd.CaseMonitorFlag, "Monitor flag: checkin_cut(+0:20)")
	if got, err := w.pg.NewestAskCase(t.Context(), "t-flagask"); err != nil || got.ID != ask.ID {
		t.Fatalf("NewestAskCase = %+v, %v; want the cap case %d, not the flag", got, err, ask.ID)
	}
}
