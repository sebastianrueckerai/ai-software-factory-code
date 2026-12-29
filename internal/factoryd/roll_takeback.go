package factoryd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// revertedCards reads the card that a merge brought to main, and holds the cards
// that built on it.
type revertedCards interface {
	// MergedCard is the card of repository that merged as commit, or whose issue
	// or pull request is number: 0 and "" match none.
	MergedCard(ctx context.Context, repository string, number int64, commit string) (kernel.Task, bool, error)
	// HoldStarted puts hold h on each card that depends on h's release card, has
	// started and has no hold, and answers their ids. A card that has not
	// started waits for its dependency.
	HoldStarted(ctx context.Context, h kernel.CardHold) ([]string, error)
}

// ErrCardRevert refuses a revert_card with its reason and what fits.
type ErrCardRevert string

func (e ErrCardRevert) Error() string { return string(e) }

// AdmitCardRevert is the merge commit of the card, or the pull request, number
// of card taskID's project once its plain revert applies to main's head.
func (r *roll) AdmitCardRevert(ctx context.Context, taskID string, number int64) (string, error) {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return "", err
	}
	card, ok, err := r.reverted.MergedCard(ctx, t.Repository, number, "")
	switch {
	case err != nil:
		return "", err
	case !ok:
		return "", ErrCardRevert(fmt.Sprintf("no card of this project merged as #%d. Name the card or the pull request whose merge broke main: `git log --first-parent` names both. "+
			"A commit that no card merged needs no tool: revert it on your branch with `git revert`", number))
	case card.RevertedAt != nil:
		return "", ErrCardRevert(fmt.Sprintf("the work of card #%d is off main already, so something else keeps main red. Name another card, or fix main on your branch", card.IssueNumber))
	}
	conflict, err := GroupRevertBranch(ctx, r.forgejo, repo, []string{card.MergeCommit}, "", false, "")
	switch {
	case err != nil:
		return "", fmt.Errorf("try the revert of card #%d: %w", card.IssueNumber, err)
	case conflict != "":
		return "", ErrCardRevert(fmt.Sprintf("the revert of card #%d stops at a conflict in commit %s, so your session goes on. Run `git revert -m 1 %s` on your branch, resolve each conflict so that the later changes stay, and finish the card. "+
			"Keep the line `This reverts commit` in the commit's message: by it the factory files the work of card #%d again", card.IssueNumber, conflict, conflict, card.IssueNumber))
	}
	return card.MergeCommit, nil
}

// LandCardRevert puts the revert of merge on main's head and on card t's branch,
// in place of what the branch held, and answers the branch's new head.
func (r *roll) LandCardRevert(ctx context.Context, t kernel.Task, merge string) (string, error) {
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return "", err
	}
	branch := sessionfacts.TaskBranch(t)
	conflict, err := GroupRevertBranch(ctx, r.forgejo, repo, []string{merge}, "", false, branch)
	if err != nil {
		return "", err
	}
	if conflict != "" {
		return "", errors.New("main moved, and the revert stops at a conflict now")
	}
	fork := r.forgejo.Fork(repo)
	head, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, branch)
	if err == nil {
		r.record(ctx, t.ID, "revert_pushed", map[string]any{"merge": merge, "commit": head})
	}
	return head, err
}

// endReverted ends the cards whose merges merged repair card fix reverted: the ones
// that its own commits name (git's "This reverts commit"), by the tool or by
// hand, but for a revert that a later commit of fix reverted again. It runs
// before fix ends merged, and each step is safe to repeat.
func (r *roll) endReverted(ctx context.Context, repo kernel.Repo, fix kernel.Task) error {
	if fix.Source != kernel.SourceMainFix {
		return nil
	}
	merge, merged, err := RemedyMerge(ctx, r.forgejo, fix)
	if err != nil || !merged || merge == "" {
		return err
	}
	_, main, err := r.forgejo.CommitCommitter(ctx, repo.Owner, repo.Name, merge)
	if err != nil {
		return err
	}
	commits, err := r.forgejo.CommitsBetween(ctx, repo.Owner, repo.Name, main, merge)
	if err != nil {
		return err
	}
	off := map[string]bool{}
	for _, c := range commits { // newest first
		if c.Reverts != "" && !off[c.SHA] {
			off[c.Reverts] = true
		}
	}
	for _, sha := range slices.Sorted(maps.Keys(off)) {
		card, ok, err := r.reverted.MergedCard(ctx, fix.Repository, 0, sha)
		if err != nil {
			return err
		}
		if !ok {
			continue // a commit of fix itself, or one that no card merged
		}
		if err := r.cardOffMain(ctx, repo, card, fix); err != nil {
			return fmt.Errorf("end reverted card #%d: %w", card.IssueNumber, err)
		}
	}
	return nil
}

// refiledSources are the sources whose reverted work is filed again, beside a
// plan's cards. An alert's fix waits for the alert's next firing, and the
// factory's own passes file their cards again.
var refiledSources = []string{kernel.SourceWebhook, kernel.SourceAPI, kernel.SourceRoutine, kernel.SourceSuccessor, kernel.SourceDelegate, kernel.SourceRework, policy.SourceToolRequest}

// cardOffMain ends card, whose merge fix reverted: its work is filed again, each
// card that built on it is held until that work is back, and card is marked
// reverted. A merged card ends closed, and one that ended done stays so.
func (r *roll) cardOffMain(ctx context.Context, repo kernel.Repo, card, fix kernel.Task) error {
	if card.Kind == "agent" && (kernel.IsPlanCard(card) || slices.Contains(refiledSources, card.Source)) {
		why, err := r.revertReason(ctx, card, fix)
		if err != nil {
			return err
		}
		again, err := r.revertedAgain(ctx, repo, card, fix, why)
		if err != nil {
			return err
		}
		if err := r.holdForAgain(ctx, card, again); err != nil {
			return err
		}
	}
	marked, err := r.store.MarkReverted(ctx, card.ID, time.Now())
	if err != nil {
		return err
	}
	if marked {
		CountReverted(ctx, r.cfg.Metrics, r.store, card.Repository)
	}
	if card.Status != "merged" {
		return nil
	}
	return r.finish(ctx, card.ID, "closed", fmt.Sprintf("reverted by #%d", fix.IssueNumber), true)
}

// revertReason is why fix's agent took card off main, in its own words from its
// revert_card, "" when it reverted by hand and said none.
func (r *roll) revertReason(ctx context.Context, card, fix kernel.Task) (string, error) {
	events, err := r.store.IntakeEvents(ctx, fix.ID)
	if err != nil {
		return "", err
	}
	for _, e := range slices.Backward(events) {
		for _, n := range []int64{card.IssueNumber, card.PRNumber} {
			if why, ok := strings.CutPrefix(e.Body, revertAsked(n)); ok && e.Kind == IntakeAgentRevert {
				return r.untrusted(card, textutil.OneLine(why)), nil
			}
		}
	}
	return "", nil
}

// revertAsked opens the record of a revert_card of card number, before its why.
func revertAsked(number int64) string { return fmt.Sprintf("Card #%d\n\nWhy: ", number) }

// holdForAgain holds each started card that built on card until again, which
// does card's work again, merged, and tells its agent. Its next session, its
// turn and its merge wait, so main never takes card's lines out of its branch
// before main has them again.
func (r *roll) holdForAgain(ctx context.Context, card, again kernel.Task) error {
	hold := kernel.CardHold{Reason: fmt.Sprintf("the work of #%d came off main, and #%d does it again", card.IssueNumber, again.IssueNumber),
		Release: again.ID, By: kernel.FactoryDecider, At: time.Now()}
	held, err := r.reverted.HoldStarted(ctx, hold)
	if err != nil {
		return err
	}
	for _, id := range held {
		t, _, err := r.store.Task(ctx, id)
		if err != nil {
			return err
		}
		if _, err := r.store.Record(ctx, kernel.Event{Repository: t.Repository, TaskID: id, IssueNumber: t.IssueNumber, Kind: kernel.EventCardHeld,
			Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"reason": hold.Reason, "release": again.IssueNumber}}); err != nil {
			log.Printf("task %s: record its hold: %s", id, MaskedErr(err))
		}
		live, later := BuiltOnReverted(card, again)
		err = r.MessageSession(ctx, id, kernel.FactoryDecider, live)
		if err != nil {
			err = r.KeepMessage(ctx, id, kernel.FactoryDecider, later)
		}
		if err != nil && !errors.Is(err, sessionfacts.ErrNoSessionYet) {
			log.Printf("task %s: tell it that the work of #%d came off main: %s", id, card.IssueNumber, r.Scrub.String(err.Error()))
		}
	}
	return nil
}

// BuiltOnReverted is what the agent of a card that built on card reads once the
// card came off main and again does its work again: live in a session at work,
// later at the start of the next one, which begins once the hold ended.
func BuiltOnReverted(card, again kernel.Task) (live, later string) {
	off := fmt.Sprintf("the repair of main took the merged work of card #%d off main, because it broke main", card.IssueNumber)
	return fmt.Sprintf("%s. Card #%d does that work again. Go on with your card. Do not merge main into your branch: main lacks those lines now, and the merge would take them out of your branch too. "+
			"Your card's next session and its merge wait until card #%d merged. Then the new version comes into your branch from main.", textutil.Capitalize(off), again.IssueNumber, again.IssueNumber),
		fmt.Sprintf("While your card waited, %s, and card #%d was filed to do that work again. If your change uses that work, check it against main as it is now.", off, again.IssueNumber)
}
