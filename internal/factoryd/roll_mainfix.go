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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// pauseStore reads the pause of a merge queue and the card that ends it.
type pauseStore interface {
	QueuePause(ctx context.Context, project string) (cases.QueuePause, bool, error)
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
}

// startWait is why no session of card t starts now: the pause of a part's move,
// or on the first start of a build card a red main. A card that worked already,
// a plan and the pause's own cards go on, and a repair card does before the
// pause names it. "" when nothing holds it.
func startWait(ctx context.Context, store pauseStore, placer *Placer, t kernel.Task) (string, error) {
	why, err := placer.paused(ctx, t.ID)
	if err != nil || why != "" || t.Usage.Attempts > 0 || t.Track == policy.TrackPlan || t.Source == kernel.SourceMainFix {
		return why, err
	}
	return mainWait(ctx, store, t)
}

// mainWait is why card t waits for the pause of its repository's merge queue,
// "" while no pause holds it.
func mainWait(ctx context.Context, store pauseStore, t kernel.Task) (string, error) {
	p, paused, err := store.QueuePause(ctx, t.Repository)
	if err != nil || !paused || !p.Holds(t.ID) {
		return "", err
	}
	on, ok, err := store.Task(ctx, cmp.Or(p.FixTask, p.Plan))
	switch {
	case err != nil:
		return "", err
	case !ok:
		return QueueWaitsMain + ", which is red: its failed jobs run again", nil
	case p.Plan != "":
		return fmt.Sprintf("%s: the work of plan #%d comes off it", QueueWaitsMain, on.IssueNumber), nil
	}
	return fmt.Sprintf("%s, which is red: card #%d is on it", QueueWaitsMain, on.IssueNumber), nil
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
