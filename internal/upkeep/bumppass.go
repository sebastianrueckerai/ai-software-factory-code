package upkeep

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"go.temporal.io/sdk/temporal"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/follow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// jointWithin is how far apart two units may be dropped for one card to move
// them together.
const jointWithin = 7 * 24 * time.Hour

// updateRun is what one run of the finder did: the moves it filed a card
// for, again those it filed for a second try, the open cards it moved to a newer version, the cards it closed, and
// the units that stay at their version: the listed moves the update
// dropped, the moves the list could not make, and the moves that wait: of
// parts that sessions or checks put off, and to versions that are too new.
// failed are the cards it could not file, move or close, each with why.
type updateRun struct {
	filed, moved []Move
	again        []string
	closed       []string
	drops        []BumpDrop
	kept         []Move
	waiting      []Move
	failed       []error
}

// fail keeps err, the failure of the card of unit, and lets the run go on.
func (u *updateRun) fail(unit string, err error) {
	if err != nil {
		u.failed = append(u.failed, fmt.Errorf("%s: %w", unit, err))
	}
}

// err is the run's failure, which names each card of failed, nil for none:
// terminal when no retry fixes any of them.
func (u *updateRun) err() error {
	if len(u.failed) == 0 {
		return nil
	}
	all, retry := u.failed[0], false
	for i, err := range u.failed {
		if i > 0 {
			all = fmt.Errorf("%w; %w", all, err)
		}
		app := (*temporal.ApplicationError)(nil)
		retry = retry || !errors.As(err, &app) || !app.NonRetryable()
	}
	all = fmt.Errorf("the update did everything except for these units: %w", all)
	if !retry {
		return activityio.TerminalError("%v", all)
	}
	return all
}

// openBump is an open update card with what it moves.
type openBump struct {
	kernel.Task
	filed BumpFiled
}

// waits says update card t has not started: its move is made at its start.
func waits(t kernel.Task) bool { return t.Status == "queued" && t.AdmittedAt == nil }

// updatePass is the finder, run n of update routine rt on project p. It
// runs the update's list over main's head, or for a project with parts
// compares them with the upstream lists (partList), and keeps one open card for each
// listed move (kernel.SourceBump). A move without a card gets one, which
// queues with no pull request. A card no session worked on goes to a newer
// version of its unit (retarget). A queued card whose unit is no longer
// listed closes. A version the update dropped gets no card but the one of its
// second try (tryAgain), after the others. A unit whose
// newest version the finder does not know for versionAge moves to the newest
// one that it does, and waits when there is none. A unit the daily scan names in
// in takes such a version when it holds the fix, else the newest at once, and
// comes first among the project's update cards. The versions of parts waited before they came on the lists. It
// files the held card too (heldCard). An update card that fails stops no other: the run
// does the rest and then fails with its name (updateRun.err). A second run over
// the same list changes nothing.
func (r *Jobs) updatePass(ctx context.Context, p kernel.Project, rt policy.Routine, n int, in activityio.RoutineRunInput) (updateRun, error) {
	lock, _ := r.updateLocks.LoadOrStore(p.Repository, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()
	repo := p.Repo()
	head, err := r.Forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
	if err != nil {
		return updateRun{}, fmt.Errorf("main's head: %w", err)
	}
	source, res, now := kernel.SourceBump, UpdateResult{}, time.Now()
	if len(r.Policy().Projects[p.Name].Parts) > 0 {
		source = kernel.SourcePart
		_, res, err = r.partList(ctx, p)
	} else {
		var seen map[string][]SeenVersion
		if seen, err = r.Seen.Seen(ctx, p.Name, now); err != nil {
			return updateRun{}, fmt.Errorf("the versions the update saw: %w", err)
		}
		res, err = r.updateList(ctx, p, head, seen)
	}
	if err != nil {
		return updateRun{}, err
	}
	if err := r.heldCard(ctx, p, rt, n, head, res.Held); err != nil {
		return updateRun{}, err
	}
	drops, err := r.Routines.BumpDrops(ctx, p.Name, rt.Name)
	if err != nil {
		return updateRun{}, err
	}
	open, err := r.openBumps(ctx, p.Repository)
	if err != nil {
		return updateRun{}, err
	}
	did := updateRun{kept: res.Kept}
	listed := map[string]bool{}
	for _, m := range res.Kept {
		listed[m.Group] = true
	}
	var again []BumpDrop
	found := func(m Move) bool { return slices.Contains(in.Units, m.Group) }
	// the cards file in the order they start in
	slices.SortStableFunc(res.Units, func(a, b Move) int {
		switch {
		case found(a) == found(b):
			return 0
		case found(a):
			return -1
		}
		return 1
	})
	for _, m := range res.Units {
		listed[m.Group] = true
		o, ok := open[m.Group]
		if source == kernel.SourceBump {
			first, err := r.Seen.Listed(ctx, p.Name, m, res.Main[m.Group], now)
			if err != nil {
				return updateRun{}, fmt.Errorf("when the update first saw %s: %w", moveText(m), err)
			}
			if len(o.filed.With) > 0 {
				continue // the next version waits for the joint card's end
			}
			if !oldEnough(first, now) {
				aged, some := res.Aged[m.Group]
				fixes := func(v Move) bool { return reaches(v, in.Needs[m.Group], len(res.Packages[m.Group]) == 1) }
				switch _, drop := dropped(drops, aged); {
				case !found(m) && ok && (o.filed.Found != "" || o.filed.Move.To == m.To):
					continue // the card moves to a version as new, for the scan
				case !found(m) && !some:
					late := m
					late.Why = tooNew(first)
					did.waiting = append(did.waiting, late)
					continue
				case !found(m):
					m = aged
				case ok && o.filed.Move.Pins != "" && fixes(o.filed.Move):
					m = o.filed.Move
				case some && !drop && fixes(aged):
					m = aged
				}
			}
		}
		if d, was := dropped(drops, m); was {
			d.Move = m
			switch {
			case d.First != "" || ok && o.filed.Move.To != m.To:
				did.drops = append(did.drops, d)
			case !ok:
				again = append(again, d)
			}
			continue
		}
		if source == kernel.SourcePart {
			nights, err := r.Routines.PutOffs(ctx, p.Repository, m.Group)
			if err != nil {
				return updateRun{}, err
			}
			if nights > 0 {
				late := m
				late.Why = "put off " + textutil.Plural(nights, "time", "times") + ", since sessions or checks still ran"
				did.waiting = append(did.waiting, late)
			}
		}
		f, priority := BumpFiled{Routine: rt.Name, Run: n, Move: m}, 0
		if found(m) {
			f.Found, priority = in.Found, priorityFound
		}
		switch {
		case !ok:
			filed, err := r.fileBump(ctx, p, rt, f, source, priority)
			did.fail(m.name(), err)
			if filed {
				did.filed = append(did.filed, m)
			}
		case o.filed.Move.To != m.To:
			moved, err := r.retarget(ctx, p, rt, head, o, f, priority)
			did.fail(m.name(), err)
			if moved {
				did.moved = append(did.moved, m)
			}
		case priority > o.Priority && waits(o.Task):
			_, err := r.Routines.RetargetBump(ctx, o.ID, o.Objective, priority, []string{"queued"})
			did.fail(m.name(), err)
		}
	}
	for _, group := range slices.Sorted(maps.Keys(open)) {
		o, ok := open[group]
		if !ok || listed[group] {
			continue
		}
		closed, err := r.closeUnlisted(ctx, o.ID, head)
		did.fail(group, err)
		if closed {
			did.closed = append(did.closed, cases.ShownName(o.Task))
			maps.DeleteFunc(open, func(_ string, c openBump) bool { return c.ID == o.ID })
		}
	}
	if err := r.tryAgain(ctx, p, rt, n, source, again, &did); err != nil {
		return updateRun{}, err
	}
	return did, did.err()
}

// tryAgain files the second try of each version of again, which failed once and
// has no open card, and adds it to did. Units of pinned versions that dropped
// within jointWithin of each other get one card that moves them together. Any
// other version, and each one of a part, waits until the move of another unit
// merged after its drop. The mark that a version had its second try is the drop
// that this try writes (BumpDrop.First), so a card that ends for a cause outside
// it leaves the try to the next run.
func (r *Jobs) tryAgain(ctx context.Context, p kernel.Project, rt policy.Routine, n int, source string, again []BumpDrop, did *updateRun) error {
	slices.SortStableFunc(again, func(a, b BumpDrop) int { return a.At.Compare(b.At) })
	for len(again) > 0 {
		set := again[:1]
		for source == kernel.SourceBump && len(set) < len(again) && again[len(set)].At.Sub(again[0].At) <= jointWithin {
			set = again[:len(set)+1]
		}
		again = again[len(set):]
		f := BumpFiled{Routine: rt.Name, Run: n, Move: set[0].Move}
		note := ""
		if len(set) > 1 {
			for _, d := range set[1:] {
				f.With = append(f.With, d.Move)
			}
			f.Again = jointText(set)
		} else {
			since, ok, err := r.Routines.MovedSince(ctx, p.Repository, f.Move.Group, set[0].At)
			if err != nil {
				return err
			}
			if !ok || source == kernel.SourcePart && r.nodesRefuse(ctx, p, f.Move) {
				did.drops = append(did.drops, set[0])
				continue
			}
			word := "unit"
			if source == kernel.SourcePart {
				word = "part"
			}
			f.Again, note = againText(set[0], word, since), " (after the move of "+moveText(since)+")"
		}
		filed, err := r.fileBump(ctx, p, rt, f, source, 0)
		did.fail(unitNames(f.moves()), err)
		if filed {
			did.again = append(did.again, f.text()+note)
		}
	}
	return nil
}

// reaches reports whether move m brings each package of needs, "<package>
// <version>", to that version or a newer one. m's pins name a package's version
// in a line of the same form. Where none does, m.To is the version of the unit's
// single package, and of no package of more.
func reaches(m Move, needs []string, single bool) bool {
	return len(needs) > 0 && !slices.ContainsFunc(needs, func(need string) bool {
		pkg, fixed, _ := strings.Cut(need, " ")
		at := ""
		if single {
			at = m.To
		}
		for line := range strings.SplitSeq(m.Pins, "\n") {
			if f := strings.Fields(line); len(f) > 1 && f[0] == pkg {
				at = f[1]
			}
		}
		return !bump.Reaches(at, fixed)
	})
}

// priorityFound is the priority of the card of a unit the daily scan found
// a vulnerability in: it starts before the project's other update cards.
const priorityFound = 2

// openBumps are repository's open update cards that have not merged, by
// their unit.
func (r *Jobs) openBumps(ctx context.Context, repository string) (map[string]openBump, error) {
	cards, err := r.Store.BoardTasks(ctx, repository)
	if err != nil {
		return nil, err
	}
	out := map[string]openBump{}
	for _, c := range cards {
		if !kernel.IsUpdate(c.Source) || c.Status == "merged" {
			continue
		}
		f, err := r.bumpFiled(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		for _, m := range f.moves() {
			out[m.Group] = openBump{c.Task, f}
		}
	}
	return out, nil
}

// bumpTaskID is the ID of the update card that run n of routine on project
// files for unit: a second attempt of a filing finds the first one's card.
func bumpTaskID(project, routine string, n int, unit string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("bump\x00%s\x00%s\x00%d\x00%s", project, routine, n, unit)))
	return "t-" + hex.EncodeToString(sum[:6])
}

// fileBump files the update card of f, of source, with priority, with
// no pull request: its run makes the move at its start (BumpMove, PartOpen). It files
// nothing, false, when this run filed the card already.
func (r *Jobs) fileBump(ctx context.Context, p kernel.Project, rt policy.Routine, f BumpFiled, source string, priority int) (bool, error) {
	id := bumpTaskID(p.Name, rt.Name, f.Run, f.Move.Group)
	if _, ok, err := r.Store.Task(ctx, id); err != nil || ok {
		return false, err
	}
	if err := r.recordBumpFiled(ctx, p.Repository, id, f); err != nil {
		return false, err
	}
	b, objective := r.bumpFace(p.Repository, rt, f, source, "")
	_, _, err := factoryd.FileAgentTask(ctx, r.Store, r.Forgejo, r.Workflows, r.Timeline, p, b, []string{"routine"},
		kernel.Task{ID: id, RiskClass: "standard", BudgetEUR: r.Policy().Document.Budget.ClampBudget(0), Objective: objective, Source: source, Priority: priority})
	return err == nil, err
}

// retarget moves open card o to f's newer version of its unit, unless a
// session worked on it or it is making its move now, and reports whether it
// did. A queued card takes the new text alone. One in review takes the
// move's files too, committed on top of its branch, so its pull request
// stays and its run takes the new head through every gate. A branch that holds
// more than the factory's own move keeps its version.
func (r *Jobs) retarget(ctx context.Context, p kernel.Project, rt policy.Routine, head string, o openBump, f BumpFiled, priority int) (bool, error) {
	now, ok, err := r.Store.Task(ctx, o.ID)
	if err != nil || !ok {
		return false, err
	}
	o.Task = now
	f.Found = cmp.Or(f.Found, o.filed.Found)
	report := ""
	switch {
	case waits(o.Task):
	case o.Source == kernel.SourceBump && o.Status == "in-review" && o.PRNumber != 0 && o.Usage.Attempts == 0:
		l, err := r.updateLookup(ctx, p, head, []Move{f.Move})
		if err != nil || len(l.moves) == 0 || l.moves[0].To != f.Move.To {
			return false, err
		}
		// the lookup takes minutes, in which a session may have started
		t, _, err := r.Store.Task(ctx, o.ID)
		if err != nil || t.Status != "in-review" || t.Usage.Attempts > 0 {
			return false, err
		}
		if red, err := r.Store.TaskEventsOfKind(ctx, o.ID, kernel.EventBumpRed, 1); err != nil || len(red) > 0 {
			return false, err
		}
		fork, branch := r.Forgejo.Fork(p.Repo()), sessionfacts.TaskBranch(t)
		at, err := r.Forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, branch)
		if err != nil {
			return false, err
		}
		own, err := factoryd.OwnMove(ctx, r.Forgejo, r.Store, t, p.Repo(), at)
		if err != nil {
			return false, err
		}
		report = l.text()
		commit := at // of an earlier try that recorded nothing, unless own
		if own {
			if commit, err = r.commitMove(ctx, fork, branch, o.ID, moveTitle(f.Move), l); err != nil {
				return false, err
			}
		}
		if commit != "" {
			if alone, err := r.movesAlone(ctx, t, p.Repo(), commit, l); err != nil || !alone {
				return false, err
			}
		}
		f.Head = cmp.Or(commit, o.filed.Head)
	default:
		return false, nil
	}
	b, objective := r.bumpFace(p.Repository, rt, f, o.Source, report)
	ok, err = r.Routines.RetargetBump(ctx, o.ID, objective, priority, []string{"queued", "in-review"})
	if err != nil || !ok {
		return false, err
	}
	if o.PRNumber != 0 {
		title, body := factoryd.PullRequestText(objective, o.IssueNumber)
		if err := r.Forgejo.EditIssue(ctx, p.Repo().Owner, p.Repo().Name, o.PRNumber, title, body); err != nil {
			return false, err
		}
	}
	return true, r.writeBump(ctx, o.Task, f, b)
}

// movesAlone reports whether commit of update card t's branch holds move l and
// nothing else, on top of a head that holds the factory's own move alone: a push
// between the read of that head and the commit lies below it.
func (r *Jobs) movesAlone(ctx context.Context, t kernel.Task, repo kernel.Repo, commit string, l lookup) (bool, error) {
	fork := r.Forgejo.Fork(repo)
	parents, err := r.Forgejo.CommitParents(ctx, fork.Owner, fork.Name, commit)
	if err != nil || len(parents) != 1 {
		return false, err
	}
	if own, err := factoryd.OwnMove(ctx, r.Forgejo, r.Store, t, repo, parents[0]); err != nil || !own {
		return false, err
	}
	if left, err := r.Forgejo.FileChanges(ctx, fork, commit, l.want, l.gone); err != nil || len(left) > 0 {
		return false, err
	}
	trees := make([]map[string]forge.TreeEntry, 2)
	for i, at := range []string{parents[0], commit} {
		entries, err := r.Forgejo.TreeEntries(ctx, fork.Owner, fork.Name, at)
		if err != nil {
			return false, err
		}
		trees[i] = map[string]forge.TreeEntry{}
		for _, e := range entries {
			if e.Type != "tree" {
				trees[i][e.Path] = e
			}
		}
	}
	was, is := trees[0], trees[1]
	for path, e := range is {
		if _, moved := l.want[path]; e != was[path] && (!moved || e.Mode != cmp.Or(was[path].Mode, "100644")) {
			return false, nil
		}
	}
	for path := range was {
		if _, stays := is[path]; !stays && !slices.Contains(l.gone, path) {
			return false, nil
		}
	}
	return true, nil
}

// note is the run's note: what it filed, moved and closed, and the units
// that stay at their version, each with why.
func (u updateRun) note() string {
	var parts []string
	add := func(head string, lines []string) {
		if len(lines) > 0 {
			parts = append(parts, head+strings.Join(lines, ", "))
		}
	}
	if len(u.filed)+len(u.again)+len(u.moved)+len(u.closed) == 0 {
		parts = append(parts, "no new move")
	}
	add("filed ", bumpMovesText(u.filed))
	add("filed the second try of ", u.again)
	add("moved open cards to ", bumpMovesText(u.moved))
	add("closed, since the list names their unit no more: ", u.closed)
	var stay []string
	for _, d := range u.drops {
		stay = append(stay, moveText(d.Move)+" ("+d.why()+")")
	}
	for _, m := range u.kept {
		stay = append(stay, moveText(m)+" ("+m.Why+")")
	}
	add("not tried: ", stay)
	var late []string
	for _, m := range u.waiting {
		late = append(late, moveText(m)+" ("+m.Why+")")
	}
	add("not started yet: ", late)
	return strings.Join(parts, "; ")
}

// weekly is the report of the units that stay at their version, "" when
// there are none, under title, the routine's.
func (u updateRun) weekly(title string) string {
	if len(u.drops)+len(u.kept)+len(u.waiting) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s: the units that stay at their version. A unit is a set of pinned versions that move together.\n", messenger.NothingForYou, title)
	if len(u.drops) > 0 {
		b.WriteString("\nTried, and main keeps the old version. The update tries a version at most twice, then it waits for the next one:\n")
		for _, d := range u.drops {
			fmt.Fprintf(&b, "- %s: %s\n", moveText(d.Move), d.why())
		}
	}
	if len(u.kept) > 0 {
		b.WriteString("\nThe update could not make these moves. It tries them again each run:\n")
		for _, m := range u.kept {
			fmt.Fprintf(&b, "- %s: %s\n", moveText(m), m.Why)
		}
	}
	if len(u.waiting) > 0 {
		b.WriteString("\nThe update did not start these moves yet. It tries them again each run:\n")
		for _, m := range u.waiting {
			fmt.Fprintf(&b, "- %s: %s\n", moveText(m), m.Why)
		}
	}
	return strings.TrimSpace(b.String())
}

// bumpMovesText is each of moves as moveText names it.
func bumpMovesText(moves []Move) []string {
	out := make([]string, len(moves))
	for i, m := range moves {
		out[i] = moveText(m)
	}
	return out
}

// lookup is the update of a card's units with its copy into the store: their
// moves, none when there is nothing to move, those the list could not
// make, with why, the result, the files it changes and deletes, the copy's findings and the pins the store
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

// updateLookup runs p's update in the update pod over main's head for the units
// of moves alone: the list command, then the apply command. Its moves are the
// listed ones, each to the version its pins name, or to the newest with none. For
// the factory's own code repository, the factory's store copies what the update adds
// before any pull request starts the checks, and answers for each new
// pin. A unit moves only when the store holds the copy of each of its new
// pins: a pin the store lacks is refused, and the update runs again with
// it in UPDATE_REFUSED, which holds its unit. A copy that fails as a whole,
// or a store that still lacks a new pin after bumpRounds runs, moves
// nothing. An update that lists no unit of moves moves nothing, and one that lists
// some and changes no file keeps them.
func (r *Jobs) updateLookup(ctx context.Context, p kernel.Project, head string, moves []Move) (lookup, error) {
	run, err := r.updateRunOf(ctx, p, head)
	if err != nil {
		return lookup{}, err
	}
	run.Pins = map[string]string{}
	for _, m := range moves {
		run.Names = append(run.Names, m.Group)
		if m.Pins != "" {
			run.Pins[m.Group] = m.Pins
		}
	}
	main, err := r.storeInputs(ctx, run.Repo, head)
	if err != nil {
		return lookup{}, err
	}
	l := lookup{refused: map[string]string{}}
	for round := 1; ; round++ {
		run.Refused = l.refused
		if l.res, err = r.Upstream.Update(ctx, run); err != nil {
			return lookup{}, err
		}
		unasked := func(m Move) bool { return !slices.Contains(run.Names, m.Group) }
		l.moves, l.kept = slices.DeleteFunc(l.res.Units, unasked), slices.DeleteFunc(l.res.Kept, unasked)
		l.want, l.gone = l.res.Files, l.res.Gone
		if len(l.moves) > 0 && len(l.want)+len(l.gone) == 0 {
			// the list saw the move and the apply did not: its own lookup failed
			for _, m := range l.moves {
				m.Why = "the list command names the move, and the apply command changed no file"
				l.kept = append(l.kept, m)
			}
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

// updateRunOf is the run of p's update commands over main's head for every
// unit: main's factory/update.yaml, in p's default image. A main with no such
// file, or a broken one, is a terminal error with what to change.
func (r *Jobs) updateRunOf(ctx context.Context, p kernel.Project, head string) (UpdateRun, error) {
	if r.Upstream == nil {
		return UpdateRun{}, activityio.TerminalError("the update runs in the upstream pod, and this factoryd has none")
	}
	repo := p.Repo()
	raw, err := r.Forgejo.FileAt(ctx, repo.Owner, repo.Name, head, policy.UpdatePath)
	if errors.Is(err, kernel.ErrNotFound) {
		return UpdateRun{}, activityio.TerminalError("main %s of %s holds no %s, which names the update's list and apply commands and the hosts they reach: a pull request adds it, and the project's template brings one", textutil.ShortSHA(head), repo, policy.UpdatePath)
	}
	if err != nil {
		return UpdateRun{}, fmt.Errorf("main's %s: %w", policy.UpdatePath, err)
	}
	file, findings := policy.ParseUpdateFile(raw)
	if len(findings) > 0 {
		return UpdateRun{}, activityio.TerminalError("%s at main %s: %s", policy.UpdatePath, textutil.ShortSHA(head), strings.Join(findings, "; "))
	}
	image, _, err := r.TaskImage(ctx, kernel.Task{Repository: p.Repository})
	return UpdateRun{Repo: repo, URL: r.repoURL(repo), Commit: head, Image: image, File: file}, err
}

// updateList runs p's list command alone over main's head, with the versions
// the finder saw: no unit moves.
func (r *Jobs) updateList(ctx context.Context, p kernel.Project, head string, seen map[string][]SeenVersion) (UpdateResult, error) {
	run, err := r.updateRunOf(ctx, p, head)
	if err != nil {
		return UpdateResult{}, err
	}
	run.File.Apply, run.Seen = nil, seen
	return r.Upstream.Update(ctx, run)
}

// storeInputs are main's files at head the copy into the store reads:
// the lists, the inputs of the Go module and npm tarballs and the copy's
// scripts. They are nil for every repository but the factory's own code: the
// scripts run with a login that writes the store.
func (r *Jobs) storeInputs(ctx context.Context, repo kernel.Repo, head string) (map[string][]byte, error) {
	if repo != r.Code {
		return nil, nil
	}
	main := map[string][]byte{}
	for _, path := range slices.Concat(upstreamHeadFiles, upstreamScripts) {
		b, err := r.Forgejo.FileAt(ctx, repo.Owner, repo.Name, head, path)
		if err != nil {
			return nil, fmt.Errorf("main's %s: %w", path, err)
		}
		main[path] = b
	}
	return main, nil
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
	files := maps.Clone(main)
	for _, path := range upstreamHeadFiles {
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
// of main head holds and a human moves by the update round, each behind its
// newest version. It files none while the last one waits, nor within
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
		Why: "The update never moves a held line: the runner runs the checks of every move, and the other tools run outside the cluster. A human moves them.",
		Info: fmt.Sprintf("The update of main %s found newer versions of these held lines:\n- %s\n\n", textutil.ShortSHA(head), strings.Join(lines, "\n- ")) +
			"Start the update round with a local agent on the machine that runs the factory (skill `update-round`): it moves these lines. " +
			"The update files this card at most every 60 days.\n\n" + RoutineProvenanceLine(rt.Name, n),
		Happened: fmt.Sprintf("The update of main %s found newer versions of %s it holds.", textutil.ShortSHA(head), count),
		Choices:  factoryd.HumanWorkChoices(false),
	}
}
