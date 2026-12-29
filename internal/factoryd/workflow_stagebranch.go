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
	return fmt.Sprintf("stage-%s-r%d", plan, revision)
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
	return store.LacksMain(ctx, t.ID, *b.MainAt)
}

// stageHead is the head of card t's base, its stage's branch, at the start of
// t's work. The first start of the stage makes the branch at main's head. A
// later one merges main into it when a card that t depends on brought its work
// to main since. note tells t's agent of a main that conflicts with the branch.
func (r *flow) stageHead(ctx context.Context, t kernel.Task, repo kernel.Repo) (head, note string, err error) {
	r.stageMu.Lock()
	defer r.stageMu.Unlock()
	b, ok, err := r.store.StageBranch(ctx, t.Parent)
	if err != nil {
		return "", "", err
	}
	if !ok || b.Branch != t.Base {
		return "", "", activityio.TerminalError("card %s works on the branch %s, and its plan runs no stage on that branch", t.ID, t.Base)
	}
	at := time.Now()
	switch {
	case b.MainAt == nil:
		if err := r.makeStageBranch(ctx, repo, b.Branch); err != nil {
			return "", "", fmt.Errorf("make the branch %s: %w", b.Branch, err)
		}
	default:
		lacks, err := r.store.LacksMain(ctx, t.ID, *b.MainAt)
		if err != nil {
			return "", "", err
		}
		if !lacks {
			head, err = r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, b.Branch)
			return head, "", err
		}
		conflict, err := r.mergeMainInto(ctx, repo, b.Branch)
		if err != nil {
			return "", "", fmt.Errorf("merge main into the branch %s: %w", b.Branch, err)
		}
		if conflict != "" {
			note = fmt.Sprintf("The cards of this card's stage merge into the branch %[1]s. This card also depends on work that only main holds. "+
				"The factory could not merge main into %[1]s, since the two conflict in %[2]s. "+
				"First merge main into your own branch with `git merge origin/main` and resolve each conflict so that the changes of both sides stay. Then do your card.", b.Branch, conflict)
		}
	}
	if note == "" {
		if err := r.store.SetStageMain(ctx, b.Branch, at); err != nil {
			return "", "", err
		}
	}
	head, err = r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, b.Branch)
	return head, note, err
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
	p, _, err := r.store.ProjectByRepository(ctx, repo.String())
	if err != nil {
		return "", err
	}
	src, cleanup, err := r.cloneBranch(ctx, repo, branch)
	if err != nil {
		return "", err
	}
	defer cleanup()
	login := forge.BasicLogin(r.forgejo.BotUser, r.forgejo.BotPassword)
	if _, err := forge.Git(ctx, src, login, "fetch", "-q", "origin", kernel.MainBranch); err != nil {
		return "", err
	}
	if _, err := forge.Git(ctx, src, "", "-c", "user.name="+gateresults.MergeUser, "-c", "user.email="+gateresults.MergeUser+"@factory",
		"merge", "-q", "--no-edit", "-m", "Merge main into "+branch, "FETCH_HEAD"); err != nil {
		files, derr := forge.Git(ctx, src, "", "diff", "--name-only", "--diff-filter=U")
		if derr != nil || files == "" {
			return "", errors.Join(err, derr)
		}
		return strings.Join(strings.Fields(files), ", "), nil
	}
	_, err = forge.Git(ctx, src, forge.BasicLogin(gateresults.MergeUser, r.forgejo.Access(p).Merge), "push", "-q", "origin", "HEAD:refs/heads/"+branch)
	return "", err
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

// landStage ends the stage whose integration card t merged into main: main
// holds the work of each of its cards, which wait for main's run as t does,
// or end done with t in a project whose chain runs none.
func (r *flow) landStage(ctx context.Context, t kernel.Task) error {
	if t.OffMain() {
		if err := r.store.LandStage(ctx, t.Base, t.MergeCommit); err != nil {
			return err
		}
	}
	cards, err := PlanWaits(ctx, r.store, t.Parent)
	if err != nil {
		return err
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
// plan p's running stage, on that branch, and marks the cards reverted; try
// only tries the reverts. It answers the card whose revert conflicts, and
// changes nothing then. The branch as it stood goes to the plan's salvage
// branch. A revert that an earlier call pushed is not made again.
func (r *flow) takeOffStage(ctx context.Context, p kernel.Task, cards []kernel.Task, try bool) (conflict kernel.Task, err error) {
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
	if err != nil || sha != "" || try {
		return bySHA[sha], err
	}
	if len(shas) > 0 {
		if err := r.salvageStage(ctx, repo, p.ID, src, stood); err != nil {
			return kernel.Task{}, err
		}
		project, _, err := r.store.ProjectByRepository(ctx, repo.String())
		if err != nil {
			return kernel.Task{}, err
		}
		if _, err := forge.Git(ctx, src, forge.BasicLogin(gateresults.MergeUser, r.forgejo.Access(project).Merge), "push", "-q", "origin", "HEAD:refs/heads/"+branch); err != nil {
			return kernel.Task{}, err
		}
	}
	return kernel.Task{}, r.markOffStage(ctx, cards)
}

// salvageStage puts commit of clone src, the head of a branch of plan's stage,
// on the plan's salvage branch.
func (r *flow) salvageStage(ctx context.Context, repo kernel.Repo, plan, src, commit string) error {
	if err := r.forgejo.EnsureFork(ctx, repo); err != nil {
		return err
	}
	_, err := forge.Git(ctx, src, forge.BasicLogin(r.forgejo.BotUser, r.forgejo.BotPassword), "push", "-q", r.forgejo.BaseURL+"/"+r.forgejo.Fork(repo).String()+".git",
		"+"+commit+":refs/heads/"+salvageBranch(plan))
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
	switch _, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, b.Branch); {
	case errors.Is(err, kernel.ErrNotFound): // an earlier call deleted it
	case err != nil:
		return err
	default:
		src, cleanup, err := r.cloneBranch(ctx, repo, b.Branch)
		if err != nil {
			return err
		}
		defer cleanup()
		if err := r.salvageStage(ctx, repo, p.ID, src, "HEAD"); err != nil {
			return err
		}
	}
	if err := r.markOffStage(ctx, onStage(cards)); err != nil {
		return err
	}
	if err := r.deleteStageBranch(ctx, b); err != nil {
		return err
	}
	return r.store.UnmakeStageBranch(ctx, b.Branch)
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
// of the stage runs: the cards that merged into b end closed, and main never
// takes their work.
func (r *flow) endClosedStage(ctx context.Context, b StageBranch) error {
	p, _, err := r.Task(ctx, b.Plan)
	if err != nil || p.Status != "closed" {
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
