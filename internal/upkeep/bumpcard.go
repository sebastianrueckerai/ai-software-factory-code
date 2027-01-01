package upkeep

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.temporal.io/sdk/activity"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// Move is one unit's move in an update: the unit's name as the project's
// list command prints it, and its version before and after, and for a
// move the list could not make, why it stays.
type Move struct {
	Group string `json:"group"`
	From  string `json:"from"`
	To    string `json:"to"`
	Why   string `json:"why,omitempty"`
	// Pins name the version To exactly, for the apply command alone
	// (UPDATE_PINS), "" where the project's list prints none.
	Pins string `json:"pins,omitempty"`
	// Version is the versions of a part's lines in the lists, which To does
	// not name where a reference is a digest alone.
	Version string `json:"version,omitempty"`
}

// BumpFiled is what an update card moves, its newest EventBumpFiled: the
// update routine and its run that wrote the card's text last, the unit's
// move, and what the daily scan found when it started that run. The card of
// a part's move adds whether the move can change stored data and whether it
// restarts the nodes. Head is the commit the factory pushed for the move: of a
// part's card the only one that merges, of a unit's card what its pull request is
// held to (gateresults.PolicyGate.OwnMove). With are the moves of the other
// units that a joint card moves together with Move, and Again is the card's
// text about its second try, "" for a first one.
type BumpFiled struct {
	Routine string
	Run     int
	Move    Move
	With    []Move `json:",omitempty"`
	Again   string `json:",omitempty"`
	Found   string `json:",omitempty"`
	Data    bool   `json:",omitempty"`
	Nodes   bool   `json:",omitempty"`
	Base    bool   `json:",omitempty"`
	Head    string `json:",omitempty"`
}

// moves are the moves of f's card, one for each unit.
func (f BumpFiled) moves() []Move { return append([]Move{f.Move}, f.With...) }

// BumpDrop is a unit's move that did not pass: the move, its last
// card's pull request, 0 for a card that opened none, the checks that were
// red after their one re-run, none for a card that closed for another
// cause, that cause when the reports name it, and when its card ended. Main
// keeps the unit's old version. The update tries the version once more while
// First is "": else both tries failed, First says why the first one did, and
// With names the units that the second one moved too.
type BumpDrop struct {
	Move
	PR     int64
	Checks []activityio.FailedCheck
	Why    string
	At     time.Time
	First  string
	With   string
}

// dropped is the drop of drops that holds move m's unit at m's version.
func dropped(drops []BumpDrop, m Move) (BumpDrop, bool) {
	i := slices.IndexFunc(drops, func(d BumpDrop) bool { return d.Group == m.Group && d.To == m.To })
	if i < 0 {
		return BumpDrop{}, false
	}
	return drops[i], true
}

// why says how d's card ended, and after two tries how each did.
func (d BumpDrop) why() string {
	if d.First == "" {
		return d.end()
	}
	second := "The second try: "
	if d.With != "" {
		second = "The second try moved it together with " + d.With + ", and none of them passed: "
	}
	return "it failed twice. The first try: " + strings.TrimSuffix(d.First, ".") + ". " + second + d.end()
}

// end says how d's last card ended.
func (d BumpDrop) end() string {
	switch {
	case strings.HasSuffix(d.Why, "."): // a part's: it tells its end too
		return d.Why
	case d.Why != "":
		return fmt.Sprintf("%s, so pull request #%d closed", d.Why, d.PR)
	case d.PR == 0:
		return "its card closed before it opened a pull request"
	case len(d.Checks) == 0:
		return fmt.Sprintf("its card closed without a merge, and pull request #%d says why", d.PR)
	}
	return fmt.Sprintf("it failed the checks %s in pull request #%d", taskflow.CheckNames(d.Checks), d.PR)
}

// newDigest says m keeps its version and takes a new digest, whose first
// digits follow the version in To.
func (m Move) newDigest() bool { return strings.HasPrefix(m.To, m.From+"@") }

// name is m's unit without its version, which a line of no group carries.
func (m Move) name() string {
	name, _ := strings.CutSuffix(m.Group, m.From)
	return cmp.Or(strings.TrimRight(name, " :"), m.Group)
}

// noVersion is what a title leaves out of a reference: a digest or a commit,
// short or whole, and a URL.
var noVersion = regexp.MustCompile(`https://\S+|[@-]?\b(?:sha256:)?[0-9a-f]{12,}\b`)

// versions are the distinct versions that refs, joined by commas, name, ""
// for digests alone.
func versions(refs string) string {
	var out []string
	for ref := range strings.SplitSeq(refs, ", ") {
		if v := noVersion.ReplaceAllString(ref, ""); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return strings.Join(out, ", ")
}

// moveTitle is the title of move m's card: its unit and its versions, or the
// count of its new references where nothing names a version. One longer than
// a card's title may be names the unit by the end of its path, and is then
// cut at a word.
func moveTitle(m Move) string {
	from, to := versions(m.From), cmp.Or(versions(m.To), versions(m.Version))
	if to == "" {
		to = textutil.Plural(strings.Count(m.To, ", ")+1, "new reference", "new references")
	}
	move := " to " + to
	switch from {
	case "":
	case to:
		move = " " + from + " to a new digest"
	default:
		move = " from " + from + move
	}
	title := "Move " + m.name() + move
	if utf8.RuneCountInString(title) > brief.TitleMax {
		title = "Move " + path.Base(m.name()) + move
	}
	return textutil.WordCut(title, brief.TitleMax)
}

// moveText is move m as a note names it.
func moveText(m Move) string {
	if m.To == "" {
		return strings.TrimSpace(m.name() + " " + m.From)
	}
	if m.newDigest() {
		return m.name() + " " + m.From + ": a new digest"
	}
	return m.name() + " " + m.From + " → " + m.To
}

// title is the title of f's card.
func (f BumpFiled) title() string {
	if len(f.With) == 0 {
		return moveTitle(f.Move)
	}
	return textutil.WordCut(fmt.Sprintf("Move %d units together: %s", len(f.With)+1, unitNames(f.moves())), brief.TitleMax)
}

func unitNames(moves []Move) string {
	names := make([]string, len(moves))
	for i, m := range moves {
		names[i] = m.name()
	}
	return textutil.AndList(names)
}

// text is the moves of f's card as the finder's note names them.
func (f BumpFiled) text() string {
	return strings.Join(bumpMovesText(f.moves()), " together with ")
}

// BumpText is the text of the update card of moves, one for each unit it
// moves, and of its pull request.
func BumpText(moves ...Move) string {
	m := moves[0]
	this, keeps := fmt.Sprintf("This card moves the unit %s from %s to %s.", m.name(), m.From, m.To), m.From
	if len(moves) > 1 {
		this, keeps = "This card moves these units at once:\n- "+strings.Join(bumpMovesText(moves), "\n- "), "the old version of each unit"
	}
	return "A unit is a set of pinned versions that move together. " + this + "\n\n" +
		"The factory makes the move when this card starts, from the main of that moment, and opens the pull request. The pull request merges when its checks pass. If an agent changed the code, it also needs a review and an approval. " +
		"A check that fails runs once more. When it fails again, an agent gets the log and changes the code, the tests or the build scripts until the checks pass with the new version. " +
		"The pin files hold the versions. They are the factory's, and a push that changes one is refused.\n\n" +
		"When the move does not pass, the factory closes this card, and main keeps " + keeps + "."
}

// againText is the text of the second try of the version that d dropped,
// after the move since of another unit, a part where word says so.
func againText(d BumpDrop, word string, since Move) string {
	return fmt.Sprintf("This is the second try of this version. The first try failed: %s. After that, another %s moved: %s. So the same version can pass now. "+
		"If this try fails too, the update does not try this version again.", strings.TrimSuffix(d.why(), "."), word, moveText(since))
}

// jointText is the text of the second try of the versions that drops
// dropped, on one card.
func jointText(drops []BumpDrop) string {
	lines := make([]string, len(drops))
	for i, d := range drops {
		lines[i] = moveText(d.Move) + ": " + d.why()
	}
	return "This is the second try of these versions. Each one failed on a card of its own:\n- " + strings.Join(lines, "\n- ") +
		"\n\nSome versions pass only together, so this card moves them at once. If this try fails too, the update does not try these versions again."
}

// PartText is the text of the card of the move m of a part of the cluster,
// data says that the move can change stored data, base that the part is of the
// base layer, and nodes that the move restarts the nodes.
func PartText(m Move, data, base, nodes bool) string {
	back := m.From + " back"
	if nodes {
		back = "the pin of " + m.From + " back"
	}
	s := fmt.Sprintf("A part is a piece of the cluster that moves as one. This card moves the part %s from %s to %s. "+
		"The factory opens the pull request, merges it and tests the cluster. When a test fails, the factory puts %s and closes this card.", m.Group, m.From, m.To, back)
	if data {
		s += "\n\nA revert alone may not undo this version."
	}
	if base {
		s += "\n\nThe rest of the cluster stands on this part."
	}
	if data || base {
		s += " Before the merge the factory starts no new session and no new check, and waits for the running ones. " +
			"Then it makes a backup of the database, of Forgejo's repositories and of etcd, the store of the cluster's own objects. Without that backup it does not merge."
	}
	if nodes {
		s += "\n\nThis move restarts the nodes. The job node-update moves one node after the other. After a failure it takes back at most the node that failed: every other node that runs " + m.To + " keeps it."
	}
	return s
}

// bumpFace is the brief and the objective of update card f of routine rt and
// of source, with report, what the move changes, "" before the move.
func (r *Jobs) bumpFace(repository string, rt policy.Routine, f BumpFiled, source, report string) (b brief.Text, objective string) {
	text := BumpText(f.moves()...)
	if source == kernel.SourcePart {
		text = PartText(f.Move, f.Data, f.Base, f.Nodes)
	}
	b = cases.SourceBriefs[source](cases.BriefFacts{Name: textutil.OneLine(f.title()), Of: rt.Name, Why: rt.Why})
	var parts []string
	for _, s := range []string{f.Found, text, f.Again, report} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	b.Body = r.untrusted(kernel.Task{Repository: repository}, strings.Join(parts, "\n\n"))
	objective = alerts.IssueObjective(b.Title, b.Body)
	b.Body += "\n\n" + RoutineProvenanceLine(rt.Name, f.Run)
	return b, objective
}

// recordBumpFiled records f as the EventBumpFiled of card id.
func (r *Jobs) recordBumpFiled(ctx context.Context, repository, id string, f BumpFiled) error {
	if r.Timeline == nil || r.Timeline.Events == nil {
		return errors.New("the update card's filing: this factoryd records no events")
	}
	_, err := r.Timeline.Events.Record(ctx, kernel.Event{Repository: repository, TaskID: id, Kind: kernel.EventBumpFiled, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
		Detail: map[string]any{"filed": f}})
	return err
}

// bumpFiled is what update card id moves.
func (r *Jobs) bumpFiled(ctx context.Context, id string) (BumpFiled, error) {
	var f BumpFiled
	ok, err := r.bumpEvent(ctx, id, kernel.EventBumpFiled, "filed", &f)
	if err == nil && !ok {
		err = activityio.TerminalError("update card %s records no move", id)
	}
	return f, err
}

// bumpEvent decodes key of update card id's newest event of kind into v, ok
// false when the card has none.
func (r *Jobs) bumpEvent(ctx context.Context, id, kind, key string, v any) (ok bool, err error) {
	events, err := r.Store.TaskEventsOfKind(ctx, id, kind, 1)
	if err != nil || len(events) == 0 {
		return false, err
	}
	raw, err := json.Marshal(events[0].Detail[key])
	if err == nil {
		err = json.Unmarshal(raw, v)
	}
	if err != nil {
		return false, fmt.Errorf("event %d %s: %s: %w", events[0].ID, kind, key, err)
	}
	return true, nil
}

// BumpMove makes the move of update card taskID on the current main, to the
// version its card names, or to the newest where the card names no pins: the
// update of its units alone with its copy into the store (updateLookup), one
// commit on the card's branch, cut from the main the update read, and the
// card's text of the version it moved to. Moved.Current says why there is
// nothing to move. The card has no pull request yet, so a second attempt
// cuts the branch again. A move that cannot be made is a terminal error
// with why. A joint card moves all of its units to the versions it names, or
// nothing.
func (r *Jobs) BumpMove(ctx context.Context, taskID string) (taskflow.BumpMoved, error) {
	defer beat(ctx)()
	t, ok, err := r.Store.Task(ctx, taskID)
	if err != nil || !ok {
		return taskflow.BumpMoved{}, cmp.Or(err, activityio.TerminalError("no update card %s", taskID))
	}
	f, err := r.bumpFiled(ctx, taskID)
	if err != nil {
		return taskflow.BumpMoved{}, err
	}
	p, ok, err := r.Store.ProjectByRepository(ctx, t.Repository)
	if err != nil || !ok {
		return taskflow.BumpMoved{}, cmp.Or(err, activityio.TerminalError("no project has the repository %s", t.Repository))
	}
	rt, ok := r.Policy().Routine(p.Name, f.Routine)
	if !ok {
		return taskflow.BumpMoved{}, activityio.TerminalError("the routine %s/%s, which filed this card, is no longer in the configuration", p.Name, f.Routine)
	}
	repo := p.Repo()
	head, err := r.Forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
	if err != nil {
		return taskflow.BumpMoved{}, fmt.Errorf("main's head: %w", err)
	}
	l, err := r.updateLookup(ctx, p, head, f.moves())
	if err != nil {
		return taskflow.BumpMoved{}, err
	}
	current := fmt.Sprintf("main %s has nothing left to move for %s", textutil.ShortSHA(head), unitNames(f.moves()))
	if len(l.moves) < len(f.moves()) {
		if len(l.kept)+len(l.refused) > 0 {
			return taskflow.BumpMoved{}, activityio.TerminalError("on main %s %s", textutil.ShortSHA(head), noMove(l.refused, l.findings, l.kept))
		}
		if len(l.moves) == 0 {
			return taskflow.BumpMoved{Current: current}, nil
		}
	}
	same := !slices.ContainsFunc(f.moves(), func(m Move) bool {
		return !slices.ContainsFunc(l.moves, func(now Move) bool { return now.Group == m.Group && now.To == m.To })
	})
	if len(f.With) > 0 && !same {
		return taskflow.BumpMoved{Current: fmt.Sprintf("the update's list at main %s no longer names every move of this card, so the factory moves none of them here. The update's next run files what is left", textutil.ShortSHA(head))}, nil
	}
	// a card without pins, whose list prints some, is of a factoryd that kept none
	if m := l.moves[0]; len(f.With) == 0 && f.Found == "" && f.Move.Pins == "" && (m.Pins != "" || m.To != f.Move.To) {
		now := time.Now()
		if first, err := r.Seen.Listed(ctx, p.Name, m, "", now); err != nil {
			return taskflow.BumpMoved{}, fmt.Errorf("when the update first saw %s: %w", moveText(m), err)
		} else if !oldEnough(first, now) {
			waits := fmt.Sprintf("its new version %s", m.To)
			if m.To != f.Move.To {
				waits = fmt.Sprintf("its maker replaced %s by %s, which", f.Move.To, m.To)
			}
			return taskflow.BumpMoved{Current: fmt.Sprintf("%s moves nothing now: %s waits until %s. The first run after that files a new card", m.name(), waits, alerts.Stamp(first.Add(versionAge)))}, nil
		}
	}
	f.Move, f.With = l.moves[0], l.moves[1:]
	if !same {
		f.Again = "" // of another version
	}
	b, objective := r.bumpFace(t.Repository, rt, f, kernel.SourceBump, l.text())
	branch := sessionfacts.TaskBranch(t)
	if err := r.cutBranch(ctx, repo, branch, head); err != nil {
		return taskflow.BumpMoved{}, err
	}
	if err := r.Store.SetTaskSHA(ctx, taskID, head); err != nil {
		return taskflow.BumpMoved{}, err
	}
	commit, err := r.commitMove(ctx, r.Forgejo.Fork(repo), branch, taskID, b.Title, l)
	if err != nil {
		return taskflow.BumpMoved{}, err
	}
	if commit == "" {
		return taskflow.BumpMoved{Current: current}, nil
	}
	if _, err := r.Routines.RetargetBump(ctx, taskID, objective, 0, []string{"running"}); err != nil {
		return taskflow.BumpMoved{}, err
	}
	f.Head = commit
	return taskflow.BumpMoved{Commit: commit}, r.writeBump(ctx, t, f, b)
}

// cutBranch cuts branch on the bot's fork of repo from commit head of main,
// again when it exists.
func (r *Jobs) cutBranch(ctx context.Context, repo kernel.Repo, branch, head string) error {
	fork := r.Forgejo.Fork(repo)
	if err := r.Forgejo.EnsureFork(ctx, repo); err != nil {
		return err
	}
	if err := r.Forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, branch); err != nil {
		return err
	}
	if err := r.Forgejo.SyncFork(ctx, fork); err != nil {
		return err
	}
	return r.Forgejo.CreateBranchAt(ctx, fork, branch, head)
}

// commitMove commits l's files on branch of fork as card taskID's and
// returns the commit, "" when the branch holds them already.
func (r *Jobs) commitMove(ctx context.Context, fork kernel.Repo, branch, taskID, title string, l lookup) (string, error) {
	changes, err := r.Forgejo.FileChanges(ctx, fork, branch, l.want, l.gone)
	if err != nil || len(changes) == 0 {
		return "", err
	}
	return r.Forgejo.CommitFiles(ctx, fork.Owner, fork.Name, branch, "", forge.Attribution{Role: "routine", Task: taskID}, title, changes)
}

// writeBump writes face b of update card t on its issue, then f, the move
// the card makes now, as its newest EventBumpFiled: a write that stops
// before the event leaves the old move, and the next run writes it again.
func (r *Jobs) writeBump(ctx context.Context, t kernel.Task, f BumpFiled, b brief.Text) error {
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return err
	}
	if err := r.Forgejo.EditIssue(ctx, repo.Owner, repo.Name, t.IssueNumber, b.Title, brief.IssueText(b)); err != nil {
		return err
	}
	return r.recordBumpFiled(ctx, t.Repository, t.ID, f)
}

// BumpRed records failed, the checks of update card taskID still red after
// their one re-run, as the card's EventBumpRed, once.
func (r *Jobs) BumpRed(ctx context.Context, taskID string, failed []activityio.FailedCheck) error {
	events, err := r.Store.TaskEventsOfKind(ctx, taskID, kernel.EventBumpRed, 1)
	if err != nil || len(events) > 0 {
		return err
	}
	return r.Timeline.WriteRow(ctx, taskID, kernel.EventBumpRed, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"red": failed})
}

// BumpDrop is the one place that decides whether each move of update card
// taskID, which ends without a merge, is dropped: own says the run ended the
// card for a cause of the move's own (taskRun.finish), and a close the
// factory marked as another cause's (kernel.EventBumpClosed) drops nothing. A
// second try's drop keeps why the first one failed, which ends the version.
func (r *Jobs) BumpDrop(ctx context.Context, taskID string, own bool) error {
	var closed factoryd.UpdateClose
	if _, err := r.bumpEvent(ctx, taskID, kernel.EventBumpClosed, "close", &closed); err != nil || !own || closed.Again {
		return err
	}
	t, ok, err := r.Store.Task(ctx, taskID)
	if err != nil || !ok {
		return err
	}
	f, err := r.bumpFiled(ctx, taskID)
	if err != nil {
		return err
	}
	p, ok, err := r.Store.ProjectByRepository(ctx, t.Repository)
	if err != nil || !ok {
		return err
	}
	drops, err := r.Routines.BumpDrops(ctx, p.Name, f.Routine)
	if err != nil {
		return err
	}
	d := BumpDrop{PR: t.PRNumber, Checks: []activityio.FailedCheck{}, Why: closed.Why, At: time.Now()}
	if _, err := r.bumpEvent(ctx, taskID, kernel.EventBumpRed, "red", &d.Checks); err != nil {
		return err
	}
	for i, m := range f.moves() {
		d.Move, d.First, d.With = m, "", ""
		if was, ok := dropped(drops, m); ok && f.Again != "" {
			// a second attempt of this step finds First written
			d.First, d.With = cmp.Or(was.First, was.end()), unitNames(slices.Delete(f.moves(), i, i+1))
		}
		if err := r.Routines.DropBump(ctx, p.Name, f.Routine, f.Run, d); err != nil {
			return err
		}
	}
	return nil
}

// closeUnlisted closes update card id, of whose units the list names one no more,
// when it still waits for its start, and leaves its move to a later run. It
// reports whether it closed it.
func (r *Jobs) closeUnlisted(ctx context.Context, id, head string) (bool, error) {
	t, ok, err := r.Store.Task(ctx, id)
	if err != nil || !ok || !waits(t) {
		return false, err
	}
	return true, factoryd.CloseUpdateCard(ctx, r.Store, r.Forgejo, r.Timeline, t,
		fmt.Sprintf("The update's list at main %s no longer names every move of this card. The factory closes this card. The update's next run files a card for each move that is left.", textutil.ShortSHA(head)), factoryd.UpdateClose{Again: true})
}

// beat records a heartbeat of ctx's activity now and at each
// activityio.HeartbeatEvery until stopped, so a factoryd that dies in a pod's
// run is noticed within the heartbeat timeout; outside an activity it does
// nothing.
func beat(ctx context.Context) (stop func()) {
	if !activity.IsActivity(ctx) {
		return func() {}
	}
	ctx, stop = context.WithCancel(ctx)
	activity.RecordHeartbeat(ctx)
	go func() {
		tick := time.NewTicker(activityio.HeartbeatEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				activity.RecordHeartbeat(ctx)
			}
		}
	}()
	return stop
}
