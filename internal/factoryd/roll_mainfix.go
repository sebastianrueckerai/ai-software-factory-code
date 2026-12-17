package factoryd

import (
	"context"
	"fmt"
	"log"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// Landing tells a remedy card of a red main whose merge runs (its gate is
// merge) or ran (RemedyMerge).
func Landing(ctx context.Context, forgejo *forge.Forgejo, t kernel.Task) (bool, error) {
	if !kernel.Final(t.Status) && t.Gate == gateresults.GateMerge {
		return true, nil
	}
	_, merged, err := RemedyMerge(ctx, forgejo, t)
	return merged, err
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
// revert merges only under the pause that names it (a red main's, a
// plan's), as a green main ends the pause before the revert's end, and a
// merge retry or an end that failed would revert a commit on a green main;
// and a red main's revert gives way to its fix-forward card whose merge
// runs or ran (landing).
func (r *roll) revertRefusal(ctx context.Context, t kernel.Task) (string, error) {
	if t.Source != kernel.SourceRevert {
		return "", nil
	}
	p, paused, err := r.store.QueuePause(ctx, t.Repository)
	switch {
	case err != nil:
		return "", err
	case !paused || p.RevertTask != t.ID:
		return "no pause of the merge queue names this revert: main turned green, or the plan's revert ended, without it", nil
	case p.FixTask == "":
		return "", nil
	}
	fix, ok, err := r.store.Task(ctx, p.FixTask)
	if err != nil || !ok {
		return "", err
	}
	if landed, err := Landing(ctx, r.forgejo, fix); err != nil || !landed {
		return "", err
	}
	return fmt.Sprintf("the fix-forward card #%d (%s) of main's red merged or merges: a red main gets one remedy at a time", fix.IssueNumber, fix.ID), nil
}
