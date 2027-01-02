package factoryd

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/manual"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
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

// SleepCase puts live case id of card taskID to sleep until until, out of a
// human's sight: no rung owns it, and the case-wake pass runs it again then.
// The issue that faced the case asks no more, so the case's next face is a
// comment. waited says the project agent chose the wait, which the card's firings take
// once. ErrNotFound when the case is not live.
func (s *ladderStore) SleepCase(ctx context.Context, id int64, taskID string, until time.Time, waited bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	res, err := tx.ExecContext(ctx, `UPDATE cases SET status = $3, owner_rung = 0, wake_on = '{}', next_wake_at = $4, facts = facts - $5::text WHERE id = $1 AND task_id = $2 AND `+cases.CaseLive,
		id, taskID, cases.CaseOpen, until, factFaceIssue)
	if err := OneRow(res, err, fmt.Sprintf("live case %d", id)); err != nil {
		return err
	}
	if waited {
		if _, err := tx.ExecContext(ctx, `UPDATE alert_firings SET waited_at = now() WHERE ended_at IS NULL
			AND fingerprint IN (SELECT fingerprint FROM alerts WHERE task_id = $1 AND kind = $2)`, taskID, alerts.AlertSigNoz); err != nil {
			return err
		}
	}
	events, _, err := ChangeStatusOn(ctx, tx, TransitionSet, TransitionWhere, taskID, "waiting-agent", []string{"waiting-human"})
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.RecordStatus(ctx, events)
	return nil
}

// AlertWaited reports whether a firing of card taskID's alert that still stands
// took its wait, on this card or on an earlier one.
func (s *ladderStore) AlertWaited(ctx context.Context, taskID string) (bool, error) {
	var waited bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM alert_firings WHERE ended_at IS NULL AND waited_at IS NOT NULL
		AND fingerprint IN (SELECT fingerprint FROM alerts WHERE task_id = $1 AND kind = $2))`, taskID, alerts.AlertSigNoz).Scan(&waited)
	return waited, err
}

// FaultCards are the newest open cards of repositories that work on a fault,
// at most limit, but card not: each with its issue, and none that a human put
// off with "Not now".
func (s *ladderStore) FaultCards(ctx context.Context, repositories []string, not string, limit int) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE repository = ANY($1) AND id <> $2 AND source = ANY($3) AND status <> ALL($4) AND issue_number > 0
		AND NOT EXISTS (SELECT 1 FROM cases c JOIN case_steps st ON st.case_id = c.id WHERE c.task_id = tasks.id AND c.`+cases.CaseLive+` AND st.rung = 3 AND st.decision = $5)
		ORDER BY created_at DESC, id DESC LIMIT $6`,
		repositories, not, append([]string{kernel.SourcePlatformDeaths}, fixSources...), manual.FinalStatuses, cases.AnswerPark, limit)
}
