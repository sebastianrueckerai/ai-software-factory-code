package roll

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// RevertWindow is how long after a task finished a revert of its pull
// request or a refiling of its alert still marks it reverted.
const RevertWindow = 14 * 24 * time.Hour

// RevertEvery is the revert pass's period.
const RevertEvery = 24 * time.Hour

// revertDiffMax is the largest pull request diff the pass judges; a
// longer one (Forgejo's reply is cut at 1 MiB) is never a revert.
const revertDiffMax = 1<<20 - 1

// RevertBook is what the revert pass reads and marks.
type RevertBook interface {
	// RevertCandidates are the merged agent tasks finished since since
	// and not marked: done, with a pull request, not a roll.
	RevertCandidates(ctx context.Context, since time.Time) ([]kernel.Task, error)
	// MarkReverted sets task id's reverted_at to at unless it has one,
	// and reports whether it set it.
	MarkReverted(ctx context.Context, id string, at time.Time) (bool, error)
	// MarkRefiledFixes marks every done task finished since since whose
	// alert's fingerprint was filed again after the task finished and
	// within within of it, at the first refiling, and returns the tasks it
	// marked.
	MarkRefiledFixes(ctx context.Context, since time.Time, within time.Duration) ([]kernel.Task, error)
	// SetDiffSize writes the task's diff size: the changed files and the
	// hunks' inserted and deleted lines.
	SetDiffSize(ctx context.Context, id string, files, insertions, deletions int) error
	// MergedCard is the card of repository that merged as commit, or whose issue
	// or pull request is number: 0 and "" match none.
	MergedCard(ctx context.Context, repository string, number int64, commit string) (kernel.Task, bool, error)
	// Task is the task id, found or not.
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	// CreateTask files the row of task t.
	CreateTask(ctx context.Context, t kernel.Task) error
	factoryd.ProjectLookup
}

// RevertPass is the daily check behind tasks.reverted_at and
// factory.task.reverted{project}. A merged agent pull
// request is reverted by a pull request merged into the same base of the
// same repository after its task finished and within RevertWindow of it
// that undoes every file it changed (reverts); a fix is reverted too when
// its alert is filed again after the task finished (the refile path of
// the SigNoz intake), within the same window. The work card of a person,
// a routine or the API on the direct track that a revert undid is filed
// again, once, as a card of its own (refile).
type RevertPass struct {
	Book      RevertBook
	Forgejo   *forge.Forgejo
	Workflows factoryd.Workflows
	Timeline  *factoryd.Timeline
	Metrics   *telemetry.Metrics
	Now       func() time.Time
	// pastBound holds the merged pull requests, owner/name#number, whose
	// diff is past revertDiffMax: a merged diff stays as it is, so a later
	// pass neither reads nor logs it again.
	pastBound map[string]bool
}

// Loop runs the pass now and every RevertEvery until ctx ends.
func (p *RevertPass) Loop(ctx context.Context) {
	for {
		if err := p.Run(ctx); err != nil {
			log.Printf("revert pass: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(RevertEvery):
		}
	}
}

// Run is one pass. Candidates reach back one period more than the window,
// so a revert merged just inside the window a day before is still found.
func (p *RevertPass) Run(ctx context.Context) error {
	since := p.Now().Add(-RevertWindow - RevertEvery)
	tasks, err := p.Book.RevertCandidates(ctx, since)
	if err != nil {
		return err
	}
	byRepo := map[string][]kernel.Task{}
	for _, t := range tasks {
		byRepo[t.Repository] = append(byRepo[t.Repository], t)
	}
	var errs []error
	for _, repository := range slices.Sorted(maps.Keys(byRepo)) {
		if err := p.repository(ctx, repository, byRepo[repository]); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", repository, err))
		}
	}
	refiled, err := p.Book.MarkRefiledFixes(ctx, since, RevertWindow)
	for _, t := range refiled {
		log.Printf("revert pass: task %s (%s) reverted: its alert was filed again after the fix", t.ID, t.Repository)
		factoryd.CountReverted(ctx, p.Metrics, p.Book, t.Repository)
	}
	return errors.Join(append(errs, err)...)
}

func (p *RevertPass) repository(ctx context.Context, repository string, tasks []kernel.Task) error {
	repo, err := kernel.SplitRepo(repository)
	if err != nil {
		return err
	}
	since := *tasks[0].FinishedAt
	for _, t := range tasks {
		if t.FinishedAt.Before(since) {
			since = *t.FinishedAt
		}
	}
	prs, err := p.Forgejo.MergedPullRequestsSince(ctx, repo.Owner, repo.Name, since)
	if errors.Is(err, kernel.ErrNotFound) {
		// a removed project's repository: nothing on it can revert its cards
		return nil
	}
	if err != nil {
		return err
	}
	slices.SortFunc(prs, func(a, b forge.MergedPullRequest) int { return a.MergedAt.Compare(b.MergedAt) })
	diffs := map[int64]string{}
	diff := func(n int64) (string, error) {
		if d, ok := diffs[n]; ok {
			return d, nil
		}
		key := fmt.Sprintf("%s#%d", repository, n)
		if p.pastBound[key] {
			return "", nil
		}
		d, err := p.Forgejo.PullRequestDiff(ctx, repo.Owner, repo.Name, n, revertDiffMax)
		if err != nil {
			return "", err
		}
		if len(d) > revertDiffMax {
			log.Printf("revert pass: pull request #%d of %s/%s is past 1 MiB; the pass records no diff size for it", n, repo.Owner, repo.Name)
			if p.pastBound == nil {
				p.pastBound = map[string]bool{}
			}
			p.pastBound[key] = true
			d = ""
		}
		diffs[n] = d
		return d, nil
	}
	var errs []error
	for _, t := range tasks {
		if err := p.task(ctx, t, prs, diff); err != nil {
			errs = append(errs, fmt.Errorf("task %s: %w", t.ID, err))
		}
	}
	return errors.Join(errs...)
}

func (p *RevertPass) task(ctx context.Context, t kernel.Task, prs []forge.MergedPullRequest, diff func(int64) (string, error)) error {
	agent, err := diff(t.PRNumber)
	if err != nil {
		return err
	}
	if agent != "" {
		files, insertions, deletions := diffStat(agent)
		if err := p.Book.SetDiffSize(ctx, t.ID, files, insertions, deletions); err != nil {
			return err
		}
	}
	for _, pr := range prs {
		if pr.Number == t.PRNumber || pr.Base != kernel.MainBranch || !pr.MergedAt.After(*t.FinishedAt) || pr.MergedAt.After(t.FinishedAt.Add(RevertWindow)) {
			continue
		}
		later, err := diff(pr.Number)
		if err != nil {
			return err
		}
		if !reverts(agent, later) {
			continue
		}
		// what undoes a revert brings work back: the revert itself did not fail
		if undid, err := p.undid(ctx, t); err != nil {
			return err
		} else if undid {
			return nil
		}
		if err := p.refile(ctx, t, pr); err != nil {
			return err
		}
		marked, err := p.Book.MarkReverted(ctx, t.ID, pr.MergedAt)
		if err != nil || !marked {
			return err
		}
		log.Printf("revert pass: task %s (%s #%d) reverted by #%d, merged %s", t.ID, t.Repository, t.PRNumber, pr.Number, pr.MergedAt.Format(time.RFC3339))
		factoryd.CountReverted(ctx, p.Metrics, p.Book, t.Repository)
		return nil
	}
	return nil
}

// undid reports whether the merge of card t took the work of a merged card off
// main.
func (p *RevertPass) undid(ctx context.Context, t kernel.Task) (bool, error) {
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil || t.MergeCommit == "" {
		return false, err
	}
	off, err := factoryd.RevertsOf(ctx, p.Forgejo, repo, t.MergeCommit)
	for _, sha := range off {
		if _, ok, err := p.Book.MergedCard(ctx, t.Repository, 0, sha); err != nil || ok {
			return ok, err
		}
	}
	return false, err
}

// RefileLine is the first line of the card that does the work of card old
// again after pull request pr undid it.
func RefileLine(old kernel.Task, pr forge.MergedPullRequest) string {
	return fmt.Sprintf("Pull request #%d, \"%s\", undid the merged work of #%d (pull request #%d). This card does that work again on main as it stands now.",
		pr.Number, pr.Title, old.IssueNumber, old.PRNumber)
}

// refile files the work of t, which pull request pr undid, as one new
// card with t's brief. Only the work card of a person, a routine or the
// API on the direct track is filed again: a plan's card follows its plan,
// an alert's fix the alert's next firing, and every other card is the
// factory's own. A card whose successor stands is not filed again.
func (p *RevertPass) refile(ctx context.Context, t kernel.Task, pr forge.MergedPullRequest) error {
	if t.Track != policy.TrackDirect || t.PlanKey != "" || !slices.Contains([]string{kernel.SourceWebhook, kernel.SourceAPI, kernel.SourceRoutine}, t.Source) {
		return nil
	}
	if _, found, err := p.Book.Task(ctx, plans.RefileID(t.ID)); err != nil || found {
		return err
	}
	project, ok, err := p.Book.ProjectByRepository(ctx, t.Repository)
	if err != nil || !ok {
		return err
	}
	body := alerts.IssueObjective(RefileLine(t, pr), cardfaces.ContinuesBody(kernel.Task{Objective: t.Objective}))
	card := kernel.Task{ID: plans.RefileID(t.ID), Priority: t.Priority, RiskClass: t.RiskClass, BudgetEUR: t.BudgetEUR, Source: t.Source, Author: t.Author,
		AuthorWriter: t.AuthorWriter, Image: t.Image, ToolImage: t.ToolImage, Rung: t.Rung, SHA: t.SHA, ChatFiled: t.ChatFiled, Repository: t.Repository}
	title := brief.CardTitle(t)
	filed, ref, err := factoryd.FileAgentTask(ctx, p.Book, p.Forgejo, p.Workflows, p.Timeline, project,
		brief.Text{Title: title, Why: t.Why, Summary: t.Summary, Body: body}, nil, card)
	if err != nil {
		return err
	}
	log.Printf("revert pass: task %s (%s #%d) undone by #%d is filed again as task %s, issue #%d", t.ID, t.Repository, t.PRNumber, pr.Number, filed.ID, ref.Number)
	return nil
}

// diffFiles reads a git diff into its files (the "diff --git" header's
// new path, the whole header for a quoted path) and each file's net
// change: per line text, the times it was added less the times it was
// removed, zeros left out. Context, positions and how the diff aligned a
// moved block do not count.
func diffFiles(diff string) map[string]map[string]int {
	files := map[string]map[string]int{}
	var cur map[string]int
	hunk := false
	for line := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			hunk = false
			// git quotes a path with spaces or non-ASCII characters; the
			// same path gives the same header in both diffs
			path := line
			if i := strings.LastIndex(line, " b/"); i >= 0 && !strings.HasSuffix(line, `"`) {
				path = line[i+3:]
			}
			if files[path] == nil {
				files[path] = map[string]int{}
			}
			cur = files[path]
		case strings.HasPrefix(line, "@@"):
			hunk = true
		case hunk && cur != nil && strings.HasPrefix(line, "+"):
			cur[line[1:]]++
		case hunk && cur != nil && strings.HasPrefix(line, "-"):
			cur[line[1:]]--
		}
	}
	for _, net := range files {
		maps.DeleteFunc(net, func(_ string, n int) bool { return n == 0 })
	}
	return files
}

// diffStat counts a git diff's changed files, inserted lines and deleted
// lines: the files of the "diff --git" headers (diffFiles' path rule, so
// the same path counts once), the hunks' + and - lines.
func diffStat(diff string) (files, insertions, deletions int) {
	hunk := false
	seen := map[string]bool{}
	for line := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			hunk = false
			path := line
			if i := strings.LastIndex(line, " b/"); i >= 0 && !strings.HasSuffix(line, `"`) {
				path = line[i+3:]
			}
			if !seen[path] {
				seen[path] = true
				files++
			}
		case strings.HasPrefix(line, "@@"):
			hunk = true
		case hunk && strings.HasPrefix(line, "+"):
			insertions++
		case hunk && strings.HasPrefix(line, "-"):
			deletions++
		}
	}
	return files, insertions, deletions
}

// reverts is the revert rule: later reverts agent when agent's net change
// is not empty and, for every file agent changed, later's net change of
// the same file is its exact opposite (it adds back what agent removed and
// removes what agent added, however git aligned either diff). Files later
// changes besides are allowed (one pull request may revert several); a
// file of agent's that later leaves alone or changes otherwise is no
// revert.
func reverts(agent, later string) bool {
	a, l := diffFiles(agent), diffFiles(later)
	changed := false
	for path, an := range a {
		ln, ok := l[path]
		if !ok || len(ln) != len(an) {
			return false
		}
		for text, n := range an {
			if ln[text] != -n {
				return false
			}
		}
		changed = changed || len(an) > 0
	}
	return changed
}

var _ RevertBook = (*factoryd.PGStore)(nil)
