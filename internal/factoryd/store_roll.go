package factoryd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// rollStore is the roll part's store: its SQL on the base's pool.
type rollStore struct{ *storeBase }

// PauseQueue writes the project's pause; a pause that stands, a re-run's,
// takes p's run and card and keeps its since and what it knows of the
// companions (SetPauseCompanions). A plan's pause stands as it
// is, and the answer is false: nothing was written.
func (s *rollStore) PauseQueue(ctx context.Context, p cases.QueuePause) (bool, error) {
	companions, err := companionsJSON(p.Companions)
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO queue_pauses (project, run_id, sha, since, fix_task, companions) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (project) DO UPDATE SET run_id = EXCLUDED.run_id, sha = EXCLUDED.sha, fix_task = EXCLUDED.fix_task
		WHERE queue_pauses.plan = ''`,
		p.Project, p.RunID, p.SHA, p.Since, p.FixTask, companions)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// companionsJSON is the column companions for heads, {} for none.
func companionsJSON(heads map[string]string) ([]byte, error) {
	if heads == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(heads)
}

// SetPauseCompanions writes on the pause of project's red main what the poll
// knows of the companions, and nothing else: a card may take the pause at the
// same time.
func (s *rollStore) SetPauseCompanions(ctx context.Context, project string, heads map[string]string, rerun, reran bool) error {
	companions, err := companionsJSON(heads)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE queue_pauses SET companions = $2, rerun = $3, reran = $4 WHERE project = $1 AND plan = ''`, project, companions, rerun, reran)
	return err
}

// SetPauseFix names card taskID on the pause of project's red main and changes
// nothing else: the poll may write what it knows of the companions at the same
// time.
func (s *rollStore) SetPauseFix(ctx context.Context, project, taskID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE queue_pauses SET fix_task = $2 WHERE project = $1 AND plan = ''`, project, taskID)
	return err
}

// PauseQueueForRevert pauses the project's queue for a plan's group revert.
// It answers false when a pause stands, whatever its kind.
func (s *rollStore) PauseQueueForRevert(ctx context.Context, p cases.QueuePause) (bool, error) {
	reverts, err := json.Marshal(append([]string{}, p.Reverts...))
	if err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO queue_pauses (project, run_id, sha, since, revert_task, plan, reverts) VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (project) DO NOTHING`, p.Project, p.RunID, p.SHA, p.Since, p.RevertTask, p.Plan, reverts)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *rollStore) QueuePause(ctx context.Context, project string) (cases.QueuePause, bool, error) {
	p, err := scanQueuePause(s.db.QueryRowContext(ctx, `SELECT `+queuePauseColumns+` FROM queue_pauses WHERE project = $1`, project))
	if errors.Is(err, sql.ErrNoRows) {
		return cases.QueuePause{}, false, nil
	}
	return p, err == nil, err
}

func (s *rollStore) MergedCard(ctx context.Context, repository string, number int64, commit string) (kernel.Task, bool, error) {
	cards, err := s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE repository = $1 AND merge_commit <> '' AND status IN ('merged', 'done', 'closed')
		AND ($2 > 0 AND (issue_number = $2 OR pr_number = $2) OR merge_commit = $3) ORDER BY integration DESC, finished_at DESC NULLS LAST, id LIMIT 1`, repository, number, commit)
	if err != nil || len(cards) == 0 {
		return kernel.Task{}, false, err
	}
	return cards[0], true, nil
}

func (s *rollStore) StageOf(ctx context.Context, card kernel.Task) ([]kernel.Task, error) {
	if !card.Integration {
		return nil, nil
	}
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE repository = $1 AND merge_commit = $2 AND id <> $3 ORDER BY id`, card.Repository, card.MergeCommit, card.ID)
}

func (s *rollStore) StageWaitsOn(ctx context.Context, on string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO task_deps (task_id, depends_on) SELECT i.id, $1 FROM tasks i
		WHERE i.integration AND i.base <> 'main' AND i.status NOT IN ('done', 'failed', 'closed', 'merged') AND i.id <> $1
			AND EXISTS (SELECT 1 FROM tasks c JOIN task_deps d ON d.task_id = c.id AND d.depends_on = $1
				WHERE c.base = i.base AND c.parent_task = i.parent_task AND c.status = 'merged' AND c.reverted_at IS NULL)
		ON CONFLICT DO NOTHING`, on)
	return err
}

func (s *rollStore) MoveWaits(ctx context.Context, from []string, to string) error {
	_, err := s.db.ExecContext(ctx, `WITH moved AS (DELETE FROM task_deps WHERE depends_on = ANY($1) AND task_id <> $2 AND NOT task_id = ANY($1) RETURNING task_id)
		INSERT INTO task_deps (task_id, depends_on) SELECT DISTINCT task_id, $2 FROM moved ON CONFLICT DO NOTHING`, from, to)
	return err
}

func (s *rollStore) HoldStarted(ctx context.Context, on string, h kernel.CardHold) ([]string, error) {
	started := `id IN (SELECT task_id FROM task_deps WHERE depends_on = $1) AND ` + boundCards + ` AND ` + startedCards
	rows, err := s.db.QueryContext(ctx, `WITH held AS (UPDATE tasks SET hold_at = $3, hold_by = $4, hold_reason = $5, hold_release = NULLIF($2, '')
			WHERE `+started+` AND hold_at IS NULL RETURNING id)
		SELECT id FROM held UNION ALL SELECT id FROM tasks WHERE `+started+` AND hold_at IS NOT NULL AND (hold_by, hold_reason) <> ($4, $5) ORDER BY id`,
		on, h.Release, h.At, h.By, h.Reason) // #nosec G202 -- the conditions are built from constants
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// PlanQueuePauses are the pauses that name a plan, in project order.
func (s *rollStore) PlanQueuePauses(ctx context.Context) ([]cases.QueuePause, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+queuePauseColumns+` FROM queue_pauses WHERE plan <> '' ORDER BY project`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cases.QueuePause
	for rows.Next() {
		p, err := scanQueuePause(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *rollStore) SetQueuePauseRevert(ctx context.Context, project, taskID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE queue_pauses SET revert_task = $2 WHERE project = $1`, project, taskID)
	return err
}

func (s *rollStore) ClearQueuePause(ctx context.Context, project string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM queue_pauses WHERE project = $1`, project)
	return err
}

func (s *rollStore) ClearRevertPause(ctx context.Context, project, revertTask string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM queue_pauses WHERE project = $1 AND revert_task = $2`, project, revertTask)
	return err
}

func (s *rollStore) Release(ctx context.Context, repository string) (Release, error) {
	r, err := scanRelease(s.db.QueryRowContext(ctx, `SELECT `+releaseColumns+` FROM releases WHERE repository = $1`, repository).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Release{Repository: repository}, nil
	}
	return r, err
}

func (s *rollStore) Releases(ctx context.Context) ([]Release, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+releaseColumns+` FROM releases ORDER BY repository`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Release
	for rows.Next() {
		r, err := scanRelease(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *rollStore) RecordReleaseAsk(ctx context.Context, repository, commit string, held bool, at time.Time) error {
	told := ""
	if held {
		told = commit
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO releases (repository, asks_at, told_held) VALUES ($1, $2, $3)
		ON CONFLICT (repository) DO UPDATE SET asks_at = EXCLUDED.asks_at,
			told_held = CASE WHEN $4 THEN EXCLUDED.told_held ELSE releases.told_held END`, repository, at, told, held)
	return err
}

func (s *rollStore) PutReleaseHold(ctx context.Context, repository string, since, asked, was, wasHeld time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO releases (repository, held_since, asked_at) VALUES ($1, $2, $3)
		ON CONFLICT (repository) DO UPDATE SET held_since = COALESCE(releases.held_since, EXCLUDED.held_since), asked_at = EXCLUDED.asked_at
		WHERE releases.asked_at IS NOT DISTINCT FROM $4 AND releases.held_since IS NOT DISTINCT FROM $5`,
		repository, nullTime(since), nullTime(asked), nullTime(was), nullTime(wasHeld))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *rollStore) SetDeployNow(ctx context.Context, repository, commit string, since time.Time, ended kernel.Event) error {
	return s.releaseWrite(ctx, ended, `INSERT INTO releases (repository, held_since, deploy_now) VALUES ($1, $3, $4)
		ON CONFLICT (repository) DO UPDATE SET deploy_now = EXCLUDED.deploy_now, held_since = EXCLUDED.held_since, asked_at = NULL
		WHERE `+heldAsRead, repository, since, commit)
}

func (s *rollStore) ClearDeployNow(ctx context.Context, repository, commit string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE releases SET deploy_now = '' WHERE repository = $1 AND deploy_now = $2`, repository, commit)
	return err
}

func (s *rollStore) EndReleaseHold(ctx context.Context, repository string, ended kernel.Event) error {
	return s.releaseWrite(ctx, ended, `UPDATE releases SET held_since = NULL, asked_at = NULL, deploy_now = ''
		WHERE repository = $1 AND `+heldAsRead, repository)
}

// releaseWrite runs the releases statement, its $2 the hold ended's fact
// names, and writes ended, the hold's production_released row, in one
// transaction: the state and the fact of its change land together or not
// at all, and a hold that moved since it was read refuses with
// ErrHoldMoved. A zero ended writes no row and guards nothing.
func (s *rollStore) releaseWrite(ctx context.Context, ended kernel.Event, query string, args ...any) error {
	var held any
	if ended.Kind != "" {
		held = ended.Detail["held_since"]
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, query, append([]any{args[0], held}, args[1:]...)...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 && held != nil {
		return ErrHoldMoved
	}
	inserted := false
	if ended.Kind != "" {
		if ended, inserted, err = s.InsertEventTx(ctx, tx, ended); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if inserted {
		s.Publish(ended)
	}
	return nil
}

func (s *rollStore) ClearToldHeld(ctx context.Context, repository, commit string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE releases SET told_held = '' WHERE repository = $1 AND told_held = $2`, repository, commit)
	return err
}

func (s *rollStore) FixesMergedSince(ctx context.Context, repository string, since time.Time) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks
		CROSS JOIN LATERAL (SELECT COALESCE(min(e.at), CASE WHEN tasks.merge_commit <> '' THEN tasks.finished_at END) AS merged_at
			FROM events e WHERE e.task_id = tasks.id AND e.kind = 'pull_request_merged') m
		WHERE repository = $1 AND source = ANY($2) AND m.merged_at > $3
		ORDER BY m.merged_at, id`, repository, fixSources, since)
}

func (s *rollStore) RevertCandidates(ctx context.Context, since time.Time) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks
		WHERE status = 'done' AND pr_number <> 0 AND reverted_at IS NULL AND source <> $2 AND finished_at >= $1
		ORDER BY finished_at, id`, since, kernel.SourceRoll)
}

func (s *rollStore) MarkReverted(ctx context.Context, id string, at time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET reverted_at = $2 WHERE id = $1 AND reverted_at IS NULL`, id, at)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// SetDiffSize writes the task's diff size (roadmap 198): the pass holds
// the diff and counts it. A task the pass has not seen keeps NULL.
func (s *rollStore) SetDiffSize(ctx context.Context, id string, files, insertions, deletions int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET files = $2, insertions = $3, deletions = $4 WHERE id = $1`,
		id, files, insertions, deletions)
	return err
}

func (s *rollStore) MarkRefiledFixes(ctx context.Context, since time.Time, within time.Duration) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `UPDATE tasks SET reverted_at = r.first
		FROM (SELECT a1.task_id, min(a2.raised_at) AS first
		      FROM alerts a1
		      JOIN alerts a2 ON a2.kind = a1.kind AND a2.fingerprint = a1.fingerprint AND a2.id > a1.id
		      JOIN tasks f ON f.id = a1.task_id
		      WHERE a1.kind = $1 AND f.status = 'done' AND f.reverted_at IS NULL AND f.finished_at >= $3
		        AND a2.raised_at > f.finished_at AND a2.raised_at <= f.finished_at + make_interval(secs => $2)
		      GROUP BY a1.task_id) r
		WHERE tasks.id = r.task_id AND tasks.reverted_at IS NULL
		RETURNING `+kernel.TaskColumns, alerts.AlertSigNoz, within.Seconds(), since)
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
// carries marker, else the live agent card a hand-over of such a card
// filed (IntakeHandover), whatever its text says since: the question the
// marker names stands, no ladder escalates twice while it does, and its
// answer, when one comes, is the card's to consume.
func (s *rollStore) StandingQuestion(ctx context.Context, repository, marker string) (kernel.Task, bool, error) {
	return s.oneTask(ctx, `repository = $1 AND (kind = 'human' AND status = ANY($3) AND objective LIKE '%' || $2 || '%'
		OR kind <> 'human' AND status <> ALL($4) AND EXISTS (SELECT 1 FROM intake_events e JOIN tasks h ON h.id = e.task_id
			WHERE e.kind = $5 AND e.body = tasks.id AND h.objective LIKE '%' || $2 || '%'))
		ORDER BY kind = 'human' DESC, created_at LIMIT 1`,
		repository, marker, cases.HumanCardWaits, cases.FinalStatuses, IntakeHandover)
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

const queuePauseColumns = `project, run_id, sha, since, fix_task, revert_task, plan, reverts, companions, rerun, reran`

func scanQueuePause(row rowScanner) (cases.QueuePause, error) {
	var p cases.QueuePause
	var reverts, companions []byte
	if err := row.Scan(&p.Project, &p.RunID, &p.SHA, &p.Since, &p.FixTask, &p.RevertTask, &p.Plan, &reverts, &companions, &p.Rerun, &p.Reran); err != nil {
		return cases.QueuePause{}, err
	}
	if err := json.Unmarshal(reverts, &p.Reverts); err != nil {
		return cases.QueuePause{}, err
	}
	if len(p.Reverts) == 0 {
		p.Reverts = nil
	}
	if err := json.Unmarshal(companions, &p.Companions); err != nil {
		return cases.QueuePause{}, err
	}
	if len(p.Companions) == 0 {
		p.Companions = nil
	}
	return p, nil
}

// fixSources are the sources of the cards that fix production: one merged
// while held asks a person at once.
var fixSources = []string{kernel.SourceAlert, kernel.SourceMainFix, kernel.SourceChainRepair}

const releaseColumns = `repository, asks_at, held_since, asked_at, told_held, deploy_now`

func scanRelease(scan func(dest ...any) error) (Release, error) {
	var r Release
	var asks, held, asked sql.NullTime
	err := scan(&r.Repository, &asks, &held, &asked, &r.ToldHeld, &r.DeployNow)
	r.AsksAt, r.HeldSince, r.AskedAt = asks.Time, held.Time, asked.Time
	return r, err
}

// heldAsRead is the releases write's guard: the row still holds the hold
// its fact ($2) ends, or no clock yet; a write with no fact is unguarded.
const heldAsRead = `($2::timestamptz IS NULL OR releases.held_since IS NULL OR releases.held_since = $2::timestamptz)`

// ErrHoldMoved refuses a release whose hold changed after it was read:
// another pass or press ended or restarted it. Read the hold again.
var ErrHoldMoved = errors.New("the production hold changed since it was read; read it again")

// rollUndo is the SET clause that takes a retry's request back to the
// failed attempt it overwrote.
const rollUndo = `state = 'failed', task_id = failed_tasks[cardinality(failed_tasks)],
	failed_tasks = failed_tasks[1:cardinality(failed_tasks) - 1], committed = false, head = NULL, settled_at = now()`
