package factoryd

import (
	"context"
	"database/sql"
	"fmt"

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

// WithdrawUnregisteredCases withdraws the live cases of every repository
// outside registered, which no ReconcileCases visits, and counts them. An
// empty registered withdraws nothing: an empty registry read says nothing
// about any repository.
func (s *ladderStore) WithdrawUnregisteredCases(ctx context.Context, registered []string) (int, error) {
	if len(registered) == 0 {
		return 0, nil
	}
	return s.withdrawCases(ctx, false, `SELECT c.id, 'the repository left the registry' FROM cases c
		WHERE c.status IN `+cases.CaseLiveStatuses+` AND c.repository <> '' AND c.repository <> ALL($1::text[])`, registered)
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

// RungOneSteps are the in-progress steps of rung 1 on open cases still
// within their due, oldest first: the conversations a factoryd that
// stopped left running. One past its due is the expiry's (ExpireSteps).
func (s *ladderStore) RungOneSteps(ctx context.Context) ([]cases.CaseStep, error) {
	return s.caseSteps(ctx, `SELECT `+caseStepColumns+` FROM case_steps WHERE rung = 1 AND outcome = $1 AND due_at > now()
		AND case_id IN (SELECT id FROM cases WHERE status = $2) ORDER BY id`, cases.StepInProgress, cases.CaseOpen)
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
