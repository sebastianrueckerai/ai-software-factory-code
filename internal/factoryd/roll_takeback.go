package factoryd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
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
	// HoldStarted puts hold h on each card that depends on card on, has started
	// and has no hold, and answers their ids and those that another hold holds,
	// which h follows when it ends (EndCardHold). A card that has not started waits
	// for its dependency.
	HoldStarted(ctx context.Context, on string, h kernel.CardHold) ([]string, error)
	// StageOf are the other cards that merge commit of card brought to main: the
	// cards of the stage whose integration card it is, none for any other card.
	StageOf(ctx context.Context, card kernel.Task) ([]kernel.Task, error)
	// StageWaitsOn lets the card that lands a stage wait on card on when a card
	// that merged into the stage's branch depends on it.
	StageWaitsOn(ctx context.Context, on string) error
	// MoveWaits points the cards that wait on a card of from, and are none of
	// from or to itself, at to.
	MoveWaits(ctx context.Context, from []string, to string) error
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
	case card.OffMain() && !card.Integration:
		return "", ErrCardRevert(fmt.Sprintf("card #%d merged into the branch of its plan's stage alone, so its work is not on main and cannot have broken it. Name a card that merged into main", card.IssueNumber))
	case card.RevertedAt != nil:
		return "", ErrCardRevert(fmt.Sprintf("the work of card #%d is off main already, so something else keeps main red. Name another card, or fix main on your branch", card.IssueNumber))
	}
	unread := func(err error) (string, error) {
		return "", fmt.Errorf("the factory could not try the revert of card #%d now: %w. Your session goes on: call `revert_card` again in a minute, or fix main on your branch", card.IssueNumber, err)
	}
	if events, err := r.store.IntakeEvents(ctx, taskID); err != nil {
		return unread(err)
	} else if slices.ContainsFunc(events, func(e kernel.IntakeEvent) bool { return e.Kind == IntakeRevertByHand }) {
		return "", ErrCardRevert(fmt.Sprintf("a revert on this card stopped at a conflict before, so its reverts go on your branch by hand: the tool would put a new branch in the place of that work. Your session goes on. "+
			"Run `git revert -m 1 %s` on your branch, unless your branch holds that revert already, and finish the card. Keep the line `This reverts commit` in the commit's message: by it the factory files the work of card #%d again",
			card.MergeCommit, card.IssueNumber))
	}
	switch on, err := r.revertOnBranch(ctx, t, repo); {
	case err != nil:
		return unread(err)
	case on == card.IssueNumber:
		return "", ErrCardRevert(fmt.Sprintf("this card's branch takes the work of card #%d off main already. Your session goes on. Finish the card: if a check is red still, fix it on your branch or take off another card", on))
	case on != 0:
		return "", ErrCardRevert(fmt.Sprintf("this card's branch takes the work of card #%d off main already, and the tool would put a new branch in its place. Your session goes on. "+
			"Run `git revert -m 1 %s` on your branch and finish the card. Keep the line `This reverts commit` in the commit's message: by it the factory files the work of card #%d again",
			on, card.MergeCommit, card.IssueNumber))
	}
	conflict, err := GroupRevertBranch(ctx, r.forgejo, repo, []string{card.MergeCommit}, "", false, "")
	switch {
	case errors.Is(err, errNoMainMerge):
		return "", ErrCardRevert(fmt.Sprintf("the merge %s of card #%d is not on main's own line (`git log --first-parent`), so the factory cannot take it off alone. "+
			"Name the card whose merge brought it to main, or revert its commits with `git revert` on your branch", card.MergeCommit, card.IssueNumber))
	case err != nil:
		return unread(err)
	case conflict != "":
		if _, err := r.store.InsertIntakeEvent(ctx, kernel.IntakeEvent{TaskID: taskID, Kind: IntakeRevertByHand, Author: kernel.FactoryDecider, Body: fmt.Sprintf("Card #%d", card.IssueNumber)}); err != nil {
			return unread(err)
		}
		return "", ErrCardRevert(fmt.Sprintf("the revert of card #%d stops at a conflict in commit %s, so your session goes on. Run `git revert -m 1 %s` on your branch, resolve each conflict so that the later changes stay, and finish the card. "+
			"Keep the line `This reverts commit` in the commit's message: by it the factory files the work of card #%d again", card.IssueNumber, conflict, conflict, card.IssueNumber))
	}
	return card.MergeCommit, nil
}

// revertOnBranch is the issue of the merged card that a commit of card t's pushed
// branch reverts, 0 for none.
func (r *roll) revertOnBranch(ctx context.Context, t kernel.Task, repo kernel.Repo) (int64, error) {
	fork := r.forgejo.Fork(repo)
	head, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, sessionfacts.TaskBranch(t))
	if errors.Is(err, kernel.ErrNotFound) || t.SHA == "" {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	off, err := revertsBetween(ctx, r.forgejo, fork, t.SHA, head)
	if err != nil {
		return 0, err
	}
	for _, sha := range off {
		if card, ok, err := r.reverted.MergedCard(ctx, t.Repository, 0, sha); err != nil {
			return 0, err
		} else if ok && card.RevertedAt == nil {
			return card.IssueNumber, nil
		}
	}
	return 0, nil
}

// revertsBetween are the commits that repo's commits after base up to head leave
// reverted (forge.NetReverts).
func revertsBetween(ctx context.Context, f *forge.Forgejo, repo kernel.Repo, base, head string) ([]string, error) {
	commits, err := f.CommitsBetween(ctx, repo.Owner, repo.Name, base, head)
	if err != nil {
		return nil, err
	}
	reverts := map[string][]string{}
	for _, c := range commits {
		reverts[c.SHA] = c.Reverts
	}
	return forge.NetReverts(reverts), nil
}

// RevertsOf are the commits that merge, a merge on repo's main, takes off main.
func RevertsOf(ctx context.Context, f *forge.Forgejo, repo kernel.Repo, merge string) ([]string, error) {
	_, main, err := f.CommitCommitter(ctx, repo.Owner, repo.Name, merge)
	if err != nil {
		return nil, err
	}
	return revertsBetween(ctx, f, repo, main, merge)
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
// hand, but for a revert that another commit of fix reverted again. It runs
// before fix ends merged, and each step is safe to repeat.
func (r *roll) endReverted(ctx context.Context, repo kernel.Repo, fix kernel.Task) error {
	if fix.Source != kernel.SourceMainFix {
		return nil
	}
	merge, merged, err := RemedyMerge(ctx, r.forgejo, fix)
	if err != nil || !merged || merge == "" {
		return err
	}
	off, err := RevertsOf(ctx, r.forgejo, repo, merge)
	if err != nil {
		return err
	}
	if len(off) == 0 {
		return nil
	}
	var pr forge.PullRequestRef
	if fix.PRNumber != 0 {
		if pr, err = r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, fix.PRNumber); err != nil {
			return err
		}
	}
	for _, sha := range off {
		card, ok, err := r.reverted.MergedCard(ctx, fix.Repository, 0, sha)
		if err != nil {
			return err
		}
		if !ok {
			continue // a commit that no card merged
		}
		if err := r.cardOffMain(ctx, repo, card, fix, pr.MergedAt); err != nil {
			return fmt.Errorf("end reverted card #%d: %w", card.IssueNumber, err)
		}
	}
	return nil
}

// refiledSources are the sources whose reverted work is filed again, beside a
// plan's cards. An alert's fix waits for the alert's next firing, and the
// factory's own passes file their cards again.
var refiledSources = []string{kernel.SourceWebhook, kernel.SourceAPI, kernel.SourceRoutine, kernel.SourceSuccessor, kernel.SourceDelegate, kernel.SourceRework, policy.SourceToolRequest}

// cardOffMain ends card, whose merge fix reverted: its work is filed again where
// the factory does so (refiledSources), each card that built on it is held until
// that work is back or a human ends the hold, and card is marked reverted. A
// merged card ends closed, and one that ended done stays so. merged is when fix
// did. A stage came to main in the one merge of its integration card: its other
// cards come off with card, and the one card that does card's work again does
// theirs too.
func (r *roll) cardOffMain(ctx context.Context, repo kernel.Repo, card, fix kernel.Task, merged time.Time) error {
	stage, err := r.reverted.StageOf(ctx, card)
	if err != nil {
		return err
	}
	var again kernel.Task
	if card.Kind == "agent" && (kernel.IsPlanCard(card) || slices.Contains(refiledSources, card.Source)) {
		why, err := r.revertReason(ctx, append(stage, card), fix)
		if err != nil {
			return err
		}
		if again, err = r.revertedAgain(ctx, repo, card, fix, why); err != nil {
			return err
		}
	}
	if len(stage) > 0 {
		ids := make([]string, len(stage))
		for i, c := range stage {
			ids[i] = c.ID
		}
		if err := r.reverted.MoveWaits(ctx, ids, again.ID); err != nil {
			return err
		}
	}
	// marked first: a hold that ends from here on finds the work off main
	for _, c := range append(stage, card) {
		marked, err := r.store.MarkReverted(ctx, c.ID, time.Now())
		if err != nil {
			return err
		}
		if marked {
			CountReverted(ctx, r.cfg.Metrics, r.store, c.Repository)
		}
	}
	if err := r.holdBuiltOn(ctx, card, again, merged); err != nil {
		return err
	}
	for _, c := range stage {
		if c.Status != "merged" {
			continue
		}
		// done, not closed: the card that does the work again depends on it
		if err := r.finish(ctx, c.ID, "done", fmt.Sprintf("reverted with its stage by #%d", fix.IssueNumber), true); err != nil {
			return err
		}
	}
	if card.Status != "merged" {
		return nil
	}
	return r.finish(ctx, card.ID, "closed", fmt.Sprintf("reverted by #%d", fix.IssueNumber), true)
}

// revertReason is why fix's agent took cards off main, in its own words from its
// revert_card of one of them, "" when it reverted by hand and said none.
func (r *roll) revertReason(ctx context.Context, cards []kernel.Task, fix kernel.Task) (string, error) {
	events, err := r.store.IntakeEvents(ctx, fix.ID)
	if err != nil {
		return "", err
	}
	for _, e := range slices.Backward(events) {
		for _, c := range cards {
			for _, n := range []int64{c.IssueNumber, c.PRNumber} {
				if why, ok := strings.CutPrefix(e.Body, revertAsked(n)); ok && e.Kind == IntakeAgentRevert {
					return r.untrusted(c, textutil.OneLine(why)), nil
				}
			}
		}
	}
	return "", nil
}

// revertAsked opens the record of a revert_card of card number, before its why.
func revertAsked(number int64) string { return fmt.Sprintf("Card #%d\n\nWhy: ", number) }

// The reasons of the factory's hold on a card whose work builds on work that came
// off main, %s the issue of the card that does that work again or, for none, of
// the reverted card.
const (
	holdForAgain = "the work it builds on came off main, and #%s does it again. " +
		"A release by hand merges main into its branch without that work, and git then takes the work out of the branch too"
	holdForNone = "the work of #%s that it builds on came off main, and no card does it again. " +
		"A release merges main into its branch without that work, and git then takes the work out of the branch too. Release it when that fits, or close the card"
)

// holdBuiltOn holds each started card that built on card until again, which does
// card's work again, merged, or with no such card (again without an id) until a
// human ends the hold, and tells its agent. Its next session, its turn and its
// merge wait, so main never takes card's lines out of its branch before main has
// them again. A session whose clone may hold main without card's lines, merged at
// merged, stops (HoldSession). The work slots that the held cards leave go to the
// queue.
func (r *roll) holdBuiltOn(ctx context.Context, card, again kernel.Task, merged time.Time) error {
	hold, on := kernel.CardHold{Reason: fmt.Sprintf(holdForNone, strconv.FormatInt(card.IssueNumber, 10)), By: kernel.FactoryDecider, At: time.Now()}, card.ID
	if again.ID != "" {
		hold.Reason, hold.Release, on = fmt.Sprintf(holdForAgain, strconv.FormatInt(again.IssueNumber, 10)), again.ID, again.ID
	}
	// a stage's branch may hold work that built on card's: git would take card's
	// lines out of it with the next merge of main
	if err := r.reverted.StageWaitsOn(ctx, on); err != nil {
		return err
	}
	held, err := r.reverted.HoldStarted(ctx, on, hold)
	if err != nil {
		return err
	}
	for _, id := range held {
		t, _, err := r.store.Task(ctx, id)
		if err != nil {
			return err
		}
		if t.Held() && t.Hold.Reason == hold.Reason {
			detail := map[string]any{"reason": hold.Reason}
			if again.ID != "" {
				detail["release"] = again.IssueNumber
			}
			if _, err := r.store.Record(ctx, kernel.Event{Repository: t.Repository, TaskID: id, IssueNumber: t.IssueNumber, Kind: kernel.EventCardHeld,
				Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: detail}); err != nil {
				log.Printf("task %s: record its hold: %s", id, MaskedErr(err))
			}
		}
		live, later := BuiltOnReverted(card, again)
		if err := r.HoldSession(ctx, id, hold, merged, live, later); err != nil && !errors.Is(err, sessionfacts.ErrNoSessionYet) {
			log.Printf("task %s: tell it that the work of #%d came off main: %s", id, card.IssueNumber, r.Scrub.String(err.Error()))
		}
	}
	if len(held) > 0 {
		PullQueued(ctx, r.store, r.cfg.Workflows)
	}
	return nil
}

// BuiltOnReverted is what the agent of a card that built on card reads once the
// card came off main and again, or no card (again without an id), does its work
// again: live in a session at work, later at the start of the next one, which
// begins once the hold ended.
func BuiltOnReverted(card, again kernel.Task) (live, later string) {
	off := fmt.Sprintf("the repair of main took the merged work of card #%d off main, because it broke main", card.IssueNumber)
	const clone = "Go on with your card. The main in your clone is from before that and still holds the work, so `git merge origin/main` is safe here. "
	if again.ID == "" {
		return textutil.Capitalize(off) + ". No card does that work again. " + clone +
				"Your card's next session and its merge wait until a human decides.",
			fmt.Sprintf("While your card waited, %s. No card does that work again. If your change uses that work, check it against main as it is now.", off)
	}
	return fmt.Sprintf("%s. Card #%d does that work again. "+clone+
			"Your card's next session and its merge wait until card #%d merged. Then the new version comes into your branch from main.", textutil.Capitalize(off), again.IssueNumber, again.IssueNumber),
		fmt.Sprintf("While your card waited, %s, and card #%d was filed to do that work again. If your change uses that work, check it against main as it is now.", off, again.IssueNumber)
}
