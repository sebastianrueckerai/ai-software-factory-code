package factoryd

import (
	"context"
	"log"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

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
