package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// The activities of a bump: a card's record of its checks still red after
// their one re-run, and the run's loop of trials (bumpLoop).
const (
	ActivityBumpRed    = "BumpRed"
	ActivityBumpTrial  = "BumpTrial"
	ActivityBumpCard   = "BumpCard"
	ActivityBumpClose  = "BumpClose"
	ActivityBumpReport = "BumpReport"
)

// The events of a bump card: EventBumpFiled holds the moves of its pull
// request, recorded under the card's ID before the card is filed
// (bumpTaskID). EventBumpRed holds its checks still red after their one
// re-run, recorded when the card closes on them.
const (
	EventBumpFiled = "bump_filed"
	EventBumpRed   = "bump_red"
)

// bumpDay is how long after its run began a bump files a trial card, and
// how long a trial card waits for a decision: at its end the card closes.
const bumpDay = 24 * time.Hour

// bumpEndMargin is how long before the routine's next scheduled run a
// bump run's waits end: with the close of its card (bumpCloseGrace) the
// run ends before the next run is due, so it holds no later run.
const bumpEndMargin = 2 * time.Hour

// bumpCloseGrace is how long a run waits for a card it closed to end.
const bumpCloseGrace = time.Hour

// bumpPoll is how often a run reads the card it waits for during its day,
// bumpPollLate after it.
const (
	bumpPoll     = 5 * time.Minute
	bumpPollLate = time.Hour
)

// The comments of a card the run closes at the end of its wait.
const (
	bumpCardClosed  = "No decision came before the bump's next run. The factory closes this card and its pull request, and the next run tries every group again."
	bumpTrialClosed = "No decision came within the bump's day. The factory closes this card and its pull request, and main keeps the old version. The next run tries the group again."
)

// BumpFiled is a bump card as it was filed: its task, issue and pull
// request, the moves of its pull request (every group's on the combined
// card, its one group's on a trial), and the groups that wait for a
// line. Skip says why no card was filed: the lookup moved nothing.
type BumpFiled struct {
	TaskID    string
	Issue, PR int64
	Moves     []bump.Move
	Waiting   []string `json:",omitempty"`
	Skip      string   `json:",omitempty"`
}

// BumpRun is what a bump run's loop works from: the run, its combined
// card, Until, which ends the filing of trials and each trial card's
// waits, CardUntil, which ends the combined card's waits, and the
// routine's budget for the run, 0 for none, and the adapt cards the run may
// file, 0 for none.
type BumpRun struct {
	Run              int
	Card             BumpFiled
	Until, CardUntil time.Time
	BudgetEUR        float64
	AdaptCards       int `json:",omitempty"`
}

// bumpBounds is run n of bump routine rt, which began at started in time
// zone loc and filed combined card f. Until is a day after started, and
// CardUntil the same. A routine with a cron trigger moves both to
// bumpEndMargin before its next scheduled run: CardUntil there, Until
// there when that comes first.
func bumpBounds(rt policy.Routine, n int, started time.Time, loc *time.Location, f BumpFiled) BumpRun {
	b := BumpRun{Run: n, Card: f, Until: started.Add(bumpDay), BudgetEUR: rt.BudgetEUR, AdaptCards: rt.AdaptCards}
	b.CardUntil = b.Until
	if next, ok := rt.NextCron(started, loc); ok {
		b.CardUntil = next.Add(-bumpEndMargin)
		if b.CardUntil.Before(b.Until) {
			b.Until = b.CardUntil
		}
	}
	return b
}

// BumpCard is a bump card as its run reads it: its status, its spend, and
// Red with Checks when it closed on checks still red after their one
// re-run. Closed says the run closed it at the end of its wait, Stuck
// that it did not end within bumpCloseGrace after.
type BumpCard struct {
	Status        string
	SpentEUR      float64
	Red           bool          `json:",omitempty"`
	Checks        []FailedCheck `json:",omitempty"`
	Closed, Stuck bool          `json:",omitempty"`
}

// The ends of a group in a bump run (BumpTried.End), and of its combined
// card (endOf).
const (
	trialMerged     = "merged"
	trialAdapted    = "adapted"     // its trial was dropped, and its adapt card merged
	trialDropped    = "dropped"     // its checks still failed after their one re-run
	trialMainRed    = "main red"    // each of its red checks fails on main too
	trialNoDecision = "no decision" // its card closed at the end of its wait
	trialEnded      = "ended"       // its card ended another way
	trialNothing    = "nothing"     // the lookup moved nothing of it on the current main
	trialUntried    = "not tried"   // no card was filed for it
)

// endOf is how card c ended for its run: one of the ends above but
// trialNothing and trialUntried.
func endOf(c BumpCard) string {
	switch {
	case c.Status == "done" || c.Status == "merged":
		return trialMerged
	case c.Red && onMainOnly(c.Checks):
		return trialMainRed
	case c.Red:
		return trialDropped
	case c.Closed:
		return trialNoDecision
	}
	return trialEnded
}

// BumpTried is one group of a bump run: its move, as its trial moved it
// on the current main, else as the combined card did, its trial card's
// issue and pull request, its end, the card as it ended, and why it was
// not tried or moved nothing.
type BumpTried struct {
	Move      bump.Move
	Issue, PR int64 `json:",omitempty"`
	End       string
	Card      BumpCard   `json:",omitzero"`
	Why       string     `json:",omitempty"`
	Adapt     *BumpAdapt `json:",omitempty"`
}

// BumpAdapt is the adapt card of a group its trial dropped: its issue and
// pull request, and the card as it ended.
type BumpAdapt struct {
	Issue, PR int64
	Card      BumpCard
}

// BumpReport is a bump run's report: the run, its combined card as filed
// and as it ended, each group tried alone, the spend of the run's cards
// and its budget.
type BumpReport struct {
	Run       int
	Card      BumpFiled
	End       BumpCard
	Tried     []BumpTried `json:",omitempty"`
	SpentEUR  float64
	BudgetEUR float64 `json:",omitempty"`
}

// bumpLoop is the loop of run b of in's bump routine, whose activity filed
// the combined card: it waits for that card to end (awaitBumpCard). When
// the card closed on checks still red after their one re-run, and one of
// them does not fail on main too, it files a trial card for each group the
// combined card moved, in its order, from the current main
// (ActivityBumpTrial), and waits for each to end before it files the next.
// It files none after b.Until, none once the spend of the run's cards
// reached its budget, and none after a trial whose red checks fail on main
// too. Each trial card's waits end at b.Until. Then it ends the run with
// its report (ActivityBumpReport). Each activity is safe to run twice.
func bumpLoop(ctx workflow.Context, in RoutineRunInput, b BumpRun) error {
	files := workflow.WithActivityOptions(ctx, followOptions(routineRunBound(), 0))
	rep := BumpReport{Run: b.Run, Card: b.Card, BudgetEUR: b.BudgetEUR}
	var err error
	if rep.End, err = awaitBumpCard(ctx, b.Card.TaskID, b.CardUntil, b.Until, bumpCardClosed); err != nil {
		return err
	}
	rep.SpentEUR = rep.End.SpentEUR
	if endOf(rep.End) == trialDropped {
		stop, adapted := "", 0
		for _, m := range b.Card.Moves {
			tr := BumpTried{Move: m, End: trialUntried}
			if tr.Why = cmp.Or(stop, runRoom(ctx, b, rep.SpentEUR)); tr.Why != "" {
				rep.Tried = append(rep.Tried, tr)
				continue
			}
			var f BumpFiled
			if err := workflow.ExecuteActivity(files, ActivityBumpTrial, in, b.Run, m.Group, b.Card.PR).Get(ctx, &f); err != nil {
				tr.Why = "the factory could not file its card: " + failureWords(err)
				rep.Tried = append(rep.Tried, tr)
				continue
			}
			if f.Skip != "" {
				tr.End, tr.Why = trialNothing, f.Skip
				rep.Tried = append(rep.Tried, tr)
				continue
			}
			if len(f.Moves) > 0 {
				tr.Move = f.Moves[0]
			}
			tr.Issue, tr.PR = f.Issue, f.PR
			if tr.Card, err = awaitBumpCard(ctx, f.TaskID, b.Until, b.Until, bumpTrialClosed); err != nil {
				return err
			}
			rep.SpentEUR += tr.Card.SpentEUR
			if tr.End = endOf(tr.Card); tr.End == trialMainRed {
				stop = "main is red, so the run tried no further group"
			}
			if tr.End == trialDropped && b.AdaptCards > 0 {
				if tr.Why = runRoom(ctx, b, rep.SpentEUR); tr.Why == "" && adapted >= b.AdaptCards {
					tr.Why = fmt.Sprintf("the run filed its %d adapt cards", b.AdaptCards)
				}
				if tr.Why == "" {
					adapted++
					if err := adaptCard(ctx, files, in, b, &tr); err != nil {
						return err
					}
					if tr.Adapt != nil {
						rep.SpentEUR += tr.Adapt.Card.SpentEUR
					}
				}
			}
			rep.Tried = append(rep.Tried, tr)
		}
	}
	return workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, finishOptions()), ActivityBumpReport, in, rep).Get(ctx, nil)
}

// runRoom is why the run files no further card, "" while it may: a day has
// passed since it began, or its cards spent its budget.
func runRoom(ctx workflow.Context, b BumpRun, spent float64) string {
	switch {
	case !workflow.Now(ctx).Before(b.Until):
		return "the run files no card a day after it began"
	case b.BudgetEUR > 0 && spent >= b.BudgetEUR:
		return fmt.Sprintf("the run's cards spent %s EUR, which reached its budget of %s EUR", textutil.EUR(spent), textutil.EUR(b.BudgetEUR))
	}
	return ""
}

// awaitBumpCard waits for bump card taskID to end or merge, and reads it
// every bumpPoll until day, every bumpPollLate after. At until it closes
// the card as the factory with why as the comment (ActivityBumpClose): the
// card's run then closes its pull request, deletes its branch, leaves the
// merge queue and withdraws an open approval, whose case retires. A card
// that did not end within bumpCloseGrace of its close is answered as it
// stands, Stuck.
func awaitBumpCard(ctx workflow.Context, taskID string, until, day time.Time, why string) (BumpCard, error) {
	short := workflow.WithActivityOptions(ctx, finishOptions())
	var closed time.Time
	for {
		var c BumpCard
		if err := workflow.ExecuteActivity(short, ActivityBumpCard, taskID).Get(ctx, &c); err != nil {
			return BumpCard{}, err
		}
		c.Closed = !closed.IsZero()
		if Final(c.Status) || c.Status == "merged" {
			return c, nil
		}
		now := workflow.Now(ctx)
		wait := bumpPoll
		switch {
		case closed.IsZero() && !now.Before(until):
			if err := workflow.ExecuteActivity(short, ActivityBumpClose, taskID, why).Get(ctx, nil); err != nil {
				return BumpCard{}, err
			}
			closed = now
		case !closed.IsZero() && now.Sub(closed) >= bumpCloseGrace:
			c.Stuck = true
			return c, nil
		case closed.IsZero() && !now.Before(day):
			wait = min(bumpPollLate, until.Sub(now))
		case closed.IsZero():
			wait = min(bumpPoll, until.Sub(now))
		}
		if err := workflow.Sleep(ctx, wait); err != nil {
			return BumpCard{}, err
		}
	}
}

// bumpRed is a bump card's verdict on its checks still red after their one
// re-run, failed: it records them (ActivityBumpRed), and the card closes,
// which closes its pull request and deletes its branch. The bump's run
// reads the record and reports what comes next.
func (t *taskRun) bumpRed(failed []FailedCheck) verdict {
	if err := workflow.ExecuteActivity(t.short, ActivityBumpRed, t.taskID, failed).Get(t.ctx, nil); err != nil {
		return verdict{final: "failed", reason: "record the red checks: " + errMessage(err)}
	}
	return verdict{final: "closed", reason: fmt.Sprintf("the checks %s failed after one re-run, so the factory closes the pull request, and the bump's run reports what comes next", checkNames(failed))}
}

// BumpRed records failed, the checks of bump card taskID still red after
// their one re-run, as the card's EventBumpRed, once.
func (r *Runner) BumpRed(ctx context.Context, taskID string, failed []FailedCheck) error {
	if _, ok, err := r.bumpRedChecks(ctx, taskID); err != nil || ok {
		return err
	}
	return r.timeline.WriteRow(ctx, taskID, EventBumpRed, FactoryDecider, ViaFactoryd, map[string]any{"red": failed})
}

// bumpRedChecks are the checks bump card taskID closed on, ok false when
// it recorded none.
func (r *Runner) bumpRedChecks(ctx context.Context, taskID string) (checks []FailedCheck, ok bool, err error) {
	events, err := r.store.TaskEventsOfKind(ctx, taskID, EventBumpRed, 1)
	if err != nil || len(events) == 0 {
		return nil, false, err
	}
	return checks, true, detailOf(events[0], "red", &checks)
}

// detailOf decodes the value of key in event e's detail into v.
func detailOf(e Event, key string, v any) error {
	raw, err := json.Marshal(e.Detail[key])
	if err == nil {
		err = json.Unmarshal(raw, v)
	}
	if err != nil {
		return fmt.Errorf("event %d %s: %s: %w", e.ID, e.Kind, key, err)
	}
	return nil
}

// recordBumpFiled records the moves of f, a bump card not yet filed, as
// the EventBumpFiled of its ID on project p.
func (r *Runner) recordBumpFiled(ctx context.Context, p Project, f BumpFiled) error {
	if r.timeline == nil || r.timeline.Events == nil {
		return errors.New("the bump's filing: this factoryd records no events")
	}
	_, err := r.timeline.Events.Record(ctx, Event{Repository: p.Repository, TaskID: f.TaskID, Kind: EventBumpFiled, Actor: FactoryDecider, Via: ViaFactoryd,
		Detail: map[string]any{"filed": BumpFiled{Moves: f.Moves, Waiting: f.Waiting}}})
	return err
}

// bumpFiled is bump card id as it was filed, ok false when no card of
// that ID exists.
func (r *Runner) bumpFiled(ctx context.Context, id string) (BumpFiled, bool, error) {
	t, ok, err := r.store.Task(ctx, id)
	if err != nil || !ok {
		return BumpFiled{}, false, err
	}
	events, err := r.store.TaskEventsOfKind(ctx, id, EventBumpFiled, 1)
	if err != nil {
		return BumpFiled{}, false, err
	}
	if len(events) == 0 {
		return BumpFiled{}, false, terminalError("bump card %s records no moves", id)
	}
	var f BumpFiled
	if err := detailOf(events[0], "filed", &f); err != nil {
		return BumpFiled{}, false, err
	}
	f.TaskID, f.Issue, f.PR = t.ID, t.IssueNumber, t.PRNumber
	return f, true, nil
}

// bumpRunOf is what run, a run of bump routine rt that filed its card,
// works from (BumpRun), in time zone loc: nil for a run whose card is a
// routine card, filed by a factoryd from before the bump's loop, which ends
// its run when it ends.
func (r *Runner) bumpRunOf(ctx context.Context, rt policy.Routine, run RoutineRun, loc *time.Location) (*BumpRun, error) {
	t, ok, err := r.store.Task(ctx, run.TaskID)
	if err != nil || !ok || t.Source != SourceBump {
		return nil, err
	}
	f, _, err := r.bumpFiled(ctx, run.TaskID)
	if err != nil {
		return nil, err
	}
	b := bumpBounds(rt, run.Run, run.Started, loc, f)
	return &b, nil
}

// loopHandover names on run the workflow execution that runs its loop: the
// one this activity runs in, so the heal pass finds it when it ended
// without ending the run (healBumpRuns). Outside an activity it records
// nothing.
func (r *Runner) loopHandover(ctx context.Context, project, routine string, run int) error {
	if !activity.IsActivity(ctx) {
		return nil
	}
	info := activity.GetInfo(ctx)
	return r.Routines.SetBumpLoopRun(ctx, project, routine, run, info.WorkflowExecution.ID, info.WorkflowExecution.RunID)
}

// BumpTrial files the trial card of group of run n of in's bump routine,
// which moves the group alone from the current main and names combined,
// the combined card's pull request (fileBump).
func (r *Runner) BumpTrial(ctx context.Context, in RoutineRunInput, n int, group string, combined int64) (BumpFiled, error) {
	rt, ok := r.cfg.Policy().Routine(in.Project, in.Routine)
	if !ok {
		return BumpFiled{}, terminalError("routine %s/%s is no longer in the configuration", in.Project, in.Routine)
	}
	p, ok, err := r.Routines.Project(ctx, in.Project)
	if err != nil || !ok {
		return BumpFiled{}, cmp.Or(err, terminalError("routine %s/%s: no project %s in the store", in.Project, in.Routine, in.Project))
	}
	return r.fileBump(ctx, p, rt, n, group, combined, nil)
}

// BumpCard reads bump card taskID for its run (BumpCard).
func (r *Runner) BumpCard(ctx context.Context, taskID string) (BumpCard, error) {
	t, ok, err := r.store.Task(ctx, taskID)
	if err != nil || !ok {
		return BumpCard{}, cmp.Or(err, terminalError("no bump card %s", taskID))
	}
	c := BumpCard{Status: t.Status, SpentEUR: t.SpentEUR}
	if Final(t.Status) {
		c.Checks, c.Red, err = r.bumpRedChecks(ctx, taskID)
	}
	return c, err
}

// BumpClose closes bump card taskID as the factory, with why as the
// comment on its issue: the webhook then ends the card's run, which closes
// its pull request, deletes its branch, leaves the merge queue and
// withdraws an open approval. A card that ended closes nothing.
func (r *Runner) BumpClose(ctx context.Context, taskID, why string) error {
	t, ok, err := r.store.Task(ctx, taskID)
	if err != nil || !ok || Final(t.Status) {
		return err
	}
	return closeIssueAsFactory(ctx, r.store, r.forgejo, t, why)
}

// BumpReport ends run rep.Run of in's bump routine with its report: each
// dropped group in the routine's memory (bump_drops) with its checks and
// their logs' last lines, the run's outcome, note, combined card and the
// spend of its cards, then one routine_ran event, whose poke is the report
// when the routine tells the inbox. A run that ended already writes
// nothing, so a second run of it pokes nobody twice.
func (r *Runner) BumpReport(ctx context.Context, in RoutineRunInput, rep BumpReport) error {
	rt, ok := r.cfg.Policy().Routine(in.Project, in.Routine)
	if !ok {
		rt = policy.Routine{Name: in.Routine, Title: in.Routine}
	}
	p, ok, err := r.Routines.Project(ctx, in.Project)
	if err != nil || !ok {
		return cmp.Or(err, terminalError("routine %s/%s: no project %s in the store", in.Project, in.Routine, in.Project))
	}
	outcome := "closed"
	if rep.merged() {
		outcome = "done"
	}
	note := rep.note()
	ended, err := r.Routines.EndBumpRun(ctx, in.Project, in.Routine, rep.Run, outcome, note, rep.Card.TaskID, rep.Card.Issue, rep.SpentEUR, rep.drops(r.Clock()))
	if err != nil || !ended {
		return err
	}
	poke := ""
	if rt.TellRule() == policy.TellInbox {
		poke = rep.Text(rt.Title)
	}
	r.routineRan(ctx, p.Repository, in, rt.Words(), rep.Run, outcome, note, rep.Card.TaskID, rep.Card.Issue, poke)
	return nil
}

// merged tells whether the run merged a move: its combined card's or a
// trial's.
func (rep BumpReport) merged() bool {
	return endOf(rep.End) == trialMerged || slices.ContainsFunc(rep.Tried, func(t BumpTried) bool { return t.End == trialMerged || t.End == trialAdapted })
}

// drops are the groups rep dropped, each at at, for the routine's memory.
func (rep BumpReport) drops(at time.Time) []BumpDrop {
	var out []BumpDrop
	for _, t := range rep.Tried {
		if t.End == trialDropped {
			out = append(out, BumpDrop{Move: t.Move, PR: t.PR, Checks: t.Card.Checks, At: at})
		}
	}
	return out
}

// BumpDrop is a group a bump run dropped: its move, the pull request that
// tried it alone, and its checks still red after their one re-run. Main
// keeps the group's old version. At is when the run recorded it.
type BumpDrop struct {
	bump.Move
	PR     int64
	Checks []FailedCheck
	At     time.Time
}

// onMainOnly: each of red fails on main too, so main is red, which no
// group caused.
func onMainOnly(red []FailedCheck) bool {
	return len(red) > 0 && !slices.ContainsFunc(red, func(c FailedCheck) bool { return !c.OnMain })
}

// retried are the drops of drops whose group moves to the dropped version
// again in moves.
func retried(moves []bump.Move, drops []BumpDrop) []BumpDrop {
	var out []BumpDrop
	for _, d := range drops {
		if slices.ContainsFunc(moves, func(m bump.Move) bool { return m.Group == d.Group && m.To == d.To }) {
			out = append(out, d)
		}
	}
	return out
}

// triedAgain names each earlier drop of a version that a bump tries
// again, "" for none.
func triedAgain(again []BumpDrop) string {
	if len(again) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nTried again: an earlier bump dropped these versions. The factory tries the same version again only by its checks, with no session, and that costs one run of the checks:\n")
	for _, d := range again {
		fmt.Fprintf(&b, "- %s: dropped on %s, after the checks %s failed on pull request #%d\n", moveText(d.Move), d.At.UTC().Format(time.DateOnly), checkNames(d.Checks), d.PR)
	}
	return strings.TrimRight(b.String(), "\n")
}

// bumpNote is the note of a bump run that filed its combined card: the
// groups that moved, the groups that wait for a line, and the versions
// tried again.
func bumpNote(moved []bump.Move, waiting []string, again []BumpDrop) string {
	var parts []string
	add := func(head string, lines []string) {
		if len(lines) > 0 {
			parts = append(parts, head+strings.Join(lines, ", "))
		}
	}
	var a []string
	for _, d := range again {
		a = append(a, moveText(d.Move))
	}
	add("moved ", bumpMovesText(moved))
	add("waiting for a line: ", waiting)
	add("tried again by one run of the checks, with no session: ", a)
	if len(parts) == 0 {
		return "moved no group"
	}
	return strings.Join(parts, "; ")
}

// moveText is move m as a report names it: the group, or the pin of a
// line of no group without its version, then its versions, or a new digest
// at the same version.
func moveText(m bump.Move) string {
	name, _ := strings.CutSuffix(m.Group, m.From)
	name = cmp.Or(strings.TrimRight(name, " :"), m.Group)
	if m.From == m.To {
		return name + " " + m.To + ": a new digest"
	}
	return name + " " + m.From + " → " + m.To
}

// bumpMovesText is each of moves as moveText names it.
func bumpMovesText(moves []bump.Move) []string {
	out := make([]string, len(moves))
	for i, m := range moves {
		out[i] = moveText(m)
	}
	return out
}

// quoted are the names of checks, quoted and joined.
func quoted(checks []FailedCheck) string {
	names := make([]string, len(checks))
	for i, c := range checks {
		names[i] = fmt.Sprintf("%q", c.Name)
	}
	return strings.Join(names, ", ")
}

// checkNames are the names of checks, quoted and joined, each that fails
// on main too marked so.
func checkNames(checks []FailedCheck) string {
	if len(checks) == 0 {
		return "of the head"
	}
	names := make([]string, len(checks))
	for i, c := range checks {
		names[i] = fmt.Sprintf("%q", c.Name)
		if c.OnMain {
			names[i] += " (it fails on main too)"
		}
	}
	return strings.Join(names, ", ")
}

// endWords are the ends of BumpTried in a run's note.
var endWords = []struct{ end, words string }{
	{trialMerged, "merged"},
	{trialAdapted, "adapted"},
	{trialDropped, "dropped"},
	{trialMainRed, "main turned red"},
	{trialNoDecision, "no decision"},
	{trialEnded, "ended with no merge"},
	{trialNothing, "nothing to move"},
	{trialUntried, "not tried"},
}

// note is rep as its routine run's note, one line: how the combined card
// ended, and when it closed on its checks, the groups by their end.
func (rep BumpReport) note() string {
	switch endOf(rep.End) {
	case trialMerged:
		return fmt.Sprintf("pull request #%d merged: ", rep.Card.PR) + strings.Join(bumpMovesText(rep.Card.Moves), ", ")
	case trialMainRed:
		return fmt.Sprintf("the checks of #%d failed after one re-run and fail on main too: main is red, so no group was tried alone", rep.Card.PR)
	case trialNoDecision:
		return fmt.Sprintf("#%d got no decision before the next run, so the factory closed it", rep.Card.PR)
	case trialEnded:
		return fmt.Sprintf("card #%d ended %s with no merge, so no group was tried alone", rep.Card.Issue, rep.End.Status)
	}
	var parts []string
	for _, e := range endWords {
		var groups []string
		for _, t := range rep.Tried {
			if t.End == e.end {
				groups = append(groups, moveText(t.Move))
			}
		}
		if len(groups) > 0 {
			parts = append(parts, e.words+": "+strings.Join(groups, ", "))
		}
	}
	return fmt.Sprintf("the checks of #%d failed after one re-run, so each group was tried alone: ", rep.Card.PR) + strings.Join(parts, "; ")
}

// Text is rep as the report a human reads in the inbox, under title, the
// routine's: how the combined card ended, then each group by its end with
// its pull request, the groups that wait for a line, and the spend against
// the budget. A dropped group's card holds its checks' logs.
func (rep BumpReport) Text(title string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s, run %d.\n\n", NothingForYou, title, rep.Run)
	switch endOf(rep.End) {
	case trialMerged:
		fmt.Fprintf(&b, "Pull request #%d moved every group, and it merged.\n", rep.Card.PR)
		writeLines(&b, "Moved", bumpMovesText(rep.Card.Moves))
	case trialMainRed:
		fmt.Fprintf(&b, "The checks %s of pull request #%d, which moved every group, failed after one re-run, and they fail on main too. Main is red, which no group caused, so the factory closed the pull request and tried no group alone. The next bump tries every group again.\n", quoted(rep.End.Checks), rep.Card.PR)
	case trialNoDecision:
		fmt.Fprintf(&b, "Pull request #%d, which moved every group, got no decision before the bump's next run. The factory closed it and tried no group alone. The next bump tries every group again.\n", rep.Card.PR)
	case trialEnded:
		fmt.Fprintf(&b, "Card #%d of pull request #%d, which moved every group, ended %s with no merge, and no check failed. The factory tried no group alone.\n", rep.Card.Issue, rep.Card.PR, rep.End.Status)
	default:
		fmt.Fprintf(&b, "The checks %s of pull request #%d, which moved every group, failed after one re-run. The factory closed it and tried each group alone on the current main, each on its own card, one after the other.\n", checkNames(rep.End.Checks), rep.Card.PR)
	}
	lines := map[string][]string{}
	for _, t := range rep.Tried {
		line := moveText(t.Move)
		switch t.End {
		case trialMerged, trialNoDecision:
			line += fmt.Sprintf(", pull request #%d", t.PR)
		case trialAdapted:
			line += fmt.Sprintf(", pull request #%d: the checks %s failed after one re-run, and adapt card #%d (pull request #%d) merged", t.PR, checkNames(t.Card.Checks), t.Adapt.Issue, t.Adapt.PR)
		case trialDropped:
			line += fmt.Sprintf(", pull request #%d: the checks %s failed after one re-run", t.PR, checkNames(t.Card.Checks))
			switch {
			case t.Adapt != nil:
				line += fmt.Sprintf(", and adapt card #%d (pull request #%d) ended %s with no merge", t.Adapt.Issue, t.Adapt.PR, t.Adapt.Card.Status)
			case t.Why != "":
				line += ", and no adapt card was filed: " + t.Why
			}
		case trialMainRed:
			line += fmt.Sprintf(", pull request #%d: the checks %s fail on main too", t.PR, quoted(t.Card.Checks))
		case trialEnded:
			line += fmt.Sprintf(", pull request #%d: card #%d ended %s", t.PR, t.Issue, t.Card.Status)
		default:
			line += ": " + t.Why
		}
		lines[t.End] = append(lines[t.End], line)
	}
	for _, part := range []struct{ end, head string }{
		{trialMerged, "Merged, each alone"},
		{trialAdapted, "Dropped, then merged by its adapt card"},
		{trialDropped, "Dropped, so main keeps the old version"},
		{trialMainRed, "Main turned red, so the run stopped"},
		{trialNoDecision, "No decision within the run's day, so main keeps the old version"},
		{trialEnded, "Ended with no merge, so main keeps the old version"},
		{trialNothing, "Nothing to move on the current main"},
		{trialUntried, "Not tried, so the next bump tries them"},
	} {
		writeLines(&b, part.head, lines[part.end])
	}
	writeLines(&b, "A group moves only to a version that each of its lines has. These groups wait for a line", rep.Card.Waiting)
	if rep.BudgetEUR > 0 {
		fmt.Fprintf(&b, "\nThe run's cards spent %s EUR of its budget of %s EUR.\n", textutil.EUR(rep.SpentEUR), textutil.EUR(rep.BudgetEUR))
	}
	return strings.TrimSpace(b.String())
}

// writeLines writes head and each of lines as a list, nothing for none.
func writeLines(b *strings.Builder, head string, lines []string) {
	if len(lines) == 0 {
		return
	}
	fmt.Fprintf(b, "\n%s:\n", head)
	for _, l := range lines {
		b.WriteString("- " + l + "\n")
	}
}
