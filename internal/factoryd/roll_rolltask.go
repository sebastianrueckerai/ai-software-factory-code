package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.temporal.io/sdk/activity"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// Roll request states: the task a commit's images opened or were folded
// into, merged or failed with it, skipped when they changed nothing, or
// refused when one carries no signature by the factory's key, its task the
// human card that says so.
const (
	RollOpened  = "opened"
	RollMerged  = "merged"
	RollSkipped = "skipped"
	RollFailed  = "failed"
	RollRefused = "refused"
)

// RollRequest is factoryd's judgement of one main commit whose push run
// went green: Changes maps each roll target whose image differs from main's
// pin to the digest main CI published for the commit, what a roll cut at the
// commit pins; Committed, that the roll task's branch carries the commit.
// PRs are the pull requests merged among the commits it carries, the link
// each card reads to track its own deploy (roadmap 296).
type RollRequest struct {
	SHA        string
	Repository string
	RunID      int64
	State      string
	TaskID     string
	PRs        []int64
	Changes    map[string]string
	Summary    string
	Committed  bool
	// Head is the branch commit RollCommit wrote when it committed this.
	Head      string
	CreatedAt time.Time
	// FailedTasks are the roll tasks of this commit's earlier failed
	// attempts, oldest first: the roller tries a failed roll again on its own.
	FailedTasks []string
}

func (s *rollStore) RollRequestSeen(ctx context.Context, sha string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM roll_requests WHERE sha = $1)`, sha).Scan(&found)
	return found, err
}

// RollRuns bounds the push runs the roller judges on repository: first,
// the oldest it judged (0 for none), and carried, the newest a roll task
// carries (opened or merged): an older run going green later would roll
// main back.
func (s *rollStore) RollRuns(ctx context.Context, repository string) (first, carried int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(min(run_id), 0), COALESCE(max(run_id) FILTER (WHERE state IN ('opened', 'merged')), 0)
		FROM roll_requests WHERE repository = $1`, repository).Scan(&first, &carried)
	return first, carried, err
}

// OpenRollTask is repository's roll task still running, if any.
func (s *rollStore) OpenRollTask(ctx context.Context, repository string) (kernel.Task, bool, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT r.task_id FROM roll_requests r JOIN tasks t ON t.id = r.task_id
		WHERE r.repository = $1 AND r.state = 'opened' AND t.status <> ALL($2) ORDER BY r.run_id DESC LIMIT 1`,
		repository, cases.FinalStatuses).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return kernel.Task{}, false, nil
	}
	if err != nil {
		return kernel.Task{}, false, err
	}
	return s.Task(ctx, id)
}

func (s *rollStore) InsertRollRequest(ctx context.Context, r RollRequest) error {
	changes, err := json.Marshal(r.Changes)
	if err != nil {
		return err
	}
	var task *string
	if r.TaskID != "" {
		task = &r.TaskID
	}
	prs := r.PRs
	if prs == nil {
		prs = []int64{}
	}
	// a commit whose roll failed keeps its request: the retry writes the
	// new attempt over it and counts the failure
	res, err := s.db.ExecContext(ctx, `INSERT INTO roll_requests (sha, repository, run_id, state, task_id, prs, changes, summary)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (sha) DO UPDATE SET run_id = $3, state = $4, task_id = $5, prs = $6, changes = $7, summary = $8,
			committed = false, head = NULL, settled_at = NULL, created_at = now(),
			failed_tasks = roll_requests.failed_tasks || roll_requests.task_id
		WHERE roll_requests.state = 'failed'`, r.SHA, r.Repository, r.RunID, r.State, task, prs, changes, r.Summary)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("roll request %s exists", r.SHA)
	}
	return nil
}

// rollUndo is the SET clause that takes a retry's request back to the
// failed attempt it overwrote.
const rollUndo = `state = 'failed', task_id = failed_tasks[cardinality(failed_tasks)],
	failed_tasks = failed_tasks[1:cardinality(failed_tasks) - 1], committed = false, head = NULL, settled_at = now()`

// ForgetRollRequest takes back a request whose roll never started, so its
// commit is judged again: a first attempt's request goes, a retry's goes
// back to the failed attempt it overwrote, which keeps its place on the
// ladder.
func (s *rollStore) ForgetRollRequest(ctx context.Context, sha string) error {
	_, err := s.db.ExecContext(ctx, `WITH undone AS (
		UPDATE roll_requests SET `+rollUndo+`
		WHERE sha = $1 AND cardinality(failed_tasks) > 0 RETURNING sha)
		DELETE FROM roll_requests WHERE sha = $1 AND sha NOT IN (SELECT sha FROM undone)`, sha)
	return err
}

func (s *rollStore) DeleteRollRequest(ctx context.Context, sha string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM roll_requests WHERE sha = $1`, sha)
	return err
}

// TaskRolls are task's roll requests, oldest first: a write cuts the branch
// at the newest run's commit that holds main's files, pins that run's build,
// and carries the requests of that run and the older ones.
func (s *rollStore) TaskRolls(ctx context.Context, taskID string) ([]RollRequest, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sha, repository, run_id, state, committed, changes, summary, created_at, prs FROM roll_requests
		WHERE task_id = $1 ORDER BY run_id`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RollRequest
	for rows.Next() {
		r := RollRequest{TaskID: taskID}
		var changes []byte
		// the array arrives as a string through database/sql; pgx's
		// scanner decodes it into the slice (as cloudres does)
		if err := rows.Scan(&r.SHA, &r.Repository, &r.RunID, &r.State, &r.Committed, &changes, &r.Summary, &r.CreatedAt, pgtype.NewMap().SQLScanner(&r.PRs)); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(changes, &r.Changes); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UncommittedRolls are the roll requests of task its branch does not carry
// yet, oldest first.
func (s *rollStore) UncommittedRolls(ctx context.Context, taskID string) ([]RollRequest, error) {
	reqs, err := s.TaskRolls(ctx, taskID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(reqs, func(r RollRequest) bool { return r.Committed }), nil
}

func (s *rollStore) MarkRollsCommitted(ctx context.Context, taskID string, shas []string, head string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE roll_requests SET committed = true, head = $3 WHERE task_id = $1 AND sha = ANY($2)`, taskID, shas, head)
	return err
}

// RollHead is the branch commit RollCommit last wrote for task, "" before
// its first.
func (s *rollStore) RollHead(ctx context.Context, taskID string) (string, error) {
	var head sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT head FROM roll_requests WHERE task_id = $1 AND committed ORDER BY run_id DESC LIMIT 1`, taskID).Scan(&head)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return head.String, err
}

// RebaseRolls puts task's roll markings back where its branch is: two
// RollCommit runs can overlap (an attempt outliving its timeout), and the
// later one then finds the branch at an earlier commit the store itself
// wrote, its requests marked past it. Only a marking at that head is on
// the branch; the ones past it go back to pending, the next write cutting
// the branch again with them. It reports whether any request of the task
// is marked at head at all: false means the branch is at a commit factoryd
// does not know, another writer's move.
func (s *rollStore) RebaseRolls(ctx context.Context, taskID, head string) (bool, error) {
	var recorded bool
	err := s.db.QueryRowContext(ctx, `WITH stale AS (
		UPDATE roll_requests SET committed = false, head = ''
		WHERE task_id = $1 AND committed AND head <> $2 AND EXISTS (
			SELECT 1 FROM roll_requests r WHERE r.task_id = $1 AND r.committed AND r.head = $2)
		RETURNING 1)
		SELECT EXISTS (SELECT 1 FROM roll_requests WHERE task_id = $1 AND committed AND head = $2)`,
		taskID, head).Scan(&recorded)
	return recorded, err
}

// RollTaskPRs are the pull requests of repository's roll tasks.
func (s *rollStore) RollTaskPRs(ctx context.Context, repository string) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT pr_number FROM tasks WHERE source = $1 AND repository = $2 AND pr_number <> 0 ORDER BY pr_number`,
		kernel.SourceRoll, repository)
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
		out = append(out, n)
	}
	return out, rows.Err()
}

// SettleRollRequests follows the roll tasks that ended: a done or merged
// task's committed requests merged, and the ones folded in after its
// last commit forgotten, so the next poll judges their images again; a
// task that ended otherwise fails its requests; a request whose task or
// card never got filed is forgotten. A failed settle ends its commit's
// Deploy now window in the same statement, so a poll that dies after the
// settle cannot leave the window standing. It returns the requests it
// settled, whose verdicts the caller reports as commit statuses (roadmap
// 297).
func (s *rollStore) SettleRollRequests(ctx context.Context) ([]RollRequest, error) {
	rows, err := s.db.QueryContext(ctx, `WITH forgotten AS (
		SELECT r.sha FROM roll_requests r WHERE r.state IN ('opened', 'refused') AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.id = r.task_id)
			OR r.state = 'opened' AND NOT r.committed AND EXISTS (SELECT 1 FROM tasks t WHERE t.id = r.task_id AND t.status IN ('done', 'merged'))),
	gone AS (
		DELETE FROM roll_requests WHERE sha IN (SELECT sha FROM forgotten) AND cardinality(failed_tasks) = 0 RETURNING sha),
	undone AS (
		UPDATE roll_requests SET `+rollUndo+`
		WHERE sha IN (SELECT sha FROM forgotten) AND cardinality(failed_tasks) > 0 RETURNING sha),
	settled AS (
		UPDATE roll_requests r SET settled_at = now(), state = CASE WHEN t.status IN ('done', 'merged') THEN 'merged' ELSE 'failed' END
		FROM tasks t WHERE r.state = 'opened' AND t.id = r.task_id AND t.status = ANY($1 || ARRAY['merged'])
		AND r.sha NOT IN (SELECT sha FROM forgotten)
		RETURNING r.sha, r.state),
	ended AS (
		UPDATE releases SET deploy_now = '' WHERE deploy_now IN (SELECT sha FROM settled WHERE state = 'failed')
		RETURNING repository)
	SELECT r.sha, r.state FROM settled r`, cases.FinalStatuses)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var settled []RollRequest
	for rows.Next() {
		var r RollRequest
		if err := rows.Scan(&r.SHA, &r.State); err != nil {
			return nil, err
		}
		settled = append(settled, r)
	}
	return settled, rows.Err()
}

// FailedRolls are repository's roll requests that failed since the last
// one merged, oldest first: the roll ladder's attempts. None before a
// merged roll counts — the ladder climbs from the last success.
func (s *rollStore) FailedRolls(ctx context.Context, repository string) ([]RollRequest, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT sha, run_id, task_id, summary, failed_tasks FROM roll_requests
		WHERE repository = $1 AND state = 'failed'
		AND run_id > COALESCE((SELECT max(run_id) FROM roll_requests WHERE repository = $1 AND state = 'merged'), 0)
		ORDER BY run_id`, repository)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RollRequest
	for rows.Next() {
		var r RollRequest
		if err := rows.Scan(&r.SHA, &r.RunID, &r.TaskID, &r.Summary, pgtype.NewMap().SQLScanner(&r.FailedTasks)); err != nil {
			return nil, err
		}
		r.Repository = repository
		out = append(out, r)
	}
	return out, rows.Err()
}

// RetryableRoll is the commit whose failed roll the roller tries again:
// repository's newest request is a failed one that settled at least
// backoff ago by the database's clock, no roll is open, and fewer than bound attempts failed
// since the last merged roll. A newer request of any state, a new head's,
// takes the place of the retry.
func (s *rollStore) RetryableRoll(ctx context.Context, repository string, backoff time.Duration, bound int) (string, bool, error) {
	var sha string
	err := s.db.QueryRowContext(ctx, `SELECT sha FROM roll_requests
		WHERE repository = $1 AND state = 'failed' AND settled_at <= now() - make_interval(secs => $2)
		AND run_id = (SELECT max(run_id) FROM roll_requests WHERE repository = $1)
		AND NOT EXISTS (SELECT 1 FROM roll_requests WHERE repository = $1 AND state = 'opened')
		AND (SELECT COALESCE(sum(1 + cardinality(failed_tasks)), 0) FROM roll_requests WHERE repository = $1 AND state = 'failed'
			AND run_id > COALESCE((SELECT max(run_id) FROM roll_requests WHERE repository = $1 AND state = 'merged'), 0)) < $3
		LIMIT 1`, repository, backoff.Seconds(), bound).Scan(&sha)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return sha, err == nil, err
}

// StandingQuestion is repository's human card still waiting whose ask
// carries marker: the question the marker names stands, no ladder
// escalates twice while it does, and its answer, when one comes, is the
// card's to consume.
func (s *rollStore) StandingQuestion(ctx context.Context, repository, marker string) (kernel.Task, bool, error) {
	return s.oneTask(ctx, `repository = $1 AND kind = 'human' AND status = ANY($3) AND objective LIKE '%' || $2 || '%'`,
		repository, marker, cases.HumanCardWaits)
}

// RollRetirees are repository's cards whose reason its newest merged roll,
// roll, took away, oldest first: the failed roll cards filed before roll
// that carry no newer run, the roll ladder's human card asked before roll
// settled, and the human card of a refused commit older than roll's run.
// A card whose close factoryd recorded is left to that close. With no
// merged roll there is none.
func (s *rollStore) RollRetirees(ctx context.Context, repository string) (roll kernel.Task, cards []kernel.Task, err error) {
	var id string
	var run int64
	var settled time.Time
	err = s.db.QueryRowContext(ctx, `SELECT task_id, run_id, settled_at FROM roll_requests
		WHERE repository = $1 AND state = 'merged' ORDER BY run_id DESC LIMIT 1`, repository).Scan(&id, &run, &settled)
	if errors.Is(err, sql.ErrNoRows) {
		return kernel.Task{}, nil, nil
	}
	if err != nil {
		return kernel.Task{}, nil, err
	}
	roll, ok, err := s.Task(ctx, id)
	if err != nil || !ok {
		return kernel.Task{}, nil, err
	}
	cards, err = s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE repository = $1 AND (
			source = $2 AND status = 'failed' AND created_at < $5 AND NOT EXISTS (SELECT 1 FROM roll_requests r
				WHERE r.repository = $1 AND r.run_id > $6 AND (r.task_id = tasks.id OR tasks.id = ANY(r.failed_tasks)))
			OR source = $3 AND status = ANY($8) AND created_at < $7
			OR source = $4 AND status = ANY($8) AND EXISTS (SELECT 1 FROM roll_requests r
				WHERE r.task_id = tasks.id AND r.state = 'refused' AND r.run_id < $6))
		AND NOT EXISTS (SELECT 1 FROM intake_events e WHERE e.task_id = tasks.id AND e.kind = $9 AND e.comment_id = tasks.issue_number)
		ORDER BY created_at, id`, repository, kernel.SourceRoll, kernel.SourceRollFailed, kernel.SourceRollRefused, roll.CreatedAt, run, settled, cases.HumanCardWaits, cases.IntakeFactoryClosed)
	return roll, cards, err
}

// bumpDigest points the one pinned reference to image in a manifest at
// digest, and changes nothing else.
func bumpDigest(content []byte, image, digest string) ([]byte, error) {
	ref, old, err := pinnedRef(content, image)
	if err != nil {
		return nil, err
	}
	return bytes.Replace(content, []byte(ref), []byte(strings.TrimSuffix(ref, old)+digest), 1), nil
}

// commitValue is factoryd's FACTORY_COMMIT in its manifest, the commit
// its images come from, which the schema copier orders its build by.
var commitValue = regexp.MustCompile(`(- name: FACTORY_COMMIT\n\s+value: )"[0-9a-f]{40}"`)

// pinnedCommit captures the sha of factoryd's FACTORY_COMMIT.
var pinnedCommit = regexp.MustCompile(`- name: FACTORY_COMMIT\n\s+value: "([0-9a-f]{40})"`)

// FullSHA is a commit's full sha.
var FullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// setCommit points factoryd's FACTORY_COMMIT in its manifest at sha, the
// commit whose images the roll pins, and changes nothing else.
func setCommit(content []byte, sha string) ([]byte, error) {
	if n := len(commitValue.FindAll(content, -1)); n != 1 {
		return nil, fmt.Errorf("%d FACTORY_COMMIT values, want exactly 1", n)
	}
	return commitValue.ReplaceAll(content, []byte(`${1}"`+sha+`"`)), nil
}

// registryPath is a pinned reference's repository path in its registry:
// git.example/sf/ci-runner@sha256:... is sf/ci-runner.
func registryPath(ref string) string {
	name, _, _ := strings.Cut(ref, "@")
	_, path, _ := strings.Cut(name, "/")
	return path
}

func rollTarget(name string) (RollTarget, bool) {
	for _, t := range RollTargets {
		if t.Name == name {
			return t, true
		}
	}
	return RollTarget{}, false
}

// RollerStore is what the roller keeps: the roll requests and the tasks
// it files.
type RollerStore interface {
	CreateTask(ctx context.Context, t kernel.Task) error
	CreateHumanCard(ctx context.Context, t kernel.Task, ask cases.HumanAsk) (kernel.Task, bool, error)
	RollTaskPRs(ctx context.Context, repository string) ([]int64, error)
	MergedCardCommits(ctx context.Context, repository string, shas []string) (map[string]int64, error)
	SetAgentSummary(ctx context.Context, id, summary string) error
	RollRequestSeen(ctx context.Context, sha string) (bool, error)
	RollRuns(ctx context.Context, repository string) (first, carried int64, err error)
	OpenRollTask(ctx context.Context, repository string) (kernel.Task, bool, error)
	InsertRollRequest(ctx context.Context, r RollRequest) error
	DeleteRollRequest(ctx context.Context, sha string) error
	SettleRollRequests(ctx context.Context) ([]RollRequest, error)
	FailedRolls(ctx context.Context, repository string) ([]RollRequest, error)
	RetryableRoll(ctx context.Context, repository string, backoff time.Duration, bound int) (string, bool, error)
	ForgetRollRequest(ctx context.Context, sha string) error
	StandingQuestion(ctx context.Context, repository, marker string) (kernel.Task, bool, error)
	RollRetirees(ctx context.Context, repository string) (kernel.Task, []kernel.Task, error)
	IntakeEvents(ctx context.Context, taskID string) ([]kernel.IntakeEvent, error)
	ProjectByRepository(ctx context.Context, repository string) (kernel.Project, bool, error)
	// the backstop of the cheap merge turn (roll_mainfix.go)
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	InsertIntakeEvent(ctx context.Context, e kernel.IntakeEvent) (int64, error)
	ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error
	// a revert on a project without agents is a human card (FileFactoryPRTask)
	TaskByIssue(ctx context.Context, repository string, issueNumber int64) (kernel.Task, bool, error)
	SetTaskPR(ctx context.Context, id string, number int64) error
	WaitingQueueHeads(ctx context.Context) ([]string, error)
	PauseQueue(ctx context.Context, p cases.QueuePause) (bool, error)
	QueuePause(ctx context.Context, project string) (cases.QueuePause, bool, error)
	SetQueuePauseRevert(ctx context.Context, project, taskID string) error
	ClearQueuePause(ctx context.Context, project string) error
	// the hold while a plan is open on main (markHeld, setFlux)
	OpenGroups(ctx context.Context) (map[string][]gateresults.Group, error)
	Release(ctx context.Context, repository string) (Release, error)
	ClearDeployNow(ctx context.Context, repository, commit string) error
	ChainCard(ctx context.Context, repository, source string) (kernel.Task, bool, error)
	QueuedPlans(ctx context.Context, repository string) ([]int64, error)
}

// FluxSwitch reads and sets the suspend of a Flux Kustomization.
type FluxSwitch interface {
	KustomizationState(ctx context.Context, namespace, name string) (kube.FluxState, error)
	SuspendKustomization(ctx context.Context, namespace, name string, suspend bool) error
}

// Roller opens the roll of the code repository: for the push
// runs of main whose three image jobs are green (the run itself may still
// run) and it has not
// judged, newest first and none older than a commit a roll carries, it
// compares the images the run published
// (the registry tags of the commit's short sha) with the ones k8s/ pins,
// and for a changed image files a task of source roll whose one commit
// bumps the digests; while a roll task is open, every newer run is folded
// into it, its branch cut again at the newer run's commit. A changed image
// without a signature by SigningKey refuses the commit: a human card says
// why, and nothing of it rolls. It judges each commit once. While a plan's
// group is open on main, only Deploy now's commit rolls (markHeld), and the
// factory's Kustomization stays suspended, from the plan's first card in the
// merge queue on, but while a roll goes out (setFlux).
type Roller struct {
	Forgejo  *forge.Forgejo
	Registry *registry.Registry
	// SigningKey is the public half of main CI's cosign key (k8s/cosign.pub).
	SigningKey *ecdsa.PublicKey
	Store      RollerStore
	Workflows  Workflows
	// Timeline records the events of the tasks it files.
	Timeline *Timeline
	Repo     kernel.Repo
	Token    string // reads the repository's Actions
	Budget   func() policy.Budget
	// LinkHosts are policy.yaml's link_hosts: links in the carried
	// subjects and titles may point there or at the Forgejo host
	LinkHosts func() []string
	Poll      time.Duration
	// Scrub cleans the job log lines a fix-forward card carries of secrets
	Scrub *redact.Scrubber
	// Flux suspends the factory's own Kustomization while held (setFlux)
	Flux FluxSwitch
	// Kube and Namespace read the factory's Deployments: a retried roll is
	// judged live only when they run main's pins.
	Kube      DeploymentReader
	Namespace string

	// heldPosted is main's newest commit markHeld last marked held, heldLogged
	// the one it last said held; heldErr the text of its last refused mark,
	// logged once
	heldPosted, heldLogged, heldErr string
	// waited is the runs whose wait for main's files was judged, each with
	// the main head it was judged against: such a run is judged again only
	// when main's head moves, and its wait is logged once
	waited map[int64]string
	// main is main's head as a roll reads it, read once per poll
	main *mainHead
	// conflicted is "<red sha> <main's head>" of the main-red revert that
	// last conflicted: the revert clones main again only once main moved
	conflicted string
	// fluxLevel is the suspend setFlux last set, "suspended" or "resumed",
	// "" since the start or a refused set; fluxErr is the text of its last refused suspend,
	// fluxReadErr of its last failed read of Flux's state, each logged
	// once; fluxNoted is the hold's ask a refused suspend was noted on
	fluxLevel, fluxErr, fluxReadErr string
	fluxNoted                       int64
	// fluxWaiting is the newest commit that goes live through Flux alone
	// met while a queued plan card held Flux: Flux stays resumed until it
	// applied that commit or a newer one (judgedLive, setFlux). A restart
	// forgets it, and the commit, still unjudged, takes the same path again.
	fluxWaiting   forge.ActionRun
	unreadyLogged string
	// stall is the main run stalledMain last saw blocked with a red job,
	// and since when
	stall struct {
		run  int64
		seen time.Time
	}
}

// Run polls until ctx ends. A failed poll logs once until it recovers.
func (r *Roller) Run(ctx context.Context) {
	var last string
	for {
		if err := r.poll(ctx); err != nil && err.Error() != last {
			log.Printf("roller: %v", err)
			last = err.Error()
		} else if err == nil {
			last = ""
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(r.Poll):
		}
	}
}

// runsPage is how many runs one read of the runs list asks for: a run
// carries its event payload, so a page of 20 answers about 470 KB and a
// page of 50 passes MaxForgejoAnswer.
// Walking pages by (page-1)*n needs the forge to honor the limit asked.
const runsPage = 20

func (r *Roller) poll(ctx context.Context) error {
	settled, err := r.Store.SettleRollRequests(ctx)
	if err != nil {
		return err
	}
	stuck := false
	for _, req := range settled {
		if req.State == RollMerged {
			r.rollStatus(ctx, req.SHA, "success", "roll task done: the change runs live")
		} else {
			r.rollStatus(ctx, req.SHA, "failure", "roll task failed: the change does not run live")
			stuck = true
		}
	}
	if stuck {
		r.escalateRolls(ctx)
	}
	r.retireRolls(ctx)
	// the queue before the groups: a plan card counts as queued from its
	// approval wait until it merged, so one that merges between the two
	// reads counts in one
	queued, err := r.Store.QueuedPlans(ctx, r.Repo.String())
	if err != nil {
		return err
	}
	all, err := r.Store.OpenGroups(ctx)
	if err != nil {
		return err
	}
	release, err := r.Store.Release(ctx, r.Repo.String())
	if err != nil {
		return err
	}
	groups, deploy := all[r.Repo.String()], release.DeployNow
	held := len(groups) > 0
	if !held {
		r.heldPosted, r.heldLogged = "", ""
	}
	// with no Deploy now the level needs no runs, unless a commit waits on
	// Flux while no plan is open (an open plan forgets it): set before they
	// are read, so a poll that fails on them or on main's state holds a
	// plan's merge all the same; a refused resume ends the poll after
	// main's state
	var level error
	early := deploy == "" && (r.fluxWaiting.ID == 0 || held)
	if early {
		_, level = r.setFlux(ctx, nil, groups, queued, "")
	}
	runs, err := r.Forgejo.ActionRuns(ctx, r.Token, r.Repo.Owner, r.Repo.Name, url.Values{"event": {"push"}, "limit": {strconv.Itoa(runsPage)}})
	if err != nil {
		return errors.Join(level, err)
	}
	r.main = nil
	for id := range r.waited {
		if !slices.ContainsFunc(runs, func(x forge.ActionRun) bool { return x.ID == id }) {
			delete(r.waited, id)
		}
	}
	if err := r.mainState(ctx, runs); err != nil {
		return errors.Join(level, err)
	}
	if held {
		if err := r.markHeld(ctx, runs, groups, deploy); err != nil {
			return errors.Join(level, err)
		}
	}
	if !early {
		deploy, level = r.setFlux(ctx, runs, groups, queued, deploy)
	}
	if level != nil {
		return level
	}
	first, carried, err := r.Store.RollRuns(ctx, r.Repo.String())
	if err != nil {
		return err
	}
	retry, _, err := r.Store.RetryableRoll(ctx, r.Repo.String(), rollRetryBackoff, rollAttemptBound)
	if err != nil {
		return err
	}
	if head := newestMain(runs); head == nil || head.CommitSHA != retry {
		retry = "" // a newer head is not rolled by its predecessor's retry
	}
	var green []forge.ActionRun
	for _, run := range runs {
		if run.PrettyRef != kernel.MainBranch || len(run.CommitSHA) < 7 {
			continue
		}
		if held && run.CommitSHA != deploy {
			continue // while held, only Deploy now's commit rolls
		}
		// a run older than the first judged, or than a commit a roll
		// carries, would roll main back
		if run.ID < first || run.ID <= carried {
			continue
		}
		if seen, err := r.Store.RollRequestSeen(ctx, run.CommitSHA); err != nil {
			return err
		} else if seen && run.CommitSHA != retry {
			continue
		}
		// a run that waits for main's files is judged again when main's head
		// moves
		if head := newestMain(runs); head != nil && r.waited[run.ID] == head.CommitSHA {
			continue
		}
		ok, err := r.imagesGreen(ctx, run.CommitSHA)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		green = append(green, run)
	}
	if len(green) == 0 {
		return nil
	}
	// newest first: the newest changed images file (or fold) the roll, and
	// the older runs fall below it
	slices.SortFunc(green, func(a, b forge.ActionRun) int { return cmp.Compare(b.ID, a.ID) })
	if first == 0 {
		green = green[:1] // the first judgement: the newest only
	}
	for _, run := range green {
		if done, err := r.judge(ctx, run, runs, !held && len(queued) > 0); err != nil || done {
			return err
		}
	}
	return nil
}

// markHeld says once per commit why main's newest push commit does not
// roll while groups are open on main, unless it is deploy, the commit an
// approver's Deploy now released. A commit the roller has not judged gets
// factory/roll success with a held description: the chain requires the
// context on main's head, so without it no merged card would end done, a
// plan's cards that wait on done would never start, and the hold would
// never end. A judged commit keeps its verdict: an open roll's pending, a
// failed roll's failure. A mark Forgejo refuses is posted again by the next
// poll, and the poll goes on.
func (r *Roller) markHeld(ctx context.Context, runs []forge.ActionRun, groups []gateresults.Group, deploy string) error {
	head := newestMain(runs)
	if head == nil || head.CommitSHA == deploy {
		return nil
	}
	reason := HoldReason(groups)
	seen, err := r.Store.RollRequestSeen(ctx, head.CommitSHA)
	switch {
	case err != nil:
		return err
	case seen && head.CommitSHA == r.heldLogged:
		return nil
	case !seen && head.CommitSHA == r.heldPosted:
		return nil
	case !seen:
		mark := forge.CommitStatus{State: "success", Context: rollStatusContext, Description: "held: " + reason + "; the roll follows once no plan is open on main"}
		if err := r.Forgejo.CreateCommitStatus(ctx, r.Repo.Owner, r.Repo.Name, head.CommitSHA, mark); err != nil {
			if err.Error() != r.heldErr {
				log.Printf("roller: %s: mark %s held: %v: the next poll posts it again", reason, head.CommitSHA, err)
				r.heldErr = err.Error()
			}
			return nil
		}
		r.heldPosted = head.CommitSHA
	}
	r.heldErr = ""
	log.Printf("roller: %s: no roll until no plan is open on main", reason)
	r.heldLogged = head.CommitSHA
	return nil
}

// setFlux keeps the factory's Kustomization, which applies the code
// repository's k8s/ at every merge to main, suspended while groups hold
// production or a plan's card is in the merge queue (fluxHold), and
// resumed otherwise, so no manifest goes live during a hold, the plan's
// first merge included. An open roll and deploy, Deploy now's commit, go out through
// Flux: deploy has gone out once it was judged, no roll is open and Flux
// applied main's newest push commit; then its Deploy now is spent and
// setFlux answers "". The commit waiting on Flux (fluxWaiting) keeps it
// resumed while no group is open, until Flux applied it or a newer push
// commit; a group forgets it, and the hold suspends. A refused resume ends
// the poll: no roll goes out without Flux. A refused suspend does not,
// since rolls stay held: it is logged and noted on the hold's ask.
func (r *Roller) setFlux(ctx context.Context, runs []forge.ActionRun, groups []gateresults.Group, queued []int64, deploy string) (string, error) {
	reason := fluxHold(groups, queued)
	_, rollOpen, err := r.Store.OpenRollTask(ctx, r.Repo.String())
	if err != nil {
		return deploy, err
	}
	goingOut := false
	if deploy != "" {
		seen, err := r.Store.RollRequestSeen(ctx, deploy)
		if err != nil {
			return deploy, err
		}
		goingOut = !seen || rollOpen || r.fluxBehind(ctx, runs)
		if !goingOut {
			if err := r.Store.ClearDeployNow(ctx, r.Repo.String(), deploy); err != nil {
				return deploy, err
			}
			deploy = ""
		}
	}
	if r.fluxWaiting.ID != 0 {
		if len(groups) > 0 || r.fluxApplied(ctx, runs, r.fluxWaiting) {
			r.fluxWaiting = forge.ActionRun{}
		} else {
			goingOut = true
		}
	}
	return deploy, r.setLevel(ctx, reason != "" && !rollOpen && !goingOut, reason)
}

// setLevel sends the factory's Kustomization its suspend, reason naming
// what holds it. A refused resume is the error. A refused suspend is
// logged and noted on the hold's ask, and is no error.
func (r *Roller) setLevel(ctx context.Context, suspend bool, reason string) error {
	if err := r.Flux.SuspendKustomization(ctx, kube.FluxNamespace, kube.FactoryKustomization, suspend); err != nil {
		r.fluxLevel = "" // unknown: the next success says the level
		if !suspend {
			return fmt.Errorf("the factory's Kustomization could not be resumed: %w: no roll until it is", err)
		}
		if err.Error() != r.fluxErr {
			log.Printf("roller: %s: the factory's Kustomization could not be suspended (%v): a change under k8s/ goes live at its merge", reason, err)
			r.fluxErr = err.Error()
		}
		return r.noteFluxRefused(ctx)
	}
	r.fluxErr = ""
	level := "resumed"
	if suspend {
		level = "suspended"
	}
	if level != r.fluxLevel {
		if suspend {
			log.Printf("roller: %s: the factory's Kustomization is suspended", reason)
		} else {
			log.Printf("roller: the factory's Kustomization is resumed")
		}
		r.fluxLevel = level
	}
	return nil
}

// fluxHold names what holds the factory's Kustomization: the plans open
// on main, else the plans with a card in the merge queue (queued, their
// issues), whose merge would open their group; "" when none does. Rolls
// stay held by the open groups alone (markHeld).
func fluxHold(groups []gateresults.Group, queued []int64) string {
	if len(groups) > 0 {
		return HoldReason(groups)
	}
	if len(queued) == 0 {
		return ""
	}
	plans := make([]string, len(queued))
	for i, issue := range queued {
		plans[i] = fmt.Sprintf("#%d", issue)
	}
	if len(plans) == 1 {
		return "plan " + plans[0] + " has a card in the merge queue"
	}
	return "plans " + textutil.AndList(plans) + " have cards in the merge queue"
}

// fluxBehind answers whether the factory's Kustomization has not applied
// main's newest push commit yet.
func (r *Roller) fluxBehind(ctx context.Context, runs []forge.ActionRun) bool {
	head := newestMain(runs)
	return head == nil || !r.fluxApplied(ctx, runs, *head)
}

// fluxApplied answers whether the factory's Kustomization has applied
// run's commit or a newer push commit of main, by run order among runs. A
// state Flux does not tell counts as not yet, logged once.
func (r *Roller) fluxApplied(ctx context.Context, runs []forge.ActionRun, run forge.ActionRun) bool {
	state, err := r.Flux.KustomizationState(ctx, kube.FluxNamespace, kube.FactoryKustomization)
	if err != nil {
		if err.Error() != r.fluxReadErr {
			log.Printf("roller: the factory's Kustomization could not be read (%v): it stays resumed, and what goes out through it waits", err)
			r.fluxReadErr = err.Error()
		}
		return false
	}
	r.fluxReadErr = ""
	return slices.ContainsFunc(runs, func(x forge.ActionRun) bool {
		return x.PrettyRef == kernel.MainBranch && x.ID >= run.ID && len(x.CommitSHA) >= 7 && strings.HasSuffix(state.Applied, x.CommitSHA)
	})
}

// fluxRefusedNote is what a refused suspend notes on the hold's ask.
const fluxRefusedNote = "The factory's Kustomization flux-system/factory could not be suspended, so a change under k8s/ goes live at its merge while production is held. The roller's log names the error."

// noteFluxRefused notes a refused suspend once on the hold's ask, the code
// repository's newest card of SourceProductionHeld while it waits. Before
// the keeper files the ask, the log alone says it.
func (r *Roller) noteFluxRefused(ctx context.Context) error {
	ask, ok, err := r.Store.ChainCard(ctx, r.Repo.String(), kernel.SourceProductionHeld)
	if err != nil || !ok || kernel.Final(ask.Status) || ask.IssueNumber == 0 || ask.IssueNumber == r.fluxNoted {
		return err
	}
	if err := r.Forgejo.CommentOnce(ctx, r.Repo.Owner, r.Repo.Name, ask.IssueNumber, fluxRefusedNote); err != nil {
		return fmt.Errorf("note the refused suspend on the hold's ask #%d: %w", ask.IssueNumber, err)
	}
	r.fluxNoted = ask.IssueNumber
	return nil
}

// imageContexts are main CI's three image jobs' commit-status contexts:
// the images they publish are what a roll rolls.
var imageContexts = []string{"ci / image (push)", "ci / image-sandbox (push)", "ci / image-runner (push)"}

// imagesGreen reads whether sha's three image jobs report success. The
// roller judges a run on this, not on the run's own state: the run may
// still be running when its images are green.
func (r *Roller) imagesGreen(ctx context.Context, sha string) (bool, error) {
	cs, err := r.Forgejo.CombinedStatus(ctx, r.Repo.Owner, r.Repo.Name, sha)
	if err != nil {
		return false, err
	}
	green := map[string]bool{}
	for _, s := range cs.Statuses {
		if s.State == "success" && slices.Contains(imageContexts, s.Context) {
			green[s.Context] = true
		}
	}
	return len(green) == len(imageContexts), nil
}

// rollStatusContext is the commit-status context the roller reports its
// verdict under, and the factory's project file requires: success means the
// commit's change runs live or, with a description starting held:, that the
// roller does not block the commit while no roll may start; its runs alone
// decide its chain verdict. Failure means it will not run live, pending
// means a roll task is carrying it or, with held:, that the open roll is cut
// before it and its later runs carry the change.
const rollStatusContext = "factory/roll"

// rollStatus reports the roller's verdict on sha as a commit status. A
// status the API refuses is logged, not fatal: the card and the roll
// request, not the status, are the record.
func (r *Roller) rollStatus(ctx context.Context, sha, state, description string) {
	if err := r.Forgejo.CreateCommitStatus(ctx, r.Repo.Owner, r.Repo.Name, sha,
		forge.CommitStatus{State: state, Context: rollStatusContext, Description: description}); err != nil {
		log.Printf("roller: %s: report %s: %v", sha, state, err)
	}
}

// rollAttemptBound is how many roll requests fail since the last merged
// roll before the ladder asks a human: three attempts, each its own card
// with its own failure, is a stuck pipeline no fourth automatic attempt
// solves. A merged roll resets the ladder to zero.
const rollAttemptBound = 3

// rollRetryBackoff is how long after a roll request failed the roller
// starts the next attempt for the same commit, until the failures reach
// rollAttemptBound. A newer commit's request takes the retry's place.
const rollRetryBackoff = 10 * time.Minute

// escalateRolls is the roll ladder's end. A roll request settled failed
// this poll (each settles once) and the failures since the last merged
// roll at the bound: the question reaches a person (try the roll again,
// not now, or end the card) once per climb, never twice while the
// question stands. A failure that settles after the card closed climbs
// again.
func (r *Roller) escalateRolls(ctx context.Context) {
	reqs, err := r.Store.FailedRolls(ctx, r.Repo.String())
	if err != nil {
		log.Printf("roller: read the failed rolls: %v", err)
		return
	}
	failures := 0
	for _, req := range reqs {
		failures += 1 + len(req.FailedTasks)
	}
	if failures < rollAttemptBound {
		return
	}
	if _, standing, err := r.Store.StandingQuestion(ctx, r.Repo.String(), cases.RollAskMarker); err != nil || standing {
		if err != nil {
			log.Printf("roller: read the standing question: %v", err)
		}
		return
	}
	var failed []RollFailure
	for _, req := range reqs {
		title, _, _ := strings.Cut(req.Summary, "\n\n")
		for _, id := range append(slices.Clone(req.FailedTasks), req.TaskID) {
			f := RollFailure{Title: title}
			if t, ok, err := r.Store.Task(ctx, id); err == nil && ok {
				f.Issue = t.IssueNumber
			}
			failed = append(failed, f)
		}
	}
	q := RollFailedQuestion(failed)
	if _, err := EscalateToHuman(ctx, r.Store, r.Forgejo, r.Repo, q, "the roller", kernel.Task{Source: kernel.SourceRollFailed}); err != nil {
		log.Printf("roller: escalate the failed rolls: %v", err)
	}
}

// retireRolls closes the cards whose reason the newest merged roll took
// away (RollRetirees) as factoryd's own, each with a comment that names
// the roll, a card's live ask withdrawn first. It reads the store on each
// poll, so the next poll tries a close that failed again, and a restart
// loses none.
func (r *Roller) retireRolls(ctx context.Context) {
	roll, cards, err := r.Store.RollRetirees(ctx, r.Repo.String())
	if err != nil {
		log.Printf("roller: read the cards a merged roll retires: %v", err)
		return
	}
	for _, t := range cards {
		why := "was filed, so rolls work again"
		switch t.Source {
		case kernel.SourceRoll:
			why = "failed and carries newer images, so this card needs no retry"
		case kernel.SourceRollRefused:
			why = "was filed and carries signed images of a newer commit"
		}
		msg := fmt.Sprintf("Roll card %s merged after this card %s. Closing this issue.", cases.ShownName(roll), why)
		err := r.Timeline.WithdrawAsk(ctx, t, msg, nil)
		if err == nil {
			err = CloseIssueAsFactory(ctx, r.Store, r.Forgejo, t, msg)
		}
		if err != nil {
			log.Printf("roller: close card %s, which roll card %s retires: %v", cases.CardLogName(t), cases.CardLogName(roll), err)
			continue
		}
		log.Printf("roller: roll card %s merged: card %s closes", cases.CardLogName(roll), cases.CardLogName(t))
	}
}

// RollFailure is one failed roll task of the roll ladder's end: the roll's
// title, which names its commit, and its card's issue, 0 for none.
type RollFailure struct {
	Title string
	Issue int64
}

// RollFailedQuestion is the roll ladder's end's question over the failed
// roll tasks, oldest first: try the roll again, not now, or end the card.
func RollFailedQuestion(failed []RollFailure) cases.HumanQuestion {
	facts := make([]string, len(failed))
	for i, f := range failed {
		facts[i] = fmt.Sprintf("- %s — roll task failed: the change does not run live", f.Title)
		if f.Issue > 0 {
			facts[i] += fmt.Sprintf(" (card #%d)", f.Issue)
		}
	}
	var cards []int64
	for _, f := range failed {
		if f.Issue > 0 {
			cards = append(cards, f.Issue)
		}
	}
	happened := ""
	if len(cards) > 0 {
		happened = "The failed roll cards: " + IssueRefs(cards) + "."
	}
	b := cases.SourceBriefs[kernel.SourceRollFailed](cases.BriefFacts{Name: strconv.Itoa(len(failed))})
	return cases.HumanQuestion{
		Ask: b.Title,
		Why: b.Why,
		Info: "The roll tasks that carry main's images into k8s/ keep failing, so the repository pins the last images that went live and every card merged since waits on a green chain." +
			fmt.Sprintf("\n\nThe failed attempts, oldest first:\n%s\n\nTry the roll again starts one roll task of main's newest green images. Not now leaves this card waiting. End the card ends it, and the images stay pinned as they are until a new roll merges.", strings.Join(facts, "\n")),
		Recommendation: "Try the roll again, after reading the newest failed card's reason",
		Recommended:    cases.AnswerRetryRoll,
		Source:         "the roller",
		Choices:        cases.Choices(cases.ActRetry+"/"+cases.VariantRoll, cases.KeyPark, cases.ActClose),
		Happened:       happened,
		Waits:          "Every card merged since the last roll waits for a green chain.",
	}
}

// RollRetryStore is what RetryRoll reads and writes.
type RollRetryStore interface {
	FailedRolls(ctx context.Context, repository string) ([]RollRequest, error)
	DeleteRollRequest(ctx context.Context, sha string) error
	OpenGroups(ctx context.Context) (map[string][]gateresults.Group, error)
	InsertIntakeEvent(ctx context.Context, e kernel.IntakeEvent) (int64, error)
	IntakeEvents(ctx context.Context, taskID string) ([]kernel.IntakeEvent, error)
	ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error
}

// RetryRoll is the failed-roll card's Retry the roll, the work of its
// answer: it resets the ladder. The failed attempts' requests go, their
// commits unjudged again, and card t closes as factoryd's own, so the
// roller's next poll files one fresh roll of main's newest green images,
// or, while a plan is open on main, the first poll after none is; a failure
// after it climbs from zero. Park and close need no work: park leaves the
// card waiting, close ends it. A second call finds nothing to delete and
// closes the card once.
func RetryRoll(ctx context.Context, store RollRetryStore, forgejo *forge.Forgejo, t kernel.Task) error {
	reqs, err := store.FailedRolls(ctx, t.Repository)
	if err != nil {
		return err
	}
	for _, req := range reqs {
		if err := store.DeleteRollRequest(ctx, req.SHA); err != nil {
			return err
		}
	}
	groups, err := store.OpenGroups(ctx)
	if err != nil {
		return err
	}
	when := ""
	if len(groups[t.Repository]) > 0 {
		when = " once no plan is open on main"
	}
	log.Printf("roller: the card's retry: %d failed attempts reset, the roll starts again%s", len(reqs), when)
	return CloseIssueAsFactory(ctx, store, forgejo, t,
		"A human pressed “Try the roll again”. The failed attempts no longer count, and one roll of main's newest green images starts"+when+". This issue closes.")
}

// judge decides one run of main whose image jobs are green: a skip, a roll
// task, or a fold into the open one. done: it filed or folded, or waits
// while the open roll has no pull request yet; the older runs wait for the
// next poll. A skip says the commit is live through Flux alone
// (judgedLive); queued says a queued plan card holds Flux, runs are the
// poll's.
func (r *Roller) judge(ctx context.Context, run forge.ActionRun, runs []forge.ActionRun, queued bool) (done bool, err error) {
	open, folding, err := r.Store.OpenRollTask(ctx, r.Repo.String())
	if err != nil {
		return false, err
	}
	if folding && open.PRNumber == 0 {
		return true, nil // folded in once its pull request is open
	}
	// the pull requests the run's commits merged since the last roll: every
	// state carries them, so a card tracks its own deploy through a skip or
	// a refusal too (roadmap 296)
	base, err := r.rolledCommit(ctx)
	if err != nil {
		return false, err
	}
	// a run the pinned commit's history holds is no roll: its images are
	// older than the live ones
	if held, err := r.Forgejo.Holds(ctx, r.Repo, base, run.CommitSHA); err != nil {
		return false, err
	} else if held {
		return false, r.judgedLive(ctx, run, runs, queued,
			RollRequest{SHA: run.CommitSHA, Repository: r.Repo.String(), RunID: run.ID, State: RollSkipped},
			"is older than the live pins ("+textutil.ShortSHA(base)+")", "nothing to roll: older than the live pins ("+textutil.ShortSHA(base)+")")
	}
	commits, merged, err := r.carried(ctx, base, run.CommitSHA)
	if err != nil {
		return false, err
	}
	prs := make([]int64, len(merged))
	for i, p := range merged {
		prs[i] = p.Number
	}
	req := RollRequest{SHA: run.CommitSHA, Repository: r.Repo.String(), RunID: run.ID, State: RollSkipped, PRs: prs}
	// a roll that has no commit to be cut at (rollBase) would conflict with
	// main: the run waits, and the next run, which descends from main's
	// change, rolls
	m, err := r.mainHead(ctx)
	if err != nil {
		return false, err
	}
	if at, moved, err := rollBase(ctx, r.Forgejo, r.Repo, run.CommitSHA, *m); err != nil {
		return false, err
	} else if at == "" {
		if r.waited == nil {
			r.waited = map[int64]string{}
		}
		if _, logged := r.waited[run.ID]; !logged {
			log.Printf("roller: run %d (%s) predates a change on main to %s: it waits for a run that holds it", run.ID, run.CommitSHA, movedWhy(ctx, r.Forgejo, r.Repo, moved))
		}
		if head := newestMain(runs); head != nil {
			r.waited[run.ID] = head.CommitSHA
		}
		return false, nil
	}
	// the run's build against main's pins, which its own files hold: what a
	// roll cut at it pins
	changes, refs, unsigned, err := r.changes(ctx, r.Repo, kernel.MainBranch, textutil.ShortSHA(run.CommitSHA))
	if err != nil {
		return false, err
	}
	// an open roll takes every newer run, whatever its images: such a run's
	// images go live only with the roll, and a verdict of live would end the
	// cards of the commits the roll carries before it merges
	if !folding && len(changes) == 0 {
		return false, r.judgedLive(ctx, run, runs, queued, req, "changed no image", "no image changed: already live")
	}
	req.Changes = changes
	if len(unsigned) > 0 {
		return false, r.refuse(ctx, run, req, unsigned)
	}
	req.State = RollOpened
	if req.Summary, err = r.summary(ctx, run, changes, refs, commits, merged); err != nil {
		return false, err
	}
	if folding {
		return true, r.fold(ctx, open, req)
	}
	return true, r.file(ctx, req)
}

// mainHead is main's head as a roll reads it, read once per poll.
func (r *Roller) mainHead(ctx context.Context) (*mainHead, error) {
	if r.main == nil {
		m, err := readMain(ctx, r.Forgejo, r.Repo)
		if err != nil {
			return nil, err
		}
		r.main = &m
	}
	return r.main, nil
}

// judgedLive judges run's commit live through Flux alone, its skip req
// recorded with status, what saying why in the log. While a queued plan
// card holds Flux (queued), which blocks no other work, the commit waits
// unjudged until the factory's Kustomization applied it or a newer push
// commit among runs: Flux resumes, and setFlux keeps it resumed for the
// newest such commit (fluxWaiting). A refused resume ends the poll.
func (r *Roller) judgedLive(ctx context.Context, run forge.ActionRun, runs []forge.ActionRun, queued bool, req RollRequest, what, status string) error {
	if queued && !r.fluxApplied(ctx, runs, run) {
		if err := r.setLevel(ctx, false, ""); err != nil {
			return err
		}
		if run.ID > r.fluxWaiting.ID {
			log.Printf("roller: %s (run %d) %s: it waits until Flux applied it", run.CommitSHA, run.ID, what)
			r.fluxWaiting = run
		}
		return nil
	}
	if why, err := r.retriedNotRunning(ctx, run.CommitSHA); err != nil {
		return err
	} else if why != "" {
		if note := run.CommitSHA + why; note != r.unreadyLogged {
			log.Printf("roller: %s (run %d) %s, and its earlier roll failed: it is not live yet, because %s", run.CommitSHA, run.ID, what, why)
			r.unreadyLogged = note
		}
		return nil
	}
	log.Printf("roller: %s (run %d) %s; nothing to roll", run.CommitSHA, run.ID, what)
	if err := r.Store.InsertRollRequest(ctx, req); err != nil {
		return err
	}
	r.rollStatus(ctx, req.SHA, "success", status)
	return nil
}

// retriedNotRunning is why the factory's Deployments do not run main's pins,
// "" when they do, for a commit whose roll failed before: the retry's skip
// would otherwise mark a roll live that never rolled out. A commit that
// never failed is judged by Flux alone.
func (r *Roller) retriedNotRunning(ctx context.Context, sha string) (string, error) {
	failed, err := r.Store.FailedRolls(ctx, r.Repo.String())
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(failed, func(f RollRequest) bool { return f.SHA == sha }) {
		return "", nil
	}
	pending := map[string][]rollChange{}
	for _, t := range RollTargets {
		raw, err := r.Forgejo.FileAt(ctx, r.Repo.Owner, r.Repo.Name, kernel.MainBranch, t.File)
		if err != nil {
			return "", err
		}
		pinned, _, err := pinnedRef(raw, t.Image)
		if err != nil {
			return "", fmt.Errorf("%s at %s: %w", t.File, kernel.MainBranch, err)
		}
		pending[t.Deployment] = append(pending[t.Deployment], rollChange{target: t, ref: pinned})
	}
	live, err := liveDeployments(ctx, r.Kube, r.Namespace, pending)
	if err != nil {
		return "", err
	}
	var not []string
	for dep := range pending {
		if !slices.Contains(live, dep) {
			not = append(not, dep)
		}
	}
	slices.Sort(not)
	if len(not) == 0 {
		return "", nil
	}
	return "the Deployments " + strings.Join(not, ", ") + " of the factory namespace do not run main's pinned images", nil
}

// rolledCommit is the commit whose images main's pins carry: the
// FACTORY_COMMIT of k8s/factoryd.yaml at main, which every roll sets, the
// roller's and a human's alike. The commits since it are what the next
// roll carries.
func (r *Roller) rolledCommit(ctx context.Context) (string, error) {
	content, err := r.Forgejo.FileAt(ctx, r.Repo.Owner, r.Repo.Name, kernel.MainBranch, "k8s/factoryd.yaml")
	if err != nil {
		return "", err
	}
	m := pinnedCommit.FindSubmatch(content)
	if m == nil {
		return "", fmt.Errorf("k8s/factoryd.yaml at %s names no FACTORY_COMMIT of 40 hex digits: restore the pin the roll writes", kernel.MainBranch)
	}
	return string(m[1]), nil
}

// changes compares each target's image published for tag with the one
// pinned at ref of repo, by the linux/amd64 manifest, and returns the
// changed targets' new digests and their new references, and for each new
// digest without a signature by SigningKey, why, by target. A pin the
// registry does not hold (a seed, a digest the store collected) counts as
// changed.
func (r *Roller) changes(ctx context.Context, repo kernel.Repo, ref, tag string) (changes, refs, unsigned map[string]string, err error) {
	files := map[string][]byte{}
	resolved := map[string]registry.ImageManifest{}
	token := ""
	resolve := func(path, reference string) (registry.ImageManifest, error) {
		key := path + "@" + reference
		if m, ok := resolved[key]; ok {
			return m, nil
		}
		if token == "" {
			var err error
			if token, err = r.Registry.Token(ctx); err != nil {
				return registry.ImageManifest{}, err
			}
		}
		m, err := r.Registry.Resolve(ctx, token, path, reference)
		if err == nil {
			resolved[key] = m
		}
		return m, err
	}
	verified := map[string]error{}
	changes, refs, unsigned = map[string]string{}, map[string]string{}, map[string]string{}
	for _, t := range RollTargets {
		content, ok := files[t.File]
		if !ok {
			if content, err = r.Forgejo.FileAt(ctx, repo.Owner, repo.Name, ref, t.File); err != nil {
				return nil, nil, nil, err
			}
			files[t.File] = content
		}
		pinned, digest, err := pinnedRef(content, t.Image)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("%s at %s: %w", t.File, ref, err)
		}
		path := registryPath(pinned)
		now, err := resolve(path, tag)
		if err != nil {
			return nil, nil, nil, err
		}
		was, err := resolve(path, digest)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return nil, nil, nil, err
		}
		if err == nil && now.Platform == was.Platform {
			continue
		}
		changes[t.Name] = now.Digest
		refs[t.Name] = strings.TrimSuffix(pinned, digest) + now.Digest
		key := path + "@" + now.Digest
		verr, ok := verified[key]
		if !ok {
			verr = r.Registry.Verify(ctx, token, path, now.Digest, r.SigningKey)
			verified[key] = verr
		}
		var refusal registry.ErrUnsigned
		if errors.As(verr, &refusal) {
			unsigned[t.Name] = refusal.Error()
		} else if verr != nil {
			return nil, nil, nil, verr
		}
	}
	return changes, refs, unsigned, nil
}

// RollRefusal are the roll targets unsigned refuses, by name, and the line
// of each: its name and why.
func RollRefusal(unsigned map[string]string) (names, lines []string) {
	names = rollNames(unsigned)
	for _, name := range names {
		lines = append(lines, name+": "+unsigned[name])
	}
	return names, lines
}

func rollNames(changes map[string]string) []string {
	var names []string
	for _, t := range RollTargets {
		if _, ok := changes[t.Name]; ok {
			names = append(names, t.Name)
		}
	}
	return names
}

// summary is the roll's text (RollSummary), the titles of the merged pull
// requests read from Forgejo.
func (r *Roller) summary(ctx context.Context, run forge.ActionRun, changes, refs map[string]string, commits []forge.ComparedCommit, merged []forge.MergedPullRequest) (string, error) {
	// subjects and titles can be an agent's or an issue author's: the
	// summary goes into the roll issue, comments and commit messages
	hosts := []string{}
	if r.LinkHosts != nil {
		hosts = append(hosts, r.LinkHosts()...)
	}
	if u, err := url.Parse(r.Forgejo.PublicURL); err == nil && u.Hostname() != "" {
		hosts = append(hosts, u.Hostname())
	}
	prs := make([]RollPR, len(merged))
	for i, p := range merged {
		prs[i].Number = p.Number
		pr, err := r.Forgejo.PullRequestState(ctx, r.Repo.Owner, r.Repo.Name, p.Number)
		if err != nil {
			log.Printf("roller: pull request #%d: title: %v", p.Number, err)
			continue
		}
		prs[i].Title, prs[i].Read = pr.Title, true
	}
	return RollSummary(run, changes, refs, commits, prs, hosts), nil
}

// RollPR is a merged pull request a roll carries: its number, and its
// title when Forgejo answered it (Read).
type RollPR struct {
	Number int64
	Title  string
	Read   bool
}

// RollSummary is the roll's text: its title line, the new references, the
// commits since the last roll and the pull requests merged among them,
// their subjects and titles masked to hosts.
func RollSummary(run forge.ActionRun, changes, refs map[string]string, commits []forge.ComparedCommit, merged []RollPR, hosts []string) string {
	var b strings.Builder
	// an open roll takes a run whose every image is main's: cut at it, the
	// roll has nothing to roll (nothingToRoll)
	// the run's number on the forge is the one a reader can open
	ran := "Main's push run"
	if run.Index > 0 {
		ran = fmt.Sprintf("CI run %d on main", run.Index)
	}
	fmt.Fprintf(&b, "roll %s: %s\n\n%s published the images of commit %s. The digests under k8s/ that change:\n",
		textutil.ShortSHA(run.CommitSHA), cmp.Or(strings.Join(rollNames(changes), ", "), "no image changed"), ran, run.CommitSHA)
	for _, name := range rollNames(changes) {
		fmt.Fprintf(&b, "\n- %s: %s", name, refs[name])
	}
	if len(changes) == 0 {
		b.WriteString("\n- none: every image is main's")
	}
	b.WriteString("\n\nCommits it carries since the last roll:\n")
	if len(commits) == 0 {
		b.WriteString("\n- none found")
	}
	for _, c := range commits {
		fmt.Fprintf(&b, "\n- %s %s", textutil.ShortSHA(c.SHA), sanitize.Outbound(c.Subject, hosts))
	}
	if len(merged) > 0 {
		b.WriteString("\n\nMerged pull requests it carries:\n")
		for _, p := range merged {
			fmt.Fprintf(&b, "\n- #%d", p.Number)
			if p.Read {
				fmt.Fprintf(&b, " %s", sanitize.Outbound(p.Title, hosts))
			}
		}
	}
	return b.String()
}

// RollBrief is the brief of the roll task of summary, the roll's text
// (RollSummary), which changes the images of changes: its text is the
// summary's after the first line, which the roll's commit takes.
func RollBrief(summary string, changes map[string]string) brief.Text {
	b := cases.SourceBriefs[kernel.SourceRoll](cases.BriefFacts{Name: strings.Join(rollNames(changes), ", ")})
	_, b.Body, _ = strings.Cut(summary, "\n\n")
	return b
}

// rollSubject is the first line of a commit RollCommit writes.
var rollSubject = regexp.MustCompile(`^roll [0-9a-f]{7}: `)

// carried lists what head brings since base, the commit main's pins
// carry (rolledCommit): its commits oldest first, merges and roll commits left
// out, and the pull requests of the cards whose own merge commit lies
// among them, the roll tasks' own left out.
func (r *Roller) carried(ctx context.Context, base, head string) ([]forge.ComparedCommit, []forge.MergedPullRequest, error) {
	between, err := r.Forgejo.CommitsBetween(ctx, r.Repo.Owner, r.Repo.Name, base, head)
	if err != nil {
		return nil, nil, err
	}
	var commits []forge.ComparedCommit
	var shas []string
	for _, cm := range slices.Backward(between) {
		shas = append(shas, cm.SHA)
		if cm.Parents < 2 && !rollSubject.MatchString(cm.Subject) {
			commits = append(commits, cm)
		}
	}
	cards, err := r.Store.MergedCardCommits(ctx, r.Repo.String(), shas)
	if err != nil {
		return nil, nil, err
	}
	rolls, err := r.Store.RollTaskPRs(ctx, r.Repo.String())
	if err != nil {
		return nil, nil, err
	}
	var numbers []int64
	for _, sha := range shas {
		if n, ok := cards[sha]; ok && !slices.Contains(rolls, n) {
			numbers = append(numbers, n)
		}
	}
	slices.Sort(numbers)
	prs := make([]forge.MergedPullRequest, len(numbers))
	for i, n := range numbers {
		prs[i].Number = n
	}
	return commits, prs, nil
}

// file opens the roll task: its request first, so a crash before the
// task exists leaves a request the next settle forgets, then the issue,
// the task and its workflow.
func (r *Roller) file(ctx context.Context, req RollRequest) error {
	// a roll goes live through Flux, which a queued plan card may hold
	// suspended though rolls are not held
	if err := r.setLevel(ctx, false, ""); err != nil {
		return err
	}
	p, ok, err := r.Store.ProjectByRepository(ctx, r.Repo.String())
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no project has the repository %s", r.Repo)
	}
	req.TaskID = kernel.NewTaskID()
	if err := r.Store.InsertRollRequest(ctx, req); err != nil {
		return err
	}
	b := RollBrief(req.Summary, req.Changes)
	t, ref, err := FileAgentTask(ctx, r.Store, r.Forgejo, r.Workflows, r.Timeline, p, b, nil, kernel.Task{
		ID: req.TaskID, RiskClass: "standard", BudgetEUR: policy.CardBudget(r.Budget(), p.Budget, policy.TrackDirect, 0),
		Objective: alerts.IssueObjective(b.Title, b.Body), SHA: req.SHA, Source: kernel.SourceRoll,
	})
	if err != nil {
		return errors.Join(err, r.Store.ForgetRollRequest(ctx, req.SHA))
	}
	if err := r.Store.SetAgentSummary(ctx, t.ID, textutil.Truncate(req.Summary, maxAgentSummary)); err != nil {
		log.Printf("roller: task %s: summary: %v", t.ID, err)
	}
	log.Printf("roller: %s (run %d): roll task %s, issue #%d: %s", req.SHA, req.RunID, t.ID, ref.Number, b.Title)
	r.rollStatus(ctx, req.SHA, "pending", "roll task "+t.ID+" is taking the change live")
	return nil
}

// refuse records the commit refused and files the human card that names
// each unsigned image and why: its request first, linked to the card, so
// a crash before the card exists leaves a request the next settle
// forgets. No roll task is filed and nothing is folded.
func (r *Roller) refuse(ctx context.Context, run forge.ActionRun, req RollRequest, unsigned map[string]string) error {
	names, lines := RollRefusal(unsigned)
	q := RollRefusedQuestion(textutil.ShortSHA(run.CommitSHA), names, lines, fmt.Sprintf("%s/%s/actions/runs/%d", r.Forgejo.PublicURL, r.Repo, run.Index))
	title := askTitle(q)
	req.State, req.TaskID, req.Summary = RollRefused, kernel.NewTaskID(), title
	if err := r.Store.InsertRollRequest(ctx, req); err != nil {
		return err
	}
	t, err := EscalateToHuman(ctx, r.Store, r.Forgejo, r.Repo, q, "factoryd", kernel.Task{
		ID: req.TaskID, SHA: run.CommitSHA, Source: kernel.SourceRollRefused,
	})
	if err != nil {
		return errors.Join(err, r.Store.ForgetRollRequest(ctx, req.SHA))
	}
	log.Printf("roller: %s (run %d): refused, human card %s: %s", run.CommitSHA, run.ID, cases.CardLogName(t), title)
	r.rollStatus(ctx, req.SHA, "failure", "roll refused: "+strings.Join(rollNames(unsigned), ", ")+" not signed")
	return nil
}

// fold adds a newer run to the open roll task: the request, a comment on its
// pull request, and the roll_folded signal that has its workflow cut the
// branch again (RollCommit) and run the stages again.
func (r *Roller) fold(ctx context.Context, open kernel.Task, req RollRequest) error {
	req.TaskID = open.ID
	if err := r.Store.InsertRollRequest(ctx, req); err != nil {
		return err
	}
	title, _, _ := strings.Cut(req.Summary, "\n\n")
	if _, err := r.Forgejo.CreateIssueComment(ctx, r.Repo.Owner, r.Repo.Name, open.PRNumber, "Folded into this roll:\n\n"+req.Summary); err != nil {
		log.Printf("roller: task %s: comment the fold of %s: %v", open.ID, req.SHA, err)
	}
	if err := r.Workflows.Signal(ctx, open.ID, stepnames.SignalRollFolded, activityio.TaskSignal{Author: r.Forgejo.BotUser, Body: title + " folded in", PR: open.PRNumber}); err != nil {
		log.Printf("roller: task %s: signal the fold of %s: %v", open.ID, req.SHA, err)
	}
	log.Printf("roller: %s (run %d): folded into roll task %s: %s", req.SHA, req.RunID, open.ID, title)
	r.rollStatus(ctx, req.SHA, "pending", "folded into roll task "+open.ID)
	return nil
}

// RollCommit writes a roll task's one commit onto the branch on the bot's
// fork. The roll ships its cut: the commit of the task's newest run that
// holds main's files, whose code passed main's tests. The branch is cut
// there, so its pull request checks that code, its diff is only the pins and
// it merges though main has moved on, and it pins the cut's own build: each
// digest of the cut's request, which lists every image whose build differs
// from main's pin, and FACTORY_COMMIT the cut. The requests of the cut and of
// the older runs, its ancestors, are the commits the roll carries: they are
// marked with the write and settle with the roll. A newer run's request,
// whose commit the cut lacks, is taken back (takeBack). A write to a branch
// that exists (a newer run joined the roll) cuts it again and files its pull
// request fresh (refile), and so does a call with nothing to write when main
// changed the roll's files since the cut. A cut whose build is main's pins
// in every image has nothing to roll (nothingToRoll). When no run of the
// roll holds main's files, the roll ends (endMoved). With nothing to write
// and main's files unmoved it returns the branch head as it is. It is the
// roll's only work: no session, no sandbox, no model.
func (r *roll) RollCommit(ctx context.Context, taskID string) (string, error) {
	t, repo, err := r.task(ctx, taskID)
	if err != nil {
		return "", err
	}
	if t.Source != kernel.SourceRoll {
		return "", activityio.TerminalError("task %s is no roll task (source %q)", t.ID, t.Source)
	}
	pending, err := r.store.UncommittedRolls(ctx, t.ID)
	if err != nil {
		return "", err
	}
	fork, branch := r.forgejo.Fork(repo), sessionfacts.TaskBranch(t)
	head, err := r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, branch)
	exists := err == nil
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return "", err
	}
	if exists && head == t.SHA {
		// a cut that holds no commit yet: a run that died after cutting it
		exists = false
	}
	if exists {
		// every agent task's token writes the fork, this branch included
		written, err := r.store.RollHead(ctx, t.ID)
		if err != nil {
			return "", err
		}
		if head != written && written != "" {
			// an empty commit on the written one, the re-fire of the
			// checks (RerunChecks) or a human's, holds what it wrote
			if empty, err := r.emptyOn(ctx, fork, head, written); err != nil {
				return "", err
			} else if empty {
				written = head
			}
		}
		if head != written {
			// the branch at a head the store itself wrote for this task
			// (an earlier commit of the roll, not the newest) is
			// factoryd's own: the markings past it are not on the branch,
			// and the write below cuts the branch again with them — a
			// concurrent RollCommit whose write this call read the branch
			// before and the store after
			recorded, err := r.store.RebaseRolls(ctx, t.ID, head)
			if err != nil {
				return "", err
			}
			if !recorded {
				// a run that died between its write and its record finds
				// its own commit: the one it writes on the task's base for
				// the cut, the request of the commit the base's run stands
				// for, which carries the cut's and the older runs' requests
				reqs, err := r.store.TaskRolls(ctx, t.ID)
				if err != nil {
					return "", err
				}
				tested, err := r.forgejo.TestedCommit(ctx, repo, t.SHA)
				if err != nil {
					return "", err
				}
				i, own := slices.IndexFunc(reqs, func(q RollRequest) bool { return q.SHA == tested }), false
				if i >= 0 {
					if own, err = r.ownCommit(ctx, fork, head, t.SHA, reqs[i]); err != nil {
						return "", err
					}
				}
				if !own {
					return "", activityio.TerminalError("the roll's branch %s is at %s, not at %s, the commit factoryd wrote: a roll adopts only the commit it writes on its cut",
						branch, head, cmp.Or(written, "(none recorded)"))
				}
				adopted := rollSHAs(reqs[:i+1])
				if err := r.store.MarkRollsCommitted(ctx, t.ID, adopted, head); err != nil {
					return "", err
				}
				r.record(ctx, t.ID, "roll_commit", map[string]any{"commit": head, "rolls": adopted, "adopted": true})
				return head, nil
			}
			// the rebase freed requests the branch lacks; the write
			// reads the branch as it is now and marks at the head it
			// writes, never at the one it read first
			if head, err = r.forgejo.BranchHeadSHA(ctx, fork.Owner, fork.Name, branch); err != nil {
				return "", err
			}
			if pending, err = r.store.UncommittedRolls(ctx, t.ID); err != nil {
				return "", err
			}
		}
	}
	if len(pending) == 0 {
		if !exists {
			return "", activityio.TerminalError("roll task %s has no roll request to commit", t.ID)
		}
		moved, err := r.pinsMoved(ctx, repo, t.SHA)
		if err != nil || !moved {
			return head, err
		}
	}
	if !exists {
		if err := r.forgejo.EnsureFork(ctx, repo); err != nil {
			return "", err
		}
	}
	if err := r.forgejo.SyncFork(ctx, fork); err != nil {
		return "", err
	}
	reqs, err := r.store.TaskRolls(ctx, t.ID)
	if err != nil {
		return "", err
	}
	if exists && t.PRNumber == 0 {
		return "", activityio.TerminalError("the roll's branch %s is open with no pull request to cut again", branch)
	}
	at, cut, carried, dropped, err := r.rollCut(ctx, repo, reqs)
	if err != nil {
		return "", err
	}
	if at == "" {
		return "", r.endMoved(ctx, repo, t, reqs)
	}
	why := fmt.Sprintf("main's files changed since this commit, so the roll is cut at %s, before it: the next run that holds main's files rolls its change", textutil.ShortSHA(cut.SHA))
	// pending: a success would end the cards of the older commits the open
	// roll carries, its run being newer than theirs
	if err := r.takeBack(ctx, repo, t, dropped, "pending", why); err != nil {
		return "", err
	}
	if len(cut.Changes) == 0 {
		return "", r.nothingToRoll(ctx, repo, t, cut, carried, head)
	}
	if exists && at == t.SHA && !slices.ContainsFunc(carried, func(q RollRequest) bool { return !q.Committed }) {
		return head, nil // the branch is the cut's write already
	}
	reqs = carried
	// the workflow-directory guard compares the branch with its base
	if err := r.store.SetTaskSHA(ctx, t.ID, at); err != nil {
		return "", err
	}
	if t.PRNumber != 0 {
		return r.refile(ctx, t, repo, fork, branch, at, cut, reqs)
	}
	changes, err := r.rollEdits(ctx, fork, at, cut)
	if err != nil {
		return "", err
	}
	if err := r.forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, branch); err != nil {
		return "", err
	}
	if err := r.forgejo.CreateBranchAt(ctx, fork, branch, at); err != nil {
		return "", err
	}
	commit, err := r.forgejo.CommitFiles(ctx, fork.Owner, fork.Name, branch, "", forge.Attribution{Role: "roll", Task: t.ID, Human: t.Author},
		rollMessage(cut), changes)
	if err != nil {
		return "", err
	}
	if err := r.store.MarkRollsCommitted(ctx, t.ID, rollSHAs(reqs), commit); err != nil {
		return "", err
	}
	r.record(ctx, t.ID, "roll_commit", map[string]any{"commit": commit, "rolls": rollSHAs(reqs), "files": len(changes)})
	return commit, nil
}

// rollFileNames are the files a roll edits, once each.
func rollFileNames() []string {
	var names []string
	for _, t := range RollTargets {
		if !slices.Contains(names, t.File) {
			names = append(names, t.File)
		}
	}
	return names
}

// movedFiles lists the files a roll edits whose content at ref differs from
// mains, main's head's. A roll's branch cut at ref merges only when it lists none:
// the cut is then the merge base, and main changed none of the lines the
// roll edits or lies next to. A file that ref lacks counts as differing.
func movedFiles(ctx context.Context, f *forge.Forgejo, repo kernel.Repo, ref string, mains map[string][]byte) ([]string, error) {
	var moved []string
	for _, name := range rollFileNames() {
		theirs, err := f.FileAt(ctx, repo.Owner, repo.Name, ref, name)
		if errors.Is(err, kernel.ErrNotFound) || err == nil && !bytes.Equal(mains[name], theirs) {
			moved = append(moved, name)
		} else if err != nil {
			return nil, err
		}
	}
	return moved, nil
}

// mainHead is main's head as a roll reads it: the commit, the commit its
// main CI run stands for (TestedCommit), and the files a roll edits.
type mainHead struct {
	sha, tested string
	files       map[string][]byte
}

// readMain reads main's head as a roll reads it.
func readMain(ctx context.Context, f *forge.Forgejo, repo kernel.Repo) (mainHead, error) {
	sha, err := f.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
	if err != nil {
		return mainHead{}, err
	}
	tested, err := f.TestedCommit(ctx, repo, sha)
	if err != nil {
		return mainHead{}, err
	}
	files := map[string][]byte{}
	for _, name := range rollFileNames() {
		content, err := f.FileAt(ctx, repo.Owner, repo.Name, kernel.MainBranch, name)
		if err != nil {
			return mainHead{}, err
		}
		files[name] = content
	}
	return mainHead{sha: sha, tested: tested, files: files}, nil
}

// rollBase is the commit a roll of sha's build is cut at, so that its pull
// request merges and its diff is only the roll's pins: main's head when sha
// is the commit main's run stands for, main having moved past sha only
// under k8s/; sha itself when it holds main's roll files; "" with the files
// main changed since sha otherwise.
func rollBase(ctx context.Context, f *forge.Forgejo, repo kernel.Repo, sha string, m mainHead) (string, []string, error) {
	if sha == m.tested {
		return m.sha, nil, nil
	}
	moved, err := movedFiles(ctx, f, repo, sha, m.files)
	if err != nil || len(moved) > 0 {
		return "", moved, err
	}
	return sha, nil, nil
}

// movedWhy names each moved file with the newest commit on main that
// changed it, as far as Forgejo answers.
func movedWhy(ctx context.Context, f *forge.Forgejo, repo kernel.Repo, files []string) string {
	var parts []string
	for _, name := range files {
		sha, subject, err := f.LatestCommitSubject(ctx, repo.Owner, repo.Name, kernel.MainBranch, name)
		if err != nil {
			parts = append(parts, name)
			continue
		}
		parts = append(parts, fmt.Sprintf("%s (%s %s)", name, textutil.ShortSHA(sha), subject))
	}
	return strings.Join(parts, ", ")
}

// pinsMoved reads whether main changed a file a roll edits since the commit
// its branch is cut at.
func (r *roll) pinsMoved(ctx context.Context, repo kernel.Repo, cut string) (bool, error) {
	m, err := readMain(ctx, r.forgejo, repo)
	if err != nil {
		return false, err
	}
	moved, err := movedFiles(ctx, r.forgejo, repo, cut, m.files)
	return len(moved) > 0, err
}

// rollCut is the request of the task's newest run that has a commit to be
// cut at (rollBase), and that commit, at: there the branch is cut, so that
// its pull request merges and its diff is only the roll's pins. carried are
// the requests the cut carries, its own and the older runs', oldest first:
// on main a run's commit descends from every older run's. dropped are the
// newer runs' requests, whose commits the cut lacks. No request has a
// commit to be cut at: at is "".
func (r *roll) rollCut(ctx context.Context, repo kernel.Repo, reqs []RollRequest) (at string, cut RollRequest, carried, dropped []RollRequest, err error) {
	m, err := readMain(ctx, r.forgejo, repo)
	if err != nil {
		return "", RollRequest{}, nil, nil, err
	}
	sorted := slices.SortedFunc(slices.Values(reqs), func(a, b RollRequest) int { return cmp.Compare(a.RunID, b.RunID) })
	for i := len(sorted) - 1; i >= 0; i-- {
		at, _, err := rollBase(ctx, r.forgejo, repo, sorted[i].SHA, m)
		if err != nil {
			return "", RollRequest{}, nil, nil, err
		}
		if at != "" {
			return at, sorted[i], sorted[:i+1], sorted[i+1:], nil
		}
	}
	return "", RollRequest{}, nil, nil, nil
}

// takeBack gives back requests no roll carries, a newer run's at a cut (its
// commit is judged again once main's head moves) or every request of a roll
// that ends (endMoved), and reports each commit held in state: pending at a
// cut, where the open roll's later runs carry the change, success at an end,
// so no pending verdict stays. It goes through ForgetRollRequest: a first
// attempt's request goes and its commit is unjudged again, a retry's goes
// back to the failed attempt it overwrote, which keeps its place on the
// ladder and stays seen.
func (r *roll) takeBack(ctx context.Context, repo kernel.Repo, t kernel.Task, reqs []RollRequest, state, why string) error {
	for _, req := range reqs {
		if err := r.forgejo.CreateCommitStatus(ctx, repo.Owner, repo.Name, req.SHA,
			forge.CommitStatus{State: state, Context: rollStatusContext, Description: textutil.Truncate("held: "+why, 200)}); err != nil {
			log.Printf("roll task %s: %s: report held: %v", t.ID, req.SHA, err)
		}
		if err := r.store.ForgetRollRequest(ctx, req.SHA); err != nil {
			return err
		}
	}
	return nil
}

// endMoved ends a roll whose files main has changed past, a hand roll or a
// card having merged while it was open: none of its runs holds main's
// files. Its requests are taken back (takeBack), so the next run that holds
// main's files rolls and the end counts no failed attempt.
func (r *roll) endMoved(ctx context.Context, repo kernel.Repo, t kernel.Task, reqs []RollRequest) error {
	m, err := readMain(ctx, r.forgejo, repo)
	if err != nil {
		return err
	}
	moved, err := movedFiles(ctx, r.forgejo, repo, t.SHA, m.files)
	if err != nil {
		return err
	}
	why := fmt.Sprintf("main changed %s since %s: the next run that holds it rolls", movedWhy(ctx, r.forgejo, repo, moved), textutil.ShortSHA(t.SHA))
	if err := r.takeBack(ctx, repo, t, reqs, "success", why); err != nil {
		return err
	}
	return activityio.TerminalError("%s", why)
}

// nothingToRoll ends a roll whose cut's build is main's pins in every image:
// no roll changes FACTORY_COMMIT alone. It closes the roll's pull request
// and marks the requests the cut carries with the roll, so they settle live
// when the task ends done (versionRollNothing), and answers nothing to roll.
func (r *roll) nothingToRoll(ctx context.Context, repo kernel.Repo, t kernel.Task, cut RollRequest, carried []RollRequest, head string) error {
	why := fmt.Sprintf("nothing to roll: the images of %s are main's pins, every one", textutil.ShortSHA(cut.SHA))
	if t.PRNumber != 0 {
		if st, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber); err != nil {
			return err
		} else if st.State == "open" {
			if _, err := r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, t.PRNumber, "Closing this roll: "+why); err != nil {
				return err
			}
			if err := r.forgejo.ClosePullRequest(ctx, repo.Owner, repo.Name, t.PRNumber); err != nil {
				return err
			}
		}
	}
	if err := r.store.MarkRollsCommitted(ctx, t.ID, rollSHAs(carried), head); err != nil {
		return err
	}
	r.record(ctx, t.ID, "roll_commit", map[string]any{"rolls": rollSHAs(carried), "nothing": true})
	return nothingToRollError("%s", why)
}

// refile answers a roll whose cut moves, a newer run having joined it or
// main having changed its files past the old cut, by cutting its branch
// again at the new cut: the superseded pull request closes with a note, the
// branch is deleted and cut there with one commit of the cut's build
// (rollEdits), and a fresh pull request, titled and described by the cut's
// summary, is filed for it, which the roll card names. reqs, the requests
// the cut carries, are marked with the commit. It returns the fresh branch
// head.
func (r *roll) refile(ctx context.Context, t kernel.Task, repo, fork kernel.Repo, branch, at string, cut RollRequest, reqs []RollRequest) (string, error) {
	changes, err := r.rollEdits(ctx, fork, at, cut)
	if err != nil {
		return "", err
	}
	if st, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber); err != nil {
		return "", err
	} else if st.State == "open" {
		note := "Closing this roll: a newer run joined this roll, so a fresh pull request is filed from a branch cut at " + at
		if _, err := r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, t.PRNumber, note); err != nil {
			return "", err
		}
		if err := r.forgejo.ClosePullRequest(ctx, repo.Owner, repo.Name, t.PRNumber); err != nil {
			return "", err
		}
	}
	if err := r.forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, branch); err != nil {
		return "", err
	}
	if err := r.forgejo.CreateBranchAt(ctx, fork, branch, at); err != nil {
		return "", err
	}
	commit, err := r.forgejo.CommitFiles(ctx, fork.Owner, fork.Name, branch, "", forge.Attribution{Role: "roll", Task: t.ID, Human: t.Author},
		rollMessage(cut), changes)
	if err != nil {
		return "", err
	}
	summary := r.untrusted(t, cut.Summary)
	body := fmt.Sprintf("%s\n\nCloses #%d\n\nOpened by the factory for card #%d.", summary, t.IssueNumber, t.IssueNumber)
	fresh, err := r.forgejo.CreatePullRequest(ctx, repo.Owner, repo.Name, fork.Owner+":"+branch, kernel.MainBranch, textutil.FirstLine(summary), body)
	if err != nil {
		return "", err
	}
	if err := r.store.SetTaskPR(ctx, t.ID, fresh.Number); err != nil {
		return "", err
	}
	card := fmt.Sprintf("A newer run joined this roll and its branch is cut again at %s. Pull request #%d is superseded by #%d: %s",
		at, t.PRNumber, fresh.Number, fresh.URL)
	if _, err := r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, t.IssueNumber, card); err != nil {
		log.Printf("roller: task %s: name the fresh pull request on the card: %v", t.ID, err)
	}
	if err := r.store.MarkRollsCommitted(ctx, t.ID, rollSHAs(reqs), commit); err != nil {
		return "", err
	}
	r.record(ctx, t.ID, "roll_commit", map[string]any{"commit": commit, "rolls": rollSHAs(reqs), "files": len(changes), "refiled": true, "pr": fresh.Number})
	return commit, nil
}

// rollMessage is the subject of the commit a roll writes: the summary's
// first line alone. The summary lists the subjects of the commits the roll
// carries, and Forgejo starts no run for a head whose message holds a skip
// string such as an interim push's "[skip ci]"; the pull request's body
// keeps the whole summary.
func rollMessage(cut RollRequest) string { return textutil.FirstLine(cut.Summary) }

func rollSHAs(reqs []RollRequest) []string {
	var out []string
	for _, req := range reqs {
		out = append(out, req.SHA)
	}
	return out
}

// rollEdits are the file changes that bring the roll's files at commit at
// on fork, where the branch is cut, to cut's own build: each digest its
// request names, and FACTORY_COMMIT the cut, the commit the pinned images
// come from. Only the files whose content changes, in rollFileNames' order.
func (r *roll) rollEdits(ctx context.Context, fork kernel.Repo, at string, cut RollRequest) ([]forge.FileChange, error) {
	var changes []forge.FileChange
	for _, path := range rollFileNames() {
		was, blob, err := r.forgejo.FileContent(ctx, fork.Owner, fork.Name, at, path)
		if err != nil {
			return nil, err
		}
		content := was
		for _, name := range rollNames(cut.Changes) {
			if target, _ := rollTarget(name); target.File == path {
				if content, err = bumpDigest(content, target.Image, cut.Changes[name]); err != nil {
					return nil, activityio.TerminalError("%s: %v", path, err)
				}
			}
		}
		if path == "k8s/factoryd.yaml" {
			if content, err = setCommit(content, cut.SHA); err != nil {
				return nil, activityio.TerminalError("%s: %v", path, err)
			}
		}
		if !bytes.Equal(content, was) {
			changes = append(changes, forge.FileChange{Path: path, Content: content, Blob: blob})
		}
	}
	return changes, nil
}

// emptyOn reports whether head is a commit that changes no file and whose
// one parent is base.
func (r *roll) emptyOn(ctx context.Context, fork kernel.Repo, head, base string) (bool, error) {
	parents, err := r.forgejo.CommitParents(ctx, fork.Owner, fork.Name, head)
	if err != nil || !slices.Equal(parents, []string{base}) {
		return false, err
	}
	files, err := r.forgejo.CommitChangedFiles(ctx, fork.Owner, fork.Name, head)
	return len(files) == 0, err
}

// ownCommit reports whether head is the commit RollCommit writes for cut on
// commit at, which a run that died between its write and its record left
// unrecorded: its one parent is at, it changes the roll's files only, and
// they hold exactly what rollEdits makes of them. Nothing else on the
// branch is factoryd's: a roll takes no queue turn, so no sync merges main
// into it.
func (r *roll) ownCommit(ctx context.Context, fork kernel.Repo, head, at string, cut RollRequest) (bool, error) {
	parents, err := r.forgejo.CommitParents(ctx, fork.Owner, fork.Name, head)
	if err != nil || !slices.Equal(parents, []string{at}) {
		return false, err
	}
	changes, err := r.rollEdits(ctx, fork, at, cut)
	if err != nil {
		return false, err
	}
	diff, err := r.forgejo.CommitChangedFiles(ctx, fork.Owner, fork.Name, head)
	if err != nil {
		return false, err
	}
	want := map[string][]byte{}
	for _, c := range changes {
		want[c.Path] = c.Content
	}
	for _, path := range diff {
		if _, ok := want[path]; !ok {
			return false, nil
		}
	}
	for path, content := range want {
		got, _, err := r.forgejo.FileContent(ctx, fork.Owner, fork.Name, head, path)
		if err != nil || !bytes.Equal(got, content) {
			return false, err
		}
	}
	return true, nil
}

// AwaitRollout is a roll's last wait: after its merge it
// waits until the merge's rollout is confirmed — for every roll target
// whose pinned reference the merge changed, read on the merge commit
// against its first parent as the roll watcher judges it, its
// Deployment carries the reference and is available after Flux applied
// it — or the bound passes, when it answers Confirmed: false. A
// transient error keeps the wait; a factoryd that stops has the next
// one take the wait over from its heartbeat.
func (r *roll) AwaitRollout(ctx context.Context, taskID string, pr int64, bound time.Duration) (cases.RolloutResult, error) {
	_, repo, err := r.task(ctx, taskID)
	if err != nil {
		return cases.RolloutResult{}, err
	}
	until := time.Now().Add(bound)
	for {
		confirmed, names, err := r.rolloutConfirmed(ctx, repo, pr)
		if err != nil {
			if !time.Now().Before(until) {
				return cases.RolloutResult{}, err
			}
			log.Printf("roll %s: rollout: %v", taskID, err)
		} else if confirmed {
			slices.Sort(names)
			return cases.RolloutResult{Confirmed: true, Live: names}, nil
		}
		now := time.Now()
		if !now.Before(until) {
			return cases.RolloutResult{}, nil
		}
		activity.RecordHeartbeat(ctx)
		if err := Pause(ctx, min(RollPoll, until.Sub(now))); err != nil {
			return cases.RolloutResult{}, err
		}
	}
}

// rolloutConfirmed reads whether pull request pr's merge is rolled out
// on the factory's own Deployments: confirmed once every roll target
// whose pinned reference the merge changed — its file on the merge
// commit against the merge's first parent — is carried by its
// Deployment and is available after Flux applied it. names are the
// Deployments that went live; a merge Forgejo has not answered yet is
// simply not confirmed yet.
func (r *roll) rolloutConfirmed(ctx context.Context, repo kernel.Repo, pr int64) (confirmed bool, names []string, err error) {
	state, err := r.forgejo.PullRequestState(ctx, repo.Owner, repo.Name, pr)
	if err != nil {
		return false, nil, err
	}
	if !state.Merged || state.MergeCommit == "" {
		return false, nil, nil
	}
	parents, err := r.forgejo.CommitParents(ctx, repo.Owner, repo.Name, state.MergeCommit)
	if err != nil {
		return false, nil, err
	}
	if len(parents) == 0 {
		return false, nil, fmt.Errorf("merge %s of pull request %d has no parent", state.MergeCommit, pr)
	}
	pending := map[string][]rollChange{}
	for _, t := range RollTargets {
		now, err := r.rollRefAt(ctx, repo, state.MergeCommit, t)
		if err != nil {
			return false, nil, err
		}
		before, err := r.rollRefAt(ctx, repo, parents[0], t)
		if err != nil {
			return false, nil, err
		}
		if before != now {
			pending[t.Deployment] = append(pending[t.Deployment], rollChange{target: t, ref: now})
		}
	}
	live, err := liveDeployments(ctx, r.kube, r.cfg.FactoryNamespace, pending)
	if err != nil {
		return false, nil, err
	}
	return len(live) == len(pending), live, nil
}

// liveDeployments are the Deployments of pending that run every reference
// the merge changed and are available after Flux applied it.
func liveDeployments(ctx context.Context, kube DeploymentReader, namespace string, pending map[string][]rollChange) ([]string, error) {
	live := []string{}
	for dep, changes := range pending {
		d, err := kube.Deployment(ctx, namespace, dep)
		if err != nil {
			return nil, err
		}
		ready := true
		for _, c := range changes {
			ready = ready && d.Carries(c.ref)
		}
		applied, ok := d.Applied()
		if !ok {
			return nil, fmt.Errorf("deployment %s has no kustomize-controller entry", dep)
		}
		liveAt, ok := d.Live()
		if ready && ok && !liveAt.Before(applied) {
			live = append(live, dep)
		}
	}
	return live, nil
}

// rollRefAt is a roll target's pinned reference in its file at ref.
func (r *roll) rollRefAt(ctx context.Context, repo kernel.Repo, ref string, t RollTarget) (string, error) {
	raw, err := r.forgejo.FileAt(ctx, repo.Owner, repo.Name, ref, t.File)
	if err != nil {
		return "", err
	}
	pinned, _, err := pinnedRef(raw, t.Image)
	if err != nil {
		return "", fmt.Errorf("%s at %s: %w", t.File, ref, err)
	}
	return pinned, nil
}
