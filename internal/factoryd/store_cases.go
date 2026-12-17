package factoryd

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// ladderStore is the ladder part's store: its SQL on the base's pool.
type ladderStore struct{ *storeBase }

// DB is the store's database handle, for a reader that runs its own SQL.
func (s *ladderStore) DB() *sql.DB { return s.db }

// FreezeCards lists the freeze cards (source provider_freeze) in status,
// every repository's, in id order.
func (s *ladderStore) FreezeCards(ctx context.Context, status string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE source = $1 AND status = $2 ORDER BY id`, kernel.SourceFreezeCard, status)
}

// WaitCaseStep puts in-progress step id on the model provider's wait with
// found as its words: no due ends it and its case gets no wake, until
// RearmCaseSteps. A step already waiting keeps when its wait began.
// ErrNotFound when the step is not in progress.
func (s *ladderStore) WaitCaseStep(ctx context.Context, id int64, found string) error {
	res, err := s.db.ExecContext(ctx, `WITH step AS (
			UPDATE case_steps SET due_at = NULL, waiting_since = COALESCE(waiting_since, now()), found = $2 WHERE id = $1 AND outcome = $3 RETURNING case_id)
		UPDATE cases SET next_wake_at = NULL WHERE id = (SELECT case_id FROM step)`, id, found, cases.StepInProgress)
	return OneRow(res, err, fmt.Sprintf("in-progress step %d", id))
}

// ProviderWaits lists the rung-2 steps in progress of every repository
// that waits on its model provider, the oldest wait first and the steps
// still running to their due last.
func (s *ladderStore) ProviderWaits(ctx context.Context) ([]WaitingStep, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT s.id, s.case_id, c.task_id, t.repository, t.issue_number, c.kind, c.problem, s.waiting_since, s.found
		FROM case_steps s JOIN cases c ON c.id = s.case_id JOIN tasks t ON t.id = c.task_id
		WHERE s.rung = 2 AND s.outcome = $1 AND t.repository IN (
			SELECT t2.repository FROM case_steps s2 JOIN cases c2 ON c2.id = s2.case_id JOIN tasks t2 ON t2.id = c2.task_id
			WHERE s2.rung = 2 AND s2.outcome = $1 AND s2.waiting_since IS NOT NULL)
		ORDER BY s.waiting_since NULLS LAST, s.id`, cases.StepInProgress)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WaitingStep
	for rows.Next() {
		var w WaitingStep
		var since sql.NullTime
		if err := rows.Scan(&w.StepID, &w.CaseID, &w.TaskID, &w.Repository, &w.Issue, &w.Kind, &w.Problem, &since, &w.Found); err != nil {
			return nil, err
		}
		w.Since = since.Time
		out = append(out, w)
	}
	return out, rows.Err()
}

// RearmCaseSteps ends the wait of steps ids at a new due, an open case's
// wake with it, and answers the ids it re-armed.
func (s *ladderStore) RearmCaseSteps(ctx context.Context, ids []int64, due time.Time) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `WITH ended AS (
			UPDATE case_steps SET due_at = $2, waiting_since = NULL WHERE id = ANY($1::bigint[]) AND outcome = $3 AND waiting_since IS NOT NULL RETURNING id, case_id),
		woken AS (UPDATE cases SET next_wake_at = $2 WHERE status = $4 AND id IN (SELECT case_id FROM ended) RETURNING id)
		SELECT id FROM ended`, ids, due, cases.StepInProgress, cases.CaseOpen)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ProviderOutageCards lists the provider outage cards, every repository's
// in any status, newest first.
func (s *ladderStore) ProviderOutageCards(ctx context.Context) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE source = $1 ORDER BY created_at DESC, id DESC`, kernel.SourceProviderOutage)
}

// PlatformCards lists the platform cards, every repository's in any
// status, newest first.
func (s *ladderStore) PlatformCards(ctx context.Context) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE source = $1 ORDER BY created_at DESC, id DESC`, kernel.SourcePlatformDeaths)
}

// FacePlatformCard writes objective on platform card id and info on the
// card's newest ask of its own, with the moments said of info, in one
// transaction. A card that is no platform card is ErrNotFound.
func (s *ladderStore) FacePlatformCard(ctx context.Context, id, objective, info string, said kernel.Moments) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, SourceFaceSQL, id, objective, kernel.SourcePlatformDeaths, MomentsJSON(said.In(objective)))
	if err := OneRow(res, err, "platform card "+id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, AskInfoSQL, id, info, kernel.EventQuestionAsked, kernel.SourcePlatformDeaths, MomentsJSON(said)); err != nil {
		return err
	}
	return tx.Commit()
}

// SourceFaceSQL writes face $2 with its moments $4 on card $1 of source $3.
const SourceFaceSQL = `UPDATE tasks SET objective = $2, moments = $4::jsonb WHERE id = $1 AND source = $3`
