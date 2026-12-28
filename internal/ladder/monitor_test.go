package ladder_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/monitor"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

const queuedFlag = "queued_over_bound"

func (w *world) monitor() *monitor.Monitor {
	return &monitor.Monitor{Store: w.pg, Runner: w.r, Forgejo: w.f, Now: time.Now, Policy: func() policy.Tree { return w.tree }}
}

func (w *world) pass(m *monitor.Monitor) {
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

func (w *world) filed(id string, issue int64) int64 {
	w.t.Helper()
	res, err := w.pg.Record(w.t.Context(), kernel.Event{Repository: demoRepo, TaskID: id, IssueNumber: issue, Kind: kernel.EventCardCreated,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"budget_eur": 3.0}})
	if err != nil {
		w.t.Fatal(err)
	}
	return res
}

// flags are card id's monitor cases by flag, any status.
func (w *world) flags(id string) map[string]cases.Case {
	w.t.Helper()
	cs, err := w.pg.CasesOf(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]cases.Case{}
	for _, c := range cs {
		if c.Kind != casekinds.CaseMonitorFlag {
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
		if c.Status != cases.CaseOpen {
			continue
		}
		await(w.t, "rung 2's step", func() bool {
			for _, s := range w.steps(c.ID) {
				if s.Rung == 2 && s.Outcome == cases.StepInProgress {
					return true
				}
			}
			return false
		})
		if _, err := w.r.HandUpRung2(w.t.Context(), id, c.ID, "", factoryd.RungTwoRecommendation{Unjudged: true}, nil); err != nil {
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

func (w *world) issueFor(id string) int64 {
	w.t.Helper()
	return w.fj.AddIssue(demoRepo, "sebastian", "the card of "+id, "work").Number
}

// A queued card with no issue ages into one queued_over_bound case that a
// human may close, and the close tells its run. A queued card with an issue
// that waits for a slot opens none, even with a card filed after it
// admitted: admission keeps the queue's order (slotWait), so no flag judges
// it again.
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
		if err := w.pg.SetQueueReason(ctx, id, reason, false, since); err != nil {
			t.Fatal(err)
		}
	}
	w.aged("t-has-ahead", issue+100, "merged")
	w.exec(`UPDATE tasks SET created_at = now() - interval '1 hour 30 minutes', admitted_at = now() - interval '1 hour' WHERE id = 't-has-ahead'`)
	w.filed("t-none", 0)
	w.filed("t-has", issue)
	w.pass(m)
	offered := func(id string) ([]string, cases.Case) {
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
	if !slices.Contains(names, cases.ActClose) {
		t.Fatalf("the card with no issue is offered %v, want close", names)
	}
	if c, ok := w.flags("t-has")[queuedFlag]; ok {
		t.Fatalf("a queued card with an issue opened %+v, want no queued_over_bound case", c)
	}
	res, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-none", CaseID: c.ID, By: "sebastian", Rung: 3, Res: cases.Resolution{Action: cases.ActClose}})
	if err != nil || len(res.Did) != 1 || res.Did[0].Result != "Card t-none was told to close." {
		t.Fatalf("the close = %+v, %v; want t-none told to close", res.Did, err)
	}
	if !slices.Contains(w.wf.signalled, "t-none "+stepnames.SignalIssueClosed) {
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
	plan := w.humanCase("p-dep", casekinds.CasePlanConfirmation, "Confirm the plan?")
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
	var flags []cases.Case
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
	if left := factoryd.CaseFace(flags[0], task, cases.CaseAsk{}).Story.Left; !strings.HasPrefix(left, want) {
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
	live := w.openCase(casekinds.CaseOther, "t-live", "the stop")
	ended := w.openCase(casekinds.CaseOther, "t-ended", "the stop")
	human := w.humanCase("t-live", casekinds.CaseSessionCap, "the cap")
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
	if got := w.caseByID(human.ID); got.Status != cases.CaseAtHuman {
		t.Fatalf("the case at the human = %s, want it kept there", got.Status)
	}
}

// A rung's step past its due is handed up once by the wake pass and its case climbs past that rung,
// so a stuck check-in does not keep its card waiting; a step not yet due is left in progress. The
// case climbs from the rung that did not answer: rung 0 does not run on it again.
func TestTheWakePassHandsUpAStepPastItsDueOnce(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	w.task("t-stuck", "running")
	w.task("t-busy", "running")
	stuck := w.openCase(casekinds.CaseOther, "t-stuck", "the stop")
	busy := w.openCase(casekinds.CaseOther, "t-busy", "the stop")
	past, later := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
	for c, due := range map[int64]*time.Time{stuck.ID: &past, busy.ID: &later} {
		if _, err := w.pg.StartRungStep(ctx, cases.CaseStep{CaseID: c, Rung: 1, Actor: kernel.CheckinDecider, Outcome: cases.StepInProgress, DueAt: due}); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := m.WakeCases(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var handedUp int
	for _, s := range w.steps(stuck.ID) {
		if s.Rung == 0 {
			t.Fatalf("the stuck case ran rung 0 again: %+v", s)
		}
		if s.Rung == 1 && s.Outcome == cases.StepHandedUp {
			handedUp++
		}
		if s.Rung == 1 && s.Outcome == cases.StepInProgress {
			t.Fatalf("the stuck case's rung 1 step is still in progress: %+v", s)
		}
	}
	if handedUp != 1 {
		t.Fatalf("the stuck case holds %d handed-up rung 1 steps after two passes, want 1", handedUp)
	}
	if c := w.caseByID(stuck.ID); c.OwnerRung < 2 {
		t.Fatalf("the stuck case is owned by rung %d, want it climbed past rung 1", c.OwnerRung)
	}
	steps := w.steps(busy.ID)
	if len(steps) != 1 || steps[0].Outcome != cases.StepInProgress || w.caseByID(busy.ID).OwnerRung != 1 {
		t.Fatalf("the case not yet due = %+v, want its one step in progress at rung 1", steps)
	}
}

// The monitor's flag on a rung's answer past its bound ends the card's overdue step and climbs its
// case from that rung, with no wake pass between.
func TestTheOverdueFlagClimbsTheStuckCase(t *testing.T) {
	w := newWorld(t)
	w.task("t-stuck", "running")
	stuck := w.openCase(casekinds.CaseOther, "t-stuck", "the stop")
	past := time.Now().Add(-time.Minute)
	if _, err := w.pg.StartRungStep(t.Context(), cases.CaseStep{CaseID: stuck.ID, Rung: 1, Actor: kernel.CheckinDecider, Outcome: cases.StepInProgress, DueAt: &past}); err != nil {
		t.Fatal(err)
	}
	w.trip(cases.TripInput{TaskID: "t-stuck", Reason: "a rung's answer is over its bound", Kind: casekinds.CaseMonitorFlag, StateKey: "wait_over_bound",
		Extra: map[string]any{"flag": "wait_over_bound", "wait": "rung_answer"}})
	steps := w.steps(stuck.ID)
	if len(steps) != 2 || steps[0].Rung != 1 || steps[0].Outcome != cases.StepHandedUp || steps[1].Rung != 2 {
		t.Fatalf("the stuck case's steps = %+v, want its rung 1 step handed up and rung 2 at work", steps)
	}
}

// One judgment runs on a card at a time. While rung 1 works on the card's session cap, a monitor's flag
// on the card rides on it: its case ends withdrawn, since the judge reads the flag on the card's digest.
// Another stop of the card waits at rung 0 with one step that says on what, its wake about a minute out,
// and a wake while rung 1 still works writes no second such step. Once rung 1's step has ended, the
// stop's next wake climbs it to a rung 1 of its own.
func TestASecondCaseOfACardWaitsForTheJudgmentAtWork(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	w.task("t-two", "running")
	capped := w.openCase(casekinds.CaseSessionCap, "t-two", "the session cap")
	due := time.Now().Add(time.Hour)
	judging, _, err := w.pg.StartCardRung(ctx, "t-two", 6, cases.CaseStep{CaseID: capped.ID, Rung: 1, Actor: kernel.CheckinDecider, Outcome: cases.StepInProgress, DueAt: &due})
	if err != nil {
		t.Fatal(err)
	}

	out := w.trip(cases.TripInput{TaskID: "t-two", Reason: "Monitor flag: grant_bought_nothing (session 2)", Kind: casekinds.CaseMonitorFlag,
		StateKey: "grant_bought_nothing|session 2", Extra: map[string]any{"flag": "grant_bought_nothing", "detail": "session 2"}})
	flag := w.caseByID(out.CaseID)
	rides := fmt.Sprintf("the flag rides on case %d, which rung 1 judges", capped.ID)
	if flag.Status != cases.CaseWithdrawn || flag.Resolution == nil || !strings.HasPrefix(flag.Resolution.Reason, rides) {
		t.Fatalf("the flag's case = %s %+v, want it withdrawn: %q", flag.Status, flag.Resolution, rides)
	}

	before := time.Now()
	out = w.trip(cases.TripInput{TaskID: "t-two", Reason: "the gate stopped", Kind: casekinds.CaseOther, StateKey: "other"})
	waits := fmt.Sprintf("waits on case %d, which rung 1 judges", capped.ID)
	waitSteps := func() int {
		n := 0
		for _, s := range w.steps(out.CaseID) {
			if s.Rung == 0 && strings.HasPrefix(s.Found, waits) {
				n++
			}
			if s.Rung > 0 {
				t.Fatalf("the waiting case holds a step of rung %d: %+v", s.Rung, s)
			}
		}
		return n
	}
	other := w.caseByID(out.CaseID)
	if other.Status != cases.CaseOpen || other.OwnerRung != 0 || other.NextWakeAt == nil ||
		other.NextWakeAt.Before(before.Add(50*time.Second)) || other.NextWakeAt.After(time.Now().Add(time.Minute)) || waitSteps() != 1 {
		t.Fatalf("the other stop's case = %+v with steps %+v; want it open at rung 0, its wake a minute out, one step %q", other, w.steps(out.CaseID), waits)
	}
	now := time.Now().Add(2 * time.Minute)
	m.Now = func() time.Time { return now }
	if err := m.WakeCases(ctx); err != nil {
		t.Fatal(err)
	}
	if n := waitSteps(); n != 1 {
		t.Fatalf("a wake while rung 1 works left %d steps %q, want 1", n, waits)
	}

	if err := w.pg.EndCaseStep(ctx, cases.CaseStep{ID: judging, Outcome: cases.StepHandedUp}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if err := m.WakeCases(ctx); err != nil {
		t.Fatal(err)
	}
	steps := w.steps(out.CaseID)
	if last := steps[len(steps)-1]; last.Rung != 1 || last.Outcome != cases.StepInProgress {
		t.Fatalf("the other stop's steps after rung 1 ended = %+v, want its rung 1 at work", steps)
	}
}

// A settled flag on a changed test of the plan holds for the contents it
// was settled on: the monitor keys its case on the test and the two
// contents the newest gate compared, not on the head, as whiteboard2's
// card raised it again after each push on 2026-12-24. A push that leaves
// the file as it was opens no case; a push that changes it again opens one.
func TestASettledChangedProofComesAgainOnlyOnNewContents(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	atLevel(w, policy.AutonomyAssisted)
	w.card("t-proof", "in-review", func(t *kernel.Task) { t.BudgetEUR = 3 })
	w.filed("t-proof", 0)
	var timeline []byte
	fork := w.fj.BotUser + "/demo-app"
	w.fj.AddRepo(fork, map[string]string{"README.md": "demo\n"})
	// a push of the card's branch, then the gate's line on its head
	gate := func(push, contents string) {
		t.Helper()
		commit := w.fj.Commit(fork, "t-proof", push, map[string]string{push + ".go": "package x\n"})
		line, err := json.Marshal(map[string]any{"step": "gate_criteria", "time": time.Now().UTC(), "commit": commit, "proofs": []map[string]any{{
			"id": "t_a", "kind": "test", "outcome": "passed", "met": true, "line": "TestA in ./proofs/a passed", "state": "open",
			"path": "proofs/a/a_test.go", "changed": true, "contents": contents}}})
		if err != nil {
			t.Fatal(err)
		}
		timeline = append(append(timeline, line...), '\n')
		if err := w.obj.Put(ctx, "sessions/t-proof/timeline.jsonl", timeline); err != nil {
			t.Fatal(err)
		}
		if err := m.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	changed := func() []cases.Case {
		t.Helper()
		cs, err := w.pg.CasesOf(ctx, "t-proof")
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(cs, func(c cases.Case) bool { return c.Facts["flag"] != "opened_proof_changed" })
	}
	const settled = "opened_proof_changed|t_a proofs/a/a_test.go aaaaaaaaaaaa..bbbbbbbbbbbb"
	gate("push1", "aaaaaaaaaaaa..bbbbbbbbbbbb")
	first := changed()
	if len(first) != 1 || first[0].StateKey != settled {
		t.Fatalf("the first gate opened %+v, want one case on %q", first, settled)
	}
	if err := w.pg.ResolveCase(ctx, first[0].ID, cases.CaseResolution{By: kernel.CheckinDecider, Rung: 1, Action: cases.ActSettle,
		Reason: "No replan: the proof that changed still proves its claim"}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	gate("push2", "aaaaaaaaaaaa..bbbbbbbbbbbb")
	if got := changed(); len(got) != 1 {
		t.Fatalf("a push with the file unchanged left %d cases, want the settled one alone", len(got))
	}
	gate("push3", "aaaaaaaaaaaa..cccccccccccc")
	got := changed()
	if len(got) != 2 || got[1].StateKey != "opened_proof_changed|t_a proofs/a/a_test.go aaaaaaaaaaaa..cccccccccccc" {
		t.Fatalf("a push that changed the file again left %+v, want a second case on the new contents", got)
	}
}

// racingStore is the world's store whose first read of a card's live
// cases withdraws case end first, as an answer that lands between the
// monitor's read of the digest and its open does.
type racingStore struct {
	*factoryd.PGStore
	end  int64
	done bool
}

func (s *racingStore) OpenCasesOf(ctx context.Context, taskID string) ([]cases.Case, error) {
	if !s.done {
		s.done = true
		if err := s.WithdrawCase(ctx, s.end, "answered meanwhile"); err != nil {
			return nil, err
		}
	}
	return s.PGStore.OpenCasesOf(ctx, taskID)
}

// A monitor case open on its flag's key holds the key: the pass finishes
// a case whose climb stopped before any rung took it, and opens no second
// one. The race of 2026-12-25: the case the digest read open ends before
// the pass opens the flag's case, and the pass opens none on its key. A
// case whose flag no longer holds is withdrawn as before.
func TestAnOpenMonitorCaseHoldsItsKeyAgainstAnAnswerMeanwhile(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	atLevel(w, policy.AutonomyAssisted)
	w.card("t-proof", "in-review", func(t *kernel.Task) { t.BudgetEUR = 3 })
	w.filed("t-proof", 0)
	fork := w.fj.BotUser + "/demo-app"
	w.fj.AddRepo(fork, map[string]string{"README.md": "demo\n"})
	var timeline []byte
	gate := func(push, contents string) {
		t.Helper()
		commit := w.fj.Commit(fork, "t-proof", push, map[string]string{push + ".go": "package x\n"})
		line, err := json.Marshal(map[string]any{"step": "gate_criteria", "time": time.Now().UTC(), "commit": commit, "proofs": []map[string]any{{
			"id": "t_a", "kind": "test", "outcome": "passed", "met": true, "line": "TestA in ./proofs/a passed", "state": "open",
			"path": "proofs/a/a_test.go", "changed": true, "contents": contents}}})
		if err != nil {
			t.Fatal(err)
		}
		timeline = append(append(timeline, line...), '\n')
		if err := w.obj.Put(ctx, "sessions/t-proof/timeline.jsonl", timeline); err != nil {
			t.Fatal(err)
		}
	}
	halfOpen := func(key string) cases.Case {
		t.Helper()
		c, opened, err := w.pg.OpenCase(ctx, cases.Case{TaskID: "t-proof", Repository: demoRepo, Kind: casekinds.CaseMonitorFlag, StateKey: key,
			Problem: "Monitor flag: opened_proof_changed", Facts: map[string]any{"flag": "opened_proof_changed"}})
		if err != nil || !opened {
			t.Fatalf("the half-opened case on %s: %v, %v", key, opened, err)
		}
		return c
	}
	changed := func() []cases.Case {
		t.Helper()
		cs, err := w.pg.CasesOf(ctx, "t-proof")
		if err != nil {
			t.Fatal(err)
		}
		return slices.DeleteFunc(cs, func(c cases.Case) bool { return c.Facts["flag"] != "opened_proof_changed" })
	}
	const first, second = "opened_proof_changed|t_a proofs/a/a_test.go aaaaaaaaaaaa..bbbbbbbbbbbb", "opened_proof_changed|t_a proofs/a/a_test.go aaaaaaaaaaaa..cccccccccccc"

	stuck := halfOpen(first)
	gate("push1", "aaaaaaaaaaaa..bbbbbbbbbbbb")
	if err := w.monitor().Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if got := changed(); len(got) != 1 || got[0].ID != stuck.ID || len(w.steps(stuck.ID)) == 0 {
		t.Fatalf("cases %+v, steps of the stuck one %+v; want the stuck case alone, climbed", got, w.steps(stuck.ID))
	}

	raced := halfOpen(second)
	gate("push2", "aaaaaaaaaaaa..cccccccccccc")
	store := &racingStore{PGStore: w.pg, end: raced.ID}
	supervisor := &factoryd.SupervisorModel{GatewayURL: w.gw.URL, Token: "gw-token", Budget: worker.TokenBudget{AnswerTokens: 8192, HeadroomTokens: 16384}}
	hub := liteHub(t)
	racing, err := factoryd.NewRunner(w.cfg, store, w.kube, w.f, &factoryd.Completion{Store: w.pg, Forgejo: w.f, LiteLLM: &factoryd.LiteLLMAdmin{BaseURL: hub.URL, MasterKey: "mk", HTTP: hub.Client()}}, w.obj, supervisor)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(racing.WaitRungs)
	m := w.monitor()
	m.Runner = racing
	if err := m.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	got := changed()
	if len(got) != 2 || got[1].ID != raced.ID || got[1].Status != cases.CaseWithdrawn {
		t.Fatalf("cases %+v; want the stuck one and the raced one alone, the raced one withdrawn", got)
	}
	if got[0].Status != cases.CaseWithdrawn {
		t.Fatalf("the case on %s is %s, want it withdrawn: its flag no longer holds", first, got[0].Status)
	}
}
