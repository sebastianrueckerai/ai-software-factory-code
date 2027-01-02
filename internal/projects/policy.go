package projects

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// PolicyStore holds the loaded configuration versions, the holds and the
// open cards' tracks.
type PolicyStore interface {
	// RecordPolicy stores tree under commit unless known and activates it.
	RecordPolicy(ctx context.Context, commit string, tree policy.Tree) (policy.Version, bool, error)
	// CurrentPolicy is the version in force, false when none was ever
	// loaded.
	CurrentPolicy(ctx context.Context) (policy.Version, bool, error)
	// SweepHolds books the holds whose caller never released them.
	SweepHolds(ctx context.Context) (int, error)
	// OpenCardsByTrack are the open agent cards with their tracks.
	OpenCardsByTrack(ctx context.Context) ([]OpenCard, error)
}

// OpenCard is an open agent card: the project its repository belongs to,
// its track, the process it follows and its issue.
type OpenCard struct {
	// Project is the project whose file names the card's repository,
	// Track the track the card sits on and Process the process the card
	// follows, its own or its project's.
	Project, Track, Process string
	// Issue is the card's issue number.
	Issue int64
}

// PolicyLoader turns commits of the configuration tree into versions: each
// new valid tree becomes an immutable row and the version in force; an
// invalid one is logged and raised (Rejected), and the previous version
// stays in force. A version must let the agent capability classes call
// every model of the ladder (LadderModels), else a task would be refused
// mid-run.
type PolicyLoader struct {
	// Source reads the configuration tree the loader watches.
	Source forge.ConfigSource
	// Store holds the loader's versions, holds and ledger.
	Store PolicyStore
	// LadderModels are the ladder's models every agent class must allow.
	LadderModels []string
	// Rejected raises a refused commit, once per commit: the loader asks
	// again at the next poll while it fails. nil: logged only.
	Rejected func(ctx context.Context, commit string, reason error, current policy.Version, loaded bool) error
	// Loaded settles a loaded head once (the open rejections close): the
	// loader asks again at the next poll while it fails. nil: nothing.
	Loaded func(ctx context.Context, v policy.Version) error
	// Wake runs once per loaded head, after Loaded (the cap waits learn of
	// the new version), why naming the version. A failure leaves the head
	// unsettled: both run again at the next poll. nil: nothing.
	Wake func(ctx context.Context, why string) error
	// ReadFailing raises readFailureStreak failed reads in a row, once a
	// streak. nil: logged only.
	ReadFailing func(ctx context.Context, err error) error

	mu      sync.Mutex     // guards every field below
	current policy.Version // the version in force
	loaded  bool           // whether a valid version was ever loaded
	seen    string         // the commit last handled, valid or not
	settled string         // the loaded commit Loaded and Wake last succeeded for
	refusal error          // why seen was refused, nil for a loaded commit
	failed  int            // failed reads in a row
	// held is the valid head open cards refused, its tree and the lines it
	// was refused with: judged again at each call without a second read
	held string
	// heldTree is the held head's tree, judged again without a second
	// read.
	heldTree policy.Tree
	// heldLines is the lines the held head was refused with.
	heldLines string
}

// readFailureStreak is how many failed reads in a row, polled every 30 s,
// raise an alert: about five minutes of a factory deaf to its
// configuration.
const readFailureStreak = 10

// readFailed counts a failed read and raises the streak once.
func (l *PolicyLoader) readFailed(ctx context.Context, what string, err error) error {
	log.Printf("config: %s: %v", what, err)
	l.mu.Lock()
	l.failed++
	raise := l.failed == readFailureStreak
	l.mu.Unlock()
	if raise && l.ReadFailing != nil {
		if rerr := l.ReadFailing(ctx, err); rerr != nil {
			log.Printf("config: raise %d failed reads: %v", readFailureStreak, rerr)
			l.mu.Lock()
			l.failed--
			l.mu.Unlock()
		}
	}
	return err
}

// Boot makes the stored current version current, then loads the head. It
// fails at every call while no valid version exists at all. The stored
// version is validated again: one written under an older schema or older
// profiles is not a valid version for this binary.
func (l *PolicyLoader) Boot(ctx context.Context) error {
	v, ok, err := l.Store.CurrentPolicy(ctx)
	if err != nil {
		return fmt.Errorf("read current policy: %w", err)
	}
	var stale error // why this binary refuses the stored version
	if ok {
		if stale = v.Validate(); stale == nil {
			stale = factoryd.CheckParsedTree(v.Tree, l.LadderModels)
		}
		if stale == nil {
			l.mu.Lock()
			l.current, l.loaded = v, true
			l.mu.Unlock()
		}
	}
	// judged by what is in force, not by Load's answer: a head Load refused
	// at an earlier boot answers nil at the next one
	err = l.Load(ctx)
	l.mu.Lock()
	loaded, cur, refusal := l.loaded, l.current, l.refusal
	l.mu.Unlock()
	switch {
	case loaded && stale != nil:
		log.Printf("config: this binary refuses the stored version %d (commit %s), so factoryd starts on the head, version %d (commit %s): %v", v.ID, v.Commit, cur.ID, cur.Commit, stale)
		return nil
	case loaded:
		return nil
	case refusal != nil:
		err = fmt.Errorf("this binary refuses the head of the configuration: %w. Correct the keys these lines name on main, and factoryd reads the head again when it starts", refusal)
	}
	if stale != nil {
		err = fmt.Errorf("%w; this binary refuses the stored version %d (commit %s) too: %w", err, v.ID, v.Commit, stale)
	}
	return fmt.Errorf("no valid configuration version: %w", err)
}

// Load reads the head commit and records its tree if the commit changed
// since the last call. It logs every failure itself; a failure to read is
// tried again at the next call, a refused tree is not, unless open cards on
// a track it drops refused it (CheckOpenTracks): that head's tree is kept and
// its cards read again at each call, logged and raised only when the lines
// change.
func (l *PolicyLoader) Load(ctx context.Context) error {
	head, err := l.Source.Head(ctx)
	if err != nil {
		return l.readFailed(ctx, "read the head", err)
	}
	l.mu.Lock()
	seen, cur, loaded := l.seen, l.current, l.loaded
	held, heldTree, heldLines := l.held, l.heldTree, l.heldLines
	l.failed = 0
	l.mu.Unlock()
	if head == seen {
		return l.settle(ctx, head)
	}
	var tree policy.Tree
	if head == held {
		tree = heldTree
	} else {
		files, err := l.Source.Files(ctx, head)
		if err != nil {
			return l.readFailed(ctx, "read commit "+head, err)
		}
		tree, err = factoryd.CheckTree(files, l.LadderModels)
		if err != nil {
			if l.reject(ctx, head, err, cur, loaded) {
				l.mu.Lock()
				l.seen, l.refusal = head, err
				l.mu.Unlock()
			}
			return err
		}
	}
	cards, err := l.Store.OpenCardsByTrack(ctx)
	if err != nil {
		log.Printf("config: commit %s: open cards per track: %v", head, err)
		return fmt.Errorf("open cards per track: %w", err)
	}
	if lines := CheckOpenTracks(tree, cards); len(lines) > 0 {
		err := errors.New(strings.Join(lines, "\n"))
		if head == held && err.Error() == heldLines {
			return err
		}
		if l.reject(ctx, head, err, cur, loaded) {
			l.mu.Lock()
			l.held, l.heldTree, l.heldLines = head, tree, err.Error()
			l.mu.Unlock()
		}
		return err
	}
	v, inserted, err := l.Store.RecordPolicy(ctx, head, tree)
	if err != nil {
		log.Printf("config: record commit %s: %v", head, err)
		return fmt.Errorf("record policy: %w", err)
	}
	l.mu.Lock()
	l.current, l.loaded, l.seen, l.refusal = v, true, head, nil
	l.held, l.heldTree, l.heldLines = "", policy.Tree{}, ""
	l.mu.Unlock()
	how := "loaded"
	if !inserted {
		how = "current (commit known)"
	}
	log.Printf("config: version %d %s, commit %s", v.ID, how, v.Commit)
	return l.settle(ctx, head)
}

// reject logs head refused for reason and raises it, and reports whether
// the raise took. A tree refused on its own is not judged again; one open
// cards refused is (Load keeps it as held).
func (l *PolicyLoader) reject(ctx context.Context, head string, reason error, cur policy.Version, loaded bool) bool {
	stays := "no version is current"
	if loaded {
		stays = fmt.Sprintf("version %d (commit %s) stays current", cur.ID, cur.Commit)
	}
	log.Printf("CONFIG REJECTED: commit %s: %v; %s", head, reason, stays)
	if l.Rejected != nil {
		if err := l.Rejected(ctx, head, reason, cur, loaded); err != nil {
			log.Printf("config: raise the rejection of commit %s: %v", head, err)
			return false
		}
	}
	return true
}

// settle runs Loaded and then Wake once for head when head is the version in
// force.
func (l *PolicyLoader) settle(ctx context.Context, head string) error {
	l.mu.Lock()
	cur, done := l.current, l.settled == head
	l.mu.Unlock()
	if done || cur.Commit != head {
		return nil
	}
	if l.Loaded != nil {
		if err := l.Loaded(ctx, cur); err != nil {
			log.Printf("config: settle commit %s: %v", head, err)
			return err
		}
	}
	if l.Wake != nil {
		if err := l.Wake(ctx, fmt.Sprintf("config: version %d loaded", cur.ID)); err != nil {
			log.Printf("config: wake the cap waits for commit %s: %v", head, err)
			return err
		}
	}
	l.mu.Lock()
	l.settled = head
	l.mu.Unlock()
	return nil
}

// Watch loads the head every interval.
func (l *PolicyLoader) Watch(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			l.Load(ctx) // #nosec G104 -- Load logs every failure itself
		}
	}
}

// Current is the version in force; Boot guarantees there is one.
func (l *PolicyLoader) Current() policy.Version {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.current
}

// Budget is the current version's budget block.
func (l *PolicyLoader) Budget() policy.Budget { return l.Current().Document.Budget }

// CheckProjectFile judges a new project's file the loader's way before the
// console files it (stage11-design.md section 5): files is the tree at
// infra's head, file becomes projects/<name>.yaml, and CheckChange judges.
func CheckProjectFile(files map[string][]byte, name string, file []byte, ladder []string) error {
	path := policy.ProjectFile(name)
	if _, ok := files[path]; ok {
		return fmt.Errorf("%s: the file exists at infra's head: the project is there already", path)
	}
	return factoryd.CheckChange(files, map[string][]byte{path: file}, ladder)
}

// CheckOpenTracks is the loader's one judgement the tree alone cannot make
// (D1, D1b): no open card may sit on a track that the process its project
// follows in tree lacks. One line per project and track, on the process
// file when the card's own process lost the track, else on the project
// file.
func CheckOpenTracks(tree policy.Tree, cards []OpenCard) []string {
	type key struct {
		project, track, process string
		moved                   bool
	}
	held := map[key][]int64{}
	for _, c := range cards {
		pc, ok := tree.Projects[c.Project]
		if !ok || pc.Process == "" {
			continue
		}
		if _, ok := tree.Processes[pc.Process].Tracks.Track(c.Track); ok {
			continue
		}
		k := key{c.Project, c.Track, pc.Process, c.Process != "" && c.Process != pc.Process}
		held[k] = append(held[k], c.Issue)
	}
	var lines []string
	for k, issues := range held {
		slices.Sort(issues)
		count := fmt.Sprintf("%d open card", len(issues))
		if len(issues) > 1 {
			count += "s"
		}
		if k.moved {
			lines = append(lines, fmt.Sprintf("%s: process %s has no track %s, which holds %s of project %s (%s); close them first",
				policy.ProjectFile(k.project), k.process, k.track, count, k.project, factoryd.IssueRefs(issues)))
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: tracks: track %s is gone from process %s, which project %s follows: it holds %s (%s); close them first",
			policy.ProcessFile(k.process), k.track, k.process, k.project, count, factoryd.IssueRefs(issues)))
	}
	slices.Sort(lines)
	return lines
}

// SweepLoop books expired holds every interval until ctx ends.
func SweepLoop(ctx context.Context, store PolicyStore, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			n, err := store.SweepHolds(ctx)
			if err != nil {
				log.Printf("sweep holds: %v", err)
			}
			if n > 0 {
				log.Printf("sweep holds: booked %d expired holds at their full amount", n)
			}
		}
	}
}

// the PGStore side of PolicyStore

var _ PolicyStore = (*Store)(nil)

// ConfigBook is what the configuration alarm keeps: the human task and
// one alerts row per refused commit.
type ConfigBook interface {
	// CreateTask stores t, the human-lane task of a refused commit.
	CreateTask(ctx context.Context, t kernel.Task) error
	// ListTasksByStatus lists the tasks of one status, the open
	// rejections among waiting-human.
	ListTasksByStatus(ctx context.Context, status string) ([]kernel.Task, error)
	// TransitionTask moves task id to status to, from one of from.
	TransitionTask(ctx context.Context, id string, from []string, to string) error
	// InsertAlert stores a, answered with its id.
	InsertAlert(ctx context.Context, a alerts.Alert) (int64, error)
	// AlertByFingerprint is the alert of kind and fingerprint, false when
	// none was raised yet.
	AlertByFingerprint(ctx context.Context, kind, fingerprint string) (alerts.Alert, bool, error)
	// SetAlertTask links alert id to task taskID, detail added to its
	// detail.
	SetAlertTask(ctx context.Context, id int64, taskID string, detail map[string]any) error
	// ResolveAlert judges alert id of kind with verdict by, detail added
	// to its detail.
	ResolveAlert(ctx context.Context, id int64, kind, verdict, by string, detail map[string]any) error
	// InsertIntakeEvent records e, answered with its id.
	InsertIntakeEvent(ctx context.Context, e kernel.IntakeEvent) (int64, error)
	CreateHumanCard(ctx context.Context, t kernel.Task, ask cases.HumanAsk) (kernel.Task, bool, error)
	// IntakeEvents are task taskID's intake events, oldest first.
	IntakeEvents(ctx context.Context, taskID string) ([]kernel.IntakeEvent, error)
	// ConfirmFactoryClose confirms task taskID's factory-close intake
	// event of comment issue.
	ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error
	factoryd.ProjectLookup
	factoryd.TaskReader
}

// ConfigAlarm raises a refused commit of the configuration tree:
// a human-lane issue on the tree's repository and an alerts row of
// kind config_rejected, once per commit.
type ConfigAlarm struct {
	// Store keeps the alarm's tasks and alerts.
	Store ConfigBook
	// Forgejo files the issues a refused commit raises.
	Forgejo *forge.Forgejo
	// Repo holds the tree in directory Dir.
	Repo kernel.Repo
	// Dir is the tree's directory in Repo, what the issues link to.
	Dir string
	// Metrics counts the outcome of the tasks Resolve ends; nil counts none.
	Metrics *telemetry.Metrics
	// Timeline records the card's card_created and its ask; nil records none.
	Timeline *factoryd.Timeline
}

// ConfigStays is what a rejected configuration leaves in force: current,
// when one is loaded.
func ConfigStays(current policy.Version, loaded bool) string {
	if !loaded {
		return "No version is current: factoryd cannot run tasks until a valid commit lands."
	}
	return fmt.Sprintf("Version %d (commit %s) stays current.", current.ID, current.Commit)
}

// Raise is PolicyLoader.Rejected. The alerts row, the dedupe key, is
// written first and linked to the task once the issue is filed, so a
// failed filing is tried again without a second issue.
func (a *ConfigAlarm) Raise(ctx context.Context, commit string, reason error, current policy.Version, loaded bool) error {
	row, ok, err := a.Store.AlertByFingerprint(ctx, alerts.AlertConfigRejected, commit)
	if err != nil || row.TaskID != "" {
		return err
	}
	if !ok {
		if row.ID, err = a.Store.InsertAlert(ctx, alerts.Alert{Kind: alerts.AlertConfigRejected, Source: "loader", Fingerprint: commit,
			Detail: map[string]any{"commit": commit, "repository": a.Repo.String(), "reason": reason.Error(), "current": current.ID}}); err != nil {
			return err
		}
	}
	short := commit[:min(10, len(commit))]
	stays := ConfigStays(current, loaded)
	link := fmt.Sprintf("%s/%s/src/commit/%s/%s", a.Forgejo.PublicURL, a.Repo, commit, a.Dir)
	id, err := factoryd.FilingID(ctx, a.Store, "config rejected", commit)
	if err != nil {
		return err
	}
	t, err := factoryd.EscalateToHuman(ctx, a.Store, a.Forgejo, a.Repo, factoryd.ConfigRejectedQuestion(a.Dir, short, link, stays, reason.Error()), "factoryd", kernel.Task{
		ID: id, SHA: commit, Source: kernel.SourceConfig,
	})
	if err != nil {
		return err
	}
	return a.Store.SetAlertTask(ctx, row.ID, t.ID, map[string]any{"issue": t.IssueNumber})
}

// ReadFailing is PolicyLoader.ReadFailing: an alerts row, judged real,
// without an issue, since what fails may be the way to Forgejo.
func (a *ConfigAlarm) ReadFailing(ctx context.Context, err error) error {
	_, ierr := a.Store.InsertAlert(ctx, alerts.Alert{Kind: alerts.AlertConfigRejected, Source: "read", Verdict: alerts.VerdictReal, ResolvedBy: "factoryd",
		Detail: map[string]any{"repository": a.Repo.String(), "error": err.Error(), "failed_reads": readFailureStreak}})
	return ierr
}

// Resolve is PolicyLoader.Loaded: a valid commit loaded. Every open
// rejection is fixed: each issue gets a comment naming the commit and is
// closed as the bot, its task ends done, and its alert is judged real.
func (a *ConfigAlarm) Resolve(ctx context.Context, v policy.Version) error {
	var open []kernel.Task
	for _, status := range cases.HumanCardWaits {
		waiting, err := a.Store.ListTasksByStatus(ctx, status)
		if err != nil {
			return err
		}
		open = append(open, waiting...)
	}
	for _, t := range open {
		if t.Source != kernel.SourceConfig || t.Repository != a.Repo.String() {
			continue
		}
		row, ok, err := a.Store.AlertByFingerprint(ctx, alerts.AlertConfigRejected, t.SHA)
		if err != nil {
			return err
		}
		if ok && row.Verdict == "" {
			if err := a.Store.ResolveAlert(ctx, row.ID, alerts.AlertConfigRejected, alerts.VerdictReal, "factoryd", map[string]any{"fixed_by": v.Commit}); err != nil {
				return err
			}
		}
		msg := fmt.Sprintf("The factory loaded commit %s as version %d, so this rejection is resolved.", textutil.ShortSHA(v.Commit), v.ID)
		if err := a.Timeline.WithdrawAsk(ctx, t, msg, nil); err != nil {
			return err
		}
		if err := factoryd.CloseIssueAsFactory(ctx, a.Store, a.Forgejo, t, msg); err != nil {
			return err
		}
		if err := a.Store.TransitionTask(ctx, t.ID, cases.HumanCardWaits, "done"); err != nil {
			return err
		}
		factoryd.CountOutcome(ctx, a.Metrics, a.Store, t, "done")
		log.Printf("config: commit %s ended card %s of rejected commit %s, done", v.Commit, cases.CardIssueOrID(kernel.Event{TaskID: t.ID}, t), t.SHA)
	}
	return nil
}
