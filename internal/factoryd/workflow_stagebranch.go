package factoryd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// stageBranchName names the branch of the stage that revision of plan files.
func stageBranchName(plan string, revision int) string {
	return fmt.Sprintf(kernel.StageBranchFormat, plan, revision)
}

// workBranch is the branch that holds the newest merged work of plan: its
// running stage's once that exists, else main.
func workBranch(ctx context.Context, store stageBranches, plan string) (string, error) {
	b, ok, err := store.StageBranch(ctx, plan)
	if err != nil || !ok || b.MainAt == nil {
		return kernel.MainBranch, err
	}
	return b.Branch, nil
}

// takesMain tells whether the start of card t takes something from main: a card
// on main does, a stage's card only when its start makes the stage's branch or
// brings the work of a card it depends on into it (stageHead).
func takesMain(ctx context.Context, store stageBranches, t kernel.Task) (bool, error) {
	if !t.OffMain() {
		return true, nil
	}
	b, ok, err := store.StageBranch(ctx, t.Parent)
	if err != nil || !ok {
		return false, err
	}
	if b.MainAt == nil {
		return true, nil
	}
	since, err := store.MergedSince(ctx, t.ID, *b.MainAt)
	return len(since) > 0, err
}

// mergesAlso is the branch that a session of card t may have to merge beside the
// one its work merges into: main for a stage's card, and the stage's branch for
// the card that lands it. "" for any other card.
func mergesAlso(t kernel.Task) string {
	switch {
	case t.LandsStage():
		return t.Base
	case t.OffMain():
		return kernel.MainBranch
	}
	return ""
}

// stageHead is the head of card t's base, its stage's branch, for a session of t
// whose own branch is at own, "" for none yet. The first start of the stage makes
// the branch at main's head, and a later one brings main into it (bringMain). note
// tells t's agent of a main that conflicts with the branch.
func (r *flow) stageHead(ctx context.Context, t kernel.Task, repo kernel.Repo, own string) (head, note string, err error) {
	b, ok, err := r.store.StageBranch(ctx, t.Parent)
	if err != nil {
		return "", "", err
	}
	if !ok || b.Branch != t.Base {
		return "", "", activityio.TerminalError("card %s works on the branch %s, and its plan runs no stage on that branch", t.ID, t.Base)
	}
	conflict, _, err := r.bringMain(ctx, t, repo, own)
	if err != nil {
		return "", "", err
	}
	if conflict != "" {
		note = fmt.Sprintf("The cards of this card's stage merge into the branch %[1]s. This card also depends on work that only main holds. "+
			"The factory could not merge main into %[1]s, since the two conflict in %[2]s. "+
			"First merge main into your own branch with `git merge origin/main` and resolve each conflict so that the changes of both sides stay. Then do your card.", b.Branch, conflict)
	}
	head, err = r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, b.Branch)
	return head, note, err
}

// bringMain makes the branch of card t's stage when it does not exist, and
// merges main into it when a card that t depends on brought its work to main and
// neither the branch nor t's own, whose head is own ("" for none), holds that
// work. conflict names the files in which main and the branch conflict, and waits
// says why nothing comes from main now, "" else.
func (r *flow) bringMain(ctx context.Context, t kernel.Task, repo kernel.Repo, own string) (conflict, waits string, err error) {
	r.stageMu.Lock()
	defer r.stageMu.Unlock()
	b, ok, err := r.store.StageBranch(ctx, t.Parent)
	if err != nil || !ok || b.Branch != t.Base {
		return "", "", err
	}
	at := time.Now()
	if b.MainAt == nil {
		if err := r.makeStageBranch(ctx, repo, b.Branch); err != nil {
			return "", "", fmt.Errorf("make the branch %s: %w", b.Branch, err)
		}
		return "", "", r.store.SetStageMain(ctx, b.Branch, at)
	}
	since, err := r.store.MergedSince(ctx, t.ID, *b.MainAt)
	if err != nil || len(since) == 0 {
		return "", "", err
	}
	head, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, b.Branch)
	if err != nil {
		return "", "", err
	}
	if has, err := r.holdsOfMain(ctx, repo, repo.Owner, head, since); err != nil || has {
		return "", "", err
	}
	if own != "" {
		if has, err := r.holdsOfMain(ctx, repo, r.forgejo.Fork(repo).Owner, own, since); err != nil || has {
			return "", "", err
		}
	}
	onMain := t
	onMain.Base, onMain.Integration = "", false
	if waits, err = mainWait(ctx, r.store, onMain); err != nil || waits != "" {
		return "", waits, err
	}
	if conflict, err = r.mergeMainInto(ctx, repo, b.Branch); err != nil {
		return "", "", fmt.Errorf("merge main into the branch %s: %w", b.Branch, err)
	}
	if conflict == "" {
		err = r.store.SetStageMain(ctx, b.Branch, at)
	}
	return conflict, "", err
}

// holdsOfMain tells whether head, a commit of owner's copy of repo, holds each of
// commits, which main holds.
func (r *flow) holdsOfMain(ctx context.Context, repo kernel.Repo, owner, head string, commits []string) (bool, error) {
	took, err := r.forgejo.MergeBase(ctx, repo.Owner, repo.Name, kernel.MainBranch, owner, head)
	if err != nil {
		return false, err
	}
	for _, sha := range commits {
		if has, err := r.forgejo.Reaches(ctx, repo.Owner, repo.Name, took, sha); err != nil || !has {
			return false, err
		}
	}
	return true, nil
}

// builtOnDropped tells whether own, the head of card t's branch, holds the merge
// of a card whose work came off t's stage, while stage, the head of the stage's
// branch, does not: the branch was made again without that work (unmakeStage).
func (r *flow) builtOnDropped(ctx context.Context, t kernel.Task, repo kernel.Repo, own, stage string) (bool, error) {
	cards, err := r.store.PlanCards(ctx, t.Parent)
	if err != nil {
		return false, err
	}
	fork := r.forgejo.Fork(repo)
	for _, c := range cards {
		if c.Base != t.Base || c.RevertedAt == nil || c.MergeCommit == "" {
			continue
		}
		if has, err := r.reachesKnown(ctx, repo, stage, c.MergeCommit); err != nil || has {
			if err != nil {
				return false, err
			}
			continue
		}
		if has, err := r.reachesKnown(ctx, fork, own, c.MergeCommit); err != nil || has {
			return has, err
		}
	}
	return false, nil
}

// reachesKnown is Reaches, false for a commit that repo does not know.
func (r *flow) reachesKnown(ctx context.Context, repo kernel.Repo, head, commit string) (bool, error) {
	has, err := r.forgejo.Reaches(ctx, repo.Owner, repo.Name, head, commit)
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	return has, err
}

// takeStage merges the branch of card t's stage into t's own branch, at commit,
// when that lacks the branch's head, and answers the head t's branch then has:
// commit when nothing was missing. conflict names the files in which the two
// conflict.
func (r *flow) takeStage(ctx context.Context, t kernel.Task, repo kernel.Repo, commit string) (head, conflict string, err error) {
	stage, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, t.Base)
	if err != nil {
		return "", "", err
	}
	fork := r.forgejo.Fork(repo)
	if took, err := r.forgejo.MergeBase(ctx, repo.Owner, repo.Name, t.Base, fork.Owner, commit); err != nil || took == stage {
		return commit, "", err
	}
	src, cleanup, err := r.cloneBranch(ctx, fork, sessionfacts.TaskBranch(t))
	if err != nil {
		return "", "", err
	}
	defer cleanup()
	if head, conflict, err = r.mergeBranch(ctx, src, repo, t.Base, r.forgejo.BotUser, "Merge "+t.Base); err != nil || conflict != "" {
		return "", conflict, err
	}
	_, err = forge.Git(ctx, src, forge.BasicLogin(r.forgejo.BotUser, r.forgejo.BotPassword), "push", "-q", "origin", "HEAD:refs/heads/"+sessionfacts.TaskBranch(t))
	return head, "", err
}

// mergeBranch merges repo's branch into the checked out branch of clone src as
// user and answers its new head, or the files in which the two conflict.
func (r *flow) mergeBranch(ctx context.Context, src string, repo kernel.Repo, branch, user, message string) (head, conflict string, err error) {
	if _, err := forge.Git(ctx, src, forge.BasicLogin(r.forgejo.BotUser, r.forgejo.BotPassword), "fetch", "-q", r.forgejo.BaseURL+"/"+repo.String()+".git", branch); err != nil {
		return "", "", err
	}
	if _, err := forge.Git(ctx, src, "", "-c", "user.name="+user, "-c", "user.email="+user+"@factory",
		"merge", "-q", "--no-edit", "-m", message, "FETCH_HEAD"); err != nil {
		files, derr := forge.Git(ctx, src, "", "diff", "--name-only", "--diff-filter=U")
		if derr != nil || files == "" {
			return "", "", errors.Join(err, derr)
		}
		return "", strings.Join(strings.Fields(files), ", "), nil
	}
	head, err = forge.Git(ctx, src, "", "rev-parse", "HEAD")
	return head, "", err
}

// StageProtection lets factory-merge alone merge into a stage's branch and
// push to it, which mergeMainInto does.
func StageProtection() forge.BranchProtection {
	only := []string{gateresults.MergeUser}
	return forge.BranchProtection{EnablePush: true, EnablePushWhitelist: true, PushWhitelistUsernames: only,
		EnableMergeWhitelist: true, MergeWhitelistUsernames: only, ApplyToAdmins: true, BlockOnRejectedReviews: true}
}

// administers tells whether factoryd may protect a branch of repo: a project it
// registered, never a seed project.
func (r *flow) administers(ctx context.Context, repo kernel.Repo) (bool, error) {
	_, p, ok := r.cfg.Policy().ProjectOf(repo.String())
	if !ok || p.Objects != policy.ObjectsFactory || r.forgejo.ProjectsToken == "" {
		return false, nil
	}
	_, admin, err := r.forgejo.ProjectRepoAccess(ctx, repo)
	return admin, err
}

// makeStageBranch makes branch at main's head and protects it. Forgejo refuses
// to make a branch that a protection covers, so the protection comes second. A
// repeated call keeps the branch.
func (r *flow) makeStageBranch(ctx context.Context, repo kernel.Repo, branch string) error {
	if err := r.forgejo.CopyBranch(ctx, repo, kernel.MainBranch, branch); err != nil {
		return err
	}
	admin, err := r.administers(ctx, repo)
	if err != nil || !admin {
		return err
	}
	_, exists, err := r.forgejo.ProjectBranchProtection(ctx, repo, branch)
	if err != nil {
		return err
	}
	return r.forgejo.SaveProjectBranchProtection(ctx, repo, branch, StageProtection(), exists)
}

// mergeMainInto merges main's head into branch as factory-merge and pushes it,
// or answers the files in which the two conflict.
func (r *flow) mergeMainInto(ctx context.Context, repo kernel.Repo, branch string) (conflict string, err error) {
	src, cleanup, err := r.cloneBranch(ctx, repo, branch)
	if err != nil {
		return "", err
	}
	defer cleanup()
	head, conflict, err := r.mergeBranch(ctx, src, repo, kernel.MainBranch, gateresults.MergeUser, "Merge main into "+branch)
	if err != nil || conflict != "" {
		return conflict, err
	}
	return "", r.pushStage(ctx, repo, src, branch, head)
}

// pushStage pushes the head of clone src to stage branch branch as
// factory-merge. The commits that the factory made there are on record first
// (StageBranch.Made).
func (r *flow) pushStage(ctx context.Context, repo kernel.Repo, src, branch string, made ...string) error {
	p, _, err := r.store.ProjectByRepository(ctx, repo.String())
	if err != nil {
		return err
	}
	if err := r.store.AddStageCommits(ctx, branch, made...); err != nil {
		return err
	}
	_, err = forge.Git(ctx, src, forge.BasicLogin(gateresults.MergeUser, r.forgejo.Access(p).Merge), "push", "-q", "origin", "HEAD:refs/heads/"+branch)
	return err
}

// cloneBranch is a clone of repo's branch in a temporary directory that
// cleanup removes.
func (r *flow) cloneBranch(ctx context.Context, repo kernel.Repo, branch string) (src string, cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "stage-")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { os.RemoveAll(dir) } // #nosec G104 -- best-effort cleanup of a temporary directory
	src = filepath.Join(dir, "src")
	if _, err := forge.Git(ctx, dir, forge.BasicLogin(r.forgejo.BotUser, r.forgejo.BotPassword), "clone", "-q", "--single-branch", "--branch", branch,
		r.forgejo.BaseURL+"/"+repo.String()+".git", src); err != nil {
		cleanup()
		return "", nil, err
	}
	return src, cleanup, nil
}

// integrationStart puts integration card t's own branch at head, its stage
// branch's, and answers the commit of main that head was built on: the card's
// pull request into main is the stage's merge, so its branch holds the stage's
// work before its first session, and a session that changes nothing still hands
// that work in.
func (r *flow) integrationStart(ctx context.Context, t kernel.Task, repo kernel.Repo, head string) (string, error) {
	src, cleanup, err := r.cloneBranch(ctx, repo, t.Base)
	if err != nil {
		return "", err
	}
	defer cleanup()
	fork := r.forgejo.Fork(repo)
	if _, err := forge.Git(ctx, src, forge.BasicLogin(r.forgejo.BotUser, r.forgejo.BotPassword), "push", "-q", r.forgejo.BaseURL+"/"+fork.String()+".git",
		head+":refs/heads/"+sessionfacts.TaskBranch(t)); err != nil {
		return "", err
	}
	return r.forgejo.MergeBase(ctx, repo.Owner, repo.Name, kernel.MainBranch, fork.Owner, head)
}

// landStage lands the cards whose work integration card t's merge brought to
// main: they wait for main's run as t does, or end done with t in a project whose
// chain runs none. The stage ends with them when none is left on its branch.
func (r *flow) landStage(ctx context.Context, t kernel.Task) error {
	cards, err := PlanWaits(ctx, r.store, t.Parent)
	if err != nil {
		return err
	}
	if t.OffMain() {
		landed, err := r.landedPart(ctx, t, cards)
		if err != nil {
			return err
		}
		if err := r.store.LandStage(ctx, t.Base, t.MergeCommit, landed); err != nil {
			return err
		}
		if cards, err = PlanWaits(ctx, r.store, t.Parent); err != nil {
			return err
		}
	}
	for _, c := range cards {
		if c.ID == t.ID || c.Status != "merged" || c.OffMain() {
			continue
		}
		if !EndsMerged(c, r.cfg.Policy().Tree) {
			if err := r.finish(ctx, c.ID, "done", fmt.Sprintf("its stage merged into main with pull request #%d", t.PRNumber), true); err != nil {
				return err
			}
			continue
		}
		signalDependents(ctx, r.store, r.cfg.Workflows, c.ID)
	}
	return nil
}

// landedPart is nil when integration card t's merge brought every card of cards
// that its stage's branch holds, and else t and those it brought. The factory's own
// merge brings each (Merge). A human's merge in Forgejo may bring less: the head of
// t's pull request says what, however it was merged, and planCloseCheck asks about
// the rest.
func (r *flow) landedPart(ctx context.Context, t kernel.Task, cards []kernel.Task) ([]string, error) {
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return nil, err
	}
	stage, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, t.Base)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	pr, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber)
	if err != nil {
		return nil, err
	}
	if whole, err := r.forgejo.Reaches(ctx, repo.Owner, repo.Name, pr.HeadSHA, stage); err != nil || whole {
		return nil, err
	}
	landed, left := []string{t.ID}, false
	for _, c := range onStage(cards) {
		if c.ID == t.ID || c.Base != t.Base {
			continue
		}
		has, err := r.forgejo.Reaches(ctx, repo.Owner, repo.Name, pr.HeadSHA, c.MergeCommit)
		if err != nil {
			return nil, err
		}
		if has {
			landed = append(landed, c.ID)
		}
		left = left || !has
	}
	if !left {
		return nil, nil
	}
	return landed, nil
}

// onStage are the cards of cards whose merged work the branch of their
// stage holds.
func onStage(cards []kernel.Task) []kernel.Task {
	var out []kernel.Task
	for _, k := range cards {
		if k.MergeCommit != "" && k.OffMain() && k.RevertedAt == nil {
			out = append(out, k)
		}
	}
	return out
}

// takeOffStage reverts the merges of cards, which merged into the branch of
// plan p's running stage, on that branch, and ends the cards. It answers the
// card whose revert conflicts, and changes nothing then. The branch as it stood goes to the plan's salvage
// branch. A revert that an earlier call pushed is not made again.
func (r *flow) takeOffStage(ctx context.Context, p kernel.Task, cards []kernel.Task) (conflict kernel.Task, err error) {
	if len(cards) == 0 {
		return kernel.Task{}, nil
	}
	repo, err := kernel.SplitRepo(p.Repository)
	if err != nil {
		return kernel.Task{}, err
	}
	r.stageMu.Lock()
	defer r.stageMu.Unlock()
	branch := cards[0].Base
	src, cleanup, err := r.cloneBranch(ctx, repo, branch)
	if err != nil {
		return kernel.Task{}, err
	}
	defer cleanup()
	bySHA, shas := byMerge(cards), []string(nil)
	for sha := range bySHA {
		made, err := forge.Git(ctx, src, "", "log", "--format=%H", "--fixed-strings", "--grep=This reverts commit "+sha)
		if err != nil {
			return kernel.Task{}, err
		}
		if made == "" {
			shas = append(shas, sha)
		}
	}
	stood, err := forge.Git(ctx, src, "", "rev-parse", "HEAD")
	if err != nil {
		return kernel.Task{}, err
	}
	sha, err := revertNewest(ctx, src, gateresults.MergeUser, shas)
	if err != nil || sha != "" {
		return bySHA[sha], err
	}
	if len(shas) > 0 {
		if err := r.salvageStage(ctx, repo, p.ID, src, stood); err != nil {
			return kernel.Task{}, err
		}
		made, err := forge.Git(ctx, src, "", "rev-list", stood+"..HEAD")
		if err != nil {
			return kernel.Task{}, err
		}
		if err := r.pushStage(ctx, repo, src, branch, strings.Fields(made)...); err != nil {
			return kernel.Task{}, err
		}
	}
	return kernel.Task{}, r.endOffStage(ctx, cards)
}

// salvageStage puts commit of clone src, the head of a branch of plan's stage,
// on the plan's salvage branch. A head there that holds work commit lacks, an
// earlier save, moves to a branch of its own beside it (SalvageBranch).
func (r *flow) salvageStage(ctx context.Context, repo kernel.Repo, plan, src, commit string) error {
	if err := r.forgejo.EnsureFork(ctx, repo); err != nil {
		return err
	}
	fork, salvage := r.forgejo.Fork(repo), kernel.SalvageBranch(plan)
	login, url := forge.BasicLogin(r.forgejo.BotUser, r.forgejo.BotPassword), r.forgejo.BaseURL+"/"+fork.String()+".git"
	refs := []string{"+" + commit + ":refs/heads/" + salvage}
	kept, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, salvage)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return err
	}
	if err == nil {
		if _, err := forge.Git(ctx, src, login, "fetch", "-q", url, salvage); err != nil {
			return err
		}
		lacks, err := forge.Git(ctx, src, "", "rev-list", "-n", "1", commit+".."+kept)
		if err != nil {
			return err
		}
		if lacks != "" {
			refs = append(refs, kept+":refs/heads/"+salvage+"."+kept[:8])
		}
	}
	_, err = forge.Git(ctx, src, login, append([]string{"push", "-q", "--atomic", url}, refs...)...)
	return err
}

// markOffStage marks cards reverted: their stage's branch holds their work no more.
func (r *flow) markOffStage(ctx context.Context, cards []kernel.Task) error {
	now := time.Now()
	for _, c := range cards {
		marked, err := r.store.MarkReverted(ctx, c.ID, now)
		if err != nil {
			return err
		}
		if marked {
			CountReverted(ctx, r.cfg.Metrics, r.store, c.Repository)
		}
	}
	return nil
}

// endOffStage marks cards reverted and ends those whose merge into their stage's
// branch they still wait on: no card waits for their work there, and no landing
// counts it.
func (r *flow) endOffStage(ctx context.Context, cards []kernel.Task) error {
	if err := r.markOffStage(ctx, cards); err != nil {
		return err
	}
	for _, c := range cards {
		if c.Status != "merged" {
			continue
		}
		if err := r.finish(ctx, c.ID, "closed", "its work came off the branch of its stage", true); err != nil {
			return err
		}
	}
	return nil
}

// unmakeStage deletes the branch of plan p's running stage with the work of
// cards, p's, that merged into it: main never held that work. The stage's next
// start makes the branch again from main. The branch as it stood goes to the
// plan's salvage branch.
func (r *flow) unmakeStage(ctx context.Context, p kernel.Task, cards []kernel.Task) error {
	r.stageMu.Lock()
	defer r.stageMu.Unlock()
	b, ok, err := r.store.StageBranch(ctx, p.ID)
	if err != nil || !ok || b.MainAt == nil {
		return err
	}
	repo, err := kernel.SplitRepo(b.Repository)
	if err != nil {
		return err
	}
	if err := r.keepStage(ctx, repo, b); err != nil {
		return err
	}
	if err := r.deleteStageBranch(ctx, b); err != nil {
		return err
	}
	merged := slices.DeleteFunc(slices.Clone(cards), func(c kernel.Task) bool { return c.Base != b.Branch || c.Status != "merged" })
	if err := r.endOffStage(ctx, merged); err != nil {
		return err
	}
	return r.store.UnmakeStageBranch(ctx, b.Branch)
}

// keepStage puts stage branch b as it stands on its plan's salvage branch. A
// branch that an earlier call deleted is kept already.
func (r *flow) keepStage(ctx context.Context, repo kernel.Repo, b StageBranch) error {
	if _, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, b.Branch); errors.Is(err, kernel.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	src, cleanup, err := r.cloneBranch(ctx, repo, b.Branch)
	if err != nil {
		return err
	}
	defer cleanup()
	return r.salvageStage(ctx, repo, b.Plan, src, "HEAD")
}

// StageBranchPass ends, each minute, the stage of each plan that closed before
// the stage merged into main, and deletes the branches whose stage ended.
func (r *flow) StageBranchPass(ctx context.Context) {
	live, err := r.store.LiveStageBranches(ctx)
	if err != nil {
		log.Printf("stage branches: %s", MaskedErr(err))
		return
	}
	for _, b := range live {
		if err := r.endClosedStage(ctx, b); err != nil {
			log.Printf("stage branch %s of %s: %s", b.Branch, b.Repository, MaskedErr(err))
		}
	}
	ended, err := r.store.EndedStageBranches(ctx)
	if err != nil {
		log.Printf("stage branches: %s", MaskedErr(err))
		return
	}
	for _, b := range ended {
		err := r.deleteStageBranch(ctx, b)
		if err == nil {
			err = r.store.DroppedStageBranch(ctx, b.Branch)
		}
		if err != nil {
			log.Printf("stage branch %s of %s: %s", b.Branch, b.Repository, MaskedErr(err))
		}
	}
}

// endClosedStage ends the stage of branch b once its plan is closed and no card
// of the stage runs (stopClosedPlans stops them): the cards that merged into b
// end closed, and main never takes their work, which the plan's salvage branch
// keeps.
func (r *flow) endClosedStage(ctx context.Context, b StageBranch) error {
	p, repo, err := r.Task(ctx, b.Plan)
	if err != nil {
		return err
	}
	if over, err := planOver(ctx, r.store, p); err != nil || !over {
		return err
	}
	cards, err := PlanWaits(ctx, r.store, b.Plan)
	if err != nil {
		return err
	}
	cards = slices.DeleteFunc(cards, func(c kernel.Task) bool { return c.Base != b.Branch })
	if slices.ContainsFunc(cards, func(c kernel.Task) bool { return !kernel.Final(c.Status) && c.Status != "merged" }) {
		return nil
	}
	if held := onStage(cards); len(held) > 0 {
		if err := r.keepStage(ctx, repo, b); err != nil {
			return err
		}
		if p.IssueNumber != 0 {
			var issues []int64
			for _, c := range held {
				issues = append(issues, c.IssueNumber)
			}
			slices.Sort(issues)
			if err := r.forgejo.CommentOnce(ctx, repo.Owner, repo.Name, p.IssueNumber, fmt.Sprintf(
				"This plan closed before its stage merged into main. Main does not take the work of these cards: %s. The branch %s of %s keeps it.",
				IssueRefs(issues), kernel.SalvageBranch(b.Plan), r.forgejo.Fork(repo))); err != nil {
				return err
			}
		}
	}
	for _, c := range cards {
		if c.Status != "merged" {
			continue
		}
		if err := r.finish(ctx, c.ID, "closed", fmt.Sprintf("plan #%d closed before the stage of this card merged into main", p.IssueNumber), true); err != nil {
			return err
		}
	}
	return r.store.EndStageBranch(ctx, b.Branch)
}

// deleteStageBranch deletes branch b, its protection first: Forgejo deletes no
// protected branch.
func (r *flow) deleteStageBranch(ctx context.Context, b StageBranch) error {
	repo, err := kernel.SplitRepo(b.Repository)
	if err != nil {
		return err
	}
	admin, err := r.administers(ctx, repo)
	if err != nil {
		return err
	}
	if admin {
		if err := r.forgejo.DeleteProjectBranchProtection(ctx, repo, b.Branch); err != nil {
			return err
		}
	}
	return r.forgejo.DeleteBranch(ctx, repo.Owner, repo.Name, b.Branch)
}
