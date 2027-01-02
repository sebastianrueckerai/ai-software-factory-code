package factoryd

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/manual"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// intakeStore is the intake part's store: its SQL on the base's pool.
type intakeStore struct{ *storeBase }

func (s *intakeStore) InsertAlert(ctx context.Context, a alerts.Alert) (int64, error) {
	if a.Detail == nil {
		a.Detail = map[string]any{}
	}
	detail, err := json.Marshal(a.Detail)
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.db.QueryRowContext(ctx,
		`INSERT INTO alerts (kind, source, task_id, bound_s, verdict, resolved_by, resolved_at, detail, fingerprint)
		 VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, 0), NULLIF($5, ''), NULLIF($6, ''), CASE WHEN $5 <> '' THEN now() END, $7::jsonb, NULLIF($8, ''))
		 ON CONFLICT DO NOTHING RETURNING id`, a.Kind, a.Source, a.TaskID, a.BoundS, a.Verdict, a.ResolvedBy, detail, a.Fingerprint).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil // the task's open screening alert, or the month's month_cap alert at the percent, exists
	}
	return id, err
}

// Alerts lists the newest limit alerts, newest first.
func (s *intakeStore) Alerts(ctx context.Context, limit int) ([]alerts.Alert, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+alertColumns+` FROM alerts ORDER BY id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []alerts.Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// NewestAlertRows is the newest alerts row of kind of each fingerprint
// whose detail names namespace, every namespace for "", oldest first.
func (s *intakeStore) NewestAlertRows(ctx context.Context, kind, namespace string) ([]alerts.Alert, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+alertColumns+` FROM (
		SELECT DISTINCT ON (fingerprint) * FROM alerts WHERE kind = $1 AND fingerprint IS NOT NULL ORDER BY fingerprint, id DESC) newest
		WHERE $2 = '' OR detail->>'namespace' = $2 ORDER BY id`, kind, namespace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []alerts.Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AlertByFingerprint is the newest SigNoz alert row of fingerprint.
func (s *intakeStore) AlertByFingerprint(ctx context.Context, kind, fingerprint string) (alerts.Alert, bool, error) {
	a, err := scanAlert(s.db.QueryRowContext(ctx,
		`SELECT `+alertColumns+` FROM alerts WHERE fingerprint = $1 AND kind = $2 ORDER BY id DESC LIMIT 1`, fingerprint, kind))
	if errors.Is(err, sql.ErrNoRows) {
		return alerts.Alert{}, false, nil
	}
	return a, err == nil, err
}

// CardAlerts are the series of card taskID's SigNoz alert: the newest row
// of each fingerprint that names the card, oldest first. An alert that joined
// the card as the same cause is none of them: its rule is another.
func (s *intakeStore) CardAlerts(ctx context.Context, taskID string) ([]alerts.Alert, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+alertColumns+` FROM (
		SELECT DISTINCT ON (fingerprint) * FROM alerts WHERE kind = $1 AND task_id = $2 AND fingerprint IS NOT NULL AND verdict IS DISTINCT FROM $3 ORDER BY fingerprint, id DESC) card
		ORDER BY id`, alerts.AlertSigNoz, taskID, alerts.VerdictSameCause)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []alerts.Alert
	for rows.Next() {
		a, err := scanAlert(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AlertByTask is the newest alert of kind linked to task taskID.
func (s *intakeStore) AlertByTask(ctx context.Context, kind, taskID string) (alerts.Alert, bool, error) {
	a, err := scanAlert(s.db.QueryRowContext(ctx,
		`SELECT `+alertColumns+` FROM alerts WHERE task_id = $1 AND kind = $2 ORDER BY id DESC LIMIT 1`, taskID, kind))
	if errors.Is(err, sql.ErrNoRows) {
		return alerts.Alert{}, false, nil
	}
	return a, err == nil, err
}

// MergeAlertDetail merges detail into alert id's.
func (s *intakeStore) MergeAlertDetail(ctx context.Context, id int64, detail map[string]any) error {
	b, err := detailJSON(detail)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE alerts SET detail = detail || $2::jsonb WHERE id = $1`, id, b)
	return OneRow(res, err, "alert")
}

// JoinAlert puts row a, held until now, on the card a.TaskID, with a's detail and
// verdict.
func (s *intakeStore) JoinAlert(ctx context.Context, a alerts.Alert) error {
	b, err := detailJSON(a.Detail)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE alerts SET task_id = $2, detail = $3, verdict = NULLIF($4, ''), resolved_by = NULLIF($5, ''), resolved_at = CASE WHEN $4 <> '' THEN now() END WHERE id = $1`,
		a.ID, a.TaskID, b, a.Verdict, a.ResolvedBy)
	return OneRow(res, err, "alert")
}

// JudgeTaskAlerts sets verdict on task's alert rows of kind that have none.
func (s *intakeStore) JudgeTaskAlerts(ctx context.Context, taskID, kind, verdict, by string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE alerts SET verdict = $2, resolved_by = $3, resolved_at = now()
		 WHERE task_id = $1 AND kind = $4 AND verdict IS NULL`, taskID, verdict, by, kind)
	return err
}

// JudgeOpenTaskAlerts closes every open alert of the task, of any kind.
func (s *intakeStore) JudgeOpenTaskAlerts(ctx context.Context, taskID, verdict, by string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE alerts SET verdict = $2, resolved_by = $3, resolved_at = now()
		 WHERE task_id = $1 AND verdict IS NULL`, taskID, verdict, by)
	return err
}

func (s *intakeStore) ScreeningLetRun(ctx context.Context, taskID string) (bool, error) {
	var let bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM alerts WHERE task_id = $1 AND kind = $2 AND verdict = $3)`,
		taskID, alerts.AlertScreening, alerts.VerdictNoise).Scan(&let)
	return let, err
}

// ResolveAlert is a machine's verdict on an open alert of kind (the gate
// supervisor's on a gate_bound, a loaded commit's on a config_rejected),
// detail merged in; ErrNotFound when there is none.
func (s *intakeStore) ResolveAlert(ctx context.Context, id int64, kind, verdict, by string, detail map[string]any) error {
	b, err := detailJSON(detail)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, resolveAlertSQL, id, verdict, by, b, kind)
	return OneRow(res, err, "open "+kind+" alert")
}

// CloseClearedCard judges the open SigNoz alerts of human card taskID,
// each series of its rule, unjudged by factoryd, closed as cleared, and
// moves the card from its wait to closed, as EndClosed does, for the first
// sentence of note. With them it records the close that its issue is owed with
// note as the comment (IntakeFactoryClosed, which HealFactoryCloses finishes
// where Forgejo did not take it). All or none: a card with no open alert or no
// wait rolls them back with ErrNotFound.
// The task's status event is recorded after the commit, as changeStatus
// does, so a failed record never undoes the close.
func (s *intakeStore) CloseClearedCard(ctx context.Context, taskID, note string) error {
	b, err := json.Marshal(map[string]any{"closed": "cleared"})
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	res, err := tx.ExecContext(ctx, `UPDATE alerts SET verdict = $2, resolved_by = $3, resolved_at = now(), detail = detail || $4::jsonb
		WHERE task_id = $1 AND kind = $5 AND verdict IS NULL`, taskID, alerts.VerdictUnjudged, kernel.FactoryDecider, b, alerts.AlertSigNoz)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return cmp.Or(err, fmt.Errorf("task %s: no open %s alert: %w", taskID, alerts.AlertSigNoz, kernel.ErrNotFound))
	}
	events, changed, err := ChangeStatusOn(ctx, tx, TransitionSet+`, closing_reason = $4`, TransitionWhere, taskID, "closed", cases.HumanCardWaits, cases.CloseBodyReason(note))
	if err == nil && !changed {
		err = fmt.Errorf("task %s: %w (not waiting, cannot move to closed)", taskID, kernel.ErrNotFound)
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO intake_events (task_id, kind, author, body, comment_id)
		SELECT id, $2, $3, $4, COALESCE(issue_number, 0) FROM tasks WHERE id = $1 ON CONFLICT DO NOTHING`, taskID, cases.IntakeFactoryClosed, kernel.FactoryDecider, note); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.RecordStatus(ctx, events)
	return nil
}

// SetAskFace writes card t's objective and why line, merges facts into
// its live case caseID and stores face on the case's ask row, in one
// transaction; OneRow answers ErrNotFound for an unknown card or a case
// that ended.
func (s *intakeStore) SetAskFace(ctx context.Context, t kernel.Task, caseID int64, facts, face map[string]any) error {
	b, err := json.Marshal(facts)
	if err != nil {
		return err
	}
	k, err := json.Marshal(face)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET objective = $2, why = $3 WHERE id = $1`, t.ID, t.Objective, t.Why)
	if err := OneRow(res, err, "task "+t.ID); err != nil {
		return err
	}
	res, err = tx.ExecContext(ctx, `UPDATE cases SET facts = facts || $3::jsonb WHERE id = $1 AND task_id = $2 AND `+cases.CaseLive, caseID, t.ID, string(b))
	if err := OneRow(res, err, fmt.Sprintf("live case %d of task %s", caseID, t.ID)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, caseFaceSQL, caseID, k, kernel.EventQuestionAsked); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *intakeStore) CountFiring(ctx context.Context, taskID, at string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `UPDATE cases SET facts = facts || jsonb_build_object('firings', COALESCE((facts->>'firings')::int, 1) + 1, 'last_fired', $2::text)
		WHERE id = (SELECT id FROM cases WHERE task_id = $1 AND kind = $3 ORDER BY id DESC LIMIT 1) RETURNING (facts->>'firings')::int`, taskID, at, casekinds.CaseHumanCard).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

// MoveAlerts puts the alerts of card from, those that joined it too, on live
// card to, in one write. With same they join it as the same cause, by by; else
// to works on them in from's place. It reports whether to still lives: an
// ended card takes none.
func (s *intakeStore) MoveAlerts(ctx context.Context, from string, to kernel.Task, same bool, by string) (bool, error) {
	detail, err := detailJSON(map[string]any{"issue": to.IssueNumber})
	if err != nil {
		return false, err
	}
	var live bool
	err = s.db.QueryRowContext(ctx, `WITH target AS (SELECT id FROM tasks WHERE id = $2 AND status <> ALL($8) FOR UPDATE),
		moved AS (UPDATE alerts a SET task_id = $2,
			detail = detail || $3::jsonb || CASE WHEN $4 OR verdict = $5 THEN jsonb_build_object('same_as', $2::text) ELSE '{}'::jsonb END,
			verdict = CASE WHEN $4 THEN $5 ELSE verdict END,
			resolved_by = CASE WHEN $4 THEN $6 ELSE resolved_by END,
			resolved_at = CASE WHEN $4 THEN now() ELSE resolved_at END
			FROM target WHERE a.task_id = $1 AND a.kind = $7),
		looked AS (UPDATE alert_firings SET analysis = $2 FROM target WHERE analysis = $1)
		SELECT EXISTS (SELECT 1 FROM target)`,
		from, to.ID, detail, same, alerts.VerdictSameCause, by, alerts.AlertSigNoz, manual.FinalStatuses).Scan(&live)
	return live, err
}

// StartFiring records firing f once: a firing of its series that still stood
// open ended by the time f started.
func (s *intakeStore) StartFiring(ctx context.Context, f alerts.Firing) error {
	_, err := s.db.ExecContext(ctx, `WITH before AS (
			UPDATE alert_firings SET ended_at = $6 WHERE fingerprint = $4 AND ended_at IS NULL AND started_at < $6)
		INSERT INTO alert_firings (repository, rule, cause, fingerprint, event, started_at) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (fingerprint, started_at) DO NOTHING`, f.Repository, f.Rule, f.Cause, f.Fingerprint, f.Event, f.StartedAt)
	return err
}

// EndFiring ends the open firing of fingerprint at at.
func (s *intakeStore) EndFiring(ctx context.Context, fingerprint string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE alert_firings SET ended_at = GREATEST(started_at, $2) WHERE fingerprint = $1 AND ended_at IS NULL`, fingerprint, at)
	return err
}

// FiringsSince are the firings that stood at since or started later, by their
// start.
func (s *intakeStore) FiringsSince(ctx context.Context, since time.Time) ([]alerts.Firing, error) {
	return queryAll(ctx, s.db, `SELECT id, repository, rule, cause, fingerprint, event, started_at, ended_at, COALESCE(analysis, '') FROM alert_firings
		WHERE started_at >= $1 OR ended_at IS NULL OR ended_at >= $1 ORDER BY started_at, id`, []any{since}, func(row rowScanner) (f alerts.Firing, err error) {
		return f, row.Scan(&f.ID, &f.Repository, &f.Rule, &f.Cause, &f.Fingerprint, &f.Event, &f.StartedAt, &f.EndedAt, &f.Analysis)
	})
}

// SetFiringAnalysis names card taskID on firing id as the one that looks for
// the cause of its rule's repetition.
func (s *intakeStore) SetFiringAnalysis(ctx context.Context, id int64, taskID string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE alert_firings SET analysis = $2 WHERE id = $1`, id, taskID)
	return OneRow(res, err, "firing")
}

// RuleAnalysis is the newest card that looked for the cause of rule's
// repetition on repository, of its cause cause alone unless that is ""; the
// zero Task for none.
func (s *intakeStore) RuleAnalysis(ctx context.Context, repository, rule, cause string) (kernel.Task, error) {
	got, err := s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE id = (SELECT analysis FROM alert_firings
		WHERE repository = $1 AND rule = $2 AND ($3 = '' OR cause = $3) AND analysis IS NOT NULL ORDER BY id DESC LIMIT 1)`, repository, rule, cause)
	if err != nil || len(got) == 0 {
		return kernel.Task{}, err
	}
	return got[0], nil
}

// RuleCards are the cards that hold rule's alerts on repository raised since
// since, oldest first, each as that repository's text names it.
func (s *intakeStore) RuleCards(ctx context.Context, repository, rule string, since time.Time) ([]string, error) {
	return queryAll(ctx, s.db, `SELECT CASE WHEN t.repository = $3 THEN '' ELSE t.repository END || '#' || t.issue_number FROM alerts a JOIN tasks t ON t.id = a.task_id
		WHERE a.kind = $1 AND a.source = $2 AND a.detail->>'repository' = $3 AND a.raised_at >= $4 AND t.issue_number > 0
		GROUP BY t.repository, t.issue_number ORDER BY min(a.id)`, []any{alerts.AlertSigNoz, rule, repository, since},
		func(row rowScanner) (ref string, err error) { return ref, row.Scan(&ref) })
}

// FiledAlert is the newest alert of rule in namespace whose card was filed for
// it, with the card; false for none.
func (s *intakeStore) FiledAlert(ctx context.Context, rule, namespace string) (alerts.Alert, kernel.Task, bool, error) {
	a, err := scanAlert(s.db.QueryRowContext(ctx, `SELECT `+alertColumns+` FROM alerts WHERE kind = $1 AND source = $2 AND detail->>'namespace' = $3
		AND verdict IS DISTINCT FROM $4 AND EXISTS (SELECT 1 FROM tasks WHERE tasks.id = alerts.task_id) ORDER BY id DESC LIMIT 1`, alerts.AlertSigNoz, rule, namespace, alerts.VerdictSameCause))
	if errors.Is(err, sql.ErrNoRows) {
		return alerts.Alert{}, kernel.Task{}, false, nil
	}
	if err != nil {
		return alerts.Alert{}, kernel.Task{}, false, err
	}
	t, ok, err := s.Task(ctx, a.TaskID)
	return a, t, ok, err
}

// StartCards are the cards that held the firing of fingerprint that started at
// at, oldest first.
func (s *intakeStore) StartCards(ctx context.Context, fingerprint, at string) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE id IN (SELECT task_id FROM alerts WHERE kind = $1 AND fingerprint = $2 AND detail->>'starts_at' = $3)
		ORDER BY created_at, id`, alerts.AlertSigNoz, fingerprint, at)
}

// OpenAlertCards are the human cards that wait with an open alert of their own.
func (s *intakeStore) OpenAlertCards(ctx context.Context) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE kind = 'human' AND source = $1 AND status = ANY($2)
		AND EXISTS (SELECT 1 FROM alerts WHERE alerts.task_id = tasks.id AND alerts.kind = $3 AND verdict IS NULL) ORDER BY id`,
		kernel.SourceAlert, cases.HumanCardWaits, alerts.AlertSigNoz)
}

// CloserOf is who ended card taskID with an answer, as the newest close answer
// says; "" for none, as after a bare close of its issue, which says no reason.
func (s *intakeStore) CloserOf(ctx context.Context, taskID string) (string, error) {
	var who string
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT author FROM intake_events WHERE task_id = $1 AND kind = $2 ORDER BY id DESC LIMIT 1), '')`, taskID, cases.IntakeCloseAnswer).Scan(&who)
	return who, err
}

// SetAlertTask links alert id to the task filed for it, detail merged in.
func (s *intakeStore) SetAlertTask(ctx context.Context, id int64, taskID string, detail map[string]any) error {
	b, err := detailJSON(detail)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE alerts SET task_id = $2, detail = detail || $3::jsonb WHERE id = $1`, id, taskID, b)
	return OneRow(res, err, "alert")
}

// ResolveChainAlerts resolves a repository's open chain alerts: its head
// concluded green, the red or stall it raised was real and is mended.
func (s *intakeStore) ResolveChainAlerts(ctx context.Context, repository string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE alerts SET verdict = $2, resolved_by = $3, resolved_at = now()
		WHERE kind = ANY($4) AND fingerprint = $1 AND verdict IS NULL`,
		repository, alerts.VerdictReal, "factoryd", []string{alerts.AlertChainRed, alerts.AlertChainStalled})
	return err
}

// ResolveChainUncarried resolves repository's open chain_uncarried alerts
// whose fingerprint standing does not name: their cards are carried, or
// no longer merged.
func (s *intakeStore) ResolveChainUncarried(ctx context.Context, repository string, standing []string) error {
	if standing == nil {
		standing = []string{} // a nil array is NULL, and <> ALL(NULL) matches nothing
	}
	_, err := s.db.ExecContext(ctx, `UPDATE alerts SET verdict = $2, resolved_by = $3, resolved_at = now()
		WHERE kind = $4 AND source = $1 AND verdict IS NULL AND fingerprint <> ALL($5)`,
		repository, alerts.VerdictReal, "factoryd", alerts.AlertChainUncarried, standing)
	return err
}

func (s *intakeStore) AlertCounts(ctx context.Context) ([]AlertCount, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT kind, coalesce(verdict, 'open'), count(*) FROM alerts GROUP BY 1, 2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AlertCount
	for rows.Next() {
		var c AlertCount
		if err := rows.Scan(&c.Kind, &c.Verdict, &c.N); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RecordProjectRoll writes the project roll a CI rollout wait confirmed:
// one row per repository and digest; the first confirmation wins, and a
// later one repairs an empty commit (a poll whose workflow predates the
// template's commit parameter).
func (s *intakeStore) RecordProjectRoll(ctx context.Context, repository, namespace, digest, commit string, readyAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO project_rolls (repository, namespace, digest, commit, ready_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (repository, digest) DO UPDATE
		SET commit = EXCLUDED.commit WHERE project_rolls.commit = ''`,
		repository, namespace, digest, commit, readyAt)
	return err
}

// RecordRefusal keeps reason as issue's refusal under key, with the hash
// of the issue's text; a second record of the key holds the current
// reason, time and hash.
func (s *intakeStore) RecordRefusal(ctx context.Context, repository string, issue int64, key, reason, bodySHA string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO intake_refusals (repository, issue_number, key, reason, body_sha)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (repository, issue_number, key) DO UPDATE SET at = now(), body_sha = EXCLUDED.body_sha, reason = EXCLUDED.reason`,
		repository, issue, key, reason, bodySHA)
	return err
}

// IntakeRefusals are issue's recorded refusals, the least recently refused first.
func (s *intakeStore) IntakeRefusals(ctx context.Context, repository string, issue int64) ([]IntakeRefusal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, reason, body_sha, at FROM intake_refusals
		WHERE repository = $1 AND issue_number = $2 ORDER BY at, key`, repository, issue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []IntakeRefusal
	for rows.Next() {
		var r IntakeRefusal
		if err := rows.Scan(&r.Key, &r.Reason, &r.BodySHA, &r.At); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// The intake switch: the chat header's, an approver flips it, and a
// closed intake stops exactly one thing — the autonomous pull of the doc
// repository's roadmap. Everything else a turn does at intake stays
// open: a wake's reactive filing still files, and the human's own ask
// still files and starts. One row per repository keeps the state; no row
// is an open intake.

// SetChatIntake upserts repository's intake: closed stops the roadmap
// pull.
func (s *intakeStore) SetChatIntake(ctx context.Context, repository string, closed bool, by string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chat_intake (repository, closed, set_by, at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (repository) DO UPDATE SET closed = excluded.closed, set_by = excluded.set_by, at = excluded.at`,
		repository, closed, by, at)
	return err
}

// ChatIntakeClosed reads whether repository's intake is closed; no row:
// open. The waker's roadmap pull is what it gates.
func (s *intakeStore) ChatIntakeClosed(ctx context.Context, repository string) (bool, error) {
	var closed bool
	err := s.db.QueryRowContext(ctx, `SELECT closed FROM chat_intake WHERE repository = $1`, repository).Scan(&closed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return closed, nil
}

// ChatIntake reads repository's intake switch row whole; no row: open,
// with no setter.
func (s *intakeStore) ChatIntake(ctx context.Context, repository string) (IntakeRow, bool, error) {
	var row IntakeRow
	err := s.db.QueryRowContext(ctx, `SELECT closed, set_by, at FROM chat_intake WHERE repository = $1`, repository).
		Scan(&row.Closed, &row.By, &row.At)
	if errors.Is(err, sql.ErrNoRows) {
		return row, false, nil
	}
	if err != nil {
		return row, false, err
	}
	return row, true, nil
}

const alertColumns = `id, kind, source, COALESCE(task_id, ''), raised_at, COALESCE(bound_s, 0), resolved_at,
	COALESCE(verdict, ''), COALESCE(resolved_by, ''), COALESCE(fingerprint, ''), detail`

func scanAlert(row interface{ Scan(...any) error }) (alerts.Alert, error) {
	var a alerts.Alert
	var detail []byte
	if err := row.Scan(&a.ID, &a.Kind, &a.Source, &a.TaskID, &a.RaisedAt, &a.BoundS, &a.ResolvedAt,
		&a.Verdict, &a.ResolvedBy, &a.Fingerprint, &detail); err != nil {
		return alerts.Alert{}, err
	}
	return a, json.Unmarshal(detail, &a.Detail)
}

// detailJSON is detail as the JSON object a write merges into a row's
// detail: no detail merges as {}, where JSON null would turn the row's
// object into an array.
func detailJSON(detail map[string]any) ([]byte, error) {
	if detail == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(detail)
}

const resolveAlertSQL = `UPDATE alerts SET verdict = $2, resolved_by = $3, resolved_at = now(), detail = detail || $4::jsonb
	WHERE id = $1 AND kind = $5 AND verdict IS NULL`

// AlertCount is the number of alerts of one kind and verdict ("open" for
// none yet).
type AlertCount struct {
	Kind, Verdict string
	N             int64
}

// IntakeRow is a repository's intake switch row: its closed flag, who
// set it and when, for the board's switch line.
type IntakeRow struct {
	Closed bool
	By     string
	At     time.Time
}
