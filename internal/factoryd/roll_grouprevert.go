package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// The group revert's steps. On its plan's timeline group_revert records
// card's git work, its merges' shas newest first, and group_reverted or
// group_revert_ended the revert's end, landed or not, with the cards it
// was to take off main. On a plain revert card's own timeline
// group_revert_handover names the agent card that took it over, its
// checks red.
const (
	stepGroupRevert         = "group_revert"
	stepGroupRevertHandover = "group_revert_handover"
	stepGroupReverted       = "group_reverted"
	stepGroupRevertEnded    = "group_revert_ended"
)

// revertRefileAfter is how long a plan's pause may name a revert card with
// no row before RevertPausePass files the card again: RevertGroup files
// it within minutes of its pause, so a card still missing was lost.
const revertRefileAfter = 10 * time.Minute

// revertHookOwns is how long after a revert card's end RevertPausePass
// leaves its pause to the end's own hook (revertEnded in finish).
const revertHookOwns = time.Minute

// salvageBranch is the fork's branch that keeps main as it stood before
// plan's first group revert, the plan's work then on it. A later revert
// keeps it: the work it takes off stays in main's history. It also keeps a
// stage's branch that goes with no merge into main (salvageStage), and what it
// kept before then stands beside it as salvage/<plan>.<commit>.
func salvageBranch(plan string) string { return "salvage/" + plan }

// salvagePair is the clone's branch pair of plan's salvage branch on
// repo's fork, salvage/<plan>:salvage, when the fork holds it, else "".
func (r *roll) salvagePair(ctx context.Context, repo kernel.Repo, plan string) (string, error) {
	fork := r.forgejo.Fork(repo)
	switch _, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, salvageBranch(plan)); {
	case errors.Is(err, kernel.ErrNotFound):
		return "", nil
	case err != nil:
		return "", err
	}
	return salvageBranch(plan) + ":salvage", nil
}

// errNoMainMerge refuses to revert a commit that is not on main's own line.
var errNoMainMerge = errors.New("it is not on " + kernel.MainBranch + "'s first-parent history")

// GroupRevertBranch reverts shas on a full clone of main as the bot,
// newest first by their place in main's first-parent history; it sorts
// shas in place in that order. A merge commit reverts with -m 1. Before
// it, main's head goes to the fork's salvage branch unless salvage is ""
// or salvageExists. A revert that fails is aborted and answered as
// conflict, and the reverts are not pushed; else they go to the fork's
// branch, or nowhere for "", which only tries them. It makes no API call; a test
// substitutes it.
var GroupRevertBranch = func(ctx context.Context, f *forge.Forgejo, repo kernel.Repo, shas []string, salvage string, salvageExists bool, branch string) (conflict string, err error) {
	dir, err := os.MkdirTemp("", "revert-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	login := forge.BasicLogin(f.BotUser, f.BotPassword)
	src := filepath.Join(dir, "src")
	if _, err := forge.Git(ctx, dir, login, "clone", "-q", "--single-branch", "--branch", kernel.MainBranch, f.BaseURL+"/"+repo.String()+".git", src); err != nil {
		return "", err
	}
	fork := f.BaseURL + "/" + f.Fork(repo).String() + ".git"
	if salvage != "" && !salvageExists {
		if _, err := forge.Git(ctx, src, login, "push", "-q", fork, "HEAD:refs/heads/"+salvage); err != nil {
			return "", err
		}
	}
	if conflict, err = revertNewest(ctx, src, f.BotUser, shas); err != nil || conflict != "" || branch == "" {
		return conflict, err
	}
	// forced: a retry before the revert's card exists finds its branch, and a
	// repair card's holds its session's work
	_, err = forge.Git(ctx, src, login, "push", "-q", fork, "+HEAD:refs/heads/"+branch)
	return "", err
}

// revertNewest reverts shas on the checked out branch of clone src as user,
// newest first by their place in its first-parent history; it sorts shas in
// place in that order. It answers the one whose revert conflicts, and aborts
// that revert.
func revertNewest(ctx context.Context, src, user string, shas []string) (conflict string, err error) {
	history, err := forge.Git(ctx, src, "", "rev-list", "--first-parent", "HEAD")
	if err != nil {
		return "", err
	}
	place := map[string]int{}
	for i, sha := range strings.Fields(history) {
		place[sha] = i
	}
	for _, sha := range shas {
		if _, ok := place[sha]; !ok {
			return "", fmt.Errorf("commit %s: %w", sha, errNoMainMerge)
		}
	}
	slices.SortFunc(shas, func(a, b string) int { return cmp.Compare(place[a], place[b]) })
	for _, sha := range shas {
		parents, err := forge.Git(ctx, src, "", "show", "-s", "--format=%P", sha)
		if err != nil {
			return "", err
		}
		args := []string{"-c", "user.name=" + user, "-c", "user.email=" + user + "@factory", "revert", "--no-edit"}
		if len(strings.Fields(parents)) > 1 {
			args = append(args, "-m", "1")
		}
		if _, err := forge.Git(ctx, src, "", append(args, sha)...); err != nil {
			if _, err := forge.Git(ctx, src, "", "revert", "--abort"); err != nil {
				return "", err
			}
			return sha, nil
		}
	}
	return "", nil
}

// byMerge are cards by their merge commit. A stage's merge brought each card of
// the stage, and its integration card stands for them.
func byMerge(cards []kernel.Task) map[string]kernel.Task {
	out := map[string]kernel.Task{}
	for _, c := range cards {
		if !out[c.MergeCommit].Integration {
			out[c.MergeCommit] = c
		}
	}
	return out
}

// RevertGroup takes plan p's merged cards off main while its project's
// merge queue is paused for them; why says what asks for it. The plain
// git revert goes to a pull request whose factory pull request card merges
// on green checks; a revert that conflicts files an agent card that
// resolves it. The card holds the pause. A call that finds p's own pause,
// a retry's, goes on with its card, and once the card exists answers from
// it. Any other pause refuses (ErrNoReplan). An error lifts the pause,
// closes the pull request the call opened and ends an off-main replan
// that waits for the revert (revertUnstarted), unless the card exists.
// The answer is the note for the person. Calls for one project run one at
// a time: a replan's filing and the minute pass's heal may meet.
func (r *roll) RevertGroup(ctx context.Context, p kernel.Task, cards []kernel.Task, why string) (string, error) {
	return r.revertGroup(ctx, p, cards, why, func() error { return nil })
}

// revertGroup is RevertGroup where may, asked once the project's other
// reverts are through, lets it begin.
func (r *roll) revertGroup(ctx context.Context, p kernel.Task, cards []kernel.Task, why string, may func() error) (string, error) {
	repo, err := kernel.SplitRepo(p.Repository)
	if err != nil {
		return "", err
	}
	lock, _ := r.revertLocks.LoadOrStore(p.Repository, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()
	if err := may(); err != nil {
		return "", err
	}
	if err := r.forgejo.EnsureFork(ctx, repo); err != nil {
		r.revertUnpaused(ctx, p, err)
		return "", err
	}
	id, err := r.revertPause(ctx, p, cards)
	if err != nil {
		r.revertUnpaused(ctx, p, err)
		return "", err
	}
	card, filed, err := r.store.Task(ctx, id)
	issue, opened := card.IssueNumber, int64(0)
	if err == nil && !filed {
		issue, opened, err = r.fileGroupRevert(ctx, p, repo, cards, why, id)
	}
	if err != nil {
		if Unfiled(ctx, r.store, id) {
			CloseOpened(ctx, r.forgejo, repo, opened)
			// the replan ends before its pause lifts: a pass that finds no
			// pause finds no replan that waits either
			r.revertUnstarted(ctx, p, err)
			if cerr := r.store.ClearRevertPause(metrics.Detached(ctx), p.Repository, id); cerr != nil {
				log.Printf("plan %s: lift the merge queue's pause of %s: %v", p.ID, p.Repository, cerr)
			}
		}
		return "", err
	}
	verb := "come"
	if len(cards) == 1 {
		verb = "comes"
	}
	return fmt.Sprintf("Plan #%d's %s %s off main: the merge queue waits for the revert, card %s.", p.IssueNumber, textutil.Plural(len(cards), "merged card", "merged cards"), verb, cases.ShownName(kernel.Task{ID: id, IssueNumber: issue})), nil
}

// revertUnpaused is revertUnstarted for a revert that failed (cause) before
// it held a pause. A pause of p's own stands from an earlier call, whose
// card RevertPausePass files, so the replan goes on waiting; a pause that
// cannot be read leaves the replan to ReplanPass. A refusal is the
// caller's to record (takeOffMain).
func (r *roll) revertUnpaused(ctx context.Context, p kernel.Task, cause error) {
	if errors.As(cause, new(plans.ErrNoReplan)) {
		return
	}
	pause, paused, err := r.store.QueuePause(metrics.Detached(ctx), p.Repository)
	if err != nil {
		log.Printf("plan %s: the merge queue's pause of %s: %v", p.ID, p.Repository, err)
		return
	}
	if !paused || pause.Plan != p.ID {
		r.revertUnstarted(ctx, p, cause)
	}
}

// revertUnstarted ends plan p's pending replan that waits with off_main
// for a revert that could not start (cause), past ctx's end: a closer
// step names the error and the plan is told once; it stays done, so a
// person can replan again. A failure is logged: the next press or
// ReplanPass starts the revert again (awaitOffMain).
func (r *roll) revertUnstarted(ctx context.Context, p kernel.Task, cause error) {
	ctx = metrics.Detached(ctx)
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+p.ID+"/timeline.jsonl")
	if err != nil {
		log.Printf("plan %s: the timeline: %v", p.ID, err)
		return
	}
	step, pending, err := pendingIn(tl, p.ID)
	if err != nil {
		log.Printf("plan %s: %v", p.ID, err)
		return
	}
	if !revertWaits(tl, step, pending) {
		return
	}
	if err := r.timeline.Append(ctx, p.ID, stepOffMainFailed, map[string]any{"error": cause.Error()}); err != nil {
		log.Printf("plan %s: record %s: %v", p.ID, stepOffMainFailed, err)
		return
	}
	repo, err := kernel.SplitRepo(p.Repository)
	if err != nil {
		log.Printf("plan %s: %v", p.ID, err)
		return
	}
	r.commentOnce(ctx, p, repo, p.IssueNumber, fmt.Sprintf("The revert of plan #%d could not start: %v. Its cards stay on main. Replan the plan again.", p.IssueNumber, cause))
}

// Unfiled tells that card id has no row, read past ctx's end: a call that
// failed before it filed the card undoes what it began. A read that fails
// tells nothing, and nothing is undone.
func Unfiled(ctx context.Context, store interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
}, id string) bool {
	_, ok, err := store.Task(metrics.Detached(ctx), id)
	if err != nil {
		log.Printf("card %s: read its row: %v: nothing is undone", id, err)
	}
	return err == nil && !ok
}

// CloseOpened closes pull request pr of repo, which a call that failed
// before it filed the pull request's card opened, past ctx's end; 0 is
// none. A failure is logged.
func CloseOpened(ctx context.Context, f *forge.Forgejo, repo kernel.Repo, pr int64) {
	if pr == 0 {
		return
	}
	if err := f.ClosePullRequest(metrics.Detached(ctx), repo.Owner, repo.Name, pr); err != nil {
		log.Printf("close pull request #%d of %s: %v", pr, repo, err)
	}
}

// revertPause pauses p's project's merge queue for the revert of cards and
// answers the id of the revert's card: a new one, or the card of a pause
// that names p and the same cards already, while that card has not ended.
func (r *roll) revertPause(ctx context.Context, p kernel.Task, cards []kernel.Task) (string, error) {
	pause := cases.QueuePause{Project: p.Repository, Since: time.Now(), Plan: p.ID, RevertTask: kernel.NewTaskID()}
	for _, c := range cards {
		pause.Reverts = append(pause.Reverts, c.ID)
	}
	paused, err := r.store.PauseQueueForRevert(ctx, pause)
	if err != nil {
		return "", err
	}
	if paused {
		return pause.RevertTask, nil
	}
	standing, ok, err := r.store.QueuePause(ctx, p.Repository)
	set := func(ids []string) []string { return slices.Compact(slices.Sorted(slices.Values(ids))) }
	switch {
	case err != nil:
		return "", err
	case !ok:
		return "", fmt.Errorf("the merge queue's pause of %s ended while plan #%d's revert began", p.Repository, p.IssueNumber)
	case standing.Plan == p.ID && slices.Equal(set(standing.Reverts), set(pause.Reverts)):
		card, filed, err := r.store.Task(ctx, standing.RevertTask)
		if err != nil {
			return "", err
		}
		if !filed || !kernel.Final(card.Status) {
			return standing.RevertTask, nil
		}
	}
	return "", r.pauseRefusal(ctx, p, standing)
}

// pauseRefusal refuses the revert of plan p's cards under pause, which
// stands in its project: main red since its time, or a plan's revert.
func (r *roll) pauseRefusal(ctx context.Context, p kernel.Task, pause cases.QueuePause) error {
	cause := "main is red since " + pause.Since.UTC().Format(time.RFC3339)
	if pause.Plan != "" {
		other, _, err := r.Task(ctx, pause.Plan)
		if err != nil {
			return err
		}
		cause = fmt.Sprintf("plan #%d is being taken off main", other.IssueNumber)
	}
	return plans.ErrNoReplan(fmt.Sprintf("The merge queue of %s is paused: %s. Replan without taking work off main, or wait until the queue goes on.", p.Repository, cause))
}

// fileGroupRevert reverts cards' merges on the branch of card id and files
// the card on main's head: a factory pull request card for the plain
// revert, an agent card for one that conflicts. It records the
// group_revert step on plan p right after git, so a retry may record it
// again; a step that fails to write fails the call, as a red plain
// revert's hand-over reads the merges' order from it. It answers the
// card's issue, and the pull request it opened, 0 for none, also with an
// error.
func (r *roll) fileGroupRevert(ctx context.Context, p kernel.Task, repo kernel.Repo, cards []kernel.Task, why, id string) (issue, opened int64, err error) {
	project, ok, err := r.store.ProjectByRepository(ctx, p.Repository)
	if err != nil {
		return 0, 0, err
	}
	if !ok {
		return 0, 0, fmt.Errorf("no project has the repository %s", p.Repository)
	}
	fork, salvage, branch := r.forgejo.Fork(repo), salvageBranch(p.ID), "factory/"+id
	_, err = r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, salvage)
	salvageExists := err == nil
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return 0, 0, err
	}
	main, err := r.forgejo.DefaultBranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
	if err != nil {
		return 0, 0, err
	}
	bySHA := byMerge(cards)
	shas := slices.Collect(maps.Keys(bySHA))
	conflict, err := GroupRevertBranch(ctx, r.forgejo, repo, shas, salvage, salvageExists, branch)
	if err != nil {
		return 0, 0, fmt.Errorf("revert plan #%d's merges: %w", p.IssueNumber, err)
	}
	if err := r.timeline.Append(ctx, p.ID, stepGroupRevert, map[string]any{"card": id, "shas": shas, "salvage": salvage, "conflict": conflict}); err != nil {
		return 0, 0, fmt.Errorf("record %s: %w", stepGroupRevert, err)
	}
	merges := make([]kernel.Task, len(shas))
	for i, sha := range shas {
		merges[i] = bySHA[sha]
	}
	var ref forge.IssueRef
	if conflict == "" {
		named := make([]string, len(merges))
		for i, m := range merges {
			named[i] = fmt.Sprintf("#%d %s", m.IssueNumber, m.MergeCommit)
		}
		b := cases.SourceBriefs[kernel.SourceRevert](cases.BriefFacts{Name: planName(p)})
		b.Body = fmt.Sprintf("Takes plan #%d's merged cards off main, newest first: %s.\n\nWhy: %s\n\n"+
			"The merge queue of %s waits for this revert. A salvage branch of the bot's fork keeps main as it stood before the plan's first revert.",
			p.IssueNumber, strings.Join(named, ", "), why, p.Repository)
		var pr *forge.PullRequestRef
		if pr, err = r.forgejo.FindOpenPullRequestForBranch(ctx, repo.Owner, repo.Name, fork, branch); err != nil {
			return 0, 0, err
		}
		if pr == nil {
			var created forge.PullRequestRef
			if created, err = r.forgejo.CreatePullRequest(ctx, repo.Owner, repo.Name, fork.Owner+":"+branch, kernel.MainBranch, b.Title, b.Body); err != nil {
				return 0, 0, err
			}
			pr, opened = &created, created.Number
		}
		_, ref, err = FileFactoryPRTask(ctx, r.store, r.forgejo, r.cfg.Workflows, r.timeline, r.cfg.Policy().Document.Budget, project, b, nil, kernel.Task{
			ID: id, RiskClass: "standard", Objective: alerts.IssueObjective(b.Title, b.Body), SHA: main, Source: kernel.SourceRevert,
		}, pr.Number, "")
	} else {
		_, ref, err = r.fileRevertAgent(ctx, p, project, merges, RevertConflict(conflict), id, main)
	}
	if err != nil {
		return 0, opened, err
	}
	return ref.Number, opened, nil
}

// fileRevertAgent files agent card id, based on base, that takes plan p's
// merges off main, newest first; situation is what the card starts from.
func (r *roll) fileRevertAgent(ctx context.Context, p kernel.Task, project kernel.Project, merges []kernel.Task, situation, id, base string) (kernel.Task, forge.IssueRef, error) {
	b := GroupRevertBrief(p, merges, situation)
	return FileAgentTask(ctx, r.store, r.forgejo, r.cfg.Workflows, r.timeline, project, b, nil, kernel.Task{
		ID: id, RiskClass: "standard", BudgetEUR: policy.CardBudget(r.cfg.Policy().Document.Budget, project.Budget, policy.TrackDirect, 0),
		Objective: alerts.IssueObjective(b.Title, b.Body), SHA: base, Source: kernel.SourceGroupRevert,
	})
}

// RevertConflict is the situation a group revert's agent card starts from
// when the plain revert stopped at conflict.
func RevertConflict(conflict string) string {
	return fmt.Sprintf("The plain revert stopped at %s: resolve each conflict so the later changes on main stay and main builds green.", conflict)
}

// GroupRevertBrief is the brief of the agent card that takes plan p's
// merges off main, newest first; situation is what the card starts from.
func GroupRevertBrief(p kernel.Task, merges []kernel.Task, situation string) brief.Text {
	named := make([]string, len(merges))
	for i, m := range merges {
		named[i] = fmt.Sprintf("%s (#%d)", m.MergeCommit, m.IssueNumber)
	}
	b := cases.SourceBriefs[kernel.SourceGroupRevert](cases.BriefFacts{Name: planName(p)})
	b.Body = fmt.Sprintf("Take plan #%d's cards off main: revert these merge commits, newest first, with git revert -m 1 for a merge commit: %s. %s Change nothing else.",
		p.IssueNumber, strings.Join(named, ", "), situation)
	return b
}

// revertEnded ends the group revert whose card t, the plain revert's or
// its agent card's, ended final; merged says its change landed on main, as
// a merge commit on t does. It acts only while t's project's pause names a
// plan and t: a main-red pause, or a pause that moved on to another card,
// passes untouched. A revert that landed marks the plan's cards reverted
// and counts each card it newly marks, as the daily pass does. Any other
// end (a person closed the card, the agent card ended, a hard failure such
// as the wall clock or an error) tells the plan once that its cards stay
// on main. At the session cap the agent card asks a person first, as spec
// H wants; a hard failure lifts the pause with no person's decision, since
// nothing else could lift it. The end's step goes on the plan's timeline
// next, so a stopped card's cut finds the revert ended (revertCard). Then
// a replan that waits with off_main for the revert is carried out
// (completeReplan): the plan goes to its planner, then the cards its step
// stops stop, and with them the plan's cards that started while the
// revert ran, which the end's step names (pendingIn). The pause goes
// last, the queue's waiting heads woken.
// A step that fails leaves the pause for RevertPausePass, which runs it
// all again; a comment or a reopen Forgejo refuses is logged and passed
// instead, as no retry changes it and the queue must go on. Safe to
// repeat: MarkReverted sets only nulls, the plan comment goes once, a
// replan carried out again reopens a running plan as a no-op and stops
// only the cards that still run, and the clear of t's pause is
// idempotent. finish runs it twice for a merged card with a chain (merged,
// then EndCovered): the first call clears the pause, so the second finds
// no pause naming the card.
func (r *roll) revertEnded(ctx context.Context, t kernel.Task, final string, merged bool) {
	if t.Source != kernel.SourceRevert && t.Source != kernel.SourceGroupRevert {
		return
	}
	pause, paused, err := r.store.QueuePause(ctx, t.Repository)
	switch {
	case err != nil:
		log.Printf("task %s: the revert's end: the pause of %s: %v", t.ID, t.Repository, err)
	case paused && pause.Plan != "" && pause.RevertTask == t.ID:
		if err := r.endGroupRevert(ctx, t, pause, final, merged || t.MergeCommit != ""); err != nil {
			log.Printf("task %s: the end of plan %s's revert: %v: the minute pass tries again", t.ID, pause.Plan, err)
		}
	}
}

// endGroupRevert is revertEnded's work on pause, which names t.
func (r *roll) endGroupRevert(ctx context.Context, t kernel.Task, pause cases.QueuePause, final string, landed bool) error {
	p, repo, err := r.Task(ctx, pause.Plan)
	if err != nil {
		return err
	}
	step, detail := stepGroupReverted, map[string]any{"card": t.ID, "cards": pause.Reverts}
	if landed {
		now := time.Now()
		for _, id := range pause.Reverts {
			marked, err := r.store.MarkReverted(ctx, id, now)
			if err != nil {
				return err
			}
			if marked {
				CountReverted(ctx, r.cfg.Metrics, r.store, p.Repository)
			}
		}
	} else {
		step, detail = stepGroupRevertEnded, map[string]any{"card": t.ID, "state": final, "cards": pause.Reverts}
		msg := fmt.Sprintf("The revert of plan #%d did not land (card %s ended %s): its cards stay on main.", p.IssueNumber, cases.ShownName(t), final)
		if err := r.forgejo.CommentOnce(ctx, repo.Owner, repo.Name, p.IssueNumber, msg); ForgejoTerminal(err) {
			log.Printf("plan %s: Forgejo refused the comment that its revert did not land: %v", p.ID, err)
		} else if err != nil {
			return err
		}
	}
	replan, pending, err := r.pendingReplan(ctx, p)
	if err != nil {
		return err
	}
	carry := pending && replan.OffMain && p.Status != "closed" && p.Status != "closing"
	if carry {
		cards, err := PlanWaits(ctx, r.store, p.ID)
		if err != nil {
			return err
		}
		// no revision files while the replan waits for the revert, so a card
		// of a newer one started after an earlier run of this end; a card cut
		// into a successor stops as the successor. A card the replan did not
		// name stops as replanPlan stops it: the plan's criteria-gate
		// trigger is spared
		for _, k := range cards {
			if k.PlanRevision <= 0 || k.PlanRevision > replan.Revision || slices.Contains(replan.Stops, k.ID) {
				continue
			}
			if k.LandsStage() && Stoppable(k) {
				replan.Stops = append(replan.Stops, k.ID)
			} else if may, err := r.replanStoppable(ctx, k, p, ""); err != nil {
				return err
			} else if may {
				replan.Stops = append(replan.Stops, k.ID)
			}
		}
		if len(replan.Stops) > 0 {
			detail["stops"] = replan.Stops
		}
	}
	if err := r.timeline.Append(ctx, p.ID, step, detail); err != nil {
		return fmt.Errorf("record %s: %w", step, err)
	}
	if carry {
		_, err := r.completeReplan(ctx, p, replan)
		switch {
		case ForgejoTerminal(err):
			log.Printf("plan %s: Forgejo refused a step of its replan after the revert: %v", p.ID, err)
		case err != nil && !errors.As(err, new(plans.ErrNoReplan)):
			return err
		}
	}
	if err := r.store.ClearRevertPause(ctx, pause.Project, pause.RevertTask); err != nil {
		return err
	}
	SignalQueueHeads(ctx, r.store, r.cfg.Workflows)
	r.wakeHeld(ctx, pause.Project)
	return nil
}

// RevertPausePass heals, each minute, every pause that names a plan. One
// whose revert card ended (final, or merged) revertHookOwns ago or more
// runs revertEnded with the card's state: a lost hook (a store error, a
// factoryd that stopped between the card's final write and the hook, a
// retried finish that returns early on a final card) heals within two
// minutes, and the hook runs alone in the minute it owns. One whose card
// has no row revertRefileAfter after the pause began lost its filing:
// RevertGroup, called again with the pause's plan and cards, resumes the
// pause and files the card, unless the replan ended (revertGivenUp): then
// the pause lifts. It runs in the Runner, not in the Roller's
// mainState: the Roller polls only the factory's own repository, and a
// plan's pause can stand in any project. It does nothing under the pause
// of a part's move.
func (r *roll) RevertPausePass(ctx context.Context) {
	if why, err := r.Placer.paused(ctx, ""); err != nil || why != "" {
		if err != nil {
			log.Printf("revert pause pass: the factory's pause: %v", err)
		}
		return
	}
	pauses, err := r.store.PlanQueuePauses(ctx)
	if err != nil {
		log.Printf("revert pause pass: %v", err)
		return
	}
	for _, pause := range pauses {
		card, filed, err := r.store.Task(ctx, pause.RevertTask)
		switch {
		case err != nil:
			log.Printf("revert pause pass: the revert card %s of %s: %v", pause.RevertTask, pause.Project, err)
		case filed && (kernel.Final(card.Status) || card.Status == "merged"):
			if card.FinishedAt == nil || time.Since(*card.FinishedAt) >= revertHookOwns {
				r.revertEnded(ctx, card, card.Status, card.Status == "merged")
			}
		case !filed && time.Since(pause.Since) >= revertRefileAfter:
			if ended, err := r.revertGivenUp(ctx, pause); err != nil {
				log.Printf("revert pause pass: plan %s: %v", pause.Plan, err)
			} else if ended {
				if err := r.store.ClearRevertPause(ctx, pause.Project, pause.RevertTask); err != nil {
					log.Printf("revert pause pass: lift the pause of %s: %v", pause.Project, err)
				}
			} else if note, err := r.refileRevert(ctx, pause); err != nil {
				log.Printf("revert pause pass: file plan %s's revert card %s again: %v", pause.Plan, pause.RevertTask, err)
			} else {
				log.Printf("revert pause pass: %s", note)
			}
		}
	}
}

// revertGivenUp tells whether the replan that waited for pause's revert
// ended since the pause began, so only the pause is left to lift.
func (r *roll) revertGivenUp(ctx context.Context, pause cases.QueuePause) (bool, error) {
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+pause.Plan+"/timeline.jsonl")
	if err != nil {
		return false, fmt.Errorf("the timeline: %w", err)
	}
	at, _ := alerts.LastStep(tl, stepOffMainFailed)["time"].(string)
	ended, err := time.Parse(time.RFC3339, at)
	return err == nil && ended.After(pause.Since), nil
}

// refileRevert calls RevertGroup again for pause, whose card never filed.
func (r *roll) refileRevert(ctx context.Context, pause cases.QueuePause) (string, error) {
	p, _, err := r.Task(ctx, pause.Plan)
	if err != nil {
		return "", err
	}
	cards := make([]kernel.Task, len(pause.Reverts))
	for i, id := range pause.Reverts {
		if cards[i], _, err = r.Task(ctx, id); err != nil {
			return "", err
		}
	}
	return r.RevertGroup(ctx, p, cards, "factoryd files the revert's card again: its first filing did not finish")
}

// handOverRevert hands plain revert card t, whose checks are red, to an
// agent card when its project's pause names a plan and t: the agent card
// continues t's branch on t's base, the pause names it, and t ends closed
// with no person asked. The agent card's id goes on t's timeline before
// the card files, so a retry files that card and no other, and the pause
// names t until the card exists. A retry that finds the card filed only
// links the pause if it still names t, and finishes t whatever the pause
// says: the agent card may have ended and its end cleared the pause. With
// no card filed, any other pause, or none, leaves t to a person: false.
func (r *roll) handOverRevert(ctx context.Context, t kernel.Task) (bool, error) {
	own, err := r.timeline.Objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
	if err != nil {
		return false, fmt.Errorf("the timeline of %s: %w", t.ID, err)
	}
	id, _ := alerts.LastStep(own, stepGroupRevertHandover)["card"].(string)
	pause, paused, err := r.store.QueuePause(ctx, t.Repository)
	if err != nil {
		return false, err
	}
	held := paused && pause.Plan != "" && pause.RevertTask == t.ID
	card, filed := kernel.Task{}, false
	if id != "" {
		if card, filed, err = r.store.Task(ctx, id); err != nil {
			return false, err
		}
	}
	switch {
	case filed:
	case !held:
		return false, nil
	default:
		if id == "" {
			id = kernel.NewTaskID()
			if err := r.timeline.Append(ctx, t.ID, stepGroupRevertHandover, map[string]any{"card": id}); err != nil {
				return false, fmt.Errorf("record %s: %w", stepGroupRevertHandover, err)
			}
		}
		if card, err = r.fileHandover(ctx, t, pause, id); err != nil {
			return false, err
		}
	}
	if held {
		if err := r.store.SetQueuePauseRevert(ctx, t.Repository, id); err != nil {
			return false, err
		}
	}
	return true, r.Finish(ctx, t.ID, "closed", fmt.Sprintf("the plain revert's checks failed: card %s takes it over", cases.ShownName(card)))
}

// fileHandover files agent card id that takes over plain revert card t,
// whose pause names its plan and the cards it reverted: the merges come
// newest first from the plan's group_revert step of t, and the card's
// branch first continues t's, as the card's issue can start it. Merges it
// cannot name, or t's branch gone, are terminal: no retry changes them,
// and t's failure lifts the pause.
func (r *roll) fileHandover(ctx context.Context, t kernel.Task, pause cases.QueuePause, id string) (kernel.Task, error) {
	p, _, err := r.Task(ctx, pause.Plan)
	if err != nil {
		return kernel.Task{}, err
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+p.ID+"/timeline.jsonl")
	if err != nil {
		return kernel.Task{}, fmt.Errorf("the timeline of %s: %w", p.ID, err)
	}
	var shas []string
	for line := range bytes.SplitSeq(tl, []byte("\n")) {
		var s struct {
			Step, Card string
			Shas       []string
		}
		if json.Unmarshal(line, &s) == nil && s.Step == stepGroupRevert && s.Card == t.ID {
			shas = s.Shas
		}
	}
	project, ok, err := r.store.ProjectByRepository(ctx, t.Repository)
	if err != nil {
		return kernel.Task{}, err
	}
	if !ok {
		return kernel.Task{}, fmt.Errorf("no project has the repository %s", t.Repository)
	}
	reverts := pause.Reverts
	cards := make([]kernel.Task, len(reverts))
	for i, c := range reverts {
		if cards[i], _, err = r.Task(ctx, c); err != nil {
			return kernel.Task{}, err
		}
	}
	bySHA := byMerge(cards)
	merges := make([]kernel.Task, len(shas))
	for i, sha := range shas {
		m, ok := bySHA[sha]
		if !ok {
			return kernel.Task{}, activityio.TerminalError("plan #%d's revert %s reverted %s, a merge of none of its cards %q", p.IssueNumber, t.ID, sha, reverts)
		}
		merges[i] = m
	}
	if len(merges) != len(bySHA) {
		return kernel.Task{}, activityio.TerminalError("plan #%d's timeline records %d of the %d merges of revert %s", p.IssueNumber, len(merges), len(bySHA), t.ID)
	}
	if _, err := r.ContinueBranch(ctx, t, kernel.Task{ID: id}); errors.Is(err, ErrNoBranch) {
		return kernel.Task{}, activityio.TerminalError("continue the branch of %s: %v", t.ID, err)
	} else if err != nil {
		return kernel.Task{}, fmt.Errorf("continue the branch of %s: %w", t.ID, err)
	}
	card, _, err := r.fileRevertAgent(ctx, p, project, merges, "The plain revert is on this card's branch; its checks failed: make main build green.", id, t.SHA)
	return card, err
}
