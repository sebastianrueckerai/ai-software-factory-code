package factoryd

import (
	"context"
	"database/sql"
	"errors"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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

// BumpRunsInFlight are the runs of bump routines that are in flight, oldest
// first: a run that filed a card of source bump and has not ended, whatever
// its card did.
func (s *cardStore) BumpRunsInFlight(ctx context.Context) ([]kernel.RoutineRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+RoutineRunColumns+` FROM routine_runs r WHERE ended IS NULL AND task_id <> ''
		AND EXISTS (SELECT 1 FROM tasks t WHERE t.id = r.task_id AND t.source = $1) ORDER BY project, routine, run`, kernel.SourceBump)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kernel.RoutineRun
	for rows.Next() {
		r, err := ScanRoutineRun(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
