package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// mergeRule is the merge rule of card t in project p: auto for a card that
// merges into its stage's branch, since nothing there runs anywhere.
func mergeRule(t kernel.Task, p kernel.Project) string {
	if t.MergesInto() != kernel.MainBranch {
		return policy.MergeAuto
	}
	return p.MergeRule
}

const (
	// stageScope is what the review of a stage's merge into main reads.
	stageScope = "This pull request merges the branch of a plan's stage into main. Each card of the stage passed its own review and its own checks before it merged into that branch. " +
		"The diff shows only what no review read yet: the commits of this card itself, and how it resolved the conflicts with main."
	// nothingOfItsOwn is the review of a stage's merge into main that adds
	// nothing to the work of the stage's cards.
	nothingOfItsOwn = "This pull request brings the work of its stage's cards to main and changes nothing itself. A review of each card read that work before the card merged into the stage's branch."
)

// gateDiffs is the diff of pull request pr that the gates of card t read: the
// whole one, or, on a stage's merge into main, what no gate of the stage's
// cards read. view is the commit the second one starts from, "" for the whole.
func (r *gates) gateDiffs(ctx context.Context, t kernel.Task, repo kernel.Repo, pr int64) (files []forge.FileDiff, view string, err error) {
	if t.LandsStage() {
		files, view, err = r.stageOwnDiffs(ctx, t, repo, pr)
		if err != nil || view != "" {
			return files, view, err
		}
	}
	files, err = r.forgejo.PullRequestFileDiffs(ctx, repo.Owner, repo.Name, pr)
	return files, "", err
}

// stageOwnDiffs is what the head of pull request pr of integration card t holds
// beside git's own merge of its stage's branch with the main it took: the
// card's own commits, and each conflict as the card resolved it, against the
// conflict's markers. from is the stage's commit in the head. A stage's branch
// that holds a commit that neither a card merged nor the factory made
// (StageBranch.Made) answers no from: nobody read that commit.
func (r *gates) stageOwnDiffs(ctx context.Context, t kernel.Task, repo kernel.Repo, pr int64) (files []forge.FileDiff, from string, err error) {
	dir, err := os.MkdirTemp("", "stage-merge-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(dir) // #nosec G104 -- best-effort cleanup of a temporary directory
	login, src := forge.BasicLogin(r.forgejo.BotUser, r.forgejo.BotPassword), filepath.Join(dir, "src")
	if _, err := forge.Git(ctx, dir, login, "clone", "-q", "--no-checkout", r.forgejo.BaseURL+"/"+repo.String()+".git", src); err != nil {
		return nil, "", err
	}
	git := func(args ...string) (string, error) { return forge.Git(ctx, src, "", args...) }
	const head = "refs/factory/head"
	if _, err := forge.Git(ctx, src, login, "fetch", "-q", "origin", fmt.Sprintf("refs/pull/%d/head:%s", pr, head)); err != nil {
		return nil, "", err
	}
	stage, err := git("merge-base", "origin/"+t.Base, head)
	if err != nil {
		return nil, "", err
	}
	main, err := git("merge-base", "origin/"+kernel.MainBranch, head)
	if err != nil {
		return nil, "", err
	}
	line, err := git("rev-list", "--first-parent", stage, "^origin/"+kernel.MainBranch)
	if err != nil {
		return nil, "", err
	}
	cards, err := r.stageMerges(ctx, t)
	if err != nil {
		return nil, "", err
	}
	b, _, err := r.store.StageBranch(ctx, t.Parent)
	if err != nil {
		return nil, "", err
	}
	for _, sha := range strings.Fields(line) {
		if !slices.Contains(b.Made, sha) && !slices.ContainsFunc(cards, func(c kernel.Task) bool { return c.MergeCommit == sha }) {
			return nil, "", nil
		}
	}
	if _, err := git("checkout", "-q", "--detach", stage); err != nil {
		return nil, "", err
	}
	if _, err := git("-c", "user.name="+r.forgejo.BotUser, "-c", "user.email="+r.forgejo.BotUser+"@factory", "merge", "-q", "--no-commit", "--no-ff", main); err != nil {
		if conflicts, derr := git("diff", "--name-only", "--diff-filter=U"); derr != nil || conflicts == "" {
			return nil, "", err
		}
	}
	if _, err := git("add", "-A"); err != nil {
		return nil, "", err
	}
	merged, err := git("write-tree")
	if err != nil {
		return nil, "", err
	}
	diff, err := forge.GitRun(ctx, src, "", nil, forge.GitLimits{MaxOut: forge.MaxDiffRead}, "diff", "--no-color", "--no-ext-diff", merged, head)
	switch {
	case errors.Is(err, forge.ErrGitOutput):
		return nil, stage, forge.ErrDiffTooLong
	case err != nil:
		return nil, "", err
	case diff == "":
		return nil, stage, nil
	}
	return forge.SplitDiff(diff + "\n"), stage, nil
}

// stageMerges are the cards that merged into integration card t's stage
// branch, by issue.
func (r *gates) stageMerges(ctx context.Context, t kernel.Task) ([]kernel.Task, error) {
	cards, err := PlanWaits(ctx, r.store, t.Parent)
	if err != nil {
		return nil, err
	}
	cards = slices.DeleteFunc(cards, func(c kernel.Task) bool { return c.ID == t.ID || c.Base != t.Base || c.MergeCommit == "" })
	slices.SortFunc(cards, func(a, b kernel.Task) int { return cmp.Compare(a.IssueNumber, b.IssueNumber) })
	return cards, nil
}

// maxStagePaths bounds the paths a stage's line names of one card.
const maxStagePaths = 10

// stageLines are one line for each card whose work integration card t's merge
// brings to main: its risk class, its migrations and its paths. remarks are what
// the review of a card that merged with no human left open: that merge asked
// nobody, so this one does. None for any other card.
func (r *gates) stageLines(ctx context.Context, t kernel.Task, repo kernel.Repo, risk policy.Risk) (lines, remarks []string, err error) {
	if !t.LandsStage() {
		return nil, nil, nil
	}
	cards, err := r.stageMerges(ctx, t)
	if err != nil {
		return nil, nil, err
	}
	named := func(paths []string) string {
		if n := len(paths) - maxStagePaths; n > 0 {
			return strings.Join(paths[:maxStagePaths], ", ") + fmt.Sprintf(" and %d more", n)
		}
		return strings.Join(paths, ", ")
	}
	for _, c := range cards {
		if c.RevertedAt != nil {
			continue // its work came off the stage's branch
		}
		name := fmt.Sprintf("card #%d, %s", c.IssueNumber, textutil.FirstLine(c.Objective))
		tl, err := r.timeline.Objects.Get(ctx, "sessions/"+c.ID+"/timeline.jsonl")
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return nil, nil, fmt.Errorf("the timeline of card #%d: %w", c.IssueNumber, err)
		}
		if remark := reviewRemark(tl); remark != "" {
			remarks = append(remarks, name+": "+remark)
		}
		files, err := r.forgejo.PullRequestFiles(ctx, repo.Owner, repo.Name, c.PRNumber)
		if err != nil {
			return nil, nil, fmt.Errorf("the files of card #%d: %w", c.IssueNumber, err)
		}
		var paths []string
		for _, f := range files {
			for _, p := range []string{f.Filename, f.PreviousFilename} {
				if p != "" && !slices.Contains(paths, p) {
					paths = append(paths, p)
				}
			}
		}
		slices.Sort(paths)
		k := risk.Classify(paths)
		line := name + ": risk class " + k.Class.Name
		if len(k.Migrations) > 0 {
			line += "; migrations " + named(k.Migrations)
		}
		lines = append(lines, line+"; changes "+named(paths))
	}
	return lines, remarks, nil
}

// reviewRemark is what the last review on timeline tl left open, when its card
// merged with no human: "" for a review that approved the change as a strict
// improvement, and for a merge that a human or the project agent decided.
func reviewRemark(tl []byte) string {
	if by, _ := alerts.LastStep(tl, "merged")["approver"].(string); by != "" && by != gateresults.AutoApprover {
		return ""
	}
	rv := alerts.LastStep(tl, "model_review")
	summary, _ := rv["summary"].(string)
	strict, _ := rv["strict_improvement"].(bool)
	switch verdict, _ := rv["verdict"].(string); {
	case verdict == "", verdict == "approve" && strict:
		return ""
	case verdict == "approve":
		return "its review did not find the change a strict improvement with no drawback: " + summary
	default:
		return "its review has a remark: " + summary
	}
}

// withoutMains are paths, which pull request pr of card t changes at head commit
// of headRepo, without those that main changed since the stage last took it and
// that the head holds as main does. A card of a stage may merge main itself, and
// what main changed is no change of the card. A path that main left as it was and
// that the card sets back to main's content is one: it takes the stage's change off.
func (r *gates) withoutMains(ctx context.Context, t kernel.Task, repo kernel.Repo, pr int64, headRepo, commit string, paths []string) ([]string, error) {
	if t.MergesInto() == kernel.MainBranch || headRepo == "" {
		return paths, nil
	}
	owner, _, _ := strings.Cut(headRepo, "/")
	took, err := r.forgejo.MergeBase(ctx, repo.Owner, repo.Name, kernel.MainBranch, owner, commit)
	if err != nil {
		return nil, err
	}
	stage, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, t.Base)
	if err != nil {
		return nil, err
	}
	if has, err := r.forgejo.Reaches(ctx, repo.Owner, repo.Name, stage, took); err != nil || has {
		return paths, err
	}
	src, cleanup, err := r.cloneBranch(ctx, repo, kernel.MainBranch)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	if _, err := forge.Git(ctx, src, forge.BasicLogin(r.forgejo.BotUser, r.forgejo.BotPassword), "fetch", "-q", "origin", fmt.Sprintf("refs/pull/%d/head", pr), "refs/heads/"+t.Base); err != nil {
		return nil, err
	}
	had, err := forge.Git(ctx, src, "", "merge-base", stage, took)
	if err != nil {
		return nil, err
	}
	changed := func(from, to string) ([]string, error) {
		out, err := forge.Git(ctx, src, "", "diff", "--name-only", "--no-renames", "-z", from, to)
		return strings.Split(out, "\x00"), err
	}
	own, err := changed(took, commit)
	if err != nil {
		return nil, err
	}
	mains, err := changed(had, took)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return slices.Contains(mains, p) && !slices.Contains(own, p) }), nil
}
