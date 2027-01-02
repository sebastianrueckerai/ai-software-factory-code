// Package chain watches main after a merge and runs the checks of every
// pull request: the chain poller that reads main's CI runs into one
// verdict per head, files and closes the repair of a red head and asks
// about a stalled one, the CI spawner with the runner pods and the build
// machines it starts, and the runs a sweep reads. It sits on top of the
// run engine (internal/factoryd) and imports it; the engine never
// imports it.
package chain

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// ChainStore is the chain's rows — what the poller reads and writes of
// chain_runs, the covered merged cards among them, the head row's stall
// ladder — and the repair and stall cards its head files.
type ChainStore interface {
	ChainHead(ctx context.Context, repository string) (int64, error)
	ChainCovered(ctx context.Context, repository string) (map[string]int64, error)
	MergedCardCommits(ctx context.Context, repository string, shas []string) (map[string][]int64, error)
	UncarriedMerged(ctx context.Context, repository string) ([]kernel.Task, error)
	RecordChainRun(ctx context.Context, repository string, pr int64, sha string, run, index int64, status string) error
	RecordChainHead(ctx context.Context, repository, sha string, run, index int64, status string) error
	ChainGreen(ctx context.Context, repository string) (int64, error)
	RecordChainGreen(ctx context.Context, repository, sha string, run, index int64) error
	UnmappedChainRuns(ctx context.Context) (map[string][]int64, error)
	SetChainRunIndex(ctx context.Context, repository string, runID, index int64) error
	UnsettledChainCommits(ctx context.Context, repository string, shas []string) (map[string]bool, error)
	RefreshChainStatus(ctx context.Context, repository, sha, status string) error
	RecordChainStall(ctx context.Context, repository, sha string) error
	ChainHeadSince(ctx context.Context, repository, sha string) (time.Time, bool, error)
	factoryd.AgentCardStore
	ChainCard(ctx context.Context, repository, source string) (kernel.Task, bool, error)
	ChainLadder(ctx context.Context, repository, sha string) (factoryd.ChainLadder, error)
	factoryd.CIFacts
	InsertIntakeEvent(ctx context.Context, e kernel.IntakeEvent) (int64, error)
	CreateHumanCard(ctx context.Context, t kernel.Task, ask cases.HumanAsk) (kernel.Task, bool, error)
	ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error
	IntakeEvents(ctx context.Context, taskID string) ([]kernel.IntakeEvent, error)
	ChainCarriedIssues(ctx context.Context, repository, sha string) ([]int64, error)
	ChainHeldIssues(ctx context.Context, repository string) ([]int64, error)
	HeldPlanCards(ctx context.Context, repository string) ([]kernel.Task, error)
	PlanRevision(ctx context.Context, id string, n int) (plans.PlanRevision, bool, error)
	InsertAlert(ctx context.Context, a alerts.Alert) (int64, error)
	ResolveChainAlerts(ctx context.Context, repository string) error
	ResolveChainUncarried(ctx context.Context, repository string, standing []string) error
}

// ChainProjects is the project list the poller serves.
type ChainProjects interface {
	Projects(ctx context.Context) ([]kernel.Project, error)
}

// chainModeNone turns a repository's chain recording off by its file.
const chainModeNone = "none"

// chainComplaint names why a project file's chain block cannot run — a
// mode the poller does not know (a typo), a negative stall. "" when the
// block is usable.
func chainComplaint(c policy.ChainConfig) string {
	if c.Mode != "" && c.Mode != policy.ChainModeRun && c.Mode != chainModeNone {
		return fmt.Sprintf("chain mode %q is neither run nor none", c.Mode)
	}
	if c.Stall < 0 {
		return fmt.Sprintf("chain stall %s is negative", c.Stall)
	}
	return ""
}

// headKey is one repository's head row, followed between polls.
type headKey struct {
	repository, sha string
}

// chainEpisode is what a head row's watch holds between polls: when its
// pending was first seen, and whether its stall already fired.
type chainEpisode struct {
	since   time.Time
	stalled bool
}

// ChainPoller records the CI chain of every run-mode repository (roadmap
// 297): the card's deploy fact, read from the chain itself, for any
// project — the roll stays the factory's own repository's engine and
// writes none of it. Each poll reads the repository's newest main push
// runs, maps the pull requests each new run carries (the compare against
// the run before it), moves the rows of runs that concluded to their
// final status, and writes the head row: the newest run's commit,
// carrying the AND of every push run on that commit and every required
// context of the repository's file, so a fast green run never greens a
// red one and a required context the commit does not carry holds the
// head pending; then every merged card a green run covers ends through
// End. A red push run of main is RedMain's. A required context that is red
// on a head whose runs are green is the deploy's: repair files the one repair
// card per repository for it, never for the factory's own, whose roll task
// owns it. A repair card that finds nothing to change hands the head to a
// human. A red run the platform took down — a runner pod's death naming a
// platform cause — runs its red jobs again first, with no card. A head
// pending past the project's stall bound is operational: the stall
// ladder asks a person on one stall card per repository, the factory's
// own included. A repository without
// a workflow degrades to none for itself; a chain block the poller
// cannot read leaves its repository unrecorded.
type ChainPoller struct {
	Forgejo  *forge.Forgejo
	Store    ChainStore
	Projects ChainProjects
	// Policy is the version in force: the repository's project file
	// carries its chain block; a repository no file names runs the
	// default.
	Policy func() policy.Version
	// Workflows starts the repair card a red head files.
	Workflows factoryd.Workflows
	// End ends merged card taskID done, covered by green run run: the
	// runner's EndCovered, through the one function that ends a task.
	End func(ctx context.Context, taskID string, run int64) error
	// Timeline records the events of the cards the poller files; nil
	// records none.
	Timeline *factoryd.Timeline
	// RedMain judges a project's main off its newest push runs and its head
	// commit, and repairs a red one (roll.MainFix.Judge). read is
	// runAgain on one run.
	RedMain func(ctx context.Context, proj kernel.Project, runs []forge.ActionRun, head string, read func(context.Context, forge.ActionRun) (bool, map[int64]factoryd.JobEnd)) error
	// EndRedMain ends the pause of a red main that no poll can judge any more,
	// since the project is not served, why says (roll.MainFix.End).
	EndRedMain func(ctx context.Context, proj kernel.Project, why string) error
	// Own is the factory's own repository: a red required context there files
	// no repair card, since the roll task owns a red roll.
	Own kernel.Repo
	// Rollout probes the dependencies that a red run's one re-run waits for;
	// nil waits for none.
	Rollout *factoryd.RolloutChecks
	// Now reads the clock the stall watchdog arms itself on.
	Now  func() time.Time
	Poll time.Duration

	superseded map[string]bool              // repository, commit, test context -> whether the run's tests were skipped
	ranges     map[[3]string][]string       // repository, base, head -> the commits of that compare
	tested     map[[2]string]string         // repository, commit -> the commit whose run stands for it (TestedCommit)
	watched    map[string]bool              // repository -> true once its pushes run a workflow
	noted      map[string]bool              // the chain-block complaints logged, once each
	failed     map[string]string            // repository -> the failure it last logged
	episodes   map[headKey]chainEpisode     // the head rows watched between polls
	ends       map[string]map[string]string // repository -> covered card -> the end failure it last logged
	woken      map[string]bool              // the held cards already woken on a landed companion pin
	rerunMu    sync.Mutex                   // held by runAgain, which a part's judgment calls beside the poll; guards judged
	judged     map[string]judgedRun         // by repository, run and attempt

	pollMu sync.Mutex
	polled map[string]time.Time // repository -> its last successful tick, read by the poll age gauge

	nudgeMu sync.Mutex
	nudged  map[string]bool // the repositories with a nudge pending
	wake    chan struct{}
}

// Run polls until ctx ends. A failed poll logs once until it recovers.
// A nudge ticks its repository at once, in this same goroutine: the
// caches below never see two ticks.
func (p *ChainPoller) Run(ctx context.Context) {
	p.once()
	// a stopped poller reports no age: a factoryd handing over its work at
	// a roll would report a growing one until it exits
	defer func() {
		p.pollMu.Lock()
		clear(p.polled)
		p.pollMu.Unlock()
	}()
	wake := p.wakeChan()
	if err := p.backfillRunIndexes(ctx); err != nil {
		log.Printf("chain poller: backfill the forge's run numbers: %v", err)
	}
	ticker := time.NewTicker(p.Poll)
	defer ticker.Stop()
	var last string
	report := func(err error) {
		if err != nil && err.Error() != last {
			log.Printf("chain poller: %v", err)
			last = err.Error()
		} else if err == nil {
			last = ""
		}
	}
	report(p.Tick(ctx))
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			report(p.Tick(ctx))
		case <-wake:
			for _, repository := range p.takeNudges() {
				report(p.tickRepository(ctx, repository))
			}
		}
	}
}

// Nudge asks the poller to tick repository now: the run webhook's
// message that a run changed. The poll stays the source of facts; a nudge
// only advances the next tick. It never blocks, and a nudge while one is
// pending for the repository is dropped.
func (p *ChainPoller) Nudge(repository string) {
	wake := p.wakeChan()
	p.nudgeMu.Lock()
	if p.nudged == nil {
		p.nudged = map[string]bool{}
	}
	p.nudged[repository] = true
	p.nudgeMu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (p *ChainPoller) wakeChan() chan struct{} {
	p.nudgeMu.Lock()
	defer p.nudgeMu.Unlock()
	if p.wake == nil {
		p.wake = make(chan struct{}, 1)
	}
	return p.wake
}

func (p *ChainPoller) takeNudges() []string {
	p.nudgeMu.Lock()
	defer p.nudgeMu.Unlock()
	out := slices.Sorted(maps.Keys(p.nudged))
	clear(p.nudged)
	return out
}

// once initialises the maps a pass keeps between polls.
func (p *ChainPoller) once() {
	if p.watched == nil {
		p.watched, p.noted, p.failed, p.episodes = map[string]bool{}, map[string]bool{}, map[string]string{}, map[headKey]chainEpisode{}
		p.ranges = map[[3]string][]string{}
		p.tested = map[[2]string]string{}
		p.superseded = map[string]bool{}
		p.pollMu.Lock()
		p.polled = map[string]time.Time{}
		p.pollMu.Unlock()
		p.ends = map[string]map[string]string{}
		p.woken = map[string]bool{}
	}
}

// Tick polls every active project's chain once; one repository's failure
// logs and stops no other's. A project that is not active keeps no pause of a
// red main.
func (p *ChainPoller) Tick(ctx context.Context) error {
	p.once()
	projects, err := p.Projects.Projects(ctx)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, proj := range projects {
		if !proj.Active() {
			p.outcome(proj.Repository, p.EndRedMain(ctx, proj, "the project has no file in the configuration, or its registration has not run"))
			continue
		}
		seen[proj.Repository] = true
		p.tickProject(ctx, proj)
	}
	p.pollMu.Lock()
	maps.DeleteFunc(p.polled, func(repository string, _ time.Time) bool { return !seen[repository] })
	p.pollMu.Unlock()
	return nil
}

// tickRepository polls repository's chain once, the way Tick does; a
// repository no active project names is ignored.
func (p *ChainPoller) tickRepository(ctx context.Context, repository string) error {
	p.once()
	projects, err := p.Projects.Projects(ctx)
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(projects, func(proj kernel.Project) bool { return proj.Active() && proj.Repository == repository }); i >= 0 {
		p.tickProject(ctx, projects[i])
	}
	return nil
}

func (p *ChainPoller) tickProject(ctx context.Context, proj kernel.Project) {
	p.polledSince(proj.Repository)
	if p.outcome(proj.Repository, p.project(ctx, proj)) {
		p.polledNow(proj.Repository)
	}
}

// outcome logs a repository's failure once until it recovers, and answers whether
// there was none: it stops no other's poll.
func (p *ChainPoller) outcome(repository string, err error) bool {
	if err == nil {
		delete(p.failed, repository)
		return true
	}
	if p.failed[repository] != err.Error() {
		log.Printf("chain poller: %s: %v", repository, err)
	}
	p.failed[repository] = err.Error()
	return false
}

// polledSince starts a repository's poll age at its first sight, so a
// repository whose every tick fails still ages.
func (p *ChainPoller) polledSince(repository string) {
	p.pollMu.Lock()
	defer p.pollMu.Unlock()
	if _, ok := p.polled[repository]; !ok {
		p.polled[repository] = p.now()
	}
}

func (p *ChainPoller) polledNow(repository string) {
	p.pollMu.Lock()
	defer p.pollMu.Unlock()
	p.polled[repository] = p.now()
}

// project serves one repository: its file's chain block read, its
// workflow list watched, its chain recorded and the merged cards that
// recording covers ended. A repository not served keeps no pause of a red
// main. The merged cards the chain still does not carry
// are watched whether the repository is served or recording fails.
func (p *ChainPoller) project(ctx context.Context, proj kernel.Project) error {
	unserved, chain, err := p.serves(ctx, proj)
	var cards uncarriedCards
	switch {
	case err != nil:
	case unserved != "":
		err = p.EndRedMain(ctx, proj, unserved)
	default:
		if err = p.record(ctx, proj, chain, &cards); err == nil {
			p.reconcile(ctx, proj.Repository)
		}
	}
	p.uncarried(ctx, proj.Repository, cmp.Or(chain.Stall, policy.DefaultChainStall), &cards)
	p.companions(ctx, proj)
	return err
}

// companions wakes the plan cards the project's repository holds at their
// approval on a companion pin: every pin the card
// carries is read live through the factory-config token, and a card whose
// pins all read met is signalled companion_landed once — the gates read
// again and the card merges or holds on what they see. A companion read
// that fails counts as unmet: the card's own gate names the unread
// companion, which is where it shows. A plan card that cannot be read is
// skipped, its pins unknown, and the next tick reads again; a wake whose
// signal fails is tried again on the next tick, for the card is only
// woken once Temporal takes the signal.
func (p *ChainPoller) companions(ctx context.Context, proj kernel.Project) {
	if len(proj.Companions) == 0 {
		return
	}
	cards, err := p.Store.HeldPlanCards(ctx, proj.Repository)
	if err != nil {
		log.Printf("chain poller: %s: held plan cards: %v", proj.Repository, err)
		return
	}
	token := p.Forgejo.Seeded[policy.SecretConfig]
	for _, card := range cards {
		if p.woken[card.ID] {
			continue
		}
		pins, err := factoryd.CardCompanions(ctx, p.Store, card)
		if err != nil {
			continue
		}
		met := true
		for _, pin := range pins {
			owner, name, _ := strings.Cut(pin.Repository, "/")
			at, _, err := p.Forgejo.MainAtLeast(ctx, token, kernel.Repo{Owner: owner, Name: name}, pin.At)
			if err != nil || !at {
				met = false
				break
			}
		}
		if !met {
			continue
		}
		if err := p.Workflows.Signal(ctx, card.ID, stepnames.SignalCompanionLanded, activityio.TaskSignal{}); err != nil {
			log.Printf("chain poller: %s: wake %s on a landed companion: %v", proj.Repository, card.ID, err)
			continue
		}
		p.woken[card.ID] = true
	}
}

// uncarriedCards is a tick's one read of a repository's merged cards
// without a carry row: the late mapping takes from it the cards it gives
// a row, and the alert watches what is left.
type uncarriedCards struct {
	cards  []kernel.Task
	loaded bool
}

func (u *uncarriedCards) load(ctx context.Context, store ChainStore, repository string) error {
	if u.loaded {
		return nil
	}
	cards, err := store.UncarriedMerged(ctx, repository)
	if err != nil {
		return err
	}
	u.cards, u.loaded = cards, true
	return nil
}

// uncarried raises chain_uncarried for every merged card of repository
// still without a carry row a stall bound after its merge — no row, no
// run in sight: a repository not served, a token that cannot read it, a
// run that never came — and resolves the alert of a card that gained a
// row or left merged. The alert's own key holds it to one open row per
// card.
func (p *ChainPoller) uncarried(ctx context.Context, repository string, bound time.Duration, read *uncarriedCards) {
	if err := read.load(ctx, p.Store, repository); err != nil {
		log.Printf("chain poller: %s: uncarried cards: %v", repository, err)
		return
	}
	standing := []string{}
	for _, c := range read.cards {
		since := *c.FinishedAt
		if p.now().Sub(since) <= bound {
			continue
		}
		fingerprint := repository + " " + c.ID
		standing = append(standing, fingerprint)
		if _, err := p.Store.InsertAlert(ctx, alerts.Alert{Kind: alerts.AlertChainUncarried, Source: repository, Fingerprint: fingerprint,
			Detail: map[string]any{"card": c.ID, "since": since}}); err != nil {
			log.Printf("chain poller: %s: raise %s for %s: %v", repository, alerts.AlertChainUncarried, c.ID, err)
		}
	}
	if err := p.Store.ResolveChainUncarried(ctx, repository, standing); err != nil {
		log.Printf("chain poller: %s: resolve %s: %v", repository, alerts.AlertChainUncarried, err)
	}
}

// reconcile ends every merged card of repository a green run covers, on
// every tick, so a card that reached merged after its green run was
// recorded ends all the same. End on a card already done is a no-op; a
// failed end leaves the card merged for the next tick and logs once
// until the card ends or its End succeeds.
func (p *ChainPoller) reconcile(ctx context.Context, repository string) {
	covered, err := p.Store.ChainCovered(ctx, repository)
	if err != nil {
		log.Printf("chain poller: %s: covered cards: %v", repository, err)
		return
	}
	failed := map[string]string{}
	for id, run := range covered {
		if err := p.End(ctx, id, run); err != nil {
			if p.ends[repository][id] != err.Error() {
				log.Printf("chain poller: %s: end %s: %v", repository, id, err)
			}
			failed[id] = err.Error()
		}
	}
	p.ends[repository] = failed
}

// serves reads whether the poller serves proj's repository — its file's
// chain block usable, its mode run, its pushes running a workflow — and
// answers the chain config it serves with. unserved says why it does not serve
// it, "" when it does.
func (p *ChainPoller) serves(ctx context.Context, proj kernel.Project) (unserved string, _ policy.ChainConfig, _ error) {
	_, cfg, _ := p.Policy().ProjectOf(proj.Repository)
	if c := chainComplaint(cfg.Chain); c != "" {
		if !p.noted[proj.Repository+" "+c] {
			p.noted[proj.Repository+" "+c] = true
			log.Printf("chain poller: %s: %s: the repository stays unrecorded until its file is fixed", proj.Repository, c)
		}
		return "the project file's " + c, policy.ChainConfig{}, nil
	}
	chain := cfg.ResolvedChain()
	if chain.Mode != policy.ChainModeRun {
		return "the project file sets the chain mode to " + chain.Mode, chain, nil
	}
	watching, err := p.watching(ctx, proj.Repo())
	if err != nil || !watching {
		return "the factory sees no workflow in the repository", chain, err
	}
	return "", chain, nil
}

// errInvisible is the read of a repository that the projects token cannot see.
var errInvisible = errors.New("the projects token cannot see the repository")

// watching reads whether repository's pushes run a workflow at all: a
// repository whose workflow list is empty has no chain to record —
// PR-only CI and mode run cannot produce one — and degrades to none for
// itself, noted once, its list read again on every tick until it gains
// a workflow. Only a workflow found is cached: a served repository is
// never read again, so a failing read cannot unserve it. A repository
// whose list is empty because the projects token cannot see it at all is
// no degradation: a configuration fault, which logs every poll and
// alerts, an error (errInvisible) that says nothing of main, so a pause of its
// queue stands — access restored, the chain records.
func (p *ChainPoller) watching(ctx context.Context, repo kernel.Repo) (bool, error) {
	if p.watched[repo.String()] {
		return true, nil
	}
	files, err := p.Forgejo.WorkflowList(ctx, repo)
	if err != nil {
		return false, err
	}
	if len(files) > 0 {
		p.watched[repo.String()] = true
		delete(p.noted, repo.String()+" no workflow")
		return true, nil
	}
	// an empty list is ambiguous: a repository without workflows and a
	// repository the projects token cannot see answer alike. Ask the
	// repository itself before degrading — an invisible one is a
	// configuration fault, logged every poll and alerted once, never
	// cached; silence is how it hides.
	visible, err := p.Forgejo.RepoVisible(ctx, repo)
	if err != nil {
		return false, err
	}
	if !visible {
		log.Printf("chain poller: %s is invisible to the projects token: the chain cannot record — restore the token's access", repo)
		p.raiseChainAlert(ctx, repo.String(), alerts.AlertChainStalled, map[string]any{"reason": "the projects token cannot see the repository"})
		return false, errInvisible
	}
	if key := repo.String() + " no workflow"; !p.noted[key] {
		p.noted[key] = true
		log.Printf("chain poller: %s has no workflow: its chain degrades to none, nothing recorded", repo)
	}
	return false, nil
}

// record writes the repository's chain: one row per pull request whose
// change a new run carries, the head row of the newest run's commit, and
// the green row of the newest green run no other row records yet. Every
// row's status is its commit's verdict — the AND of the
// runs and required contexts on that commit, the same value the head
// row gets — so every reader of the rows (the coverage read, the
// inform, the facts) inherits the required contexts. A run newer than
// the recorded head is mapped once, its carry read from the compare
// against the run before it; the first recording takes the newest run
// only, the runs before it belong to the era before the chain was
// recorded. A run already recorded only moves to a status it finished
// at, and only while a carry row of its commit is not yet green: one
// store read a tick names those, so a window of green runs costs no
// Forgejo read.
func (p *ChainPoller) record(ctx context.Context, proj kernel.Project, cfg policy.ChainConfig, uncarried *uncarriedCards) error {
	repo := proj.Repo()
	seen, mainHead, err := p.mainRuns(ctx, proj)
	if err != nil || len(seen) == 0 {
		return err
	}
	// a fault of the repair stops no recording, and the next tick tries again
	key := proj.Repository + " red main"
	if err := p.RedMain(ctx, proj, seen, mainHead, func(ctx context.Context, run forge.ActionRun) (bool, map[int64]factoryd.JobEnd) {
		stands, _, ends := p.runAgain(ctx, proj.Repository, []forge.ActionRun{run})
		return stands, ends
	}); err != nil {
		if p.failed[key] != err.Error() {
			log.Printf("chain poller: %s: red main: %v", proj.Repository, err)
		}
		p.failed[key] = err.Error()
	} else {
		delete(p.failed, key)
	}
	head, err := p.Store.ChainHead(ctx, proj.Repository)
	if err != nil {
		return err
	}
	verdicts := map[string]string{}
	// verdictOf is sha's head verdict — the AND the head row writes —
	// computed once per commit the pass writes a row of.
	verdictOf := func(sha string) (string, error) {
		if v, ok := verdicts[sha]; ok {
			return v, nil
		}
		v, _, _, err := p.headVerdict(ctx, repo, cfg, seen, mainHead, sha)
		if err != nil {
			return "", err
		}
		verdicts[sha] = v
		return v, nil
	}
	superseded := p.supersededOf(ctx, repo, cfg, seen, mainHead)
	main := seen
	if head == 0 {
		main = main[len(main)-1:] // the first recording: the newest only
	}
	var finished []string
	for _, run := range main {
		if run.ID <= head && run.Finished() {
			finished = append(finished, run.CommitSHA)
		}
	}
	unsettled := map[string]bool{}
	if len(finished) > 0 {
		if unsettled, err = p.Store.UnsettledChainCommits(ctx, proj.Repository, finished); err != nil {
			return err
		}
	}
	prev := ""
	for _, run := range main {
		if run.ID > head {
			skip, err := superseded(run)
			if err != nil {
				return err
			}
			if skip {
				if prev, err = p.passOver(ctx, repo, run, prev); err != nil {
					return err
				}
				continue
			}
		}
		if run.ID <= head {
			if run.Finished() && unsettled[run.CommitSHA] {
				v, err := verdictOf(run.CommitSHA)
				if err != nil {
					return err
				}
				if err := p.Store.RefreshChainStatus(ctx, proj.Repository, run.CommitSHA, v); err != nil {
					return err
				}
			}
			prev = run.CommitSHA
			continue
		}
		prs, err := p.chainCarried(ctx, repo, run, prev)
		if err != nil {
			return err
		}
		if len(prs) > 0 {
			v, err := verdictOf(run.CommitSHA)
			if err != nil {
				return err
			}
			for _, pr := range prs {
				if err := p.Store.RecordChainRun(ctx, proj.Repository, pr, run.CommitSHA, run.ID, run.Index, v); err != nil {
					return err
				}
			}
		}
		prev = run.CommitSHA
	}
	newest := seen[len(seen)-1]
	verdict, findings, stuck, err := p.headVerdict(ctx, repo, cfg, seen, mainHead, newest.CommitSHA)
	if err != nil {
		return err
	}
	verdicts[newest.CommitSHA] = verdict
	if err := p.Store.RecordChainHead(ctx, proj.Repository, newest.CommitSHA, newest.ID, newest.Index, verdict); err != nil {
		return err
	}
	green, err := p.Store.ChainGreen(ctx, proj.Repository)
	if err != nil {
		return err
	}
	for _, run := range slices.Backward(main) {
		if run.ID <= green {
			break
		}
		if run.Status != "success" {
			continue
		}
		skip, err := superseded(run)
		if err != nil {
			return err
		}
		if skip {
			continue
		}
		v, err := verdictOf(run.CommitSHA)
		if err != nil {
			return err
		}
		if v == "success" {
			if err := p.Store.RecordChainGreen(ctx, proj.Repository, run.CommitSHA, run.ID, run.Index); err != nil {
				return err
			}
			break
		}
	}
	p.watch(ctx, proj, verdict, cfg.Stall, newest, findings, stuck)
	// the late path never gates the head, the watch or the reconciler
	key = proj.Repository + " late"
	if err := p.recordLate(ctx, proj, seen, verdictOf, superseded, uncarried); err != nil {
		if p.failed[key] != err.Error() {
			log.Printf("chain poller: %s: late carry rows: %v", proj.Repository, err)
		}
		p.failed[key] = err.Error()
	} else {
		delete(p.failed, key)
	}
	return nil
}

// mainRuns are proj's newest push runs on main, oldest first: each carry
// reads the run before it. head is main's head commit, read after the
// runs: Forgejo moves the branch before it cancels the runs a push
// supersedes, so a cancel the runs show is on a commit head has left
// whenever a newer push caused it (leftCancel).
func (p *ChainPoller) mainRuns(ctx context.Context, proj kernel.Project) (seen []forge.ActionRun, head string, err error) {
	repo := proj.Repo()
	runs, err := p.Forgejo.ActionRuns(ctx, p.Forgejo.Access(proj).Actions, repo.Owner, repo.Name,
		url.Values{"event": {"push"}, "limit": {strconv.Itoa(forge.RunsPage)}})
	if err != nil {
		return nil, "", err
	}
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].OnMain() && len(runs[i].CommitSHA) >= 7 {
			seen = append(seen, runs[i])
		}
	}
	if head, err = p.Forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch); err != nil {
		return nil, "", err
	}
	return seen, head, nil
}

// leftCancel says run is a cancel on a commit main has left for head: a
// newer push superseded it, so it is no verdict on its commit, and its
// cards take a later run's.
func leftCancel(run forge.ActionRun, head string) bool {
	return run.Status == "cancelled" && run.CommitSHA != head
}

// backfillRunIndexes once gives the chain rows written before the forge's
// run number was kept their number, from the runs API. It asks nothing
// when every row speaks its number.
func (p *ChainPoller) backfillRunIndexes(ctx context.Context) error {
	unmapped, err := p.Store.UnmappedChainRuns(ctx)
	if err != nil {
		return err
	}
	if len(unmapped) == 0 {
		return nil
	}
	projects, err := p.Projects.Projects(ctx)
	if err != nil {
		return err
	}
	byRepo := map[string]kernel.Project{}
	for _, proj := range projects {
		byRepo[proj.Repository] = proj
	}
	for repository, ids := range unmapped {
		proj, ok := byRepo[repository]
		if !ok {
			log.Printf("chain poller: %s: %d chain runs without their forge numbers and no project to read them", repository, len(ids))
			continue
		}
		if left := p.backfillRepository(ctx, proj, ids); len(left) > 0 {
			log.Printf("chain poller: %s: %d chain runs below the runs list, left without their forge numbers", repository, len(left))
		}
	}
	return nil
}

// backfillRepository maps proj's unmapped run ids to the forge numbers
// the runs API reports, paging its push runs newest first. It stops when
// the set empties, a page comes back empty, or a page's oldest run falls
// below the oldest id it lacks — that id is older than the list, or not
// of it, and reading on buys nothing. It returns the ids still unmapped.
func (p *ChainPoller) backfillRepository(ctx context.Context, proj kernel.Project, ids []int64) []int64 {
	repo := proj.Repo()
	want := map[int64]bool{}
	for _, id := range ids {
		want[id] = true
	}
	oldest := slices.Min(ids)
	for page := 1; len(want) > 0; page++ {
		runs, err := p.Forgejo.ActionRuns(ctx, p.Forgejo.Access(proj).Actions, repo.Owner, repo.Name,
			url.Values{"event": {"push"}, "limit": {strconv.Itoa(forge.RunsPage)}, "page": {strconv.Itoa(page)}})
		if err != nil {
			log.Printf("chain poller: %s: backfill page %d: %v", proj.Repository, page, err)
			break
		}
		if len(runs) == 0 {
			break
		}
		for _, run := range runs {
			if !want[run.ID] || run.Index <= 0 {
				continue
			}
			if err := p.Store.SetChainRunIndex(ctx, proj.Repository, run.ID, run.Index); err != nil {
				log.Printf("chain poller: %s: backfill run %d: %v", proj.Repository, run.ID, err)
				return slices.Collect(maps.Keys(want))
			}
			delete(want, run.ID)
		}
		if runs[len(runs)-1].ID < oldest {
			break
		}
	}
	return slices.Collect(maps.Keys(want))
}

// chainCarried lists the pull requests of the cards whose own merge
// commit lies in run's compare range, ascending.
func (p *ChainPoller) chainCarried(ctx context.Context, repo kernel.Repo, run forge.ActionRun, prev string) ([]int64, error) {
	shas, err := p.rangeSHAs(ctx, repo, run, prev)
	if err != nil || len(shas) == 0 {
		return nil, err
	}
	cards, err := p.Store.MergedCardCommits(ctx, repo.String(), shas)
	if err != nil {
		return nil, err
	}
	return slices.Sorted(slices.Values(slices.Concat(slices.Collect(maps.Values(cards))...))), nil
}

// rangeSHAs are the commits run brings over prev. The first run recorded
// has no run before it to compare: it reads its own first parent, so its
// merge's pull requests still map. A compare of two commits never
// changes, so its answer is kept for the cards a later tick maps late.
func (p *ChainPoller) rangeSHAs(ctx context.Context, repo kernel.Repo, run forge.ActionRun, prev string) ([]string, error) {
	key := [3]string{repo.String(), prev, run.CommitSHA}
	if shas, ok := p.ranges[key]; ok {
		return shas, nil
	}
	base := prev
	if base == "" {
		parent, err := p.Forgejo.CommitParent(ctx, repo.Owner, repo.Name, run.CommitSHA)
		if err != nil {
			return nil, err
		}
		base = parent
	}
	var shas []string
	if base != "" { // a root commit: no pull request rides it
		commits, err := p.Forgejo.CommitsBetween(ctx, repo.Owner, repo.Name, base, run.CommitSHA)
		if err != nil {
			return nil, err
		}
		for _, cm := range commits {
			shas = append(shas, cm.SHA)
		}
	}
	if len(p.ranges) >= chainRangesKept {
		clear(p.ranges)
	}
	p.ranges[key] = shas
	return shas, nil
}

// chainRangesKept bounds the compare answers the poller keeps: a few
// windows of runs over the served repositories.
const chainRangesKept = 512

// recordLate gives the merged cards no carry row yet theirs: the first
// run of the window whose range holds the card's merge commit records
// it, with the commit's verdict. A merge under k8s/ alone starts no run:
// while no run's range holds it, the run of the commit it was tested as
// (TestedCommit) records it. Only a card without a row is written, so no
// row moves, and nothing is read while no such card exists.
func (p *ChainPoller) recordLate(ctx context.Context, proj kernel.Project, seen []forge.ActionRun, verdictOf func(string) (string, error), superseded func(forge.ActionRun) (bool, error), uncarried *uncarriedCards) error {
	if err := uncarried.load(ctx, p.Store, proj.Repository); err != nil {
		return err
	}
	late := map[string][]int64{}
	for _, c := range uncarried.cards {
		if c.MergeCommit != "" {
			late[c.MergeCommit] = append(late[c.MergeCommit], c.PRNumber)
		}
	}
	if len(late) == 0 {
		return nil
	}
	prev := ""
	for _, run := range seen {
		skip, err := superseded(run)
		if err != nil {
			return err
		}
		if skip {
			if prev, err = p.passOver(ctx, proj.Repo(), run, prev); err != nil {
				return err
			}
			continue
		}
		shas, err := p.rangeSHAs(ctx, proj.Repo(), run, prev)
		if err != nil {
			return err
		}
		for _, sha := range shas {
			prs, ok := late[sha]
			if !ok {
				continue
			}
			v, err := verdictOf(run.CommitSHA)
			if err != nil {
				return err
			}
			if err := p.carry(ctx, proj.Repository, prs, run, v, uncarried); err != nil {
				return err
			}
			delete(late, sha)
			if len(late) == 0 {
				return nil
			}
		}
		prev = run.CommitSHA
	}
	for _, sha := range slices.Sorted(maps.Keys(late)) {
		tested, err := p.testedCommit(ctx, proj.Repo(), sha)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(seen, func(r forge.ActionRun) bool { return r.CommitSHA == tested })
		if tested == sha || i < 0 {
			continue
		}
		v, err := verdictOf(tested)
		if err != nil {
			return err
		}
		if err := p.carry(ctx, proj.Repository, late[sha], seen[i], v, uncarried); err != nil {
			return err
		}
	}
	return nil
}

// carry records run as the one that carries pull requests prs, which one merge
// brought, with verdict, and takes their cards from uncarried.
func (p *ChainPoller) carry(ctx context.Context, repository string, prs []int64, run forge.ActionRun, verdict string, uncarried *uncarriedCards) error {
	for _, pr := range prs {
		if err := p.Store.RecordChainRun(ctx, repository, pr, run.CommitSHA, run.ID, run.Index, verdict); err != nil {
			return err
		}
	}
	uncarried.cards = slices.DeleteFunc(uncarried.cards, func(c kernel.Task) bool { return slices.Contains(prs, c.PRNumber) })
	return nil
}

// testedCommit is TestedCommit of sha, kept: a commit's history never
// changes.
func (p *ChainPoller) testedCommit(ctx context.Context, repo kernel.Repo, sha string) (string, error) {
	key := [2]string{repo.String(), sha}
	if tested, ok := p.tested[key]; ok {
		return tested, nil
	}
	tested, err := p.Forgejo.TestedCommit(ctx, repo, sha)
	if err != nil {
		return "", err
	}
	if len(p.tested) >= chainRangesKept {
		clear(p.tested)
	}
	p.tested[key] = tested
	return tested, nil
}

// supersededOf answers whether a run is superseded: a cancel on a commit
// main has left (leftCancel), or a run that finished success, main has
// moved past its commit (a later run of another commit exists), and the
// chain's test context is skipped or absent on its commit, so the
// workflow skipped its tests for the newer head. Such a run's range joins
// the next run's, so its cards take the verdict of the first later run
// that tested them. A finished run's test context no longer changes, so
// the answer is kept across ticks. A failed read counts as not
// superseded, logged once per run.
func (p *ChainPoller) supersededOf(ctx context.Context, repo kernel.Repo, cfg policy.ChainConfig, seen []forge.ActionRun, head string) func(forge.ActionRun) (bool, error) {
	return func(run forge.ActionRun) (bool, error) {
		if leftCancel(run, head) {
			return true, nil
		}
		if cfg.TestContext == "" || run.Status != "success" || seen[len(seen)-1].CommitSHA == run.CommitSHA {
			return false, nil
		}
		key := fmt.Sprintf("%s %s %s", repo, run.CommitSHA, cfg.TestContext)
		if v, ok := p.superseded[key]; ok {
			return v, nil
		}
		v, err := factoryd.SkippedTests(ctx, p.Forgejo, repo, cfg.TestContext, run, seen[len(seen)-1].CommitSHA)
		if err != nil {
			if !p.noted[key] {
				p.noted[key] = true
				log.Printf("chain poller: %s run %d: test context read: %v", repo, run.ID, err)
			}
			return false, nil
		}
		if len(p.superseded) >= chainRangesKept {
			clear(p.superseded)
		}
		p.superseded[key] = v
		return v, nil
	}
}

// passOver is the prev a superseded run leaves: the one it found, or its
// own parent when it opens the window, so the next run's compare covers
// the run's commits.
func (p *ChainPoller) passOver(ctx context.Context, repo kernel.Repo, run forge.ActionRun, prev string) (string, error) {
	if prev != "" {
		return prev, nil
	}
	return p.Forgejo.CommitParent(ctx, repo.Owner, repo.Name, run.CommitSHA)
}

// reportedContexts is the state each status context of sha reports.
func (p *ChainPoller) reportedContexts(ctx context.Context, repo kernel.Repo, sha string) (map[string]string, error) {
	combined, err := p.Forgejo.CombinedStatus(ctx, repo.Owner, repo.Name, sha)
	if errors.Is(err, kernel.ErrNotFound) {
		combined, err = forge.CombinedStatus{}, nil // a commit nothing reported on yet
	}
	if err != nil {
		return nil, err
	}
	reported := make(map[string]string, len(combined.Statuses))
	for _, s := range combined.Statuses {
		reported[s.Context] = s.State
	}
	return reported, nil
}

// RequiredContextLine is a required context's line in a chain verdict's
// findings: its state on the commit, "" for none reported.
func RequiredContextLine(context, state string) string {
	return "required context " + context + ": " + cmp.Or(state, "not reported")
}

// headVerdict is sha's head verdict: the AND of every main run the poll
// sees on the commit and every required context of the repository, head
// main's head commit as mainRuns read it. A run that ended without
// success, concluded failure or cancelled on main's head, or a context
// concluded failure or error fails the head; anything else not green — a
// run still running, a run the chain skipped (the change never ran on the
// commit), a run cancelled on a commit main has left (leftCancel: a newer
// push superseded it), a required context missing from the commit or
// still pending — holds it pending; only all green is success, where a
// skipped context counts green as Forgejo ranks it. The record pass never
// asks it for a run whose tests a newer head skipped (supersededOf): that
// run's cards take a later run's verdict, so the skipped-counts-green rule
// serves the commit that is main's head. findings name each red run and
// context of a red head, each pending one of a pending head, a pending run
// with its link; stuck are the runs on the commit still running or ended
// without success.
func (p *ChainPoller) headVerdict(ctx context.Context, repo kernel.Repo, cfg policy.ChainConfig, seen []forge.ActionRun, head, sha string) (verdict string, findings []string, stuck []forge.ActionRun, err error) {
	var red, pending []string
	for _, run := range seen {
		if run.CommitSHA != sha {
			continue
		}
		switch {
		case run.Status == "success":
		case leftCancel(run, head):
			pending = append(pending, fmt.Sprintf("CI run %d cancelled for main's newer head %s", run.Index, textutil.ShortSHA(head)))
		case run.Status == "failure", run.Status == "cancelled":
			red = append(red, fmt.Sprintf("CI run %d %s", run.Index, run.Status))
			stuck = append(stuck, run)
		default: // running, waiting, skipped
			if run.Status != "skipped" {
				stuck = append(stuck, run)
			}
			part := fmt.Sprintf("CI run %d %s", run.Index, run.Status)
			if run.Index > 0 {
				part += fmt.Sprintf(" (%s/%s/actions/runs/%d)", p.Forgejo.PublicURL, repo, run.Index)
			}
			pending = append(pending, part)
		}
	}
	if len(cfg.Requires) > 0 {
		reported, err := p.reportedContexts(ctx, repo, sha)
		if err != nil {
			return "", nil, nil, err
		}
		for _, want := range cfg.Requires {
			switch reported[want] {
			case "success", "skipped":
			case "failure", "error":
				red = append(red, RequiredContextLine(want, reported[want]))
			default:
				pending = append(pending, RequiredContextLine(want, reported[want]))
			}
		}
	}
	switch {
	case len(red) > 0:
		return "failure", red, stuck, nil
	case len(pending) > 0:
		return "pending", pending, stuck, nil
	}
	return "success", nil, stuck, nil
}

// CommitVerdict is the verdict of the chain on sha of repository by the rule
// of a head, headVerdict: the CI runs of the push on the commit and the
// contexts the project's chain requires. verdict is success, failure or
// pending; findings name each red or pending run with its link, and each
// required context with its state and the text of the status. A commit that
// only CI runs fail is pending while their re-run stands that runAgain
// asks for, the poll's own rule. Such a run whose re-run Forgejo refuses says
// nothing about the commit, so the verdict is the one without it.
func (p *ChainPoller) CommitVerdict(ctx context.Context, repository, sha string) (verdict string, findings []string, err error) {
	proj, ok, err := p.projectOf(ctx, repository)
	if err != nil || !ok {
		return "", nil, errors.Join(err, fmt.Errorf("no active project serves %s", repository))
	}
	seen, head, err := p.mainRuns(ctx, proj)
	if err != nil {
		return "", nil, err
	}
	_, cfg, _ := p.Policy().ProjectOf(repository)
	repo := proj.Repo()
	verdict, findings, stuck, err := p.headVerdict(ctx, repo, cfg.ResolvedChain(), seen, head, sha)
	if err != nil || verdict == "success" {
		return verdict, findings, err
	}
	combined, err := p.Forgejo.CombinedStatus(ctx, repo.Owner, repo.Name, sha)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return "", nil, err
	}
	resolved := cfg.ResolvedChain()
	failed := func(s forge.CommitStatus) bool { return s.State == "failure" || s.State == "error" }
	ofRun := func(s forge.CommitStatus, runs []forge.ActionRun) bool {
		n, ok := factoryd.RunNumberOf(s, repo)
		return ok && slices.ContainsFunc(runs, func(r forge.ActionRun) bool { return r.Index == n })
	}
	if verdict == "failure" && !slices.ContainsFunc(combined.Statuses, func(s forge.CommitStatus) bool {
		return failed(s) && slices.Contains(resolved.Requires, s.Context) && !ofRun(s, stuck)
	}) {
		stands, refused, _ := p.runAgain(ctx, repository, stuck)
		switch {
		case stands:
			verdict = "pending"
		case len(refused) > 0:
			seen = slices.DeleteFunc(slices.Clone(seen), func(r forge.ActionRun) bool {
				return slices.ContainsFunc(refused, func(no forge.ActionRun) bool { return no.ID == r.ID })
			})
			resolved.Requires = slices.DeleteFunc(slices.Clone(resolved.Requires), func(want string) bool {
				return slices.ContainsFunc(combined.Statuses, func(s forge.CommitStatus) bool { return s.Context == want && ofRun(s, refused) })
			})
			if verdict, findings, _, err = p.headVerdict(ctx, repo, resolved, seen, head, sha); err != nil || verdict == "success" {
				return verdict, findings, err
			}
		}
	}
	for i, f := range findings {
		var index int64
		var status string
		if _, err := fmt.Sscanf(f, "CI run %d %s", &index, &status); err == nil && (f == fmt.Sprintf("CI run %d failure", index) || f == fmt.Sprintf("CI run %d cancelled", index)) {
			findings[i] = fmt.Sprintf("%s (%s/%s/actions/runs/%d)", f, p.Forgejo.PublicURL, repo, index)
		}
		for _, s := range combined.Statuses {
			if s.Description != "" && (f == RequiredContextLine(s.Context, "failure") || f == RequiredContextLine(s.Context, "error")) {
				findings[i] = f + " (" + s.Description + ")"
			}
		}
	}
	if verdict == "failure" {
		for _, s := range combined.Statuses {
			if failed(s) && !slices.Contains(cfg.Chain.Requires, s.Context) {
				findings = append(findings, fmt.Sprintf("check “%s” %s (%s)", s.Context, s.State, cmp.Or(s.Description, "no text")))
			}
		}
	}
	return verdict, findings, nil
}

// watch follows proj's head row's verdict: pending with no progress past
// the project's stall bound (headClock) records the stall once (stalled)
// and climbs the stall
// ladder every tick (climb) until a human dismisses it; concluded
// failure calls repair; a green head ends the episode and resolves the
// alerts. An open stall or repair card whose head no longer needs it
// closes (settleChainCards). A head superseded while pending leaves its
// episode behind, and a red head's episode ends with its repair card
// filed: the open card, not the episode, holds the next red tick back. The clock
// arms from the head row's own updated_at — frozen while its verdict
// stands still — so a factoryd restart reads the time the pending was
// first recorded instead of re-arming the stall.
func (p *ChainPoller) watch(ctx context.Context, proj kernel.Project, verdict string, stall time.Duration, run forge.ActionRun, findings []string, stuck []forge.ActionRun) {
	repository, sha := proj.Repository, run.CommitSHA
	for k := range p.episodes {
		if k.repository == repository && k.sha != sha {
			delete(p.episodes, k)
		}
	}
	p.settleChainCards(ctx, repository, sha, verdict)
	key := headKey{repository, sha}
	e := p.episodes[key]
	switch verdict {
	case "pending":
		if e.since.IsZero() {
			e.since = p.now()
			if since, ok, err := p.Store.ChainHeadSince(ctx, repository, sha); err != nil {
				log.Printf("chain poller: %s: read the head row's clock: %v", repository, err)
			} else if ok && !since.IsZero() {
				e.since = since
			}
		}
		if since, ok := p.headClock(ctx, proj, stuck, e.since, stall); ok && p.now().Sub(since) > stall {
			switch l, err := p.Store.ChainLadder(ctx, repository, sha); {
			case err != nil:
				log.Printf("chain poller: %s: read the stall ladder of %s: %v", repository, sha, err)
			case !l.Dismissed:
				if !e.stalled {
					e.stalled = true
					p.stalled(ctx, repository, sha)
				}
				p.climb(ctx, proj, sha, stall, e.since, findings)
			}
		}
		p.episodes[key] = e
	case "failure":
		delete(p.episodes, key)
		p.repair(ctx, repository, run, findings, stuck)
	default: // success: the head concluded green, its episode ended
		delete(p.episodes, key)
		if err := p.Store.ResolveChainAlerts(ctx, repository); err != nil {
			log.Printf("chain poller: %s: resolve the chain alerts: %v", repository, err)
		}
	}
}

// headClock is the time the stall clock of a head pending since since
// runs from: the newest progress of stuck, its pending runs, when later,
// a run's start, a job's start or end. ok is false
// while each of stuck waits for a runner (Forgejo's status waiting: no
// runner took its next job, whose runner pod may wait for a node), which
// is no stall, and while a run's jobs cannot be read, which is no evidence of one.
// They are read only once its own start lies past bound.
func (p *ChainPoller) headClock(ctx context.Context, proj kernel.Project, stuck []forge.ActionRun, since time.Time, bound time.Duration) (time.Time, bool) {
	if len(stuck) > 0 && !slices.ContainsFunc(stuck, func(r forge.ActionRun) bool { return r.Status != "waiting" }) {
		return since, false
	}
	later := func(t time.Time) {
		if t.After(since) {
			since = t
		}
	}
	repo := proj.Repo()
	for _, r := range stuck {
		switch {
		case r.Status == "waiting":
		default:
			if later(r.Started); p.now().Sub(since) <= bound {
				continue
			}
			jobs, err := p.Forgejo.TimedRunJobs(ctx, p.Forgejo.Access(proj).Actions, repo.Owner, repo.Name, r)
			if err != nil {
				log.Printf("chain poller: %s: read the jobs of run %d, whose stall clock waits for them: %v", proj.Repository, r.Index, err)
				return since, false
			}
			for _, j := range jobs {
				later(j.Started)
				later(j.Stopped)
			}
		}
	}
	return since, true
}

func (p *ChainPoller) now() time.Time {
	if p.Now == nil {
		return time.Now()
	}
	return p.Now()
}

// stalled is the stall watchdog's seam: the head row of repository at
// sha has been pending past the project's stall bound. The stall is
// recorded on the head row — what a restarted factoryd reads — and on
// the carried rows of the sha, so a merged card the chain holds reads
// it on the board, and alerted.
func (p *ChainPoller) stalled(ctx context.Context, repository, sha string) {
	log.Printf("chain poller: %s head %s stalled: pending past the stall bound", repository, sha)
	if err := p.Store.RecordChainStall(ctx, repository, sha); err != nil {
		log.Printf("chain poller: %s: record the stall of %s: %v", repository, sha, err)
	}
	if err := p.Store.RefreshChainStatus(ctx, repository, sha, "stalled"); err != nil {
		log.Printf("chain poller: %s: carry the stall of %s to its cards: %v", repository, sha, err)
	}
	_, cfg, _ := p.Policy().ProjectOf(repository)
	p.raiseChainAlert(ctx, repository, alerts.AlertChainStalled, map[string]any{"sha": sha, "bound": cfg.ResolvedChain().Stall.String()})
}

// climb is the stall ladder's step on proj's head at sha, pending since
// since past bound: the stall card, one per repository, unless one stands;
// a closed one of this commit ("check again") holds the next a bound after
// its close. Nothing of a pending head runs again: its runs have not ended,
// and a run that ended without success makes the head red.
func (p *ChainPoller) climb(ctx context.Context, proj kernel.Project, sha string, bound time.Duration, since time.Time, pending []string) {
	repository := proj.Repository
	card, ok, err := p.Store.ChainCard(ctx, repository, kernel.SourceChainStall)
	if err != nil {
		log.Printf("chain poller: %s: read the stall card: %v", repository, err)
		return
	}
	if ok && !kernel.Final(card.Status) {
		return
	}
	if ok && card.SHA == sha && card.FinishedAt != nil && p.now().Sub(*card.FinishedAt) <= bound {
		return
	}
	p.askStall(ctx, proj, sha, since, pending)
}

// askStall files the stall card of the head at sha in proj's human lane,
// the card on that commit: what is pending since when, with the run's
// link, the cards the stall holds, and the two answers.
func (p *ChainPoller) askStall(ctx context.Context, proj kernel.Project, sha string, since time.Time, pending []string) {
	repository := proj.Repository
	cards, err := p.Store.ChainHeldIssues(ctx, repository)
	if err != nil {
		log.Printf("chain poller: %s: read the held cards: %v", repository, err)
		return
	}
	t, err := factoryd.EscalateToHuman(ctx, p.Store, p.Forgejo, proj.Repo(), StallQuestion(repository, sha, since, pending, cards),
		"the chain poller", kernel.Task{Source: kernel.SourceChainStall, SHA: sha})
	if err != nil {
		log.Printf("chain poller: %s: file the stall card: %v", repository, err)
		return
	}
	log.Printf("chain poller: %s: head %s pending since %s: stall card %s", repository, sha, since.UTC().Format(time.RFC3339), cases.CardLogName(t))
}

// settleChainCards closes repository's open stall and repair cards once
// what they were filed for stands no more at the head at sha, concluded
// verdict. A stall card stands while its commit is the head and pending.
// A repair card stands until a head is green; a human one also ends when
// the head moves on from its commit, while an agent's keeps its work
// until green, and a merged one is the reconciler's to end. The close is
// recorded as factoryd's own before the issue closes, so intake ends the
// card; a close already recorded is repeated, its comment not.
func (p *ChainPoller) settleChainCards(ctx context.Context, repository, sha, verdict string) {
	for _, source := range []string{kernel.SourceChainStall, kernel.SourceChainRepair} {
		card, ok, err := p.Store.ChainCard(ctx, repository, source)
		if err != nil {
			log.Printf("chain poller: %s: read the %s card: %v", repository, source, err)
			continue
		}
		if !ok || kernel.Final(card.Status) || card.IssueNumber == 0 && card.Kind != "human" {
			continue
		}
		repair := source == kernel.SourceChainRepair
		switch {
		case repair && card.Status == "merged":
		case repair && verdict == "success", !repair && card.SHA == sha && verdict != "pending":
			p.closeChainCard(ctx, repository, card, fmt.Sprintf("the chain of %s concluded %s at %s", repository, factoryd.VerdictWord(verdict), sha))
		case card.SHA != sha && (!repair || card.Kind == "human"):
			p.closeChainCard(ctx, repository, card, fmt.Sprintf("the head of %s moved on to %s", repository, textutil.ShortSHA(sha)))
		}
	}
}

// closeChainCard closes chain card card of repository as factoryd, why
// its comment's reason.
func (p *ChainPoller) closeChainCard(ctx context.Context, repository string, card kernel.Task, why string) {
	what := "this stall"
	if card.Source == kernel.SourceChainRepair {
		what = "the red this card was filed for"
	}
	if err := factoryd.CloseIssueAsFactory(ctx, p.Store, p.Forgejo, card, textutil.Capitalize(why)+", so "+what+" no longer stands. Closing this issue."); err != nil {
		log.Printf("chain poller: %s: close card %s: %v", repository, cases.CardLogName(card), err)
	}
}

// projectOf is repository's active project.
func (p *ChainPoller) projectOf(ctx context.Context, repository string) (kernel.Project, bool, error) {
	projects, err := p.Projects.Projects(ctx)
	if err != nil {
		return kernel.Project{}, false, err
	}
	for _, cand := range projects {
		if cand.Repository == repository && cand.Active() {
			return cand, true, nil
		}
	}
	return kernel.Project{}, false, nil
}

// repair is the red head's seam: the head row of repository that run
// concludes failed; findings name each red run and each red required
// context, stuck holds the runs that did not end green. A red run is RedMain's
// to repair and a running one may still end red, so only red contexts on green
// runs file a card here.
func (p *ChainPoller) repair(ctx context.Context, repository string, run forge.ActionRun, findings []string, stuck []forge.ActionRun) {
	if stands, _, _ := p.runAgain(ctx, repository, stuck); stands {
		return
	}
	log.Printf("chain poller: %s head %s red: %s", repository, run.CommitSHA, strings.Join(findings, "; "))
	p.raiseChainAlert(ctx, repository, alerts.AlertChainRed, map[string]any{"sha": run.CommitSHA, "run": run.ID, "findings": findings})
	if len(stuck) == 0 {
		p.fileRepair(ctx, repository, run, findings)
	}
}

// judgedRun is the lasting answer of runAgain on a red run: refused when Forgejo
// refused its re-run, and ends, how its failed jobs ended, by their ID.
type judgedRun struct {
	refused bool
	ends    map[int64]factoryd.JobEnd
}

// runAgain runs the red runs of a red head again that no test made red: those
// that the platform may have turned red (factoryd.RerunPlatformRed), and those
// whose red jobs all ended without a verdict within their bound
// (factoryd.EndOf), with no alert and no
// card. stands is true while such a re-run
// stands or the answer is not read yet: one asked now, a red run of stuck
// whose jobs run again, or a read that failed within factoryd.PlatformReadWait of the run's end.
// refused are the runs whose re-run Forgejo refuses. ends are how the failed jobs
// ended, by their ID. A project's red run whose
// jobs rolled is the repair's of a red main alone (factoryd.Rolls): its re-run
// starts at the job staging. A run is judged once per
// attempt; an answer that the run is red stands only from
// PlatformReadWait after its end, since the record of a move may come late.
// A blocked run comes here only once its red job stands for a minute
// (roll.MainFix), and its blocked jobs wait for that one.
func (p *ChainPoller) runAgain(ctx context.Context, repository string, stuck []forge.ActionRun) (stands bool, refused []forge.ActionRun, ends map[int64]factoryd.JobEnd) {
	ends = map[int64]factoryd.JobEnd{}
	p.rerunMu.Lock()
	defer p.rerunMu.Unlock()
	proj, ok, err := p.projectOf(ctx, repository)
	if err != nil {
		log.Printf("chain poller: %s: read the projects: %v", repository, err)
		return true, nil, nil
	}
	if !ok {
		return false, nil, nil
	}
	judge := func(key string, as judgedRun) {
		if p.judged == nil || len(p.judged) >= chainRangesKept {
			p.judged = map[string]judgedRun{}
		}
		p.judged[key] = as
	}
	repo, token := proj.Repo(), p.Forgejo.Access(proj).Actions
	for _, r := range stuck {
		if r.Status != "cancelled" && r.Status != "failure" && r.Status != "blocked" {
			continue
		}
		jobs, err := p.Forgejo.TimedRunJobs(ctx, token, repo.Owner, repo.Name, r)
		if err != nil {
			log.Printf("chain poller: %s: read the jobs of run %d: %v", repository, r.Index, err)
			return true, nil, nil
		}
		if slices.ContainsFunc(jobs, func(j forge.ActionJob) bool {
			return !forge.DoneStatus(j.Status) && (r.Status != "blocked" || j.Status != "blocked")
		}) {
			return true, nil, nil
		}
		attempt, ended := int64(0), time.Time{}
		for _, j := range jobs {
			attempt = max(attempt, j.Attempt)
			if j.Stopped.After(ended) {
				ended = j.Stopped
			}
		}
		key := fmt.Sprintf("%s %d %d", repository, r.ID, attempt)
		if was, ok := p.judged[key]; ok {
			if was.refused {
				refused = append(refused, r)
			}
			maps.Copy(ends, was.ends)
			continue
		}
		own, unjudged, hold := p.endsOf(ctx, repo, token, r, jobs)
		maps.Copy(ends, own)
		// a blocked run whose jobs Forgejo wrote no end of has no time to judge it by
		if factoryd.Rolls(jobs) || r.Status == "blocked" && ended.IsZero() {
			continue
		}
		again, wait, err := factoryd.RerunPlatformRed(ctx, p.Forgejo, p.Store, p.Rollout, token, repo, r, jobs, p.now())
		switch {
		case wait:
			log.Printf("chain poller: %s: run %d is red; asking again what the platform did: %v", repository, r.Index, err)
			return true, nil, nil
		case errors.Is(err, forge.ErrNoRerun):
			log.Printf("chain poller: %s: the platform may have turned run %d red, and its re-run is refused, so it is no evidence against a move: %v", repository, r.Index, err)
			judge(key, judgedRun{true, own})
			refused = append(refused, r)
			continue
		case err != nil:
			log.Printf("chain poller: %s: run %d is red, and what the platform did to it did not read or its re-run failed: %v", repository, r.Index, err)
		case len(again) > 0:
			log.Printf("chain poller: %s: the platform took run %d down at %s or moved a part of the cluster while it ran: its red jobs run again", repository, r.Index, r.CommitSHA)
			return true, nil, nil
		}
		if hold {
			return true, nil, nil
		}
		if unjudged {
			err := p.Forgejo.RerunRed(ctx, token, repo.Owner, repo.Name, r.ID, forge.RedJobs(jobs))
			if err == nil {
				log.Printf("chain poller: %s: the red jobs of run %d at %s ended without a verdict: they run again", repository, r.Index, r.CommitSHA)
				return true, nil, nil
			}
			log.Printf("chain poller: %s: the red jobs of run %d ended without a verdict, and their re-run failed: %v", repository, r.Index, err)
			if errors.Is(err, forge.ErrNoRerun) {
				judge(key, judgedRun{true, own})
				refused = append(refused, r)
			}
			continue
		}
		if p.now().Sub(ended) >= factoryd.PlatformReadWait {
			judge(key, judgedRun{false, own})
		}
	}
	return false, refused, ends
}

// endsOf reads how each failed job of jobs, those of run r, ended
// (factoryd.EndOf). unjudged says that every red job ended without a verdict and
// may run again. hold says that one reads later.
func (p *ChainPoller) endsOf(ctx context.Context, repo kernel.Repo, token string, r forge.ActionRun, jobs []forge.ActionJob) (ends map[int64]factoryd.JobEnd, unjudged, hold bool) {
	ends = map[int64]factoryd.JobEnd{}
	red := forge.RedJobs(jobs)
	unjudged = len(red) > 0
	for _, j := range red {
		var end factoryd.JobEnd
		if j.Status == "failure" {
			var wait bool
			var err error
			if end, wait, err = factoryd.EndOf(ctx, p.Forgejo, p.Store, token, repo, r, j, p.now()); err != nil {
				log.Printf("chain poller: %s: run %d: %v", repo, r.Index, err)
			}
			ends[j.ID], hold = end, hold || wait
		}
		unjudged = unjudged && end.RunsAgain(j.Attempt)
	}
	return ends, unjudged, hold
}

// raiseChainAlert files the repository's open alert of kind — one row per
// project while it stands — before any card, so a repository whose own
// repair machinery files no card alerts all the same.
func (p *ChainPoller) raiseChainAlert(ctx context.Context, repository, kind string, detail map[string]any) {
	if _, err := p.Store.InsertAlert(ctx, alerts.Alert{Kind: kind, Source: repository, Fingerprint: repository, Detail: detail}); err != nil {
		log.Printf("chain poller: %s: raise %s: %v", repository, kind, err)
	}
}

// fileRepair files the repair card of repository's red head: one per
// repository while one holds it (repairHeld; a second red tick joins the
// open card's work), an agent card on the project's direct track whose
// objective carries the findings, the failing run's link and the issue
// numbers of the cards the head carried; where the project has no agents,
// a human card asking the same (RepairQuestion). An agent's card that
// closed on this head with nothing to change hands the head to a human
// (OutsideQuestion), not to a new card. The factory's own repository files
// none: the roll task files the card of a red roll.
func (p *ChainPoller) fileRepair(ctx context.Context, repository string, run forge.ActionRun, findings []string) {
	if p.Own.Name != "" && repository == p.Own.String() {
		return
	}
	card, ok, err := p.Store.ChainCard(ctx, repository, kernel.SourceChainRepair)
	if err != nil {
		log.Printf("chain poller: %s: read the open repair card: %v", repository, err)
		return
	}
	if ok {
		switch held, err := p.repairHeld(ctx, card, run.CommitSHA); {
		case err != nil:
			log.Printf("chain poller: %s: read the close of repair card %s: %v", repository, cases.CardLogName(card), err)
			return
		case held:
			return
		}
	}
	unchanged := ok && card.SHA == run.CommitSHA && strings.HasPrefix(card.ClosingReason, kernel.ClosedNoChange)
	proj, ok, err := p.projectOf(ctx, repository)
	if err != nil {
		log.Printf("chain poller: %s: read the projects: %v", repository, err)
		return
	}
	if !ok {
		return
	}
	issues, err := p.Store.ChainCarriedIssues(ctx, repository, run.CommitSHA)
	if err != nil {
		log.Printf("chain poller: %s: read the carried cards: %v", repository, err)
		return
	}
	runURL := ""
	if run.Index > 0 {
		runURL = fmt.Sprintf("%s/%s/actions/runs/%d", p.Forgejo.PublicURL, repository, run.Index)
	}
	if unchanged {
		p.askRepair(ctx, proj, run.CommitSHA, OutsideQuestion(repository, run.CommitSHA, card, findings, runURL, issues))
		return
	}
	if proj.Agents == policy.AgentsNone {
		p.askRepair(ctx, proj, run.CommitSHA, RepairQuestion(repository, run.CommitSHA, findings, runURL, issues))
		return
	}
	b := RepairCard(repository, run.CommitSHA, findings, runURL, issues)
	id, err := factoryd.FilingID(ctx, p.Store, "chain repair", repository, run.CommitSHA)
	if err != nil {
		log.Printf("chain poller: %s: the repair card's id: %v", repository, err)
		return
	}
	t, ref, err := factoryd.FileAgentTask(ctx, p.Store, p.Forgejo, p.Workflows, p.Timeline, proj, b, nil, kernel.Task{
		ID: id, RiskClass: "standard", BudgetEUR: policy.CardBudget(p.Policy().Document.Budget, proj.Budget, policy.TrackDirect, 0),
		Objective: alerts.IssueObjective(b.Title, b.Body), SHA: run.CommitSHA, Source: kernel.SourceChainRepair,
	})
	if err != nil {
		log.Printf("chain poller: %s: file the repair card: %v", repository, err)
		return
	}
	log.Printf("chain poller: %s: head %s %s: repair card %s, issue #%d", repository, run.CommitSHA, findings[0], t.ID, ref.Number)
}

// askRepair files the human repair card q on the red head at sha of proj.
func (p *ChainPoller) askRepair(ctx context.Context, proj kernel.Project, sha string, q cases.HumanQuestion) {
	t, _, err := factoryd.FileHumanTask(ctx, p.Store, p.Forgejo, p.Timeline, proj.Repo(), q, nil,
		kernel.Task{ID: kernel.NewTaskID(), Kind: "human", RiskClass: "standard", SHA: sha, Source: kernel.SourceChainRepair, Author: p.Forgejo.BotUser}, "")
	if err != nil {
		log.Printf("chain poller: %s: file the repair card: %v", proj.Repository, err)
		return
	}
	log.Printf("chain poller: %s: head %s red: human repair card %s", proj.Repository, sha, cases.CardLogName(t))
}

// RepairCard is the brief of the agent repair card of repository's red
// head at sha: findings name each red run and red required context,
// runURL is the failing run's page ("" without one), cards the issues of
// the cards whose change the head carried.
func RepairCard(repository, sha string, findings []string, runURL string, cards []int64) brief.Text {
	var b strings.Builder
	b.WriteString(fmt.Sprintf("The chain of %s is red at commit %s:\n", repository, sha))
	for _, f := range findings {
		fmt.Fprintf(&b, "- %s\n", f)
	}
	if runURL != "" {
		fmt.Fprintf(&b, "\nThe run: %s.\n", runURL)
	}
	if len(cards) > 0 {
		fmt.Fprintf(&b, "\nThe cards whose change this head carried: %s. They stay merged until a green chain covers them; this card is their repair.\n",
			factoryd.IssueRefs(cards))
	} else {
		b.WriteString("\nNo card's change rides this head; the chain alone is the work.\n")
	}
	b.WriteString("\nRead the run's log or the red status, find the cause, fix it on this card's branch from main's head, and push: the fix rides the chain again, and a green chain ends every wait. " +
		"On this card a cause outside the repository needs no change, and a close with nothing to change asks a human.\n\nFiled by the factory.")
	brief := cases.SourceBriefs[kernel.SourceChainRepair](cases.BriefFacts{Name: repository})
	brief.Body = b.String()
	return brief
}

// repairHeld reports whether repair card card, its repository's newest,
// holds the red head at sha from a new one: a card that can still act; a
// merged one while the red head is still the commit it was filed for,
// its fix not yet main's head; a human one a person closed on that head,
// which dismissed the head until it changes. factoryd's own close (the
// head turned green) dismisses nothing.
func (p *ChainPoller) repairHeld(ctx context.Context, card kernel.Task, sha string) (bool, error) {
	switch {
	case card.Status == "merged":
		return card.SHA == sha, nil
	case !kernel.Final(card.Status):
		return true, nil
	case card.Kind != "human" || card.SHA != sha:
		return false, nil
	}
	events, err := p.Store.IntakeEvents(ctx, card.ID)
	return err == nil && !cases.BotCloseRecorded(events, card), err
}

// RegisterPollAge exports factory.chain.poll_age{repository}: the seconds
// since the poller's last successful tick of each repository, computed at
// each export — never recorded at tick time, which would read 0 for as
// long as the poller is dead.
func (p *ChainPoller) RegisterPollAge(meter metric.Meter) error {
	_, err := meter.Float64ObservableGauge("factory.chain.poll_age", metric.WithUnit("s"),
		metric.WithDescription("seconds since the chain poller's last successful tick of a repository"),
		metric.WithFloat64Callback(func(_ context.Context, obs metric.Float64Observer) error {
			now := p.now()
			p.pollMu.Lock()
			defer p.pollMu.Unlock()
			for repository, at := range p.polled {
				obs.Observe(now.Sub(at).Seconds(), metric.WithAttributes(attribute.String("repository", repository)))
			}
			return nil
		}))
	return err
}

// StallQuestion is the stall card's question: what of repository's head
// at sha has been pending since when, the cards the stall holds, and the
// two answers.
func StallQuestion(repository, sha string, since time.Time, pending []string, cards []int64) cases.HumanQuestion {
	held := "No merged card waits on the chain."
	if len(cards) > 0 {
		held = "The stall holds " + factoryd.IssueRefs(cards) + ": merged, they wait for a green chain to cover them."
	}
	b := cases.SourceBriefs[kernel.SourceChainStall](cases.BriefFacts{Name: repository})
	var said kernel.Moments
	pendingSince := fmt.Sprintf("The chain of %s has been pending at commit %s since %s, past the stall bound. It waits on %s.",
		repository, textutil.ShortSHA(sha), said.Say(since, kernel.LayoutStamp), textutil.AndList(pending))
	happened := fmt.Sprintf("The chain at commit %s has been pending since %s, waiting on %s.", textutil.ShortSHA(sha), said.Say(since, kernel.LayoutWords), textutil.Plural(len(pending), "check", "checks"))
	return cases.HumanQuestion{
		Ask: b.Title,
		Why: b.Why,
		Info: pendingSince +
			"\n\n" + held + "\n\n“" + cases.LabelOf(cases.AnswerCheckAgain) +
			"” closes it and lets the watch run on. A head still pending a stall bound later asks again. “" + cases.LabelOf(cases.ActClose+"/"+cases.VariantDismiss) +
			"” resolves the stall alert and asks nothing more until the head changes. A head that concludes, green or red, closes this card by itself.",
		Choices:  cases.Choices(cases.AnswerCheckAgain, cases.ActClose+"/"+cases.VariantDismiss),
		Happened: happened,
		Moments:  said,
	}
}

// OutsideQuestion is the human repair card of repository's red head at
// sha once agent repair card card closed there with nothing to change:
// findings name each red required context, runURL is the head's run's page (""
// without one), cards the issues the head carried.
func OutsideQuestion(repository, sha string, card kernel.Task, findings []string, runURL string, cards []int64) cases.HumanQuestion {
	short := textutil.ShortSHA(sha)
	q := RepairQuestion(repository, sha, findings, runURL, cards)
	q.Info = fmt.Sprintf("The chain of %s is red at commit %s: %s. Its repair card %s closed with nothing to change: %s",
		repository, short, textutil.AndList(findings), cases.ShownName(card), textutil.Truncate(textutil.OneLine(strings.TrimPrefix(card.ClosingReason, kernel.ClosedNoChange)), outsideReasonBytes)) +
		"\n\nSo the cause lies outside the repository: the cluster or a service the deploy reaches. " +
		"Fix it there: the status turns green when its sender sets it again. Or fix the repository from main's head and push. " +
		"A green head closes this card by itself, and so does a head that moves on. Closing it yourself dismisses the red at commit " + short + ": no new card asks until the head changes."
	if runURL != "" {
		q.Info += "\n\nThe run: " + runURL
	}
	q.Happened = fmt.Sprintf("The chain of %s is red at commit %s, and its repair card found nothing to change in the repository.", repository, short)
	return q
}

// outsideReasonBytes bounds the repair card's close reason that
// OutsideQuestion quotes.
const outsideReasonBytes = 1 << 10

// RepairQuestion is the human repair card of repository's red head at
// sha, on a project without agents: findings name each red run and red
// required context, runURL is the failing run's page ("" without one),
// cards the issues of the cards whose change the head carried.
func RepairQuestion(repository, sha string, findings []string, runURL string, cards []int64) cases.HumanQuestion {
	short := textutil.ShortSHA(sha)
	carried := "No card's change rides this head. The chain alone is the work."
	if len(cards) > 0 {
		carried = "The head carries " + factoryd.IssueRefs(cards) + ": merged, they wait for a green chain to cover them. This card is their repair."
	}
	if runURL != "" {
		carried = "The run: " + runURL + "\n\n" + carried
	}
	b := cases.SourceBriefs[kernel.SourceChainRepair](cases.BriefFacts{Name: repository})
	return cases.HumanQuestion{
		Ask: b.Title,
		Why: b.Why,
		Info: fmt.Sprintf("The chain of %s is red at commit %s: %s. The project runs no agents, so a human repairs it.", repository, short, textutil.AndList(findings)) +
			"\n\n" + carried + "\n\nRead the run's log or the red status, find the cause, fix it from main's head, and push: the fix rides the chain again, and a green chain ends every wait. " +
			"A green head closes this card by itself, and so does a head that moves on. Closing it yourself dismisses the red at commit " + short + ": no new card asks until the head changes.",
		Choices:  factoryd.HumanDoneChoices,
		Happened: fmt.Sprintf("The chain of %s is red at commit %s, with %s.", repository, short, textutil.Plural(len(findings), "failed check", "failed checks")),
		Waits:    factoryd.WaitOnChain(cards),
		Check:    fmt.Sprintf("Closes the card and lets the red at commit %s stand. A red chain at a newer head files a new card.", short),
	}
}
