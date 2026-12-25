package upkeep

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/follow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// updatePass is run n of routine rt, a pull-request routine of pass
// update, on project p, which began at started: the combined card of every
// unit's move, or of in's units when the scan started it (fileBump), and
// what the run's loop needs (BumpRun). The run's note names the units that
// moved and the versions tried again (bumpNote). An update that moves no
// unit files nothing: a nil BumpRun, and the note says why.
func (r *Jobs) updatePass(ctx context.Context, p kernel.Project, rt policy.Routine, n int, started time.Time, loc *time.Location, in activityio.RoutineRunInput) (*BumpRun, string, error) {
	f, err := r.fileBump(ctx, p, rt, n, "", 0, nil, in)
	if err != nil || f.Skip != "" {
		return nil, f.Skip, err
	}
	drops, err := r.Routines.BumpDrops(ctx, p.Name, rt.Name)
	if err != nil {
		return nil, "", err
	}
	b := bumpBounds(rt, n, started, loc, f)
	return &b, bumpNote(f.Moves, retried(f.Moves, drops)), nil
}

// bumpTaskID is the task ID of run n's card of routine on project: only
// "" for the combined card, else the group the card moves alone. A second
// attempt of a filing finds the card the first one filed by it.
func bumpTaskID(project, routine string, n int, only string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("bump\x00%s\x00%s\x00%d\x00%s", project, routine, n, only)))
	return "t-" + hex.EncodeToString(sum[:6])
}

// fileBump files a card of run n of update routine rt on project p, with
// its pull request from the current main: with only "" the combined card
// of every unit's move, of scan's units alone when the scan started the
// run, its text led by what the scan found, else the trial of unit only
// alone, whose text names combined, the combined card's pull request. It runs the update
// over main (updateLookup), records the moves on the card's ID
// (EventBumpFiled), commits them on the card's branch of the bot's fork,
// opens the pull request and files its card of source bump, a FactoryPR
// card (RunState.Bump): its run verifies the pull request and starts no
// session. The combined card's run files the held card first (heldCard),
// whether a unit moves or not. A card filed already is answered as it stands (bumpFiled), and
// an update that moves nothing files nothing: Skip says why. With adapt set
// the card is the adapt card of unit only instead: the same move on its
// branch, filed as an ordinary card of source adapt, whose sessions change
// the code, with the dropped trial's checks in its text.
func (r *Jobs) fileBump(ctx context.Context, p kernel.Project, rt policy.Routine, n int, only string, combined int64, adapt *AdaptInput, scan activityio.RoutineRunInput) (BumpFiled, error) {
	id := bumpTaskID(p.Name, rt.Name, n, only)
	source := kernel.SourceBump
	if adapt != nil {
		id, source = bumpTaskID(p.Name, rt.Name, n, adaptPrefix+only), kernel.SourceAdapt
	}
	if f, ok, err := r.bumpFiled(ctx, id); err != nil || ok {
		return f, err
	}
	if r.Upstream == nil {
		return BumpFiled{}, activityio.TerminalError("routine %s: the update runs in the upstream pod, and this factoryd has none", rt.Name)
	}
	repo := p.Repo()
	base, err := r.Forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
	if err != nil {
		return BumpFiled{}, fmt.Errorf("main's head: %w", err)
	}
	names := scan.Units
	if only != "" {
		names = []string{only}
	}
	l, err := r.updateLookup(ctx, p, base, names)
	if err != nil {
		return BumpFiled{}, err
	}
	if only == "" {
		if err := r.heldCard(ctx, p, rt, n, base, l.res.Held); err != nil {
			return BumpFiled{}, err
		}
	}
	if len(l.moves) == 0 {
		skip := noMove(l.refused, l.findings, l.kept)
		if len(names) > 0 {
			skip = "on main " + textutil.ShortSHA(base) + " " + skip
		}
		return BumpFiled{Skip: skip}, nil
	}
	f := BumpFiled{TaskID: id, Moves: l.moves}
	title, text := rt.Title, l.text()
	if only == "" {
		drops, err := r.Routines.BumpDrops(ctx, p.Name, rt.Name)
		if err != nil {
			return BumpFiled{}, err
		}
		text += triedAgain(retried(f.Moves, drops))
		if scan.Found != "" {
			text = scan.Found + "\n\n" + text
		}
	} else {
		title = "Move " + strings.Join(bumpMovesText(f.Moves), ", ") + ", alone"
		text = fmt.Sprintf("The checks of pull request #%d, which moved every unit, failed after one re-run. This pull request moves one unit alone on main %s. Its card's checks, review and approval decide it, and it merges at its turn in the merge queue. When a check still fails after one re-run, the factory closes it, and main keeps the old version.\n\n%s",
			combined, textutil.ShortSHA(base), text)
	}
	if adapt != nil {
		moves := bumpMovesText(f.Moves)
		title = "Adapt the code to " + strings.Join(moves, ", ")
		text = AdaptBody(AdaptFacts{Moves: moves, Trial: adapt.Trial, Checks: adapt.Checks, Main: textutil.ShortSHA(base)})
	}
	text = r.untrusted(kernel.Task{Repository: p.Repository}, text)
	if err := r.recordBumpFiled(ctx, p, f); err != nil {
		return BumpFiled{}, err
	}
	b := cases.SourceBriefs[source](cases.BriefFacts{Name: textutil.OneLine(title), Of: rt.Name, Why: rt.Why})
	if adapt == nil {
		b.Summary = updateSummary(len(l.moves))
	}
	b.Body = text
	t := kernel.Task{ID: id, RiskClass: "standard", BudgetEUR: r.Policy().Document.Budget.ClampBudget(0),
		Objective: alerts.IssueObjective(b.Title, b.Body), Source: source}
	b.Body += "\n\n" + RoutineProvenanceLine(rt.Name, n)
	branch, fork := sessionfacts.TaskBranch(t), r.Forgejo.Fork(repo)
	if err := r.Forgejo.EnsureFork(ctx, repo); err != nil {
		return BumpFiled{}, err
	}
	// a pull request an earlier attempt opened without its card stands
	// for nothing: the branch starts again from main
	if left, err := r.Forgejo.FindOpenPullRequestForBranch(ctx, repo.Owner, repo.Name, fork, branch); err != nil {
		return BumpFiled{}, err
	} else if left != nil {
		if err := r.Forgejo.ClosePullRequest(ctx, repo.Owner, repo.Name, left.Number); err != nil {
			return BumpFiled{}, err
		}
	}
	if err := r.Forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, branch); err != nil {
		return BumpFiled{}, err
	}
	if err := r.Forgejo.SyncFork(ctx, fork); err != nil {
		return BumpFiled{}, err
	}
	changes, err := r.Forgejo.FileChanges(ctx, fork, kernel.MainBranch, l.want, l.gone)
	if err != nil {
		return BumpFiled{}, err
	}
	if _, err := r.Forgejo.CommitFiles(ctx, fork.Owner, fork.Name, kernel.MainBranch, branch, forge.Attribution{Role: "routine", Task: t.ID}, title, changes); err != nil {
		return BumpFiled{}, err
	}
	pr, err := r.Forgejo.CreatePullRequest(ctx, repo.Owner, repo.Name, fork.Owner+":"+branch, kernel.MainBranch, title, text)
	if err != nil {
		return BumpFiled{}, errors.Join(err, r.Forgejo.DeleteBranch(context.WithoutCancel(ctx), fork.Owner, fork.Name, branch))
	}
	t.PRNumber = pr.Number
	t, ref, err := factoryd.FileAgentTask(ctx, r.Store, r.Forgejo, r.Workflows, r.Timeline, p, b, []string{"routine"}, t)
	if err != nil {
		// a pull request without its card would stand open with no one to
		// answer its checks
		c := context.WithoutCancel(ctx)
		return BumpFiled{}, errors.Join(err, r.Forgejo.ClosePullRequest(c, repo.Owner, repo.Name, pr.Number), r.Forgejo.DeleteBranch(c, fork.Owner, fork.Name, branch))
	}
	if err := r.Forgejo.EditPullRequestBody(ctx, repo.Owner, repo.Name, pr.Number, fmt.Sprintf("%s\n\nCloses #%d\n\nOpened by the factory for card #%d.", text, ref.Number, ref.Number)); err != nil {
		log.Printf("routine %s: pull request #%d: name its card #%d: %v", rt.Name, pr.Number, ref.Number, err)
	}
	f.Issue, f.PR = ref.Number, pr.Number
	return f, nil
}

// lookup is an update with its copy into the store: the moves of the
// units, the moves the list could not make, each with why, the result, the
// files it changes and deletes, the copy's findings and the pins the store
// lacked after a copy, each with why.
type lookup struct {
	moves    []Move
	kept     []Move
	res      UpdateResult
	want     map[string][]byte
	gone     []string
	findings []string
	refused  map[string]string
}

// text is the pull request's text of l: the apply command's text, the
// moves when it printed none, and the lines the copy could not copy.
func (l lookup) text() string {
	text := strings.TrimSpace(l.res.Text)
	if text == "" {
		text = "The update moves:\n- " + strings.Join(bumpMovesText(l.moves), "\n- ")
	}
	if len(l.findings) > 0 {
		text += "\n\nThe copy into the store before the checks could not copy:\n- " + strings.Join(l.findings, "\n- ")
	}
	return text
}

// updateLookup runs p's update in the update pod over main's head: its
// factory/update.yaml there, the list command, then the apply command for
// every unit, or only the units names names, in p's default image. Its
// moves are the listed units, those names names alone. When main holds
// upstream-images.txt, the factory's store copies what the update adds
// before any pull request starts the checks, and answers for each new
// pin. A unit moves only when the store holds the copy of each of its new
// pins: a pin the store lacks is refused, and the update runs again with
// it in UPDATE_REFUSED, which holds its unit. A copy that fails as a whole,
// or a store that still lacks a new pin after bumpRounds runs, moves
// nothing. An update that lists no unit or changes no file moves nothing.
func (r *Jobs) updateLookup(ctx context.Context, p kernel.Project, head string, names []string) (lookup, error) {
	repo := p.Repo()
	raw, err := r.Forgejo.FileAt(ctx, repo.Owner, repo.Name, head, policy.UpdatePath)
	if errors.Is(err, kernel.ErrNotFound) {
		return lookup{}, activityio.TerminalError("main %s of %s holds no %s, which names the update's list and apply commands and the hosts they reach: a pull request adds it, and the project's template brings one", textutil.ShortSHA(head), repo, policy.UpdatePath)
	}
	if err != nil {
		return lookup{}, fmt.Errorf("main's %s: %w", policy.UpdatePath, err)
	}
	file, findings := policy.ParseUpdateFile(raw)
	if len(findings) > 0 {
		return lookup{}, activityio.TerminalError("%s at main %s: %s", policy.UpdatePath, textutil.ShortSHA(head), strings.Join(findings, "; "))
	}
	main, err := r.storeInputs(ctx, repo, head)
	if err != nil {
		return lookup{}, err
	}
	image, _, err := r.TaskImage(ctx, kernel.Task{Repository: p.Repository})
	if err != nil {
		return lookup{}, err
	}
	run := UpdateRun{Repo: repo, URL: r.repoURL(repo), Commit: head, Image: image, File: file, Names: names}
	l := lookup{refused: map[string]string{}}
	for round := 1; ; round++ {
		run.Refused = l.refused
		if l.res, err = r.Upstream.Update(ctx, run); err != nil {
			return lookup{}, err
		}
		unasked := func(m Move) bool { return len(names) > 0 && !slices.Contains(names, m.Group) }
		l.moves, l.kept = slices.DeleteFunc(l.res.Units, unasked), slices.DeleteFunc(l.res.Kept, unasked)
		l.want, l.gone = l.res.Files, l.res.Gone
		if len(l.want)+len(l.gone) == 0 {
			l.moves = nil
		}
		if len(l.moves) == 0 || main == nil {
			return l, nil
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
			return lookup{}, activityio.TerminalError("after the copy into the store of each of %d runs of the update the store lacks a new pin, so no unit moves: %s", bumpRounds, refusals(lacks, l.findings))
		}
		maps.Copy(l.refused, lacks)
	}
}

// storeInputs are main's files at head the copy into the store reads:
// the lists, the inputs of the Go module and npm tarballs and the copy's
// scripts. They are nil when main holds no upstream-images.txt: the store
// copies nothing of such a project.
func (r *Jobs) storeInputs(ctx context.Context, repo kernel.Repo, head string) (map[string][]byte, error) {
	main := map[string][]byte{}
	for _, path := range slices.Concat(upstreamHeadFiles, upstreamScripts) {
		b, err := r.Forgejo.FileAt(ctx, repo.Owner, repo.Name, head, path)
		if errors.Is(err, kernel.ErrNotFound) && path == upstreamImagesPath {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("main's %s: %w", path, err)
		}
		main[path] = b
	}
	return main, nil
}

// updateSummary is the summary of an update's card: how many units moved,
// and that no agent works on it.
func updateSummary(units int) string {
	return "The factory's update moved " + textutil.Plural(units, "unit", "units") + " in this card's pull request. Its checks and review judge it, and no agent works on it. When a check still fails after one re-run, the factory closes the pull request."
}

// bumpRounds bounds the runs of one update: the first, and one more when
// the store lacks a new pin after the first copy. The second run holds
// the units of the refused pins, and its copy finds every other new pin
// in the store already.
const bumpRounds = 2

// copyBump copies into the store what the update's files add, before its
// pull request starts the checks, with main's scripts, and returns the
// lines the copy could not make.
func (r *Jobs) copyBump(ctx context.Context, main, want map[string][]byte) ([]string, error) {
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
// by their keys in UPDATE_REFUSED, each with why. The store answers
// for each one (Jobs.storeHolds), and a store that does not answer
// fails the run.
func (r *Jobs) uncopied(ctx context.Context, main, want map[string][]byte) (map[string]string, error) {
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
// keys in UPDATE_REFUSED, an image line's reference and a file's store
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

// noMove is the note of an update that moved no unit: each move the list
// could not make, with why, and the pins the store lacked after the copy,
// whose units stay, with why.
func noMove(refused map[string]string, findings []string, kept []Move) string {
	note := "no unit moved"
	for _, m := range kept {
		note += ". The update could not move " + moveText(m) + ": " + m.Why
	}
	if len(refused) > 0 {
		note += ". The store lacks these new pins after the copy, so their units stay: " + refusals(refused, findings)
	}
	if len(kept)+len(refused) == 0 {
		return note
	}
	return note + "."
}

// heldAgain is how long after the filing of a held card the update files
// the next one, whatever became of it.
const heldAgain = 60 * 24 * time.Hour

// heldMarker ends the ask of a held card, by which the next run finds it.
const heldMarker = " the update holds"

// heldCard files a human card on p that names held, the lines the update
// of main head holds, in full or in their minor, and a human moves by the
// update round, each behind its newest version. It files none while the last one waits, nor within
// heldAgain of its filing.
func (r *Jobs) heldCard(ctx context.Context, p kernel.Project, rt policy.Routine, n int, head string, held []Move) error {
	if len(held) == 0 {
		return nil
	}
	last, ok, err := r.Routines.LastQuestion(ctx, p.Repository, heldMarker)
	if err != nil {
		return err
	}
	if ok && (!kernel.Final(last.Status) || time.Since(last.CreatedAt) < heldAgain) {
		return nil
	}
	t, _, err := factoryd.FileHumanTask(ctx, r.Store, r.Forgejo, r.Timeline, p.Repo(), heldQuestion(rt, n, head, held), []string{"routine"},
		kernel.Task{ID: kernel.NewTaskID(), Kind: "human", RiskClass: "standard", Source: kernel.SourceRoutine, Author: r.Forgejo.BotUser, SHA: head}, messenger.RoutineDecider(rt.Name, n, rt.Words()))
	if err != nil {
		return err
	}
	log.Printf("routines: %s on %s filed held card %s", rt.Name, p.Name, cases.CardIssueOrID(kernel.Event{TaskID: t.ID}, t))
	return nil
}

// heldQuestion is the ask of the held card on held at main head. The
// round runs on the machine that runs the factory, so the card offers no
// hand-over to an agent.
func heldQuestion(rt policy.Routine, n int, head string, held []Move) cases.HumanQuestion {
	lines := make([]string, len(held))
	for i, m := range held {
		lines[i] = fmt.Sprintf("%s held at %s, newest %s", m.Group, m.From, m.To)
	}
	count := textutil.Plural(len(held), "line", "lines")
	return cases.HumanQuestion{
		Ask: fmt.Sprintf("Start the update round for %s%s", count, heldMarker),
		Why: "The update never moves a held line, since a fault there breaks the factory's own way to undo a change, and moves a part that stores data only within its minor, since a newer minor may change that data, which rolling the image back does not undo: a human moves them.",
		Info: fmt.Sprintf("The update of main %s found newer versions of these held lines:\n- %s\n\n", textutil.ShortSHA(head), strings.Join(lines, "\n- ")) +
			"Start the update round with a local agent on the machine that runs the factory (skill `update-round`): it moves these lines. " +
			"The update files this card at most every 60 days.\n\n" + RoutineProvenanceLine(rt.Name, n),
		Happened: fmt.Sprintf("The update of main %s found newer versions of %s it holds.", textutil.ShortSHA(head), count),
		Choices:  factoryd.HumanWorkChoices(false),
	}
}
