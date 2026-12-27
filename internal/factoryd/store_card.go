package factoryd

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// cardStore is the card part's store: its SQL on the base's pool.
type cardStore struct{ *storeBase }

// EndRoutineRun stamps the run ended with its outcome, note, the card
// that ran it and its cost. It matches the run by number with no open
// guard — the run workflow's own ends and endRoutineRun, on a routine
// card's end, own that — and ErrNotFound names a run that never began.
func (s *cardStore) EndRoutineRun(ctx context.Context, project, routine string, run int, outcome, note, taskID string, issue int64, costEUR float64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE routine_runs SET ended = now(), outcome = $4, note = $5, task_id = $6, issue_number = $7, cost_eur = $8
		WHERE project = $1 AND routine = $2 AND run = $3`, project, routine, run, outcome, note, taskID, issue, costEUR)
	return RoutineRunChanged(res, err, project, routine, run)
}

// RepointRoutineRun moves the open run that filed taskID onto newTaskID
// and its issue: the go action's hand-over (Runner.Go), so the hold
// keeps holding and the run ends with the card that ran the work.
func (s *cardStore) RepointRoutineRun(ctx context.Context, taskID, newTaskID string, issue int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE routine_runs SET task_id = $2, issue_number = $3
		WHERE task_id = $1 AND ended IS NULL`, taskID, newTaskID, issue)
	return err
}

// RoutineRunOfTask is the earliest run that filed the task, ok false
// for a task no run filed: endRoutineRun ends a routine card's run
// through it, and the go action tells a routine's card by it.
func (s *cardStore) RoutineRunOfTask(ctx context.Context, taskID string) (kernel.RoutineRun, bool, error) {
	r, err := ScanRoutineRun(s.db.QueryRowContext(ctx, `SELECT `+RoutineRunColumns+` FROM routine_runs
		WHERE task_id = $1 AND task_id <> '' ORDER BY run LIMIT 1`, taskID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return kernel.RoutineRun{}, false, nil
	}
	return r, err == nil, err
}

// UpdateTurn is UpdateTurns.UpdateTurn. An update card is in flight from
// its admission until its merge or its end; a part's card stays in review
// through its judgment. A queued one a hold keeps, or one with no issue yet,
// is ahead of no card.
func (s *cardStore) UpdateTurn(ctx context.Context, t kernel.Task, since time.Time) (int64, float64, error) {
	var ahead int64
	var spent float64
	err := s.db.QueryRowContext(ctx, `SELECT
		COALESCE((SELECT o.issue_number FROM tasks o, tasks me
			WHERE me.id = $1 AND o.id <> me.id AND o.repository = $2 AND o.source = $3 AND o.status <> ALL($4) AND o.status <> 'merged'
				AND (o.status <> 'queued' OR o.admitted_at IS NOT NULL
					OR o.hold_at IS NULL AND o.issue_number > 0 AND (-o.priority, o.created_at, o.issue_number, o.id) < (-me.priority, me.created_at, me.issue_number, me.id))
			ORDER BY (o.status = 'queued' AND o.admitted_at IS NULL), o.priority DESC, o.created_at, o.issue_number, o.id LIMIT 1), 0),
		COALESCE((SELECT sum(spent_eur) FROM tasks WHERE repository = $2 AND source = $3 AND admitted_at >= $5), 0)::float8`,
		t.ID, t.Repository, t.Source, cases.FinalStatuses, since).Scan(&ahead, &spent)
	return ahead, spent, err
}

// RoutineRunColumns are the columns of a routine_runs row in the order
// ScanRoutineRun reads them.
const RoutineRunColumns = `project, routine, run, due, started, ended, trigger, task_id, issue_number, outcome, note, cost_eur::float8`

// ScanRoutineRun scans one row of RoutineRunColumns into a RoutineRun,
// Ended from its null time; every read of a run row goes through it.
func ScanRoutineRun(scan func(dest ...any) error) (kernel.RoutineRun, error) {
	var r kernel.RoutineRun
	var ended sql.NullTime
	err := scan(&r.Project, &r.Routine, &r.Run, &r.Due, &r.Started, &ended, &r.Trigger, &r.TaskID, &r.Issue, &r.Outcome, &r.Note, &r.CostEUR)
	r.Ended = ended.Time
	return r, err
}

// RoutineRunChanged is an UPDATE's error, ErrNotFound naming project,
// routine and run when no row matched: the shared tail of
// RoutineRunFiled and EndRoutineRun.
func RoutineRunChanged(res sql.Result, err error, project, routine string, run int) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return cmp.Or(err, fmt.Errorf("routine run %s/%s #%d: %w", project, routine, run, kernel.ErrNotFound))
	}
	return nil
}
