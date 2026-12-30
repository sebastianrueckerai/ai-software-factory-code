package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// startWait is why no session of card t starts now: the close of its plan
// (closedPlanWait), the pause of a part's move, the new run of main that a repair
// card waits for (mainRunWait),
// or on the first start of a build card that takes its work from main (takesMain)
// the pause of its merge queue. A card
// that worked already and a plan go on. "" when nothing holds it.
func startWait(ctx context.Context, store Store, placer *Placer, t kernel.Task) (string, error) {
	why, err := closedPlanWait(ctx, store, t)
	if err == nil && why == "" {
		why, err = placer.paused(ctx, t.ID)
	}
	if err == nil && why == "" {
		why, err = mainRunWait(ctx, store, t)
	}
	if err != nil || why != "" || t.Usage.Attempts > 0 || t.Track == policy.TrackPlan {
		return why, err
	}
	takes, err := takesMain(ctx, store, t)
	if err != nil {
		return "", err
	}
	if takes {
		t.Base = kernel.MainBranch
	}
	return mainWait(ctx, store, t)
}

// pauseCards names the card on a red main's pause: the store's roll part answers
// it.
type pauseCards interface {
	SetPauseFix(ctx context.Context, project, taskID string) error
}

// mainRunWait is why no session of repair card t of a red main starts now: main's
// red run runs again (QueuePause.Rerun), and green ends the card's work. "" for
// every other card.
func mainRunWait(ctx context.Context, store Store, t kernel.Task) (string, error) {
	if t.Source != kernel.SourceMainFix {
		return "", nil
	}
	p, _, err := store.QueuePause(ctx, t.Repository)
	if err != nil || !p.Rerun {
		return "", err
	}
	return kernel.QueueMainRuns, nil
}

// mainWait is why card t takes nothing from main and brings nothing to it now:
// its own hold (freshHoldWait), else the pause of its repository's merge queue. "" while neither
// holds it (QueuePause.Holds).
func mainWait(ctx context.Context, store Store, t kernel.Task) (string, error) {
	if line, err := freshHoldWait(ctx, store, t.ID); err != nil || line != "" {
		return line, err
	}
	p, paused, err := store.QueuePause(ctx, t.Repository)
	if err != nil || !paused || !p.Holds(t) {
		return "", err
	}
	on, ok, err := store.Task(ctx, cmp.Or(p.FixTask, p.Plan))
	switch {
	case err != nil:
		return "", err
	case p.Plan != "":
		return fmt.Sprintf("%s: the work of plan #%d comes off it", kernel.QueueWaitsMain, on.IssueNumber), nil
	case !ok || kernel.Final(on.Status):
		return kernel.QueueWaitsMain + ", which is red: the factory is on it", nil
	}
	return fmt.Sprintf("%s, which is red: card #%d is on it", kernel.QueueWaitsMain, on.IssueNumber), nil
}

// SkippedTests reports whether push run run of main tested nothing: it ended
// green on a commit that is not newest, the one of main's newest push run, and
// testContext, the status that says a run tested its commit, is skipped or
// missing there. The workflow left the tests to the newer run.
func SkippedTests(ctx context.Context, f *forge.Forgejo, repo kernel.Repo, testContext string, run forge.ActionRun, newest string) (bool, error) {
	if testContext == "" || run.Status != "success" || run.CommitSHA == newest {
		return false, nil
	}
	cs, err := f.CombinedStatus(ctx, repo.Owner, repo.Name, run.CommitSHA)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return false, err
	}
	for _, s := range cs.Statuses {
		if s.Context == testContext {
			return s.State == "skipped", nil
		}
	}
	return true, nil
}

// RemedyMerge tells whether remedy card t's pull request merged, and its
// merge commit where known: the recorded one, else the forge's, where a
// person can merge it while the card still reads in-review, before its
// workflow takes the merge. A pull request the forge refuses to show
// counts as merged only by the card's status.
func RemedyMerge(ctx context.Context, forgejo *forge.Forgejo, t kernel.Task) (commit string, merged bool, err error) {
	if t.MergeCommit != "" {
		return t.MergeCommit, true, nil
	}
	if t.PRNumber == 0 {
		return "", t.Status == "merged", nil
	}
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return "", false, err
	}
	pr, err := forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber)
	if ForgejoTerminal(err) {
		log.Printf("task %s: pull request #%d: %v: its merge read off the card alone", t.ID, t.PRNumber, err)
		return "", t.Status == "merged", nil
	}
	if err != nil {
		return "", false, err
	}
	return pr.MergeCommit, pr.Merged || t.Status == "merged", nil
}

// revertRefusal is why revert card t does not merge, "" when it does: a
// revert merges only under the pause that names it, a plan's, as a merge
// retry or an end that failed after the pause's end would revert commits
// on a main that went on without them.
func (r *roll) revertRefusal(ctx context.Context, t kernel.Task) (string, error) {
	if t.Source != kernel.SourceRevert {
		return "", nil
	}
	p, paused, err := r.store.QueuePause(ctx, t.Repository)
	switch {
	case err != nil:
		return "", err
	case !paused || p.RevertTask != t.ID:
		return "no pause of the merge queue names this revert: the plan's revert ended without it", nil
	}
	return "", nil
}
