package factoryd

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// RoutineSource tells a card a routine's run filed, of either source.
func RoutineSource(source string) bool {
	return source == kernel.SourceRoutine || source == kernel.SourceBump
}

// RoutineRun is one run of a routine, written when it begins and ended
// when its card ends.
type RoutineRun struct {
	Project, Routine string
	Run              int
	Due              time.Time
	Started          time.Time
	Ended            time.Time // zero while the card is open
	Trigger          string    // cron, merges, configuration-version, push-main, run-now
	TaskID           string
	Issue            int64
	Outcome          string // filed, held, skipped, no change, reported, gone, merged, closed, failed, done
	Note             string
	CostEUR          float64
	// LoopWorkflowID and LoopRunID name the workflow execution that runs
	// the loop of a bump run (bumpLoop), "" for a run that files none.
	LoopWorkflowID, LoopRunID string
}

// RoutineRunColumns are the columns of a routine_runs row in the order
// ScanRoutineRun reads them.
const RoutineRunColumns = `project, routine, run, due, started, ended, trigger, task_id, issue_number, outcome, note, cost_eur::float8, loop_workflow_id, loop_run_id`

// ScanRoutineRun scans one row of RoutineRunColumns into a RoutineRun,
// Ended from its null time; every read of a run row goes through it.
func ScanRoutineRun(scan func(dest ...any) error) (RoutineRun, error) {
	var r RoutineRun
	var ended sql.NullTime
	err := scan(&r.Project, &r.Routine, &r.Run, &r.Due, &r.Started, &ended, &r.Trigger, &r.TaskID, &r.Issue, &r.Outcome, &r.Note, &r.CostEUR, &r.LoopWorkflowID, &r.LoopRunID)
	r.Ended = ended.Time
	return r, err
}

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

// RoutineRunOfTask is the earliest run that filed the task, ok false
// for a task no run filed: endRoutineRun ends a routine card's run
// through it, and the go action tells a routine's card by it.
func (s *cardStore) RoutineRunOfTask(ctx context.Context, taskID string) (RoutineRun, bool, error) {
	r, err := ScanRoutineRun(s.db.QueryRowContext(ctx, `SELECT `+RoutineRunColumns+` FROM routine_runs
		WHERE task_id = $1 AND task_id <> '' ORDER BY run LIMIT 1`, taskID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return RoutineRun{}, false, nil
	}
	return r, err == nil, err
}

// SetBumpLoopRun names the workflow execution that runs the loop of run.
func (s *cardStore) SetBumpLoopRun(ctx context.Context, project, routine string, run int, workflowID, runID string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE routine_runs SET loop_workflow_id = $4, loop_run_id = $5 WHERE project = $1 AND routine = $2 AND run = $3`,
		project, routine, run, workflowID, runID)
	return RoutineRunChanged(res, err, project, routine, run)
}

// BumpRunsInFlight are the runs of bump routines that are in flight, oldest
// first: a run that filed a card of source bump and has not ended, whatever
// its card did.
func (s *cardStore) BumpRunsInFlight(ctx context.Context) ([]RoutineRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+RoutineRunColumns+` FROM routine_runs r WHERE ended IS NULL AND task_id <> ''
		AND EXISTS (SELECT 1 FROM tasks t WHERE t.id = r.task_id AND t.source = $1) ORDER BY project, routine, run`, kernel.SourceBump)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RoutineRun
	for rows.Next() {
		r, err := ScanRoutineRun(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
