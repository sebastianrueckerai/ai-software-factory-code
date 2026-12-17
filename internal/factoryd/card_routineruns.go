package factoryd

import (
	"cmp"
	"database/sql"
	"fmt"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// RoutineSource tells a card a routine's run filed, of either source.
func RoutineSource(source string) bool {
	return source == kernel.SourceRoutine || source == kernel.SourceBump
}

// RoutineRunColumns are the columns of a routine_runs row in the order
// ScanRoutineRun reads them.
const RoutineRunColumns = `project, routine, run, due, started, ended, trigger, task_id, issue_number, outcome, note, cost_eur::float8, loop_workflow_id, loop_run_id`

// ScanRoutineRun scans one row of RoutineRunColumns into a RoutineRun,
// Ended from its null time; every read of a run row goes through it.
func ScanRoutineRun(scan func(dest ...any) error) (kernel.RoutineRun, error) {
	var r kernel.RoutineRun
	var ended sql.NullTime
	err := scan(&r.Project, &r.Routine, &r.Run, &r.Due, &r.Started, &ended, &r.Trigger, &r.TaskID, &r.Issue, &r.Outcome, &r.Note, &r.CostEUR, &r.LoopWorkflowID, &r.LoopRunID)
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
