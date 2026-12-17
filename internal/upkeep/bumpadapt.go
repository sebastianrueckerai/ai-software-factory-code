package upkeep

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"go.temporal.io/sdk/workflow"
)

const ActivityBumpAdapt = "BumpAdapt"

// adaptPrefix keeps the ID of a group's adapt card apart from its trial
// card's.
const adaptPrefix = "adapt\x00"

const (
	bumpAdaptClosed = "No decision came within the update's day. The factory closes this card and its pull request, and main keeps the old version. The next run tries the unit again."
)

// AdaptInput is what a run's loop hands the filing of the adapt card of
// Group: the pull request of the trial that dropped the group, and the
// checks that failed there after their one re-run.
type AdaptInput struct {
	Group  string
	Trial  int64
	Checks []activityio.FailedCheck
}

// AdaptFacts are what an adapt card's text states: the moves its branch
// holds, the trial's pull request, the checks that failed on it and main's
// commit it moves from.
type AdaptFacts struct {
	Moves  []string
	Trial  int64
	Checks []activityio.FailedCheck
	Main   string
}

// AdaptBody is the text of an adapt card and its pull request.
func AdaptBody(f AdaptFacts) string {
	var b strings.Builder
	fmt.Fprintf(&b, "This pull request's branch holds the move of %s from main %s. The checks of pull request #%d, which made the same move alone, failed after one re-run, so main kept the old version. ", strings.Join(f.Moves, ", "), cmp.Or(f.Main, "its head"), f.Trial)
	b.WriteString("Change the code, the tests or the build scripts until the checks pass with the new version. The pin files are the factory's, and a push that changes one is refused.\n\nThe failed checks:\n")
	for _, c := range f.Checks {
		fmt.Fprintf(&b, "\n%q, the last lines of its log:\n\n```\n%s\n```\n", c.Name, strings.TrimSpace(c.Tail))
	}
	return strings.TrimSpace(b.String())
}

// BumpAdapt files the adapt card of in.Group of run n of in's bump routine
// (fileBump).
func (r *Jobs) BumpAdapt(ctx context.Context, in activityio.RoutineRunInput, n int, adapt AdaptInput) (BumpFiled, error) {
	rt, ok := r.Policy().Routine(in.Project, in.Routine)
	if !ok {
		return BumpFiled{}, activityio.TerminalError("routine %s/%s is no longer in the configuration", in.Project, in.Routine)
	}
	p, ok, err := r.Routines.Project(ctx, in.Project)
	if err != nil || !ok {
		return BumpFiled{}, cmp.Or(err, activityio.TerminalError("routine %s/%s: no project %s in the store", in.Project, in.Routine, in.Project))
	}
	return r.fileBump(ctx, p, rt, n, adapt.Group, 0, &adapt, activityio.RoutineRunInput{})
}

// adaptCard runs the adapt card of a group a trial dropped, and waits for
// it: it files the card (ActivityBumpAdapt) and waits for it to end or
// merge until until, where the card closes. tried is the group's entry, which
// the card's end settles: a merged card moves the group (trialAdapted), any
// other end leaves it dropped. A card the factory could not file leaves the
// group dropped, with why.
func adaptCard(ctx workflow.Context, files workflow.Context, in activityio.RoutineRunInput, b BumpRun, tr *BumpTried) error {
	var f BumpFiled
	if err := workflow.ExecuteActivity(files, ActivityBumpAdapt, in, b.Run, AdaptInput{Group: tr.Move.Group, Trial: tr.PR, Checks: tr.Card.Checks}).Get(ctx, &f); err != nil {
		tr.Why = "the factory could not file its adapt card: " + taskflow.FailureWords(err)
		return nil
	}
	if f.Skip != "" {
		tr.Why = f.Skip
		return nil
	}
	tr.Adapt = &BumpAdapt{Issue: f.Issue, PR: f.PR}
	card, err := awaitBumpCard(ctx, f.TaskID, b.Until, b.Until, bumpAdaptClosed)
	if err != nil {
		return err
	}
	tr.Adapt.Card = card
	if endOf(card) == trialMerged {
		tr.End = trialAdapted
	}
	return nil
}
