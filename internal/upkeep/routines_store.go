package upkeep

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// TriggerRunNow is the trigger of a human's Run now, the one run that
// leaves a pending Skip once for the run it was set for.
const TriggerRunNow = "run-now"

// TriggerScan is the trigger of an update run the daily scan starts for
// a finding with a fixed version.
const TriggerScan = "scan"

// TriggerReady is the trigger of the one update run a project's
// registration starts once its default image is pinned (ProjectReady).
const TriggerReady = "ready"

// RoutineState is a routine's row in the store. Project is the project
// file's stem, "" for the factory's own routines of policy.yaml.
type RoutineState struct {
	Project, Routine string
	Merges           int // merges since the last merge-triggered run
	SkipNext         bool
	SkipBy           string
	Runs             int // runs so far, the next run's number is Runs+1
	// NeedsMe is the live toggle's side: nil follows the config's files,
	// else true waits on a person and false runs on its own. NeedsMeBy
	// is who set it, "" with none.
	NeedsMe   *bool
	NeedsMeBy string
}

// RoutineStore keeps the routines' state rows, their runs and the merge
// pass's cursor.
type RoutineStore interface {
	// RoutineState reads the routine's row, creating it at zero when missing.
	RoutineState(ctx context.Context, project, routine string) (RoutineState, error)
	RoutineStates(ctx context.Context, project string) ([]RoutineState, error)
	SetRoutineMerges(ctx context.Context, project, routine string, merges int) error
	SetRoutineSkip(ctx context.Context, project, routine string, skip bool, by string) error
	// SetRoutineNeedsMe sets the routine's live side for by: nil follows
	// the config's files, else true waits on a person and false runs on
	// its own.
	SetRoutineNeedsMe(ctx context.Context, project, routine string, needsMe *bool, by string) error
	// BeginRoutineRun writes run Runs+1 of r's routine and returns it with
	// began true. A run of the same due returns that run with began false.
	// With skip a pending Skip once is consumed: the new run's outcome is
	// "skipped" with the note "skipped once by <SkipBy>".
	BeginRoutineRun(ctx context.Context, r kernel.RoutineRun, skip bool) (run kernel.RoutineRun, began bool, err error)
	// RoutineRunFiled records the card a run filed and leaves the run open
	// until EndRoutineRun. ErrNotFound for a run that never began or ended.
	RoutineRunFiled(ctx context.Context, project, routine string, run int, taskID string, issue int64, note string) error
	EndRoutineRun(ctx context.Context, project, routine string, run int, outcome, note, taskID string, issue int64, costEUR float64) error
	// RepointRoutineRun moves the open run that filed taskID onto
	// newTaskID and its issue: the go action's hand-over, so the hold
	// keeps holding and the run ends with the card that ran the work.
	RepointRoutineRun(ctx context.Context, taskID, newTaskID string, issue int64) error
	// RoutineRuns are the routine's last limit runs, newest first.
	RoutineRuns(ctx context.Context, project, routine string, limit int) ([]kernel.RoutineRun, error)
	// RoutineRunOfTask is the run that filed the task.
	RoutineRunOfTask(ctx context.Context, taskID string) (kernel.RoutineRun, bool, error)
	// OpenRoutineRun is the newest run of the routine numbered below
	// before that is in flight, with its card.
	OpenRoutineRun(ctx context.Context, project, routine string, before int) (kernel.RoutineRun, kernel.Task, bool, error)
	RoutineMergeCursor(ctx context.Context) (int64, error)
	// CountRoutineMerges adds merged[project] to the merges of every state
	// row of each project and moves the merge pass's cursor to through, in
	// one transaction.
	CountRoutineMerges(ctx context.Context, through int64, merged map[string]int) error
	// BumpDrops are the update routine's moves that did not pass, one
	// for each unit and version, oldest first.
	BumpDrops(ctx context.Context, project, routine string) ([]BumpDrop, error)
	// PutOffs counts the nights that put the move of repository's part off,
	// since sessions or checks still ran, from its last move that passed on.
	PutOffs(ctx context.Context, repository, part string) (int, error)
	// DropBump records d, whose card run run of routine filed, over an
	// earlier drop of its unit and version.
	DropBump(ctx context.Context, project, routine string, run int, d BumpDrop) error
	// MovedSince is the newest move of a unit of repository other than group
	// that merged after since and stayed, false for none. A part's move
	// stays once its card is done.
	MovedSince(ctx context.Context, repository, group string, since time.Time) (Move, bool, error)
	// RetargetBump writes objective on update card taskID and raises its
	// priority to at least priority, false for a card that is in none of
	// the statuses from, was admitted and still queues, or has a session
	// behind it or before it: one ran, or the card's checks are red.
	RetargetBump(ctx context.Context, taskID, objective string, priority int, from []string) (bool, error)
}

const routineStateColumns = `project, routine, merges, skip_next, skip_by, runs, needs_me, needs_me_by`

// scanRoutineState scans one row of routineStateColumns into a
// RoutineState; every read of a state row goes through it.
func scanRoutineState(scan func(dest ...any) error) (RoutineState, error) {
	var st RoutineState
	err := scan(&st.Project, &st.Routine, &st.Merges, &st.SkipNext, &st.SkipBy, &st.Runs, &st.NeedsMe, &st.NeedsMeBy)
	return st, err
}

// routineStates runs query, which selects routineStateColumns, and
// scans its rows in order; RoutineStates' listing is its only caller.
func (s *Store) routineStates(ctx context.Context, query string, args ...any) ([]RoutineState, error) {
	rows, err := s.DB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoutineState
	for rows.Next() {
		st, err := scanRoutineState(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// routineState reads the routine's row in tx, creating it at zero first,
// and holds the row (FOR UPDATE) to the end of tx: RoutineState's read
// and BeginRoutineRun's insert of run Runs+1 serialize on it.
func routineState(ctx context.Context, tx *sql.Tx, project, routine string) (RoutineState, error) {
	if _, err := tx.ExecContext(ctx, `INSERT INTO routine_state (project, routine) VALUES ($1, $2) ON CONFLICT DO NOTHING`, project, routine); err != nil {
		return RoutineState{}, err
	}
	return scanRoutineState(tx.QueryRowContext(ctx, `SELECT `+routineStateColumns+` FROM routine_state
		WHERE project = $1 AND routine = $2 FOR UPDATE`, project, routine).Scan)
}

// RoutineState reads the routine's row, creating it at zero when
// missing, the row held to the commit: the schedule listing reads one
// routine's state, the run workflow the files rule in force.
func (s *Store) RoutineState(ctx context.Context, project, routine string) (RoutineState, error) {
	tx, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		return RoutineState{}, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	st, err := routineState(ctx, tx, project, routine)
	if err != nil {
		return RoutineState{}, err
	}
	return st, tx.Commit()
}

// RoutineStates lists the project's state rows ordered by routine, nil
// for a project with none (no error): the merge pass reads its projects'
// merge counts, the schedules listing their routines' state.
func (s *Store) RoutineStates(ctx context.Context, project string) ([]RoutineState, error) {
	return s.routineStates(ctx, `SELECT `+routineStateColumns+` FROM routine_state WHERE project = $1 ORDER BY routine`, project)
}

// SetRoutineMerges sets the routine's merge count, creating the state
// row at zero first: the merge pass writes the remainder once it has
// started the run the count reached, so a crash between the two starts
// a second run at most, held while a card is open.
func (s *Store) SetRoutineMerges(ctx context.Context, project, routine string, merges int) error {
	_, err := s.DB().ExecContext(ctx, `INSERT INTO routine_state (project, routine, merges) VALUES ($1, $2, $3)
		ON CONFLICT (project, routine) DO UPDATE SET merges = EXCLUDED.merges`, project, routine, merges)
	return err
}

// SetRoutineSkip arms or clears the routine's Skip once, recorded with
// who set it ("" when cleared): a human's skip action writes it and
// BeginRoutineRun consumes it on the next run it begins.
func (s *Store) SetRoutineSkip(ctx context.Context, project, routine string, skip bool, by string) error {
	if !skip {
		by = ""
	}
	_, err := s.DB().ExecContext(ctx, `INSERT INTO routine_state (project, routine, skip_next, skip_by) VALUES ($1, $2, $3, $4)
		ON CONFLICT (project, routine) DO UPDATE SET skip_next = EXCLUDED.skip_next, skip_by = EXCLUDED.skip_by`, project, routine, skip, by)
	return err
}

// SetRoutineNeedsMe sets the routine's live NeedsMe side — nil follows
// the config's files — and who set it, "" with none: the console's
// needs-me action writes it. Creates the state row at zero first.
func (s *Store) SetRoutineNeedsMe(ctx context.Context, project, routine string, needsMe *bool, by string) error {
	if needsMe == nil {
		by = ""
	}
	_, err := s.DB().ExecContext(ctx, `INSERT INTO routine_state (project, routine, needs_me, needs_me_by) VALUES ($1, $2, $3, $4)
		ON CONFLICT (project, routine) DO UPDATE SET needs_me = EXCLUDED.needs_me, needs_me_by = EXCLUDED.needs_me_by`, project, routine, needsMe, by)
	return err
}

// BeginRoutineRun writes run Runs+1 of r's routine, began true; a run
// of the same due returns that run with began false, so a retry and two
// racing triggers begin one. The run workflow calls it — skip false only
// for a Run now — consuming a pending Skip once as outcome "skipped".
func (s *Store) BeginRoutineRun(ctx context.Context, r kernel.RoutineRun, skip bool) (kernel.RoutineRun, bool, error) {
	tx, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		return kernel.RoutineRun{}, false, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	st, err := routineState(ctx, tx, r.Project, r.Routine)
	if err != nil {
		return kernel.RoutineRun{}, false, err
	}
	outcome, note := "", ""
	if skip && st.SkipNext {
		outcome, note = "skipped", "skipped once by "+st.SkipBy
		st.SkipNext, st.SkipBy = false, ""
	}
	run, err := factoryd.ScanRoutineRun(tx.QueryRowContext(ctx, `INSERT INTO routine_runs (project, routine, run, due, trigger, outcome, note)
		VALUES ($1, $2, $3, $4, $5, $6, $7) ON CONFLICT (project, routine, due) DO NOTHING RETURNING `+factoryd.RoutineRunColumns,
		r.Project, r.Routine, st.Runs+1, r.Due, r.Trigger, outcome, note).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		run, err = factoryd.ScanRoutineRun(tx.QueryRowContext(ctx, `SELECT `+factoryd.RoutineRunColumns+` FROM routine_runs
			WHERE project = $1 AND routine = $2 AND due = $3`, r.Project, r.Routine, r.Due).Scan)
		return run, false, err
	}
	if err != nil {
		return kernel.RoutineRun{}, false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE routine_state SET runs = runs + 1, skip_next = $3, skip_by = $4
		WHERE project = $1 AND routine = $2`, r.Project, r.Routine, st.SkipNext, st.SkipBy); err != nil {
		return kernel.RoutineRun{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return kernel.RoutineRun{}, false, err
	}
	return run, true, nil
}

// RoutineRunFiled records the card a run filed — outcome "filed", the
// task id and issue, and the note — and leaves the run open until EndRoutineRun;
// ErrNotFound for a run that never began or already ended. The run
// workflow files the card it just opened here.
func (s *Store) RoutineRunFiled(ctx context.Context, project, routine string, run int, taskID string, issue int64, note string) error {
	res, err := s.DB().ExecContext(ctx, `UPDATE routine_runs SET outcome = 'filed', task_id = $4, issue_number = $5, note = $6
		WHERE project = $1 AND routine = $2 AND run = $3 AND ended IS NULL`, project, routine, run, taskID, issue, note)
	return factoryd.RoutineRunChanged(res, err, project, routine, run)
}

// RoutineRuns is the routine's last limit runs, newest first (the run
// numbers descend): the schedules listing reads the newest, the
// console's routine drawer the history.
func (s *Store) RoutineRuns(ctx context.Context, project, routine string, limit int) ([]kernel.RoutineRun, error) {
	rows, err := s.DB().QueryContext(ctx, `SELECT `+factoryd.RoutineRunColumns+` FROM routine_runs
		WHERE project = $1 AND routine = $2 ORDER BY run DESC LIMIT $3`, project, routine, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kernel.RoutineRun
	for rows.Next() {
		r, err := factoryd.ScanRoutineRun(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// OpenRoutineRun is the newest run of the routine numbered below before
// that is in flight, with its card, ok false for none: a run that filed a
// card and has not ended, unless its card ended, whose run ends with it. A
// later run holds while one is in flight, and the schedule listing shows
// its card.
func (s *Store) OpenRoutineRun(ctx context.Context, project, routine string, before int) (kernel.RoutineRun, kernel.Task, bool, error) {
	run, err := factoryd.ScanRoutineRun(s.DB().QueryRowContext(ctx, `SELECT `+factoryd.RoutineRunColumns+` FROM routine_runs r WHERE project = $1 AND routine = $2 AND run < $3
		AND ended IS NULL AND EXISTS (SELECT 1 FROM tasks t WHERE t.id = r.task_id AND t.status <> ALL($4))
		ORDER BY run DESC LIMIT 1`, project, routine, before, cases.FinalStatuses).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return kernel.RoutineRun{}, kernel.Task{}, false, nil
	}
	if err != nil {
		return kernel.RoutineRun{}, kernel.Task{}, false, err
	}
	t, ok, err := s.Task(ctx, run.TaskID)
	if err != nil || !ok {
		return kernel.RoutineRun{}, kernel.Task{}, false, cmp.Or(err, fmt.Errorf("routine run %s/%s #%d: task %s: %w", project, routine, run.Run, run.TaskID, kernel.ErrNotFound))
	}
	return run, t, true, nil
}

// RoutineMergeCursor is the merge pass's cursor, the id of the last
// pull_request_merged event it counted: countMerges reads it at a
// pass's start and CountRoutineMerges moves it, one batch at a time.
func (s *Store) RoutineMergeCursor(ctx context.Context) (int64, error) {
	var id int64
	err := s.DB().QueryRowContext(ctx, `SELECT last_event_id FROM routine_merge_cursor`).Scan(&id)
	return id, err
}

// CountRoutineMerges adds merged[project] to the merges of every state
// row of each project and moves the merge pass's cursor to through, in
// one transaction, the projects in name order so two passes lock the
// rows in one order; countMerges commits one batch of merges per call.
func (s *Store) CountRoutineMerges(ctx context.Context, through int64, merged map[string]int) error {
	tx, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	for _, project := range slices.Sorted(maps.Keys(merged)) {
		if _, err := tx.ExecContext(ctx, `UPDATE routine_state SET merges = merges + $2 WHERE project = $1`, project, merged[project]); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE routine_merge_cursor SET last_event_id = $1`, through); err != nil {
		return err
	}
	return tx.Commit()
}

// MergedEvents is the pull_request_merged events with an id above
// after, oldest first, at most limit: countMerges reads one batch a
// pass and ends on the short one.
func (s *Store) MergedEvents(ctx context.Context, after int64, limit int) ([]kernel.Event, error) {
	return s.QueryEvents(ctx, `SELECT `+factoryd.EventColumns+` FROM events WHERE id > $1 AND kind = $2 ORDER BY id LIMIT $3`,
		after, kernel.EventPullRequestMerged, limit)
}

// RoutineRunStore is what a routine's run reads and writes besides the
// task rows: the runs, the project it files on, the face of the card a
// scan refaces and the newest card the update's held lines filed.
type RoutineRunStore interface {
	RoutineStore
	Project(ctx context.Context, name string) (kernel.Project, bool, error)
	Projects(ctx context.Context) ([]kernel.Project, error)
	// SetAskFace writes card t's objective and why line, merges facts into
	// its live case caseID and stores face on the case's ask row, in one
	// transaction; ErrNotFound for an unknown card or a case that ended.
	SetAskFace(ctx context.Context, t kernel.Task, caseID int64, facts, face map[string]any) error
	// LastQuestion is repository's newest human card whose objective holds
	// marker, whatever its status, false for none.
	LastQuestion(ctx context.Context, repository, marker string) (kernel.Task, bool, error)
	// CarriedTexts are the texts of repository's cards that have not
	// ended, but except, each with the text of the human card it was
	// handed over from.
	CarriedTexts(ctx context.Context, repository, except string) ([]string, error)
}

// CarriedTexts are the texts of repository's cards that have not ended,
// but except: each card's own, and the text of the human card a hand-over
// filed it from (factoryd.IntakeHandover), whose work it carries whatever
// its own text says since.
func (s *Store) CarriedTexts(ctx context.Context, repository, except string) ([]string, error) {
	rows, err := s.DB().QueryContext(ctx, `SELECT t.objective || COALESCE(E'\n\n' || h.objective, '') FROM tasks t
		LEFT JOIN intake_events e ON e.kind = $4 AND e.body = t.id
		LEFT JOIN tasks h ON h.id = e.task_id
		WHERE t.repository = $1 AND t.id <> $2 AND t.status <> ALL($3) ORDER BY t.id`, repository, except, cases.FinalStatuses, factoryd.IntakeHandover)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			return nil, err
		}
		out = append(out, text)
	}
	return out, rows.Err()
}

func (s *Store) LastQuestion(ctx context.Context, repository, marker string) (kernel.Task, bool, error) {
	cards, err := s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks
		WHERE repository = $1 AND kind = 'human' AND objective LIKE '%' || $2 || '%' ORDER BY created_at DESC, id DESC LIMIT 1`, repository, marker)
	if err != nil || len(cards) == 0 {
		return kernel.Task{}, false, err
	}
	return cards[0], true, nil
}

func (s *Store) BumpDrops(ctx context.Context, project, routine string) ([]BumpDrop, error) {
	rows, err := s.DB().QueryContext(ctx, `SELECT grp, from_version, version, pr, checks, why, dropped_at, first_why, moved_with FROM bump_drops
		WHERE project = $1 AND routine = $2 ORDER BY dropped_at, grp, version`, project, routine)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BumpDrop
	for rows.Next() {
		var d BumpDrop
		var checks []byte
		if err := rows.Scan(&d.Group, &d.From, &d.To, &d.PR, &checks, &d.Why, &d.At, &d.First, &d.With); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(checks, &d.Checks); err != nil {
			return nil, fmt.Errorf("dropped move %s %s: checks: %w", d.Group, d.To, err)
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) PutOffs(ctx context.Context, repository, part string) (int, error) {
	var n int
	err := s.DB().QueryRowContext(ctx, `SELECT count(*) FROM events WHERE repository = $1 AND kind = $2 AND detail->'close'->>'PutOff' = $3
		AND at > COALESCE((SELECT max(t.finished_at) FROM tasks t JOIN events f ON f.task_id = t.id AND f.kind = $4 AND f.detail->'filed'->'Move'->>'group' = $3
			WHERE t.repository = $1 AND t.source = $5 AND t.status = 'done'), '-infinity')`,
		repository, kernel.EventBumpClosed, part, kernel.EventBumpFiled, kernel.SourcePart).Scan(&n)
	return n, err
}

func (s *Store) DropBump(ctx context.Context, project, routine string, run int, d BumpDrop) error {
	checks, err := json.Marshal(d.Checks)
	if err != nil {
		return err
	}
	_, err = s.DB().ExecContext(ctx, `INSERT INTO bump_drops (project, routine, grp, version, from_version, run, pr, checks, why, dropped_at, first_why, moved_with)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		ON CONFLICT (project, routine, grp, version) DO UPDATE SET from_version = EXCLUDED.from_version, run = EXCLUDED.run,
			pr = EXCLUDED.pr, checks = EXCLUDED.checks, why = EXCLUDED.why, dropped_at = EXCLUDED.dropped_at,
			first_why = EXCLUDED.first_why, moved_with = EXCLUDED.moved_with`,
		project, routine, d.Group, d.To, d.From, run, d.PR, checks, d.Why, d.At, d.First, d.With)
	return err
}

func (s *Store) MovedSince(ctx context.Context, repository, group string, since time.Time) (Move, bool, error) {
	var raw []byte
	err := s.DB().QueryRowContext(ctx, `SELECT f.move FROM tasks t,
		LATERAL (SELECT min(COALESCE((e.detail->>'merged_at')::timestamptz, e.at)) AS at FROM events e
			WHERE e.task_id = t.id AND (e.kind = $4 OR e.kind = $5 AND starts_with(e.detail->>'step', $6))) m,
		LATERAL (SELECT e.detail->'filed'->'Move' AS move FROM events e WHERE e.task_id = t.id AND e.kind = $7 ORDER BY e.id DESC LIMIT 1) f
		WHERE t.repository = $1 AND (t.source = $8 AND t.status IN ('merged', 'done') OR t.source = $9 AND t.status = 'done')
			AND m.at > $3 AND f.move->>'group' <> $2 ORDER BY m.at DESC LIMIT 1`,
		repository, group, since, kernel.EventPullRequestMerged, kernel.EventPartStep, kernel.PartMerged, kernel.EventBumpFiled, kernel.SourceBump, kernel.SourcePart).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return Move{}, false, nil
	}
	if err != nil {
		return Move{}, false, err
	}
	var m Move
	return m, true, json.Unmarshal(raw, &m)
}

func (s *Store) RetargetBump(ctx context.Context, taskID, objective string, priority int, from []string) (bool, error) {
	res, err := s.DB().ExecContext(ctx, `UPDATE tasks SET objective = $2, priority = GREATEST(priority, $3)
		WHERE id = $1 AND source IN ($4, $7) AND attempts = 0 AND status = ANY($5) AND (status <> 'queued' OR admitted_at IS NULL)
			AND NOT EXISTS (SELECT 1 FROM events e WHERE e.task_id = $1 AND e.kind = $6)`,
		taskID, objective, priority, kernel.SourceBump, from, kernel.EventBumpRed, kernel.SourcePart)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
