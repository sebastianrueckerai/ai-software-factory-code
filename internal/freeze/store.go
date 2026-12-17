package freeze

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// Store is the freeze watchers' SQL on the engine's store, whose reads and
// writes it holds as well: FreezeCard reads and writes both through it.
type Store struct{ *factoryd.PGStore }

// IntakeFactoryReopened records that factoryd owes Forgejo the reopen of a
// freeze card's issue, the issue's number as its comment id and the
// re-arm's comment as its body (ReopenFreezeCard). When Forgejo did not
// confirm the close before it, the body holds that close's comment first,
// then freezeOwedSplit, then the re-arm's. The row is deleted once Forgejo
// took all of it (SettleFreezeReopen).
const IntakeFactoryReopened = "factory_reopened"

// FreezeEvents reads the gateway's class_frozen and class_resumed rows
// after the stored cursor, oldest first, and returns the newest row's id
// as the cursor to persist.
func (s *Store) FreezeEvents(ctx context.Context) ([]factoryd.FreezeEvent, int64, error) {
	var stored int64
	if err := s.DB().QueryRowContext(ctx, `SELECT cursor FROM freeze_cursor WHERE id = 1`).Scan(&stored); err != nil {
		return nil, 0, err
	}
	out, err := s.freezeEvents(ctx, `SELECT `+freezeEventColumns+` FROM events
		WHERE id > $1 AND kind IN ('class_frozen', 'class_resumed') ORDER BY id`, stored)
	if err != nil {
		return nil, 0, err
	}
	if len(out) > 0 {
		stored = out[len(out)-1].ID
	}
	return out, stored, nil
}

// StandingFreezes lists the freezes that stand at the stored cursor: one
// event for each repository that armed a class since the class's last
// class_resumed, with that repository and with the id, time, reset and
// words of the class's newest class_frozen, in that id's order.
func (s *Store) StandingFreezes(ctx context.Context) ([]factoryd.FreezeEvent, error) {
	return s.freezeEvents(ctx, `WITH armed AS (
			SELECT e.id, e.at, e.repository, e.detail, e.detail->>'class' AS class FROM events e
			WHERE e.id <= (SELECT cursor FROM freeze_cursor WHERE id = 1) AND e.kind = 'class_frozen'
			  AND NOT EXISTS (SELECT 1 FROM events r WHERE r.kind = 'class_resumed' AND r.id > e.id
				AND r.id <= (SELECT cursor FROM freeze_cursor WHERE id = 1) AND r.detail->>'class' = e.detail->>'class')),
		newest AS (SELECT DISTINCT ON (class) * FROM armed ORDER BY class, id DESC)
		SELECT n.id, n.at, a.repository, '', 'class_frozen',
			COALESCE(n.class, ''), COALESCE(n.detail->>'reset', ''), COALESCE(n.detail->>'words', '')
		FROM (SELECT DISTINCT class, repository FROM armed) a JOIN newest n ON n.class IS NOT DISTINCT FROM a.class
		ORDER BY n.id, a.repository`)
}

const freezeEventColumns = `id, at, repository, COALESCE(task_id, ''), kind,
	COALESCE(detail->>'class', ''), COALESCE(detail->>'reset', ''), COALESCE(detail->>'words', '')`

func (s *Store) freezeEvents(ctx context.Context, query string, args ...any) ([]factoryd.FreezeEvent, error) {
	rows, err := s.DB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []factoryd.FreezeEvent
	for rows.Next() {
		ev := factoryd.FreezeEvent{}
		if err := rows.Scan(&ev.ID, &ev.At, &ev.Repository, &ev.TaskID, &ev.Kind, &ev.Class, &ev.Reset, &ev.Words); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// SetFreezeCursor persists the watcher's cursor: the id of the last
// events row it read.
func (s *Store) SetFreezeCursor(ctx context.Context, cursor int64) error {
	_, err := s.DB().ExecContext(ctx, `UPDATE freeze_cursor SET cursor = $1 WHERE id = 1`, cursor)
	return err
}

// ListFrozenCards lists the running and queued cards whose classes hold
// class, in every repository, in id order: the cards that hold a work slot
// or wait for one.
func (s *Store) ListFrozenCards(ctx context.Context, class string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks
		WHERE status IN ('running', 'queued') AND required_capabilities @> jsonb_build_array($1::text) ORDER BY id`, class)
}

// EndFreezeCard ends waiting freeze card t in one transaction: the row
// moves to done under face (kept when face is ""), the close of t's issue
// is recorded with comment as its body unless comment is "", and an owed
// reopen of the card is deleted. A row that no longer waits, or a close
// record that stands on the issue already, rolls all of it back and
// answers false.
func (s *Store) EndFreezeCard(ctx context.Context, t kernel.Task, face, comment string, said kernel.Moments) (bool, error) {
	tx, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	events, moved, err := factoryd.ChangeStatusOn(ctx, tx, factoryd.TransitionSet+`, objective = CASE WHEN $4::text = '' THEN objective ELSE $4::text END,
		moments = CASE WHEN $4::text = '' THEN moments ELSE $6::jsonb END`,
		factoryd.TransitionWhere+` AND source = $5`, t.ID, "done", []string{"waiting-human"}, face, kernel.SourceFreezeCard, factoryd.MomentsJSON(said.In(face)))
	if err != nil || !moved {
		return false, err
	}
	if comment != "" {
		res, err := tx.ExecContext(ctx, `INSERT INTO intake_events (task_id, kind, author, body, comment_id)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`, t.ID, cases.IntakeFactoryClosed, kernel.FactoryDecider, comment, t.IssueNumber)
		if err != nil {
			return false, err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM intake_events WHERE task_id = $1 AND kind = $2`, t.ID, IntakeFactoryReopened); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	s.RecordStatus(ctx, events)
	return true, nil
}

// ReopenFreezeCard opens done freeze card t again in one transaction: the
// row moves to waiting-human under face, ask is recorded as the card's ask
// of its new freeze, the close's record goes off the
// issue (comment_id 0) and counts as confirmed, so no pass closes the
// issue again, and the owed reopen of the issue is recorded with comment
// as its body, after the comment of that close when Forgejo did not
// confirm it (freezeOwedSplit). A row that is not done is ErrNotFound, and
// nothing is written.
func (s *Store) ReopenFreezeCard(ctx context.Context, t kernel.Task, face, comment string, ask cases.HumanAsk) (string, error) {
	tx, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	events, moved, err := factoryd.ChangeStatusOn(ctx, tx, factoryd.TransitionSet+`, objective = $4, moments = $6::jsonb`,
		factoryd.TransitionWhere+` AND source = $5`, t.ID, "waiting-human", []string{"done"}, face, kernel.SourceFreezeCard, factoryd.MomentsJSON(ask.Q.Moments.In(face)))
	if err != nil {
		return "", err
	}
	if !moved {
		return "", fmt.Errorf("freeze card %s: %w (not done, cannot open again)", t.ID, kernel.ErrNotFound)
	}
	asked, inserted, err := s.InsertEventTx(ctx, tx, ask.Event(t))
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM intake_events WHERE task_id = $1 AND kind = $2`, t.ID, IntakeFactoryReopened); err != nil {
		return "", err
	}
	var owed string
	if err := tx.QueryRowContext(ctx, `INSERT INTO intake_events (task_id, kind, author, body, comment_id)
		VALUES ($1, $2, $3, COALESCE((SELECT c.body || $7::text FROM intake_events c
			WHERE c.task_id = $1 AND c.kind = $6 AND c.comment_id = $5 AND c.confirmed_at IS NULL AND c.body <> ''), '') || $4::text, $5)
		RETURNING body`,
		t.ID, IntakeFactoryReopened, kernel.FactoryDecider, comment, t.IssueNumber, cases.IntakeFactoryClosed, freezeOwedSplit).Scan(&owed); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE intake_events SET comment_id = 0, confirmed_at = COALESCE(confirmed_at, now())
		WHERE task_id = $1 AND kind = $2 AND comment_id = $3`, t.ID, cases.IntakeFactoryClosed, t.IssueNumber); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	if inserted {
		s.Publish(asked)
	}
	s.RecordStatus(ctx, events)
	return owed, nil
}

// FaceFreezeCard writes face on freeze card taskID and info on the card's
// newest ask of its own, the question_asked row the opened card reads, in
// one transaction. A card that is no freeze card is ErrNotFound.
func (s *Store) FaceFreezeCard(ctx context.Context, taskID, face, info string, said kernel.Moments) error {
	tx, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, factoryd.SourceFaceSQL, taskID, face, kernel.SourceFreezeCard, factoryd.MomentsJSON(said.In(face)))
	if err := factoryd.OneRow(res, err, "freeze card "+taskID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, factoryd.AskInfoSQL, taskID, info, kernel.EventQuestionAsked, kernel.SourceFreezeCard, factoryd.MomentsJSON(said.In(info))); err != nil {
		return err
	}
	return tx.Commit()
}

// AskFreezeCard writes face on freeze card t and records ask, the card's
// ask, in one transaction. A card that is no freeze card is ErrNotFound.
func (s *Store) AskFreezeCard(ctx context.Context, t kernel.Task, face string, ask cases.HumanAsk) error {
	tx, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, factoryd.SourceFaceSQL, t.ID, face, kernel.SourceFreezeCard, factoryd.MomentsJSON(ask.Q.Moments.In(face)))
	if err := factoryd.OneRow(res, err, "freeze card "+t.ID); err != nil {
		return err
	}
	asked, inserted, err := s.InsertEventTx(ctx, tx, ask.Event(t))
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if inserted {
		s.Publish(asked)
	}
	return nil
}

// OwedFreezeReopens lists the reopens factoryd owes Forgejo, oldest first.
func (s *Store) OwedFreezeReopens(ctx context.Context) ([]kernel.IntakeEvent, error) {
	rows, err := s.DB().QueryContext(ctx, `SELECT `+factoryd.IntakeColumns+` FROM intake_events WHERE kind = 'factory_reopened' ORDER BY id`)
	return factoryd.ScanIntakeEvents(rows, err)
}

// UnconfirmedFreezeCloses lists the closes of freeze cards that stand on
// their issues unconfirmed for olderThan (on the store's clock), oldest
// first.
func (s *Store) UnconfirmedFreezeCloses(ctx context.Context, olderThan time.Duration) ([]kernel.IntakeEvent, error) {
	rows, err := s.DB().QueryContext(ctx, `SELECT `+factoryd.IntakeColumns+` FROM intake_events
		WHERE kind = $1 AND comment_id <> 0 AND confirmed_at IS NULL AND created_at < now() - $2 * interval '1 second'
		  AND EXISTS (SELECT 1 FROM tasks t WHERE t.id = intake_events.task_id AND t.source = $3)
		ORDER BY id`, cases.IntakeFactoryClosed, olderThan.Seconds(), kernel.SourceFreezeCard)
	return factoryd.ScanIntakeEvents(rows, err)
}

// HeldResumes lists the class_resumed rows that are the newest row of
// their class at the stored cursor and that no class_woken row names,
// oldest first.
func (s *Store) HeldResumes(ctx context.Context) ([]factoryd.FreezeEvent, error) {
	return s.freezeEvents(ctx, `SELECT `+freezeEventColumns+` FROM (
		SELECT DISTINCT ON (detail->>'class') * FROM events
		WHERE id <= (SELECT cursor FROM freeze_cursor WHERE id = 1) AND kind IN ('class_frozen', 'class_resumed')
		ORDER BY detail->>'class', id DESC) newest
		WHERE kind = 'class_resumed' AND NOT EXISTS (SELECT 1 FROM events w
			WHERE w.id > newest.id AND w.kind = 'class_woken' AND w.detail->>'resumed' = newest.id::text) ORDER BY id`)
}

// RecordFreezeWake records, on the events table, that the frozen cards of
// resumed's class were woken for that class_resumed row.
func (s *Store) RecordFreezeWake(ctx context.Context, resumed factoryd.FreezeEvent) error {
	_, err := s.DB().ExecContext(ctx, `INSERT INTO events (repository, kind, actor, via, detail)
		VALUES ($1, $2, $3, $4, jsonb_build_object('class', $5::text, 'resumed', $6::text))`,
		resumed.Repository, kernel.EventClassWoken, kernel.FactoryDecider, kernel.ViaFactoryd, resumed.Class, strconv.FormatInt(resumed.ID, 10))
	return err
}

// SettleFreezeReopen deletes the owed reopen of task taskID's issue, which
// Forgejo took.
func (s *Store) SettleFreezeReopen(ctx context.Context, taskID string, issue int64) error {
	_, err := s.DB().ExecContext(ctx, `DELETE FROM intake_events WHERE task_id = $1 AND kind = $2 AND comment_id = $3`, taskID, IntakeFactoryReopened, issue)
	return err
}
