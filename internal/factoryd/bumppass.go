package factoryd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/follow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// bumpPass is a run of routine rt, a pull-request routine of pass bump, on
// project p: the weekly bump's lookup over main's files (bumpLookup), its
// commit on the bot's fork at a new card's branch, its pull request, and
// that pull request's card of source bump, a FactoryPR card
// (RunState.Bump): its run verifies the pull request and starts no
// session. A red check runs once more, and then the trial loop tries each
// group alone (bumpTrials). The card's text is the lookup's report. The
// run's note names the groups that moved, the groups that wait for a
// member and the versions tried again (bumpNote). A bump that moves no
// pin files nothing: the zero Task, and the run's note, which names each
// refused pin with why.
func (r *Runner) bumpPass(ctx context.Context, p Project, rt policy.Routine, provenance string) (Task, IssueRef, string, error) {
	if r.Upstream == nil {
		return Task{}, IssueRef{}, "", terminalError("routine %s: the bump runs in the upstream pod, and this factoryd has none", rt.Name)
	}
	repo := p.Repo()
	_, main, err := r.bumpMain(ctx, repo)
	if err != nil {
		return Task{}, IssueRef{}, "", err
	}
	l, err := r.bumpLookup(ctx, main, "")
	if err != nil {
		return Task{}, IssueRef{}, "", err
	}
	if len(l.want) == 0 {
		return Task{}, IssueRef{}, noMove(l.refused, l.findings), nil
	}
	drops, err := r.Routines.BumpDrops(ctx, p.Name, rt.Name)
	if err != nil {
		return Task{}, IssueRef{}, "", err
	}
	again := retried(l.res.Report.Groups, drops)
	text := r.untrusted(Task{Repository: p.Repository}, l.text()+triedAgain(again))

	b := SourceBriefs[SourceBump](BriefFacts{Name: oneLine(rt.Title), Of: rt.Name, Why: rt.Why})
	b.Summary, b.Body = bumpSummary(l.res.Report), text
	t := Task{ID: NewTaskID(), RiskClass: "standard", BudgetEUR: r.cfg.Policy().Document.Budget.ClampBudget(0),
		Objective: IssueObjective(b.Title, b.Body), Source: SourceBump}
	b.Body += "\n\n" + provenance
	branch, fork := taskBranch(t), r.forgejo.Fork(repo)
	if err := r.forgejo.EnsureFork(ctx, repo); err != nil {
		return Task{}, IssueRef{}, "", err
	}
	if err := r.forgejo.SyncFork(ctx, fork); err != nil {
		return Task{}, IssueRef{}, "", err
	}
	changes, err := fileChanges(ctx, r.forgejo, fork, prBase, l.want, nil)
	if err != nil {
		return Task{}, IssueRef{}, "", err
	}
	if _, err := r.forgejo.CommitFiles(ctx, fork.Owner, fork.Name, prBase, branch, Attribution{Role: "routine", Task: t.ID}, rt.Title, changes); err != nil {
		return Task{}, IssueRef{}, "", err
	}
	pr, err := r.forgejo.CreatePullRequest(ctx, repo.Owner, repo.Name, fork.Owner+":"+branch, prBase, rt.Title, text)
	if err != nil {
		return Task{}, IssueRef{}, "", errors.Join(err, r.forgejo.DeleteBranch(context.WithoutCancel(ctx), fork.Owner, fork.Name, branch))
	}
	t.PRNumber = pr.Number
	t, ref, err := FileAgentTask(ctx, r.store, r.forgejo, r.cfg.Workflows, r.timeline, p, b, []string{"routine"}, t)
	if err != nil {
		// a pull request without its card would stand open with no one to
		// answer its checks
		c := context.WithoutCancel(ctx)
		return Task{}, IssueRef{}, "", errors.Join(err, r.forgejo.ClosePullRequest(c, repo.Owner, repo.Name, pr.Number), r.forgejo.DeleteBranch(c, fork.Owner, fork.Name, branch))
	}
	if err := r.forgejo.EditPullRequestBody(ctx, repo.Owner, repo.Name, pr.Number, fmt.Sprintf("%s\n\nCloses #%d\n\nOpened by the factory for card #%d.", text, ref.Number, ref.Number)); err != nil {
		log.Printf("routine %s: pull request #%d: name its card #%d: %v", rt.Name, pr.Number, ref.Number, err)
	}
	return t, ref, bumpNote(l.res.Report.Groups, nil, nil, nil, l.res.Report.Waiting, again), nil
}

// bumpMain is main's head of repo and, at it, each file of a bump and the
// copy's scripts.
func (r *Runner) bumpMain(ctx context.Context, repo Repo) (string, map[string][]byte, error) {
	head, err := r.forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, prBase)
	if err != nil {
		return "", nil, fmt.Errorf("main's head: %w", err)
	}
	main := map[string][]byte{}
	for _, path := range slices.Concat(bump.Files, upstreamScripts) {
		if main[path], err = r.forgejo.FileAt(ctx, repo.Owner, repo.Name, head, path); err != nil {
			return "", nil, fmt.Errorf("main's %s: %w", path, err)
		}
	}
	return head, main, nil
}

// lookup is a bump's lookup with its copy into the store: the result, the
// files it changes, the copy's findings and the pins the store lacked
// after a copy, each with why.
type lookup struct {
	res      bump.Result
	want     map[string][]byte
	findings []string
	refused  map[string]string
}

// text is the pull request's text of l: the lookup's report and the
// lines the copy could not copy.
func (l lookup) text() string {
	text := strings.TrimSpace(l.res.Report.Text())
	if len(l.findings) > 0 {
		text += "\n\nThe copy into the store before the checks could not copy:\n- " + strings.Join(l.findings, "\n- ")
	}
	return text
}

// bumpLookup runs the lookup in the bump pod over main, main's files (bumpMain),
// for every group or only the one group only names (bump.Bump), then copies
// what it adds into the store, before any pull request starts the checks,
// and asks the store for each new pin. A group moves only when the store
// holds the copy of each of its new pins: a pin the store lacks is refused,
// and the lookup runs again without it, which holds its group. A copy that
// fails as a whole, or a store that still lacks a new pin after bumpRounds
// lookups, moves nothing. A lookup that changes no file is no move: want
// is empty.
func (r *Runner) bumpLookup(ctx context.Context, main map[string][]byte, only string) (lookup, error) {
	files := map[string][]byte{}
	for _, path := range bump.Files {
		files[path] = main[path]
	}
	l := lookup{refused: map[string]string{}}
	for round := 1; ; round++ {
		var err error
		if l.res, err = r.Upstream.Bump(ctx, files, l.refused, only); err != nil {
			return lookup{}, err
		}
		l.want = map[string][]byte{}
		if len(l.res.Files) == 0 {
			return l, nil
		}
		for path, s := range l.res.Files {
			if !slices.Contains(bump.Files, path) {
				return lookup{}, terminalError("the bump pod handed back %s, which is no file of a bump", path)
			}
			l.want[path] = []byte(s)
		}
		got, err := r.copyBump(ctx, main, l.want)
		if err != nil {
			return lookup{}, fmt.Errorf("the copy into the store before the pull request: %w", err)
		}
		for _, f := range got {
			if !slices.Contains(l.findings, f) {
				l.findings = append(l.findings, f)
			}
		}
		lacks, err := r.uncopied(ctx, main, l.want)
		if err != nil {
			return lookup{}, err
		}
		if len(lacks) == 0 {
			return l, nil
		}
		if round == bumpRounds {
			return lookup{}, terminalError("after the copy into the store of each of %d lookups the store lacks a new pin, so no group moves: %s", bumpRounds, refusals(lacks, l.findings))
		}
		maps.Copy(l.refused, lacks)
	}
}

// bumpSummary is the summary of a bump's card: how many pins moved, that
// no agent works on it, and each pin the lookup could not resolve.
func bumpSummary(r bump.Report) string {
	pins := fmt.Sprintf("%d pins", len(r.Moved))
	if len(r.Moved) == 1 {
		pins = "1 pin"
	}
	s := "The factory's lookup moved " + pins + " in this card's pull request. Its checks and review judge it, and no agent works on it. When a check fails after one re-run, the factory tries each group alone."
	if len(r.Failed) > 0 {
		names := make([]string, len(r.Failed))
		for i, f := range r.Failed {
			name, _, _ := strings.Cut(f, ": ")
			names[i], _, _ = strings.Cut(name, "@")
		}
		s += " Not resolved, kept as they were: " + strings.Join(names, ", ") + "."
	}
	return textutil.Truncate(s, summaryMax)
}

// bumpRounds bounds the lookups of one bump: the first, and one more when
// the store lacks a new pin after the first copy. The second lookup holds
// the groups of the refused pins, and its copy finds every other new pin
// in the store already.
const bumpRounds = 2

// copyBump copies into the store what the bump's files add, before its
// pull request starts the checks, with main's scripts, and returns the
// lines the copy could not make.
func (r *Runner) copyBump(ctx context.Context, main, want map[string][]byte) ([]string, error) {
	files := map[string][]byte{}
	for _, path := range slices.Concat(upstreamHeadFiles, upstreamScripts) {
		files[path] = main[path]
		if b, ok := want[path]; ok {
			files[path] = b
		}
	}
	return r.Upstream.Copy(ctx, files)
}

// uncopied are the new pins of want that the store lacks after the copy,
// by their keys in a bump (bump.Bump), each with why. The store answers
// for each one (Runner.storeHolds), and a store that does not answer
// fails the run.
func (r *Runner) uncopied(ctx context.Context, main, want map[string][]byte) (map[string]string, error) {
	lacks := map[string]string{}
	for key, t := range newPins(main, want) {
		answer, stop := r.storeHolds(ctx, r.followStore(), t)
		switch {
		case stop != nil:
			return nil, stop
		case errors.Is(answer, follow.ErrMissing):
			lacks[key] = "the copy before the pull request did not make it"
		case answer != nil:
			return nil, fmt.Errorf("the store did not answer for %s after the copy, in %d tries: %w", t.Path, followStoreTries, answer)
		}
	}
	return lacks, nil
}

// newPins are the pins of want's lists that main's lists lack, by their
// keys in a bump (bump.Bump), an image line's reference and a file's store
// path, each with its copy in the store.
func newPins(main, want map[string][]byte) map[string]follow.Target {
	targets := func(files map[string][]byte) map[string]follow.Target {
		out := map[string]follow.Target{}
		images, _ := pins.ParseImages(string(files[upstreamImagesPath]))
		for _, l := range images {
			out[l.Ref] = follow.ImageTarget(l)
		}
		downloads, _ := pins.ParseFiles(string(files[upstreamFilesPath]))
		for _, l := range downloads {
			out[l.StorePath()] = follow.FileTarget(l)
		}
		return out
	}
	was, now := targets(main), targets(want)
	for k := range now {
		if _, ok := was[k]; ok {
			delete(now, k)
		}
	}
	return now
}

// refusals names each refused pin with why, then the copy's findings.
func refusals(refused map[string]string, findings []string) string {
	var named []string
	for _, k := range slices.Sorted(maps.Keys(refused)) {
		named = append(named, k+" ("+refused[k]+")")
	}
	s := strings.Join(named, ", ")
	if len(findings) > 0 {
		s += ". The copy's findings: " + strings.Join(findings, ", ")
	}
	return s
}

// noMove is the note of a bump that moved no pin: the pins the store
// lacked after the copy, whose groups stay, with why.
func noMove(refused map[string]string, findings []string) string {
	if len(refused) == 0 {
		return "no pin moved"
	}
	return "no pin moved. The store lacks these new pins after the copy, so their groups stay: " + refusals(refused, findings) + "."
}
