package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
)

// The activities of the trial loop of a bump card.
const (
	ActivityBumpPlan  = "BumpPlan"
	ActivityBumpTrial = "BumpTrial"
	ActivityBumpStep  = "BumpStep"
	ActivityBumpClose = "BumpClose"
	ActivityBumpEnd   = "BumpEnd"
)

// EventBumpStep is one step of a bump card's trial loop: detail step, its
// kind, line, the step as a human reads it, and trial, the BumpStep.
const EventBumpStep = "bump_step"

// The kinds of a trial loop's steps.
const (
	bumpBegun   = "begun"   // the bump's pull request failed, the loop takes the card
	bumpStarted = "started" // a group's trial opened its pull request
	bumpWaiting = "waiting" // a trial waits for its turn in the merge queue
	bumpMerged  = "merged"
	bumpDropped = "dropped"
	bumpSkipped = "skipped" // not tried to the end
)

// bumpLoopBound is how long after its run started the trial loop starts a
// group's trial: a group not tried by then waits for the next bump.
const bumpLoopBound = 24 * time.Hour

// bumpPlanTimeout is the plan's timeout: one run of the bump pod.
func bumpPlanTimeout() time.Duration { return bumpDeadline + 2*upstreamStartGrace + 5*time.Minute }

// BumpPlan is what the trial loop tries on the current main: each group
// the lookup moves there that the loop did not end before, in the
// lookup's order, the groups that wait for a member, the earlier drops of
// a group at the version it moves to again, Until, the loop's bound, and
// Earlier, what the loop did before a restart of the card's run (the zero
// outcome on its first run). A group that waits for a member and has no
// other newer version that each member has does not move, so it is no
// group of the plan.
type BumpPlan struct {
	Groups  []bump.Move
	Waiting []string
	Again   []BumpDrop
	Until   time.Time
	Earlier BumpOutcome
}

// BumpTrial is one group's trial: a pull request from main that moves the
// group alone. Base is main's head whose files the lookup read, Head the
// commit the checks judge. Skip says why the group is not tried: the
// lookup moves nothing of it on the current main.
type BumpTrial struct {
	Move       bump.Move
	PR         int64
	URL        string
	Head, Base string
	Skip       string
}

// BumpStep is one step of the trial loop, an event on the card
// (EventBumpStep): its kind, the group's move, the pull request, the red
// checks of a drop or of the bump's pull request, why a group was not
// tried to the end, and Line, the step as a human reads it. A restarted
// run reads the loop's state from its steps (bumpEarlier).
type BumpStep struct {
	Step   string
	Move   bump.Move     `json:",omitzero"`
	PR     int64         `json:",omitempty"`
	Checks []FailedCheck `json:",omitempty"`
	Why    string        `json:",omitempty"`
	Line   string
}

// skippedStep is the step of trial tr's group, not tried to the end for
// why.
func skippedStep(tr BumpTrial, why string) BumpStep {
	return BumpStep{Step: bumpSkipped, Move: tr.Move, PR: tr.PR, Why: why, Line: "Not tried to the end: " + moveText(tr.Move) + ": " + why + "."}
}

// BumpDrop is a group the trial loop dropped: its move, the pull request
// that tried it alone, and its checks that failed after their one re-run.
// Main keeps the group's old version. At is when the loop's end recorded
// it.
type BumpDrop struct {
	bump.Move
	PR     int64
	Checks []FailedCheck
	At     time.Time
}

// BumpOutcome is the end of a trial loop: the bump's pull request with
// every group and its checks that failed, the groups merged and dropped,
// the groups not tried to the end with why, the groups not tried, the
// groups that wait for a member and the versions tried again. MainRed says
// main is red: each red check fails on main too, so the loop stopped or
// never started. Final and Stop are a decision on the card that ended the
// loop, Stop alone why the loop stopped before its end.
type BumpOutcome struct {
	PR          int64
	Red         []FailedCheck
	Merged      []BumpTrial
	Dropped     []BumpDrop
	Skipped     []string
	Untried     []string
	Waiting     []string
	Again       []BumpDrop
	MainRed     string
	Final, Stop string
}

// trialEnd is how a trial ended on the card's own path: merged, red with
// its checks after their one re-run, a decision on the card that ends the
// loop (final and why), or why it did not merge.
type trialEnd struct {
	merged     bool
	red        []FailedCheck
	final, why string
}

// bumpSteps are the trial loop's steps in the world (cardBumpSteps). try
// takes a trial's pull request through the card's own path, the one the
// bump's pull request took; stopped is a decision on the card.
type bumpSteps interface {
	step(s BumpStep) error
	close(pr int64, why string) (merged bool, err error)
	plan() (BumpPlan, error)
	open(group string) (BumpTrial, error)
	try(tr BumpTrial) trialEnd
	now() time.Time
	stopped() (final, why string, ok bool)
}

// bumpLoop is the trial loop of the bump card whose pull request o.PR
// failed the checks o.Red after their one re-run, or of a restarted run of
// the card (resumed), whose steps hold what the loop did so far. It
// records its start on the card first, so a restarted run goes back into
// the loop. When each red check fails on main too, main is red: it closes
// the pull request and tries no group. Else it closes the pull request
// and deletes its branch, so main never holds the move, reads the plan on
// the current main, and tries each group of the plan alone (trialGroup),
// one after the other, each from the main the one before left, until the
// plan's bound. A decision on the card ends the loop before the next
// group, and so do a red main and a pull request the factory cannot
// close; the groups after are not tried.
func bumpLoop(s bumpSteps, o BumpOutcome, resumed bool) BumpOutcome {
	if !resumed {
		// the step marks the card as the loop's before its pull request
		// closes: a run that starts again goes back into the loop
		line := fmt.Sprintf("The checks %s of pull request #%d failed after one re-run. The factory closes it and tries each group alone.", checkNames(o.Red), o.PR)
		if onMainOnly(o.Red) {
			line = fmt.Sprintf("The checks %s of pull request #%d failed after one re-run, and they fail on main too. The factory closes it and tries no group alone.", quoted(o.Red), o.PR)
		}
		if err := s.step(BumpStep{Step: bumpBegun, PR: o.PR, Checks: o.Red, Line: line}); err != nil {
			o.Stop = "the factory could not record the loop's start on the card"
			return o
		}
	}
	if onMainOnly(o.Red) {
		o.MainRed = mainRedOf(o.Red, o.PR)
		return closeBump(s, o, fmt.Sprintf("The checks %s failed after one re-run, and they fail on main too: main is red, which no group of this bump caused. The factory closes this pull request, and the next bump tries every group again.", quoted(o.Red)))
	}
	if o = closeBump(s, o, fmt.Sprintf("The checks %s failed after one re-run. The factory closes this pull request and tries each group alone on the current main.", checkNames(o.Red))); o.Stop != "" {
		return o
	}
	plan, err := s.plan()
	if err != nil {
		o.Stop = "the lookup on the current main did not run"
		return o
	}
	if resumed {
		earlier := plan.Earlier
		earlier.PR, earlier.Red = o.PR, o.Red
		o = earlier
	}
	o.Waiting, o.Again = plan.Waiting, plan.Again
	for i, m := range plan.Groups {
		if final, why, ok := s.stopped(); ok {
			o.Final, o.Stop = final, why
			return o.untried(plan.Groups[i:], "the loop stopped before it")
		}
		if !s.now().Before(plan.Until) {
			return o.untried(plan.Groups[i:], "the loop starts no trial a day after its run started")
		}
		if !trialGroup(s, m, &o) {
			return o.untried(plan.Groups[i+1:], "the loop stopped before it")
		}
	}
	return o
}

// closeBump closes the bump's pull request o.PR with why. One that does not
// close stops the loop, and so does one a human merged: it moved every
// group.
func closeBump(s bumpSteps, o BumpOutcome, why string) BumpOutcome {
	merged, err := s.close(o.PR, why)
	switch {
	case err != nil:
		o.Stop = fmt.Sprintf("the factory could not close pull request #%d", o.PR)
	case merged:
		o.Final, o.Stop = "done", fmt.Sprintf("pull request #%d merged before the factory closed it", o.PR)
	}
	return o
}

// untried adds each of moves to o's groups not tried, with why.
func (o BumpOutcome) untried(moves []bump.Move, why string) BumpOutcome {
	for _, m := range moves {
		o.Untried = append(o.Untried, moveText(m)+": "+why)
	}
	return o
}

// trialGroup tries move m's group alone on the card's own path (try) and
// adds its end to o: merged, dropped with its checks that are red after
// their one re-run (dropOf), or not tried to the end with why, each a step
// on the card. A trial that did not merge is closed, and one that merged
// meanwhile counts as merged. It answers false when the loop stops: a
// decision on the card, a red main, or a pull request that does not close.
func trialGroup(s bumpSteps, m bump.Move, o *BumpOutcome) bool {
	// a step that did not record leaves the card's report as it is
	step := func(st BumpStep) { s.step(st) } // #nosec G104 -- the step logs its failure
	skip := func(tr BumpTrial, why string) {
		line := moveText(tr.Move) + ": " + why
		o.Skipped = append(o.Skipped, line)
		step(skippedStep(tr, why))
	}
	merged := func(tr BumpTrial) {
		o.Merged = append(o.Merged, tr)
		step(BumpStep{Step: bumpMerged, Move: tr.Move, PR: tr.PR, Line: fmt.Sprintf("Merged alone: %s, pull request #%d.", moveText(tr.Move), tr.PR)})
	}
	tr, err := s.open(m.Group)
	switch {
	case err != nil:
		skip(BumpTrial{Move: m}, "the factory could not open its pull request")
		return true
	case tr.Skip != "":
		skip(tr, tr.Skip)
		return true
	}
	e := s.try(tr)
	if e.merged {
		merged(tr)
		if e.final != "" {
			o.Final, o.Stop = e.final, e.why
		}
		return e.final == ""
	}
	mainRed := len(e.red) > 0 && onMainOnly(e.red)
	why := "This pull request did not merge: " + e.why + ". The factory closes it, and main keeps the old version."
	switch {
	case e.final != "":
		why = "The trial loop stopped: " + e.why + ". The factory closes this pull request, and main keeps the old version."
	case mainRed:
		why = fmt.Sprintf("The checks %s failed after one re-run, and they fail on main too: main is red, which this group did not cause. The factory closes this pull request and stops the trial loop. The next bump tries the group again.", quoted(e.red))
	case len(e.red) > 0:
		why = fmt.Sprintf("The checks %s failed after one re-run. The factory drops this group, and main keeps the old version.", checkNames(e.red))
	}
	landed, err := s.close(tr.PR, why)
	switch {
	case err != nil:
		o.Stop = fmt.Sprintf("the factory could not close pull request #%d", tr.PR)
		return false
	case landed:
		merged(tr)
		if e.final != "" {
			o.Final, o.Stop = e.final, e.why
		}
		return e.final == ""
	case e.final != "":
		o.Final, o.Stop = e.final, e.why
		return false
	case mainRed:
		o.MainRed = mainRedOf(e.red, tr.PR)
		skip(tr, "main turned red: its red checks fail on main too, so the next bump tries it again")
		return false
	case len(e.red) > 0:
		o.Dropped = append(o.Dropped, dropOf(tr, e.red))
		step(BumpStep{Step: bumpDropped, Move: tr.Move, PR: tr.PR, Checks: e.red,
			Line: fmt.Sprintf("Dropped: %s, pull request #%d: the checks %s failed after one re-run.", moveText(tr.Move), tr.PR, checkNames(e.red))})
		return true
	}
	skip(tr, e.why)
	return true
}

// onMainOnly: each of red fails on main too, so main is red, which no
// group caused.
func onMainOnly(red []FailedCheck) bool {
	return len(red) > 0 && !slices.ContainsFunc(red, func(c FailedCheck) bool { return !c.OnMain })
}

// dropOf is the typed fact of a dropped group: trial tr's move and pull
// request, and its checks red after their one re-run. BumpEnd keeps it in
// the routine's memory, and a later bump names it when it tries the same
// version again (retried).
func dropOf(tr BumpTrial, red []FailedCheck) BumpDrop {
	return BumpDrop{Move: tr.Move, PR: tr.PR, Checks: red}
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
	b.WriteString("\n\nTried again: an earlier trial loop dropped these versions. The factory tries the same version again only by its checks, with no session, and that costs one run of the checks:\n")
	for _, d := range again {
		fmt.Fprintf(&b, "- %s: dropped on %s, after the checks %s failed on pull request #%d\n", moveText(d.Move), d.At.UTC().Format(time.DateOnly), checkNames(d.Checks), d.PR)
	}
	return strings.TrimRight(b.String(), "\n")
}

// bumpNote is a bump's routine run note in one line: the groups that
// moved, the groups dropped with their failed checks, the groups not
// tried to the end, the groups not tried, the groups that wait for a
// member, and the versions tried again.
func bumpNote(moved []bump.Move, dropped []BumpDrop, skipped, untried, waiting []string, again []BumpDrop) string {
	var parts []string
	add := func(head string, lines []string) {
		if len(lines) > 0 {
			parts = append(parts, head+strings.Join(lines, ", "))
		}
	}
	var m, d, a []string
	for _, mv := range moved {
		m = append(m, moveText(mv))
	}
	for _, dr := range dropped {
		d = append(d, fmt.Sprintf("%s (the checks %s failed on #%d)", moveText(dr.Move), checkNames(dr.Checks), dr.PR))
	}
	for _, dr := range again {
		a = append(a, moveText(dr.Move))
	}
	add("moved ", m)
	add("dropped ", d)
	add("not tried to the end: ", skipped)
	add("not tried, so the next bump tries them: ", untried)
	add("waiting for a member: ", waiting)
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

// quoted are the names of checks, quoted and joined.
func quoted(checks []FailedCheck) string {
	names := make([]string, len(checks))
	for i, c := range checks {
		names[i] = fmt.Sprintf("%q", c.Name)
	}
	return strings.Join(names, ", ")
}

// mainRedOf is why main is red: each of red, the checks of pull request
// pr that failed after their one re-run, fails on main too.
func mainRedOf(red []FailedCheck, pr int64) string {
	return fmt.Sprintf("the checks %s of pull request #%d fail on main too", quoted(red), pr)
}

// Text is o as a report: what the loop did with the bump's pull request,
// why it stopped, each group it merged, each group it dropped with its
// failed checks, each group not tried to the end, each group not tried,
// each group that waits for a member, and each version tried again. With
// tails each failed check of a dropped group follows with its log's last
// lines.
func (o BumpOutcome) Text(tails bool) string {
	var b strings.Builder
	if o.MainRed != "" && len(o.Merged)+len(o.Dropped)+len(o.Skipped) == 0 && o.Untried == nil {
		fmt.Fprintf(&b, "The checks %s of pull request #%d, which moved every group, failed after one re-run, and they fail on main too. Main is red, which no group caused, so the factory closed the pull request and tried no group alone. The next bump tries every group again.\n", quoted(o.Red), o.PR)
	} else {
		fmt.Fprintf(&b, "The checks %s of pull request #%d, which moved every group, failed after one re-run. The factory closed it and deleted its branch. Then it tried each group alone on the current main, one after the other.\n", checkNames(o.Red), o.PR)
	}
	switch {
	case o.Stop != "":
		fmt.Fprintf(&b, "\nThe trial loop stopped before its end: %s.\n", o.Stop)
	case o.MainRed != "" && len(o.Merged)+len(o.Dropped)+len(o.Skipped) > 0:
		fmt.Fprintf(&b, "\nThe trial loop stopped before its end: main turned red, %s.\n", o.MainRed)
	}
	var merged, dropped []string
	for _, tr := range o.Merged {
		merged = append(merged, fmt.Sprintf("%s, pull request #%d", moveText(tr.Move), tr.PR))
	}
	for _, d := range o.Dropped {
		dropped = append(dropped, fmt.Sprintf("%s, pull request #%d: the checks %s failed after one re-run", moveText(d.Move), d.PR, checkNames(d.Checks)))
	}
	for _, part := range []struct {
		head  string
		lines []string
	}{
		{"Merged, each alone", merged},
		{"Dropped, so main keeps the old version", dropped},
		{"Not tried to the end, so main keeps the old version", o.Skipped},
		{"Not tried, so the next bump tries them", o.Untried},
		{"A group moves only to a version that each of its lines has. These groups wait for a line", o.Waiting},
	} {
		if len(part.lines) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n%s:\n", part.head)
		for _, l := range part.lines {
			b.WriteString("- " + l + "\n")
		}
	}
	text := strings.TrimSpace(b.String()) + triedAgain(o.Again)
	if tails {
		for _, d := range o.Dropped {
			for _, c := range d.Checks {
				if c.Tail != "" {
					text += fmt.Sprintf("\n\nThe last lines of the log of check %q of %s:\n\n", c.Name, d.Group) + fenced(strings.TrimRight(c.Tail, "\n"))
				}
			}
		}
	}
	return text
}

// note is o as its routine run's note: what the loop did, then bumpNote
// over the groups merged, then why the loop stopped.
func (o BumpOutcome) note() string {
	if o.MainRed != "" && len(o.Merged)+len(o.Dropped)+len(o.Skipped) == 0 && o.Untried == nil {
		return fmt.Sprintf("the checks %s of #%d failed after one re-run and fail on main too: main is red, so no group was tried alone, and the next bump tries every group again", quoted(o.Red), o.PR)
	}
	moved := make([]bump.Move, len(o.Merged))
	for i, tr := range o.Merged {
		moved[i] = tr.Move
	}
	note := fmt.Sprintf("the checks %s of #%d failed after one re-run, so each group was tried alone: ", checkNames(o.Red), o.PR) +
		bumpNote(moved, o.Dropped, o.Skipped, o.Untried, o.Waiting, o.Again)
	switch {
	case o.Stop != "":
		note += "; the trial loop stopped: " + o.Stop
	case o.MainRed != "":
		note += "; the trial loop stopped: main turned red, " + o.MainRed
	}
	return note
}

// end is how the card of o's loop ends: done when a group merged, with
// why the loop stopped; else as the decision that stopped it, failed when
// a step failed, closed on a red main or when no group merged.
func (o BumpOutcome) end() (final, reason string) {
	names := func(n int, of func(int) string) string {
		out := make([]string, n)
		for i := range out {
			out[i] = of(i)
		}
		return strings.Join(out, ", ")
	}
	merged := names(len(o.Merged), func(i int) string { return o.Merged[i].Move.Group })
	dropped := names(len(o.Dropped), func(i int) string { return o.Dropped[i].Group })
	stopped := ""
	switch {
	case o.Stop != "":
		stopped = "; then the trial loop stopped: " + o.Stop
	case o.MainRed != "":
		stopped = "; then main turned red: " + o.MainRed
	}
	switch {
	case len(o.Merged) > 0 && len(o.Dropped) > 0:
		return "done", fmt.Sprintf("the trial loop merged %s and dropped %s", merged, dropped) + stopped
	case len(o.Merged) > 0:
		return "done", "the trial loop merged " + merged + stopped
	case o.Final != "" && len(o.Dropped) > 0:
		return o.Final, o.Stop + "; before it the trial loop dropped " + dropped
	case o.Final != "":
		return o.Final, o.Stop
	case o.Stop != "":
		return "failed", "the trial loop stopped: " + o.Stop
	case o.MainRed != "" && len(o.Dropped)+len(o.Skipped) == 0:
		return "closed", "main is red: " + o.MainRed + ", so no group was tried alone"
	case len(o.Dropped) > 0:
		return "closed", "the trial loop merged no group and dropped " + dropped + stopped
	}
	return "closed", "the trial loop merged no group" + stopped
}

// cardBumpSteps are the trial loop's steps as the card's run: activities,
// each with its own bound, and each trial on the card's own path. The loop
// starts no trial past its bound (BumpPlan.Until).
type cardBumpSteps struct{ t *taskRun }

func (s cardBumpSteps) step(st BumpStep) error {
	err := workflow.ExecuteActivity(s.t.short, ActivityBumpStep, s.t.taskID, st).Get(s.t.ctx, nil)
	if err != nil {
		workflow.GetLogger(s.t.ctx).Warn("record a step of the trial loop", "task", s.t.taskID, "error", err)
	}
	return err
}

func (s cardBumpSteps) close(pr int64, why string) (bool, error) {
	var merged bool
	err := workflow.ExecuteActivity(s.t.short, ActivityBumpClose, s.t.taskID, pr, why).Get(s.t.ctx, &merged)
	return merged, err
}

func (s cardBumpSteps) plan() (BumpPlan, error) {
	var p BumpPlan
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(s.t.ctx, followOptions(bumpPlanTimeout(), 0)), ActivityBumpPlan, s.t.taskID).Get(s.t.ctx, &p)
	return p, err
}

func (s cardBumpSteps) open(group string) (BumpTrial, error) {
	var tr BumpTrial
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(s.t.ctx, followOptions(routineRunBound(), 0)), ActivityBumpTrial, s.t.taskID, group).Get(s.t.ctx, &tr)
	return tr, err
}

func (s cardBumpSteps) now() time.Time { return workflow.Now(s.t.ctx) }

func (s cardBumpSteps) stopped() (string, string, bool) {
	final, why, ok := s.t.decided()
	return final, s.t.decisionWords(why), ok
}

// try takes trial tr's pull request through the card's own path (verify):
// the copy, the policy gate, the checks with the review and the audit
// beside them, the approval as the card's process and the merge rule ask
// for it, and the merge at the card's turn in the merge queue. The card
// holds the trial's pull request for it alone: a signal about another
// pull request does not count.
func (s cardBumpSteps) try(tr BumpTrial) trialEnd {
	t := s.t
	t.trialPR(tr)
	v := t.verify(tr.Head)
	name, sig, red := t.decision, t.decisionSig, t.bumpRed
	if t.inTurn {
		// the next trial's checks run outside the queue, as every card's do
		t.leaveQueue("the trial of pull request #" + strconv.FormatInt(tr.PR, 10) + " ended")
	}
	t.pr = PullRequest{}
	switch {
	case name == SignalIssueClosed:
		// a human's close of the card's issue stops the loop, whether or
		// not this trial merged before it
		final := v.final
		if final == "done" {
			final = "closed"
		}
		return trialEnd{merged: v.final == "done", final: final, why: t.decisionWords(v.reason)}
	case v.final == "done":
		return trialEnd{merged: true}
	case v.trial:
		return trialEnd{red: red}
	case name == SignalPRClosed:
		return trialEnd{why: cmp.Or(sig.Author, "a human") + " closed it"}
	case v.requested:
		return trialEnd{why: cmp.Or(v.by, "a reviewer") + " requested changes"}
	}
	return trialEnd{why: fmt.Sprintf("the step %q ended it, as the card's timeline shows", firstClause(cmp.Or(v.reason, v.final)))}
}

// firstClause is reason up to its first colon: what failed, without the
// error's text.
func firstClause(reason string) string {
	head, _, _ := strings.Cut(reason, ": ")
	return head
}

// trialPR takes trial tr's pull request as the card's, with none of the
// state the run of an earlier pull request of the card left.
func (t *taskRun) trialPR(tr BumpTrial) {
	t.pr = PullRequest{Number: tr.PR, URL: tr.URL}
	t.redHead, t.rerunHead, t.syncedHead, t.checkedHead, t.head = "", "", "", "", ""
	t.bumpRed, t.returns, t.history, t.reviews, t.round = nil, nil, nil, nil, 0
	t.holds, t.heldHeads, t.pastGates, t.gatedChange = 0, nil, false, ""
	t.inTurn, t.turnLost, t.trialWaited = false, false, false
	t.decision, t.decisionSig = "", TaskSignal{}
	t.asked, t.askedCard, t.approvalRequested = ApprovalInput{}, nil, time.Time{}
}

// trialWaits records on the card that the trial of its pull request waits
// for its turn in the merge queue behind ahead others, once a trial.
func (t *taskRun) trialWaits(ahead int) {
	if !t.trialing || t.trialWaited {
		return
	}
	t.trialWaited = true
	line := fmt.Sprintf("Waiting for its turn in the merge queue: pull request #%d, %d ahead of it.", t.pr.Number, ahead)
	cardBumpSteps{t}.step(BumpStep{Step: bumpWaiting, PR: t.pr.Number, Line: line}) // #nosec G104 -- the step logs its failure
}

// decisionWords is the decision that ended the card as a human reads it:
// who closed the card's issue or a pull request, else why.
func (t *taskRun) decisionWords(why string) string {
	who := cmp.Or(t.decisionSig.Author, "a human")
	switch t.decision {
	case SignalIssueClosed:
		return who + " closed the card's issue"
	case SignalPRClosed:
		return fmt.Sprintf("%s closed pull request #%d", who, t.decisionSig.PR)
	case SignalPRMerged:
		return fmt.Sprintf("%s merged pull request #%d", who, t.decisionSig.PR)
	}
	return why
}

// bumpTrials runs the trial loop of the bump card, whose pull request's
// checks failed after their one re-run, or a restarted run's loop
// (resumed), records its end (BumpEnd) and ends the card. No session
// starts.
func (t *taskRun) bumpTrials(pr int64, resumed bool) (string, error) {
	t.orphanPR, t.trialing = true, true
	o := bumpLoop(cardBumpSteps{t}, BumpOutcome{PR: pr, Red: t.bumpRed}, resumed)
	if err := workflow.ExecuteActivity(t.short, ActivityBumpEnd, t.taskID, o).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record the end of the trial loop", "task", t.taskID, "error", err)
	}
	return t.finish(o.end())
}

// bumpOf is bump card taskID: its task, repository and the routine run
// that filed it.
func (r *Runner) bumpOf(ctx context.Context, taskID string) (Task, Repo, RoutineRun, error) {
	t, repo, err := r.task(ctx, taskID)
	if err != nil {
		return Task{}, Repo{}, RoutineRun{}, err
	}
	if t.Source != SourceBump {
		return Task{}, Repo{}, RoutineRun{}, terminalError("task %s is no bump card", taskID)
	}
	if r.Upstream == nil {
		return Task{}, Repo{}, RoutineRun{}, terminalError("the bump runs in the upstream pod, and this factoryd has none")
	}
	run, ok, err := r.store.RoutineRunOfTask(ctx, t.ID)
	switch {
	case err != nil:
		return Task{}, Repo{}, RoutineRun{}, err
	case !ok:
		return Task{}, Repo{}, RoutineRun{}, fmt.Errorf("bump card %s: no routine run names it yet", taskID)
	}
	return t, repo, run, nil
}

// bumpStep records step s on bump card t as an events row
// (EventBumpStep) and a line of its timeline, unless the card's newest step
// is s already: a second run of the activity records nothing.
func (r *Runner) bumpStep(ctx context.Context, t Task, s BumpStep) error {
	last, err := r.store.TaskEventsOfKind(ctx, t.ID, EventBumpStep, 1)
	if err != nil {
		return err
	}
	if len(last) > 0 {
		if was, err := stepOf(last[0]); err == nil && reflect.DeepEqual(was, s) {
			return nil
		}
	}
	detail := map[string]any{"step": s.Step, "line": s.Line, "trial": s}
	if err := r.timeline.WriteRow(ctx, t.ID, EventBumpStep, FactoryDecider, ViaFactoryd, detail); err != nil {
		return err
	}
	if err := r.timeline.Append(ctx, t.ID, StepEvent, map[string]any{"event": EventBumpStep, "step": s.Step, "line": s.Line}); err != nil {
		log.Printf("task %s: the timeline's line of a trial step: %v", t.ID, err)
	}
	return nil
}

// bumpBegun is the first step of bump card taskID's trial loop, nil when
// its loop has not begun.
func (r *Runner) bumpBegun(ctx context.Context, taskID string) (*BumpStep, error) {
	events, err := r.store.TaskEventsOfKind(ctx, taskID, EventBumpStep, cardDigestEvents)
	if err != nil || len(events) == 0 {
		return nil, err
	}
	s, err := stepOf(events[len(events)-1])
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// stepOf is the step event e records.
func stepOf(e Event) (BumpStep, error) {
	raw, err := json.Marshal(e.Detail["trial"])
	if err != nil {
		return BumpStep{}, err
	}
	var s BumpStep
	if err := json.Unmarshal(raw, &s); err != nil {
		return BumpStep{}, fmt.Errorf("step %d of the trial loop: %w", e.ID, err)
	}
	return s, nil
}

// BumpStep records step s of bump card taskID's trial loop.
func (r *Runner) BumpStep(ctx context.Context, taskID string, s BumpStep) error {
	t, _, _, err := r.bumpOf(ctx, taskID)
	if err != nil {
		return err
	}
	return r.bumpStep(ctx, t, s)
}

// bumpEarlier is what bump card t's trial loop did so far, read from its
// steps, and the groups it ended: merged, dropped, or not tried to the
// end. A trial with no step of its end is read from its pull request: one
// that merged counts as merged, one a human closed as not tried to the
// end, and each of those records its step now. One still open, or closed
// by the factory, ended nothing, so its group is tried again. A step
// recorded twice counts once.
func (r *Runner) bumpEarlier(ctx context.Context, t Task, repo Repo) (BumpOutcome, map[string]bool, error) {
	events, err := r.store.TaskEventsOfKind(ctx, t.ID, EventBumpStep, cardDigestEvents)
	if err != nil {
		return BumpOutcome{}, nil, err
	}
	slices.Reverse(events)
	var o BumpOutcome
	ended := map[string]bool{}
	seen := map[string]bool{}
	var open []BumpStep
	for _, e := range events {
		s, err := stepOf(e)
		if err != nil {
			return BumpOutcome{}, nil, err
		}
		key := fmt.Sprintf("%s %s %s %d", s.Step, s.Move.Group, s.Move.To, s.PR)
		if seen[key] {
			continue
		}
		seen[key] = true
		switch s.Step {
		case bumpStarted:
			open = append(open, s)
			continue
		case bumpMerged:
			o.Merged = append(o.Merged, BumpTrial{Move: s.Move, PR: s.PR})
		case bumpDropped:
			o.Dropped = append(o.Dropped, BumpDrop{Move: s.Move, PR: s.PR, Checks: s.Checks})
		case bumpSkipped:
			o.Skipped = append(o.Skipped, moveText(s.Move)+": "+s.Why)
		default:
			continue
		}
		ended[s.Move.Group] = true
		open = slices.DeleteFunc(open, func(st BumpStep) bool { return st.PR == s.PR })
	}
	for _, st := range open {
		pr, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, st.PR)
		if err != nil {
			return BumpOutcome{}, nil, err
		}
		tr := BumpTrial{Move: st.Move, PR: st.PR}
		var end BumpStep
		switch {
		case pr.Merged:
			o.Merged = append(o.Merged, tr)
			end = BumpStep{Step: bumpMerged, Move: st.Move, PR: st.PR, Line: fmt.Sprintf("Merged alone: %s, pull request #%d.", moveText(st.Move), st.PR)}
		case pr.State == "closed":
			closer, _, err := r.forgejo.IssueClosedBy(ctx, repo.Owner, repo.Name, st.PR)
			if err != nil {
				return BumpOutcome{}, nil, err
			}
			if closer == r.forgejo.BotUser {
				continue
			}
			why := fmt.Sprintf("%s closed pull request #%d", closer, st.PR)
			o.Skipped = append(o.Skipped, moveText(st.Move)+": "+why)
			end = skippedStep(tr, why)
		default:
			continue
		}
		ended[st.Move.Group] = true
		if err := r.bumpStep(ctx, t, end); err != nil {
			return BumpOutcome{}, nil, err
		}
	}
	return o, ended, nil
}

// BumpPlan reads the plan of bump card taskID's trial loop on the current
// main: what the loop did so far (bumpEarlier), the lookup over main's
// files in the bump pod, less the groups the loop ended, the routine's
// earlier drops of the versions it moves to, and the loop's bound, a day
// after the routine's run started. It copies nothing: each trial copies its
// own group's new pins, which the store holds already from the copy before
// the bump's pull request when the version is the same.
func (r *Runner) BumpPlan(ctx context.Context, taskID string) (BumpPlan, error) {
	t, repo, run, err := r.bumpOf(ctx, taskID)
	if err != nil {
		return BumpPlan{}, err
	}
	earlier, ended, err := r.bumpEarlier(ctx, t, repo)
	if err != nil {
		return BumpPlan{}, err
	}
	_, main, err := r.bumpMain(ctx, repo)
	if err != nil {
		return BumpPlan{}, err
	}
	files := map[string][]byte{}
	for _, path := range bump.Files {
		files[path] = main[path]
	}
	res, err := r.Upstream.Bump(ctx, files, nil, "")
	if err != nil {
		return BumpPlan{}, err
	}
	drops, err := r.Routines.BumpDrops(ctx, run.Project, run.Routine)
	if err != nil {
		return BumpPlan{}, err
	}
	groups := slices.DeleteFunc(slices.Clone(res.Report.Groups), func(m bump.Move) bool { return ended[m.Group] })
	return BumpPlan{Groups: groups, Waiting: res.Report.Waiting, Again: retried(groups, drops),
		Until: run.Started.Add(bumpLoopBound), Earlier: earlier}, nil
}

// BumpTrial opens the trial of group on the current main for bump card
// taskID: the lookup that moves the group alone, with the copy of its new
// pins into the store (bumpLookup), its commit on the card's branch of the
// bot's fork, its pull request, which the card's row then names, and the
// step that names it on the card. A pull request an earlier attempt left
// open on the branch is closed first, so a second run of it opens the
// trial anew. A lookup that moves nothing of the group skips it.
func (r *Runner) BumpTrial(ctx context.Context, taskID, group string) (BumpTrial, error) {
	t, repo, _, err := r.bumpOf(ctx, taskID)
	if err != nil {
		return BumpTrial{}, err
	}
	base, main, err := r.bumpMain(ctx, repo)
	if err != nil {
		return BumpTrial{}, err
	}
	l, err := r.bumpLookup(ctx, main, group)
	if err != nil {
		return BumpTrial{}, err
	}
	tr := BumpTrial{Move: bump.Move{Group: group}, Base: base}
	if len(l.want) == 0 {
		tr.Skip = "on main " + ShortSHA(base) + " " + noMove(l.refused, l.findings)
		return tr, nil
	}
	if i := slices.IndexFunc(l.res.Report.Groups, func(m bump.Move) bool { return m.Group == group }); i >= 0 {
		tr.Move = l.res.Report.Groups[i]
	}
	fork, branch := r.forgejo.Fork(repo), taskBranch(t)
	if err := r.forgejo.EnsureFork(ctx, repo); err != nil {
		return BumpTrial{}, err
	}
	if left, err := r.forgejo.FindOpenPullRequestForBranch(ctx, repo.Owner, repo.Name, fork, branch); err != nil {
		return BumpTrial{}, err
	} else if left != nil {
		if err := r.forgejo.CommentOnce(ctx, repo.Owner, repo.Name, left.Number, "The card's trial loop opens this trial anew from the current main. The factory closes this pull request."); err != nil {
			return BumpTrial{}, err
		}
		if err := r.forgejo.ClosePullRequest(ctx, repo.Owner, repo.Name, left.Number); err != nil {
			return BumpTrial{}, err
		}
	}
	if err := r.forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, branch); err != nil {
		return BumpTrial{}, err
	}
	if err := r.forgejo.SyncFork(ctx, fork); err != nil {
		return BumpTrial{}, err
	}
	changes, err := fileChanges(ctx, r.forgejo, fork, prBase, l.want, nil)
	if err != nil {
		return BumpTrial{}, err
	}
	title := "Move " + moveText(tr.Move) + ", alone"
	if tr.Head, err = r.forgejo.CommitFiles(ctx, fork.Owner, fork.Name, prBase, branch, Attribution{Role: "routine", Task: t.ID}, title, changes); err != nil {
		return BumpTrial{}, err
	}
	text := fmt.Sprintf("The checks of pull request #%d, which moved every group, failed after one re-run. This pull request tries one group alone on main %s: %s. Its checks, review and approval are the card's, and it merges at the card's turn in the merge queue. When its checks fail after one re-run, the factory closes it, and main keeps the old version.\n\n%s\n\nOpened by the factory for card #%d.",
		t.PRNumber, ShortSHA(base), moveText(tr.Move), l.text(), t.IssueNumber)
	pr, err := r.forgejo.CreatePullRequest(ctx, repo.Owner, repo.Name, fork.Owner+":"+branch, prBase, title, r.untrusted(t, text))
	if err != nil {
		return BumpTrial{}, errors.Join(err, r.forgejo.DeleteBranch(context.WithoutCancel(ctx), fork.Owner, fork.Name, branch))
	}
	tr.PR, tr.URL = pr.Number, pr.URL
	if err := r.store.SetTaskMerge(ctx, t.ID, pr.Number, ""); err != nil {
		return BumpTrial{}, err
	}
	return tr, r.bumpStep(ctx, t, BumpStep{Step: bumpStarted, Move: tr.Move, PR: pr.Number,
		Line: fmt.Sprintf("Trial started: %s alone, pull request #%d from main %s.", moveText(tr.Move), pr.Number, ShortSHA(base))})
}

// BumpClose closes pull request pr of bump card taskID with why as its
// comment, denies a merge approval the card still waits for, and deletes
// the card's branch on the bot's fork unless another pull request of the
// branch is open. It answers true, and closes
// nothing, for a pull request that merged. A closed pull request takes no
// comment, and a gone branch is no error, so a second run does what the
// first left.
func (r *Runner) BumpClose(ctx context.Context, taskID string, pr int64, why string) (bool, error) {
	t, repo, _, err := r.bumpOf(ctx, taskID)
	if err != nil {
		return false, err
	}
	st, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, pr)
	switch {
	case err != nil:
		return false, err
	case st.Merged:
		return true, nil
	case st.State == "open":
		if err := r.forgejo.CommentOnce(ctx, repo.Owner, repo.Name, pr, why); err != nil {
			return false, err
		}
		if err := r.forgejo.ClosePullRequest(ctx, repo.Owner, repo.Name, pr); err != nil {
			return false, err
		}
	}
	if err := r.store.ResolveApprovals(ctx, t.ID, ApprovalMerge, "denied", FactoryDecider, why); err != nil {
		return false, err
	}
	// a restarted loop closes the bump's pull request again while a
	// trial's is open on the same branch, which keeps it
	fork, branch := r.forgejo.Fork(repo), taskBranch(t)
	if open, err := r.forgejo.FindOpenPullRequestForBranch(ctx, repo.Owner, repo.Name, fork, branch); err != nil || open != nil {
		return false, err
	}
	return false, r.forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, branch)
}

// BumpEnd records the end of bump card taskID's trial loop: its note as
// the routine run's note, each dropped group in the routine's memory with
// its checks and their logs' last lines (EndBumpTrials), the last merged
// trial's pull request and merge commit on the card's row, which its end
// and the chain read, then the whole report with those lines as a comment
// on the card. A second run writes the same.
func (r *Runner) BumpEnd(ctx context.Context, taskID string, o BumpOutcome) error {
	t, repo, run, err := r.bumpOf(ctx, taskID)
	if err != nil {
		return err
	}
	at := r.Clock()
	for i := range o.Dropped {
		o.Dropped[i].At = cmp.Or(o.Dropped[i].At, at)
	}
	if err := r.Routines.EndBumpTrials(ctx, run.Project, run.Routine, run.Run, o.note(), o.Dropped); err != nil {
		return err
	}
	if n := len(o.Merged); n > 0 {
		last := o.Merged[n-1].PR
		pr, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, last)
		if err != nil {
			return err
		}
		if err := r.store.SetTaskMerge(ctx, t.ID, last, pr.MergeCommit); err != nil {
			return err
		}
	}
	return r.forgejo.CommentOnce(ctx, repo.Owner, repo.Name, t.IssueNumber, r.untrusted(t, o.Text(true)))
}
