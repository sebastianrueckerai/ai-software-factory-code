package factoryd

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// SourceChainRepair is the source of the repair card the chain poller
// files: a red head of a project's repository is code work, not a
// verdict, and the repair runs the escalation ladder as its own agent
// card.
const SourceChainRepair = "chain-repair"

// SourceChainStall is the source of the stall card, the stall ladder's
// human step: a stall is operational, a person's call.
const SourceChainStall = "chain-stall"

// chainStore is the chain part's store: its SQL on the base's pool.
type chainStore struct{ *storeBase }

// ChainHead is the newest main run whose pull requests chain_runs records.
func (s *chainStore) ChainHead(ctx context.Context, repository string) (int64, error) {
	var head int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(max(run_id), 0) FROM chain_runs WHERE repository = $1`, repository).Scan(&head)
	return head, err
}

// ChainCovered lists repository's merged cards a green chain covers, each
// with the newest green run that covers it: a card whose carry row is
// recorded and that the newest green run on main sits at or after — so a
// green run later than the card's own red carry deploys it (the deployed
// digest holds the change), and a card nothing recorded yet does not
// cover. The map is the reconciler's list and the merged inform's
// covered fact.
func (s *chainStore) ChainCovered(ctx context.Context, repository string) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, `+chainGreen+` FROM tasks
		WHERE repository = $1 AND status = 'merged' AND pr_number > 0 AND `+chainCovers, repository)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	covered := map[string]int64{}
	for rows.Next() {
		var id string
		var run int64
		if err := rows.Scan(&id, &run); err != nil {
			return nil, err
		}
		covered[id] = run
	}
	return covered, rows.Err()
}

// MergedCardCommits maps those of shas that are the merge commit of a
// card of repository to that card's pull request, whatever the card's
// status: the queue records the commit at the merge, before Finish moves
// the card to merged.
func (s *chainStore) MergedCardCommits(ctx context.Context, repository string, shas []string) (map[string]int64, error) {
	return s.commitCards(ctx, `SELECT merge_commit, pr_number FROM tasks
		WHERE repository = $1 AND pr_number > 0 AND merge_commit = ANY($2)`, repository, shas)
}

// UncarriedMerged lists the merged cards of repository with a pull
// request and no carry row, the merge commit recorded or not: the cards
// the late mapping gives a row, and those a silent chain alerts for.
func (s *chainStore) UncarriedMerged(ctx context.Context, repository string) ([]kernel.Task, error) {
	return s.tasks(ctx, `SELECT `+taskColumns+` FROM tasks
		WHERE repository = $1 AND status = 'merged' AND pr_number > 0
		AND NOT EXISTS (SELECT 1 FROM chain_runs c WHERE c.repository = tasks.repository AND c.pr_number = tasks.pr_number)
		ORDER BY id`, repository)
}

func (s *chainStore) commitCards(ctx context.Context, query string, args ...any) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	commits := map[string]int64{}
	for rows.Next() {
		var sha string
		var pr int64
		if err := rows.Scan(&sha, &pr); err != nil {
			return nil, err
		}
		commits[sha] = pr
	}
	return commits, rows.Err()
}

// ChainCard is repository's newest card of source, a repair or a stall
// card: a new one is filed only once the newest no longer holds the
// repository, so the newest is the one that acts.
func (s *chainStore) ChainCard(ctx context.Context, repository, source string) (kernel.Task, bool, error) {
	return s.oneTask(ctx, `repository = $1 AND source = $2 ORDER BY created_at DESC, id DESC LIMIT 1`, repository, source)
}

// ChainCarriedIssues are the issue numbers of the cards whose change
// repository's head at sha carried, ascending: what a repair card
// repairs for.
func (s *chainStore) ChainCarriedIssues(ctx context.Context, repository, sha string) ([]int64, error) {
	return s.issueNumbers(ctx, `SELECT t.issue_number FROM tasks t
		JOIN chain_runs c ON c.repository = t.repository AND c.pr_number = t.pr_number
		WHERE t.repository = $1 AND c.sha = $2 AND c.pr_number > 0 AND t.issue_number > 0
		ORDER BY t.issue_number`, repository, sha)
}

// ChainHeldIssues are the issue numbers of repository's merged cards no
// green chain covers yet, ascending: every card a stalled head holds,
// whichever commit carried it.
func (s *chainStore) ChainHeldIssues(ctx context.Context, repository string) ([]int64, error) {
	return s.issueNumbers(ctx, `SELECT issue_number FROM tasks
		WHERE repository = $1 AND status = 'merged' AND pr_number > 0 AND issue_number > 0 AND NOT `+chainCovers+`
		ORDER BY issue_number`, repository)
}

// issueNumbers reads query's ascending issue numbers, each once.
func (s *chainStore) issueNumbers(ctx context.Context, query string, args ...any) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var n int64
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		if len(out) == 0 || out[len(out)-1] != n {
			out = append(out, n)
		}
	}
	return out, rows.Err()
}

// RecordChainRun upserts one pull request's row to the run that carries
// it; a newer run wins, a fold's carry moving the change to the fold.
// run is the id the API speaks, index the run's number on the forge, 0
// when it reports none — and never erases a number the row already has.
func (s *chainStore) RecordChainRun(ctx context.Context, repository string, pr int64, sha string, run, index int64, status string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chain_runs (repository, pr_number, sha, run_id, run_index, status, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, now())
		ON CONFLICT (repository, pr_number) DO UPDATE SET sha = $3, run_id = $4,
			run_index = CASE WHEN $5 > 0 THEN $5 ELSE chain_runs.run_index END,
			status = $6, updated_at = now()
		WHERE chain_runs.run_id < $4`, repository, pr, sha, run, index, status)
	return err
}

// RecordChainHead upserts the head row (pr 0) to sha's chain verdict —
// the AND of every run on the commit and every required context — at
// run, the newest: an older run never unseats it, and a verdict the row
// already carries leaves it untouched. A pending never unseats a stall
// the row records; a newer run or a real verdict still rewrites. The
// stall ladder stays with its commit: a new commit clears it.
func (s *chainStore) RecordChainHead(ctx context.Context, repository, sha string, run, index int64, status string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chain_runs (repository, pr_number, sha, run_id, run_index, status, updated_at)
		VALUES ($1, 0, $2, $3, $4, $5, now())
		ON CONFLICT (repository, pr_number) DO UPDATE SET sha = $2, run_id = $3,
			run_index = CASE WHEN $4 > 0 THEN $4 ELSE chain_runs.run_index END,
			status = $5, updated_at = now(),
			rerun_at = CASE WHEN chain_runs.sha = $2 THEN chain_runs.rerun_at END,
			dismissed_at = CASE WHEN chain_runs.sha = $2 THEN chain_runs.dismissed_at END
		WHERE chain_runs.run_id <= $3 AND (chain_runs.sha <> $2 OR chain_runs.run_id <> $3 OR chain_runs.status <> $5)
		AND NOT (chain_runs.status = 'stalled' AND $5 = 'pending' AND chain_runs.run_id = $3 AND chain_runs.sha = $2)`,
		repository, sha, run, index, status)
	return err
}

// ChainGreen is the newest green run any of repository's rows records, 0
// for none: the run the coverage read compares against.
func (s *chainStore) ChainGreen(ctx context.Context, repository string) (int64, error) {
	var green int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(max(run_id), 0) FROM chain_runs
		WHERE repository = $1 AND status = 'success'`, repository).Scan(&green)
	return green, err
}

// RecordChainGreen upserts the green row (pr -1) to run, a run whose
// commit's verdict is green: a run no pull request rides that went green
// while a newer run waited is in no other row, and its green still covers
// every card carried before it. An older run never unseats it.
func (s *chainStore) RecordChainGreen(ctx context.Context, repository, sha string, run, index int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chain_runs (repository, pr_number, sha, run_id, run_index, status, updated_at)
		VALUES ($1, -1, $2, $3, $4, 'success', now())
		ON CONFLICT (repository, pr_number) DO UPDATE SET sha = $2, run_id = $3, run_index = $4, updated_at = now()
		WHERE chain_runs.run_id < $3`, repository, sha, run, index)
	return err
}

// RecordChainStall marks repository's head row of sha stalled: pending
// past the project's stall bound. It moves no updated_at — the row keeps
// the time its pending was first recorded, the durable stall clock a
// restarted factoryd reads.
func (s *chainStore) RecordChainStall(ctx context.Context, repository, sha string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chain_runs SET status = 'stalled'
		WHERE repository = $1 AND sha = $2 AND pr_number = 0 AND status = 'pending'`, repository, sha)
	return err
}

// UnmappedChainRuns lists the chain rows whose forge number is still
// unset, by repository: the ids the one-time backfill walks the runs API
// for.
func (s *chainStore) UnmappedChainRuns(ctx context.Context) (map[string][]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT repository, run_id FROM chain_runs
		WHERE run_index = 0 AND run_id > 0 ORDER BY repository, run_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]int64{}
	for rows.Next() {
		var repository string
		var id int64
		if err := rows.Scan(&repository, &id); err != nil {
			return nil, err
		}
		out[repository] = append(out[repository], id)
	}
	return out, rows.Err()
}

// SetChainRunIndex sets one chain row's forge number by its API id.
func (s *chainStore) SetChainRunIndex(ctx context.Context, repository string, runID, index int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chain_runs SET run_index = $3
		WHERE repository = $1 AND run_id = $2`, repository, runID, index)
	return err
}

// ChainHeadSince is the head row of sha's last change: with a pending
// verdict standing still it is the time the pending was first recorded.
func (s *chainStore) ChainHeadSince(ctx context.Context, repository, sha string) (time.Time, bool, error) {
	var since time.Time
	err := s.db.QueryRowContext(ctx, `SELECT updated_at FROM chain_runs
		WHERE repository = $1 AND sha = $2 AND pr_number = 0`, repository, sha).Scan(&since)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	return since, err == nil, err
}

// ChainLadder is the stall ladder on a head row: when its commit's one
// re-run was made, zero before it, and whether a member dismissed the
// stall.
type ChainLadder struct {
	RerunAt   time.Time
	Dismissed bool
}

// ChainLadder reads the stall ladder of repository's head row of sha;
// none without the row.
func (s *chainStore) ChainLadder(ctx context.Context, repository, sha string) (ChainLadder, error) {
	var rerun sql.NullTime
	var l ChainLadder
	err := s.db.QueryRowContext(ctx, `SELECT rerun_at, dismissed_at IS NOT NULL FROM chain_runs
		WHERE repository = $1 AND sha = $2 AND pr_number = 0`, repository, sha).Scan(&rerun, &l.Dismissed)
	if errors.Is(err, sql.ErrNoRows) {
		return ChainLadder{}, nil
	}
	l.RerunAt = rerun.Time
	return l, err
}

// ChainHeadRow is repository's head row: the commit the chain is at and
// its status; false with none.
func (s *chainStore) ChainHeadRow(ctx context.Context, repository string) (sha, status string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT sha, status FROM chain_runs WHERE repository = $1 AND pr_number = 0`, repository).Scan(&sha, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return sha, status, err == nil, err
}

// MarkChainRerun stamps repository's head row of sha re-run now.
func (s *chainStore) MarkChainRerun(ctx context.Context, repository, sha string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chain_runs SET rerun_at = now()
		WHERE repository = $1 AND sha = $2 AND pr_number = 0`, repository, sha)
	return err
}

// DismissChainStall is a member's dismissal of the stall of repository's
// head at sha: the head row dismissed until a new commit takes it, and
// the open chain_stalled alert resolved noise by by. A head that moved on
// from sha, or concluded, refuses with ErrStallGone and changes nothing.
func (s *chainStore) DismissChainStall(ctx context.Context, repository, sha, by string) error {
	var head, status string
	// the final read sees the row as the statement began: the updates
	// change neither its commit nor its status
	err := s.db.QueryRowContext(ctx, `WITH head AS (UPDATE chain_runs SET dismissed_at = now()
			WHERE repository = $1 AND pr_number = 0 AND sha = $2 AND status IN ('pending', 'stalled') RETURNING 1),
		resolved AS (UPDATE alerts SET verdict = $3, resolved_by = $4, resolved_at = now()
			WHERE kind = $5 AND fingerprint = $1 AND verdict IS NULL AND EXISTS (SELECT 1 FROM head))
		SELECT sha, status FROM chain_runs WHERE repository = $1 AND pr_number = 0`,
		repository, sha, VerdictNoise, by, AlertChainStalled).Scan(&head, &status)
	switch {
	case err != nil:
		return err
	case head != sha:
		return ErrStallGone{Head: head}
	case status != "pending" && status != "stalled":
		return ErrStallGone{Head: head, Verdict: verdictWord(status)}
	}
	return nil
}

// ErrStallGone refuses a stall card's answer once the stall it asks about
// stands no more: the repository's head moved on to Head, or the card's
// own commit concluded Verdict, green or red.
type ErrStallGone struct{ Head, Verdict string }

func (e ErrStallGone) Error() string {
	if e.Verdict != "" {
		return "the head concluded " + e.Verdict + "; this stall no longer stands"
	}
	return "the head moved on to " + textutil.ShortSHA(e.Head) + "; this stall no longer stands"
}

// verdictWord is a concluded head verdict as a person reads it.
func verdictWord(verdict string) string {
	if verdict == "success" {
		return "green"
	}
	return "red"
}

// UnsettledChainCommits lists the commits of shas with a carry row in
// repository not yet success: the runs the refresh reads again. A green
// row is final; a red one can still turn green by a manual re-run.
func (s *chainStore) UnsettledChainCommits(ctx context.Context, repository string, shas []string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT sha FROM chain_runs
		WHERE repository = $1 AND pr_number > 0 AND status <> 'success' AND sha = ANY($2)`, repository, shas)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			return nil, err
		}
		out[sha] = true
	}
	return out, rows.Err()
}

// RefreshChainStatus moves the rows of sha's pull requests to a status
// the run reached — or to the stall their head records, so a merged
// card the chain holds reads it. The head row is never a run's to move:
// only its own verdict (RecordChainHead) or its stall (RecordChainStall)
// writes it.
func (s *chainStore) RefreshChainStatus(ctx context.Context, repository, sha, status string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chain_runs SET status = $3, updated_at = now()
		WHERE repository = $1 AND sha = $2 AND pr_number > 0 AND status <> $3`, repository, sha, status)
	return err
}

// WorkflowList names repo's workflow files, of .forgejo/workflows and
// the .gitea one Forgejo also honours, at main's head: an empty list is
// a repository whose pushes run nothing.
func (f *Forgejo) WorkflowList(ctx context.Context, repo kernel.Repo) ([]string, error) {
	var out []string
	for _, dir := range []string{".forgejo/workflows", ".gitea/workflows"} {
		body, err := f.projectsCall(ctx, http.MethodGet,
			fmt.Sprintf("/api/v1/repos/%s/contents/%s?ref=%s", repo, dir, prBase), nil, http.StatusOK)
		if errors.Is(err, kernel.ErrNotFound) {
			continue // a repository without the directory
		}
		if err != nil {
			return nil, err
		}
		var entries []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(body, &entries); err != nil {
			return nil, fmt.Errorf("forgejo workflows %s: %w", repo, err)
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name, ".yml") || strings.HasSuffix(e.Name, ".yaml") {
				out = append(out, dir+"/"+e.Name)
			}
		}
	}
	return out, nil
}

// ChainStore is the chain's rows — what the poller reads and writes of
// chain_runs, the covered merged cards among them, the head row's stall
// ladder — and the repair and stall cards its head files.
type ChainStore interface {
	ChainHead(ctx context.Context, repository string) (int64, error)
	ChainCovered(ctx context.Context, repository string) (map[string]int64, error)
	MergedCardCommits(ctx context.Context, repository string, shas []string) (map[string]int64, error)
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
	CreateTask(ctx context.Context, t kernel.Task) error
	TaskByIssue(ctx context.Context, repository string, issueNumber int64) (kernel.Task, bool, error)
	ChainCard(ctx context.Context, repository, source string) (kernel.Task, bool, error)
	ChainLadder(ctx context.Context, repository, sha string) (ChainLadder, error)
	MarkChainRerun(ctx context.Context, repository, sha string) error
	InsertIntakeEvent(ctx context.Context, e IntakeEvent) (int64, error)
	CreateHumanCard(ctx context.Context, t kernel.Task, ask HumanAsk) (kernel.Task, bool, error)
	ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error
	IntakeEvents(ctx context.Context, taskID string) ([]IntakeEvent, error)
	ChainCarriedIssues(ctx context.Context, repository, sha string) ([]int64, error)
	ChainHeldIssues(ctx context.Context, repository string) ([]int64, error)
	HeldPlanCards(ctx context.Context, repository string) ([]kernel.Task, error)
	PlanRevision(ctx context.Context, id string, n int) (PlanRevision, bool, error)
	InsertAlert(ctx context.Context, a Alert) (int64, error)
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
// End. A head concluded red is code work: repair files the one repair
// card per repository the escalation ladder starts with — never for the
// factory's own, whose red is mainfix's and the roll task's. A head
// pending past the project's stall bound is operational: the stall
// ladder re-runs its pending runs once, then asks a person on one stall
// card per repository, the factory's own included. A repository without
// a workflow degrades to none for itself; a chain block the poller
// cannot read leaves its repository unrecorded.
type ChainPoller struct {
	Forgejo  *Forgejo
	Store    ChainStore
	Projects ChainProjects
	// Policy is the version in force: the repository's project file
	// carries its chain block; a repository no file names runs the
	// default.
	Policy func() policy.Version
	// Workflows starts the repair card a red head files.
	Workflows Workflows
	// End ends merged card taskID done, covered by green run run: the
	// runner's EndCovered, through the one function that ends a task.
	End func(ctx context.Context, taskID string, run int64) error
	// Timeline records the events of the cards the poller files; nil
	// records none.
	Timeline *Timeline
	// Own is the factory's own repository: a red head there files no
	// repair card — mainfix owns a red push run, the roll task a red roll.
	Own kernel.Repo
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
// logs and stops no other's.
func (p *ChainPoller) Tick(ctx context.Context) error {
	p.once()
	projects, err := p.Projects.Projects(ctx)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, proj := range projects {
		if !proj.Active() {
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
	if err := p.project(ctx, proj); err != nil {
		// one repository's failure stops no other's poll, and logs
		// once until it recovers
		if p.failed[proj.Repository] != err.Error() {
			log.Printf("chain poller: %s: %v", proj.Repository, err)
		}
		p.failed[proj.Repository] = err.Error()
		return
	}
	delete(p.failed, proj.Repository)
	p.polledNow(proj.Repository)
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
// recording covers ended. The merged cards the chain still does not carry
// are watched whether the repository is served or recording fails.
func (p *ChainPoller) project(ctx context.Context, proj kernel.Project) error {
	serving, chain, err := p.serves(ctx, proj)
	var cards uncarriedCards
	if err == nil && serving {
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
		pins, err := cardCompanions(ctx, p.Store, card)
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
		if err := p.Workflows.Signal(ctx, card.ID, SignalCompanionLanded, TaskSignal{}); err != nil {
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
		if _, err := p.Store.InsertAlert(ctx, Alert{Kind: AlertChainUncarried, Source: repository, Fingerprint: fingerprint,
			Detail: map[string]any{"card": c.ID, "since": since}}); err != nil {
			log.Printf("chain poller: %s: raise %s for %s: %v", repository, AlertChainUncarried, c.ID, err)
		}
	}
	if err := p.Store.ResolveChainUncarried(ctx, repository, standing); err != nil {
		log.Printf("chain poller: %s: resolve %s: %v", repository, AlertChainUncarried, err)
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
// answers the chain config it serves with.
func (p *ChainPoller) serves(ctx context.Context, proj kernel.Project) (bool, policy.ChainConfig, error) {
	_, cfg, _ := p.Policy().ProjectOf(proj.Repository)
	if c := chainComplaint(cfg.Chain); c != "" {
		if !p.noted[proj.Repository+" "+c] {
			p.noted[proj.Repository+" "+c] = true
			log.Printf("chain poller: %s: %s: the repository stays unrecorded until its file is fixed", proj.Repository, c)
		}
		return false, policy.ChainConfig{}, nil
	}
	chain := cfg.Chain.Resolved()
	if chain.Mode != policy.ChainModeRun {
		return false, chain, nil
	}
	watching, err := p.watching(ctx, proj.Repo())
	if err != nil || !watching {
		return false, chain, err
	}
	return true, chain, nil
}

// RepoVisible reports whether the projects token can see repo at all:
// a contents call answers 404 alike for a missing workflows directory
// and a repository the token has no access to, and the two must not
// read alike on the board.
func (f *Forgejo) RepoVisible(ctx context.Context, repo kernel.Repo) (bool, error) {
	_, err := f.projectsCall(ctx, http.MethodGet, "/api/v1/repos/"+repo.String(), nil, http.StatusOK)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, kernel.ErrNotFound):
		return false, nil
	}
	return false, err
}

// watching reads whether repository's pushes run a workflow at all: a
// repository whose workflow list is empty has no chain to record —
// PR-only CI and mode run cannot produce one — and degrades to none for
// itself, noted once, its list read again on every tick until it gains
// a workflow. Only a workflow found is cached: a served repository is
// never read again, so a failing read cannot unserve it. A repository
// whose list is empty because the projects token cannot see it at all is
// no degradation: a configuration fault, which logs every poll and
// alerts, and whose verdict is never cached — access restored, the
// chain records.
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
		p.raiseChainAlert(ctx, repo.String(), AlertChainStalled, map[string]any{"reason": "the projects token cannot see the repository"})
		return false, nil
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
	seen, err := p.mainRuns(ctx, proj)
	if err != nil || len(seen) == 0 {
		return err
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
		v, _, _, err := p.headVerdict(ctx, repo, cfg, seen, sha)
		if err != nil {
			return "", err
		}
		verdicts[sha] = v
		return v, nil
	}
	superseded := p.supersededOf(ctx, repo, cfg, seen)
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
	verdict, findings, stuck, err := p.headVerdict(ctx, repo, cfg, seen, newest.CommitSHA)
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
	key := proj.Repository + " late"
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
// reads the run before it.
func (p *ChainPoller) mainRuns(ctx context.Context, proj kernel.Project) ([]ActionRun, error) {
	repo := proj.Repo()
	runs, err := p.Forgejo.ActionRuns(ctx, p.Forgejo.Access(proj).Actions, repo.Owner, repo.Name,
		url.Values{"event": {"push"}, "limit": {strconv.Itoa(runsPage)}})
	if err != nil {
		return nil, err
	}
	var seen []ActionRun
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].PrettyRef == prBase && len(runs[i].CommitSHA) >= 7 {
			seen = append(seen, runs[i])
		}
	}
	return seen, nil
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
			url.Values{"event": {"push"}, "limit": {strconv.Itoa(runsPage)}, "page": {strconv.Itoa(page)}})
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
func (p *ChainPoller) chainCarried(ctx context.Context, repo kernel.Repo, run ActionRun, prev string) ([]int64, error) {
	shas, err := p.rangeSHAs(ctx, repo, run, prev)
	if err != nil || len(shas) == 0 {
		return nil, err
	}
	cards, err := p.Store.MergedCardCommits(ctx, repo.String(), shas)
	if err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Values(cards)), nil
}

// rangeSHAs are the commits run brings over prev. The first run recorded
// has no run before it to compare: it reads its own first parent, so its
// merge's pull requests still map. A compare of two commits never
// changes, so its answer is kept for the cards a later tick maps late.
func (p *ChainPoller) rangeSHAs(ctx context.Context, repo kernel.Repo, run ActionRun, prev string) ([]string, error) {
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
func (p *ChainPoller) recordLate(ctx context.Context, proj kernel.Project, seen []ActionRun, verdictOf func(string) (string, error), superseded func(ActionRun) (bool, error), uncarried *uncarriedCards) error {
	if err := uncarried.load(ctx, p.Store, proj.Repository); err != nil {
		return err
	}
	late := map[string]int64{}
	for _, c := range uncarried.cards {
		if c.MergeCommit != "" {
			late[c.MergeCommit] = c.PRNumber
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
			pr, ok := late[sha]
			if !ok {
				continue
			}
			v, err := verdictOf(run.CommitSHA)
			if err != nil {
				return err
			}
			if err := p.Store.RecordChainRun(ctx, proj.Repository, pr, run.CommitSHA, run.ID, run.Index, v); err != nil {
				return err
			}
			delete(late, sha)
			uncarried.cards = slices.DeleteFunc(uncarried.cards, func(c kernel.Task) bool { return c.PRNumber == pr })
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
		i := slices.IndexFunc(seen, func(r ActionRun) bool { return r.CommitSHA == tested })
		if tested == sha || i < 0 {
			continue
		}
		v, err := verdictOf(tested)
		if err != nil {
			return err
		}
		if err := p.Store.RecordChainRun(ctx, proj.Repository, late[sha], tested, seen[i].ID, seen[i].Index, v); err != nil {
			return err
		}
		uncarried.cards = slices.DeleteFunc(uncarried.cards, func(c kernel.Task) bool { return c.PRNumber == late[sha] })
	}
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

// supersededOf answers whether a run is superseded: it finished success,
// main has moved past its commit (a later run of another commit exists),
// and the chain's test context is skipped or absent on its commit, so the
// workflow skipped its tests for the newer head. Such a run's range joins
// the next run's, so its cards take the verdict of the first later run
// that tested them. A finished run's test context no longer changes, so
// the answer is kept across ticks. A failed read counts as not
// superseded, logged once per run.
func (p *ChainPoller) supersededOf(ctx context.Context, repo kernel.Repo, cfg policy.ChainConfig, seen []ActionRun) func(ActionRun) (bool, error) {
	return func(run ActionRun) (bool, error) {
		if cfg.TestContext == "" || run.Status != "success" || seen[len(seen)-1].CommitSHA == run.CommitSHA {
			return false, nil
		}
		key := fmt.Sprintf("%s %s %s", repo, run.CommitSHA, cfg.TestContext)
		if v, ok := p.superseded[key]; ok {
			return v, nil
		}
		reported, err := p.reportedContexts(ctx, repo, run.CommitSHA)
		if err != nil {
			if !p.noted[key] {
				p.noted[key] = true
				log.Printf("chain poller: %s run %d: test context read: %v", repo, run.ID, err)
			}
			return false, nil
		}
		state := reported[cfg.TestContext]
		v := state == "" || state == "skipped"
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
func (p *ChainPoller) passOver(ctx context.Context, repo kernel.Repo, run ActionRun, prev string) (string, error) {
	if prev != "" {
		return prev, nil
	}
	return p.Forgejo.CommitParent(ctx, repo.Owner, repo.Name, run.CommitSHA)
}

// reportedContexts is the state each status context of sha reports.
func (p *ChainPoller) reportedContexts(ctx context.Context, repo kernel.Repo, sha string) (map[string]string, error) {
	combined, err := p.Forgejo.CombinedStatus(ctx, repo.Owner, repo.Name, sha)
	if errors.Is(err, kernel.ErrNotFound) {
		combined, err = CombinedStatus{}, nil // a commit nothing reported on yet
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
// sees on the commit and every required context of the repository. A run
// concluded failure, or a context concluded failure or error, fails the
// head; anything else not green — a run still running, a run the chain
// skipped (the change never ran on the commit), a run cancelled by the
// next push's superseding run (the common transient: it advances the
// head), a required context missing from the commit or still pending —
// holds it pending; only all green is success, where a skipped context
// counts green as Forgejo ranks it. The record pass never asks it for
// a run whose tests a newer head skipped (supersededOf): that run's cards
// take a later run's verdict, so the skipped-counts-green rule serves
// the commit that is main's head. The cancelled and skipped runs are
// the stall ladder's, not repair's. findings name each red run
// and context of a red head, each pending one of a pending head, a
// pending run with its link; stuck are the runs on the commit still
// running or cancelled, what a re-run moves: a skipped run concluded.
func (p *ChainPoller) headVerdict(ctx context.Context, repo kernel.Repo, cfg policy.ChainConfig, seen []ActionRun, sha string) (verdict string, findings []string, stuck []ActionRun, err error) {
	var red, pending []string
	for _, run := range seen {
		if run.CommitSHA != sha {
			continue
		}
		switch run.Status {
		case "success":
		case "failure":
			red = append(red, fmt.Sprintf("CI run %d %s", run.Index, run.Status))
		default: // running, skipped, cancelled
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
// required context with its state and the text of the status.
func (p *ChainPoller) CommitVerdict(ctx context.Context, repository, sha string) (verdict string, findings []string, err error) {
	proj, ok, err := p.projectOf(ctx, repository)
	if err != nil || !ok {
		return "", nil, errors.Join(err, fmt.Errorf("no active project serves %s", repository))
	}
	seen, err := p.mainRuns(ctx, proj)
	if err != nil {
		return "", nil, err
	}
	_, cfg, _ := p.Policy().ProjectOf(repository)
	repo := proj.Repo()
	verdict, findings, _, err = p.headVerdict(ctx, repo, cfg.Chain.Resolved(), seen, sha)
	if err != nil || verdict == "success" {
		return verdict, findings, err
	}
	combined, err := p.Forgejo.CombinedStatus(ctx, repo.Owner, repo.Name, sha)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return "", nil, err
	}
	for i, f := range findings {
		var index int64
		if _, err := fmt.Sscanf(f, "CI run %d failure", &index); err == nil && strings.HasSuffix(f, " failure") {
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
			if (s.State == "failure" || s.State == "error") && !slices.Contains(cfg.Chain.Requires, s.Context) {
				findings = append(findings, fmt.Sprintf("check “%s” %s (%s)", s.Context, s.State, cmp.Or(s.Description, "no text")))
			}
		}
	}
	return verdict, findings, nil
}

// watch follows proj's head row's verdict: pending with no progress past
// the project's stall bound (headClock) records the stall once (stalled)
// and climbs the stall
// ladder every tick (climb) until a member dismisses it; concluded
// failure calls repair; a green head ends the episode and resolves the
// alerts. An open stall or repair card whose head no longer needs it
// closes (settleChainCards). A head superseded while pending leaves its
// episode behind, and a red head's episode ends with its repair card
// filed: the open card, not the episode, holds the next red tick back. The clock
// arms from the head row's own updated_at — frozen while its verdict
// stands still — so a factoryd restart reads the time the pending was
// first recorded instead of re-arming the stall.
func (p *ChainPoller) watch(ctx context.Context, proj kernel.Project, verdict string, stall time.Duration, run ActionRun, findings []string, stuck []ActionRun) {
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
				p.climb(ctx, proj, sha, stall, e.since, l, findings, stuck)
			}
		}
		p.episodes[key] = e
	case "failure":
		delete(p.episodes, key)
		p.repair(ctx, repository, run, findings)
	default: // success: the head concluded green, its episode ended
		delete(p.episodes, key)
		if err := p.Store.ResolveChainAlerts(ctx, repository); err != nil {
			log.Printf("chain poller: %s: resolve the chain alerts: %v", repository, err)
		}
	}
}

// headClock is the time the stall clock of a head pending since since
// runs from: the newest progress of stuck, its pending runs, when later,
// a run's start, a job's start or end, an ended run's end. ok is false
// while each of stuck waits for a runner (Forgejo's status waiting: no
// runner took its next job, whose runner pod may wait for a node), which
// is no stall. A run's jobs are read only once its own start lies past
// bound; a failed read leaves its start.
func (p *ChainPoller) headClock(ctx context.Context, proj kernel.Project, stuck []ActionRun, since time.Time, bound time.Duration) (time.Time, bool) {
	if len(stuck) > 0 && !slices.ContainsFunc(stuck, func(r ActionRun) bool { return r.Status != "waiting" }) {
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
		case r.Finished():
			later(r.Stopped)
		default:
			if later(r.Started); p.now().Sub(since) <= bound {
				continue
			}
			jobs, err := p.Forgejo.ActionRunJobs(ctx, p.Forgejo.Access(proj).Actions, repo.Owner, repo.Name, r.ID)
			if err != nil {
				log.Printf("chain poller: %s: read the jobs of run %d: %v", proj.Repository, r.Index, err)
			}
			for _, j := range jobs {
				later(j.Started)
				later(j.Stopped)
			}
		}
	}
	return since, true
}

// endedRuns are the runs of runs that ended, the ones Forgejo runs again: it
// refuses a run that still runs or waits ("workflow is still running").
func endedRuns(runs []ActionRun) []ActionRun {
	return slices.DeleteFunc(slices.Clone(runs), func(r ActionRun) bool { return !r.Finished() })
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
	p.raiseChainAlert(ctx, repository, AlertChainStalled, map[string]any{"sha": sha, "bound": cfg.Chain.Resolved().Stall.String()})
}

// climb is the stall ladder's next step on proj's head at sha, pending
// since since past bound. First move, no human: the one re-run of its
// stuck runs that ended, stamped on the head row once Forgejo answered, so
// a head gets it once whatever Forgejo answers, unless a run runs again
// (errRunsAgain), which is no re-run of the factory's. Then the stall card: a
// bound after the re-run with the head still pending, at once when Forgejo
// offers no re-run or no ended run holds the head (a run that still runs,
// which Forgejo does not run again, a skipped run, a required status:
// never re-run). One stall card stands per repository; a closed one of
// this commit ("check again") holds the next a bound after its close.
func (p *ChainPoller) climb(ctx context.Context, proj kernel.Project, sha string, bound time.Duration, since time.Time, l ChainLadder, pending []string, stuck []ActionRun) {
	repository := proj.Repository
	atOnce := false
	if stuck = endedRuns(stuck); l.RerunAt.IsZero() && len(stuck) > 0 {
		err := p.rerun(ctx, proj, stuck)
		if errors.Is(err, errRunsAgain) {
			log.Printf("chain poller: %s: re-run at %s: %v: no re-run counted", repository, sha, err)
			return
		}
		if err := p.Store.MarkChainRerun(ctx, repository, sha); err != nil {
			log.Printf("chain poller: %s: stamp the re-run of %s: %v", repository, sha, err)
			return
		}
		if !errors.Is(err, ErrNoRerun) {
			if err != nil {
				log.Printf("chain poller: %s: re-run at %s: %v: the stall card follows a bound later", repository, sha, err)
			} else {
				log.Printf("chain poller: %s: re-ran the pending runs at %s", repository, sha)
			}
			return
		}
		log.Printf("chain poller: %s: re-run at %s: %v: the stall card at once", repository, sha, err)
		atOnce = true
	}
	card, ok, err := p.Store.ChainCard(ctx, repository, SourceChainStall)
	if err != nil {
		log.Printf("chain poller: %s: read the stall card: %v", repository, err)
		return
	}
	if ok && !kernel.Final(card.Status) {
		return
	}
	last := l.RerunAt
	if ok && card.SHA == sha && card.FinishedAt != nil && card.FinishedAt.After(last) {
		last = *card.FinishedAt
	}
	if !atOnce && !last.IsZero() && p.now().Sub(last) <= bound {
		return
	}
	p.askStall(ctx, proj, sha, since, pending)
}

// askStall files the stall card of the head at sha in proj's human lane,
// the card on that commit: what is pending since when, with the run's
// link, the cards the stall holds, and the three answers.
func (p *ChainPoller) askStall(ctx context.Context, proj kernel.Project, sha string, since time.Time, pending []string) {
	repository := proj.Repository
	cards, err := p.Store.ChainHeldIssues(ctx, repository)
	if err != nil {
		log.Printf("chain poller: %s: read the held cards: %v", repository, err)
		return
	}
	t, err := EscalateToHuman(ctx, p.Store, p.Forgejo, proj.Repo(), StallQuestion(repository, sha, since, pending, cards),
		"the chain poller", kernel.Task{Source: SourceChainStall, SHA: sha})
	if err != nil {
		log.Printf("chain poller: %s: file the stall card: %v", repository, err)
		return
	}
	log.Printf("chain poller: %s: head %s pending since %s: stall card %s", repository, sha, since.UTC().Format(time.RFC3339), cardName(t))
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
	for _, source := range []string{SourceChainStall, SourceChainRepair} {
		card, ok, err := p.Store.ChainCard(ctx, repository, source)
		if err != nil {
			log.Printf("chain poller: %s: read the %s card: %v", repository, source, err)
			continue
		}
		if !ok || kernel.Final(card.Status) || card.IssueNumber == 0 && card.Kind != "human" {
			continue
		}
		repair := source == SourceChainRepair
		switch {
		case repair && card.Status == "merged":
		case repair && verdict == "success", !repair && card.SHA == sha && verdict != "pending":
			p.closeChainCard(ctx, repository, card, fmt.Sprintf("the chain of %s concluded %s at %s", repository, verdictWord(verdict), sha))
		case card.SHA != sha && (!repair || card.Kind == "human"):
			p.closeChainCard(ctx, repository, card, fmt.Sprintf("the head of %s moved on to %s", repository, textutil.ShortSHA(sha)))
		}
	}
}

// closeChainCard closes chain card card of repository as factoryd, why
// its comment's reason.
func (p *ChainPoller) closeChainCard(ctx context.Context, repository string, card kernel.Task, why string) {
	what := "this stall"
	if card.Source == SourceChainRepair {
		what = "the red this card was filed for"
	}
	if err := closeIssueAsFactory(ctx, p.Store, p.Forgejo, card, textutil.Capitalize(why)+", so "+what+" no longer stands. Closing this issue."); err != nil {
		log.Printf("chain poller: %s: close card %s: %v", repository, cardName(card), err)
	}
}

// errRunsAgain is Forgejo's refusal of a re-run of a run whose jobs run
// again since the poll read it ended.
var errRunsAgain = errors.New("the run runs again")

// rerun re-runs proj's runs through Forgejo's rerun API: ErrNoRerun when
// Forgejo re-runs none (no rerun API, or an actions token without the
// right), the other failures joined, a refusal of a run whose jobs then
// show it runs again among them as errRunsAgain.
func (p *ChainPoller) rerun(ctx context.Context, proj kernel.Project, runs []ActionRun) error {
	repo := proj.Repo()
	token := p.Forgejo.Access(proj).Actions
	var errs []error
	for _, run := range runs {
		err := p.Forgejo.RerunActionRun(ctx, token, repo.Owner, repo.Name, run.ID)
		if errors.Is(err, ErrNoRerun) {
			return err
		}
		if err != nil {
			if jobs, jerr := p.Forgejo.ActionRunJobs(ctx, token, repo.Owner, repo.Name, run.ID); jerr == nil && slices.ContainsFunc(jobs, func(j ActionJob) bool { return !doneStatus(j.Status) }) {
				err = fmt.Errorf("run %d: %w: %v", run.Index, errRunsAgain, err)
			}
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// ErrNothingToRerun refuses a re-run of a head whose pending part is a
// run that has not ended, a skipped run or a required status alone.
var ErrNothingToRerun = errors.New("no run of the head can run again: Forgejo runs a run again only once it ended, and a skipped run or a pending required status never runs again")

// RerunStall is the stall card's "re-run again" on the stall of
// repository's head at sha: its stuck runs re-run now, the head row's
// re-run stamped anew. ErrStallGone when the head moved on from sha or
// concluded, ErrNothingToRerun when no run of it that ended is stuck, or
// one runs again, ErrNoRerun
// when Forgejo re-runs none: no rerun API, or the project's actions token
// without the right.
func (p *ChainPoller) RerunStall(ctx context.Context, repository, sha string) error {
	proj, ok, err := p.projectOf(ctx, repository)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no active project serves %s", repository)
	}
	seen, err := p.mainRuns(ctx, proj)
	if err != nil {
		return err
	}
	if len(seen) == 0 {
		return ErrNothingToRerun
	}
	head := seen[len(seen)-1]
	if head.CommitSHA != sha {
		return ErrStallGone{Head: head.CommitSHA}
	}
	_, cfg, _ := p.Policy().ProjectOf(repository)
	verdict, _, stuck, err := p.headVerdict(ctx, proj.Repo(), cfg.Chain.Resolved(), seen, sha)
	stuck = endedRuns(stuck)
	switch {
	case err != nil:
		return err
	case verdict != "pending":
		return ErrStallGone{Head: sha, Verdict: verdictWord(verdict)}
	case len(stuck) == 0:
		return ErrNothingToRerun
	}
	if err := p.rerun(ctx, proj, stuck); errors.Is(err, errRunsAgain) {
		return ErrNothingToRerun
	} else if err != nil {
		return err
	}
	return p.Store.MarkChainRerun(ctx, repository, sha)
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
// context.
func (p *ChainPoller) repair(ctx context.Context, repository string, run ActionRun, findings []string) {
	log.Printf("chain poller: %s head %s red: %s", repository, run.CommitSHA, strings.Join(findings, "; "))
	p.raiseChainAlert(ctx, repository, AlertChainRed, map[string]any{"sha": run.CommitSHA, "run": run.ID, "findings": findings})
	p.fileRepair(ctx, repository, run, findings)
}

// raiseChainAlert files the repository's open alert of kind — one row per
// project while it stands — before any card, so a repository whose own
// repair machinery files no card alerts all the same.
func (p *ChainPoller) raiseChainAlert(ctx context.Context, repository, kind string, detail map[string]any) {
	if _, err := p.Store.InsertAlert(ctx, Alert{Kind: kind, Source: repository, Fingerprint: repository, Detail: detail}); err != nil {
		log.Printf("chain poller: %s: raise %s: %v", repository, kind, err)
	}
}

// fileRepair files the repair card of repository's red head: one per
// repository while one holds it (repairHeld; a second red tick joins the
// open card's work), an agent card on the project's direct track whose
// objective carries the findings, the failing run's link and the issue
// numbers of the cards the head carried; where the project has no agents,
// a human card asking the same (RepairQuestion). The factory's own
// repository files none: mainfix owns a red push run there and the roll
// task a red roll, each with its own card.
func (p *ChainPoller) fileRepair(ctx context.Context, repository string, run ActionRun, findings []string) {
	if p.Own.Name != "" && repository == p.Own.String() {
		return
	}
	card, ok, err := p.Store.ChainCard(ctx, repository, SourceChainRepair)
	if err != nil {
		log.Printf("chain poller: %s: read the open repair card: %v", repository, err)
		return
	}
	if ok {
		switch held, err := p.repairHeld(ctx, card, run.CommitSHA); {
		case err != nil:
			log.Printf("chain poller: %s: read the close of repair card %s: %v", repository, cardName(card), err)
			return
		case held:
			return
		}
	}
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
	if proj.Agents == policy.AgentsNone {
		t, _, err := fileHumanTask(ctx, p.Store, p.Forgejo, p.Timeline, proj.Repo(), RepairQuestion(repository, run.CommitSHA, findings, runURL, issues), nil,
			kernel.Task{ID: kernel.NewTaskID(), Kind: "human", RiskClass: "standard", SHA: run.CommitSHA, Source: SourceChainRepair, Author: p.Forgejo.BotUser}, "")
		if err != nil {
			log.Printf("chain poller: %s: file the repair card: %v", repository, err)
			return
		}
		log.Printf("chain poller: %s: head %s red: human repair card %s", repository, run.CommitSHA, cardName(t))
		return
	}
	b := RepairCard(repository, run.CommitSHA, findings, runURL, issues)
	t, ref, err := FileAgentTask(ctx, p.Store, p.Forgejo, p.Workflows, p.Timeline, proj, b, nil, kernel.Task{
		ID: kernel.NewTaskID(), RiskClass: "standard", BudgetEUR: policy.CardBudget(p.Policy().Document.Budget, proj.Budget, policy.TrackDirect, 0),
		Objective: IssueObjective(b.Title, b.Body), SHA: run.CommitSHA, Source: SourceChainRepair,
	})
	if err != nil {
		log.Printf("chain poller: %s: file the repair card: %v", repository, err)
		return
	}
	log.Printf("chain poller: %s: head %s %s: repair card %s, issue #%d", repository, run.CommitSHA, findings[0], t.ID, ref.Number)
}

// RepairCard is the brief of the agent repair card of repository's red
// head at sha: findings name each red run and red required context,
// runURL is the failing run's page ("" without one), cards the issues of
// the cards whose change the head carried.
func RepairCard(repository, sha string, findings []string, runURL string, cards []int64) BriefText {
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
			issueRefs(cards))
	} else {
		b.WriteString("\nNo card's change rides this head; the chain alone is the work.\n")
	}
	b.WriteString("\nRead the run's log or the red status, find the cause, fix it on this card's branch from main's head, and push: the fix rides the chain again, and a green chain ends every wait.\n\nFiled by the factory.")
	brief := SourceBriefs[SourceChainRepair](BriefFacts{Name: repository})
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
	return err == nil && !botCloseRecorded(events, card), err
}

// issueRefs names issues as a person reads them: "#3, #5".
func issueRefs(issues []int64) string {
	refs := make([]string, len(issues))
	for i, n := range issues {
		refs[i] = fmt.Sprintf("#%d", n)
	}
	return strings.Join(refs, ", ")
}
