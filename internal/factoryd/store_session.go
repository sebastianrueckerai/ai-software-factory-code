package factoryd

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// sessionStore is the session part's store: its SQL on the base's pool.
type sessionStore struct{ *storeBase }

// SessionBriefs are the texts task taskID's sessions got, oldest first.
func (s *sessionStore) SessionBriefs(ctx context.Context, taskID string) ([]SessionBrief, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT session, brief, created_at FROM session_briefs WHERE task_id = $1 ORDER BY session`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionBrief
	for rows.Next() {
		var b SessionBrief
		if err := rows.Scan(&b.Session, &b.Brief, &b.At); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// StoreSessionBrief stores text, the first message of session sessionID
// of task taskID, as the session's number among the task's sessions, which
// it returns. A session that is none of the task's is ErrNotFound; the
// same text again is stored once, and another refused
// (ErrSessionBriefStored).
func (s *sessionStore) StoreSessionBrief(ctx context.Context, taskID, sessionID, text string) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	var n int
	var inserted bool
	if err := tx.QueryRowContext(ctx, `WITH me AS (SELECT created_at, id FROM sessions WHERE id = $2 AND task_id = $1),
			n AS (SELECT count(*)::int AS n FROM sessions s, me WHERE s.task_id = $1 AND (s.created_at, s.id) <= (me.created_at, me.id)),
			ins AS (INSERT INTO session_briefs (task_id, session, brief) SELECT $1, n, $3 FROM n WHERE n > 0
				ON CONFLICT (task_id, session) DO NOTHING RETURNING 1)
		SELECT n, EXISTS (SELECT 1 FROM ins) FROM n`, taskID, sessionID, text).Scan(&n, &inserted); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, fmt.Errorf("session %s of %s: %w", sessionID, taskID, kernel.ErrNotFound)
	}
	if !inserted {
		// a statement of its own: its snapshot holds the row a store that
		// raced this one committed while the insert waited on it
		var same bool
		if err := tx.QueryRowContext(ctx, `SELECT brief = $3 FROM session_briefs WHERE task_id = $1 AND session = $2`, taskID, n, text).Scan(&same); err != nil {
			return 0, err
		}
		if !same {
			return n, ErrSessionBriefStored{Task: taskID, Session: n}
		}
	}
	return n, tx.Commit()
}

func (s *sessionStore) PutLiveSession(ctx context.Context, l sessionfacts.LiveSession) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO live_sessions (task_id, session_id, namespace, pod, message_token, started_at, deadline, lines, spent_at_start, owner, activity, time_added_ns, budget_eur, pod_uid, node, boot_id, stopping_at, running_at, briefed)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19)
		ON CONFLICT (task_id) DO UPDATE SET session_id = EXCLUDED.session_id, namespace = EXCLUDED.namespace, pod = EXCLUDED.pod,
		message_token = EXCLUDED.message_token, started_at = EXCLUDED.started_at, deadline = EXCLUDED.deadline, lines = EXCLUDED.lines,
		spent_at_start = EXCLUDED.spent_at_start, owner = EXCLUDED.owner, activity = EXCLUDED.activity, time_added_ns = EXCLUDED.time_added_ns,
		budget_eur = EXCLUDED.budget_eur, pod_uid = EXCLUDED.pod_uid, node = EXCLUDED.node, boot_id = EXCLUDED.boot_id, stopping_at = EXCLUDED.stopping_at,
		running_at = EXCLUDED.running_at, briefed = EXCLUDED.briefed`,
		l.TaskID, l.SessionID, l.Namespace, l.Pod, l.MessageToken, l.StartedAt, l.Deadline, l.Lines, l.SpentAtStart, l.Owner, l.Activity, l.TimeAdded, l.BudgetEUR, l.PodUID, l.Node, l.BootID, l.StoppingAt, l.RunningAt, l.Briefed)
	return err
}

func (s *sessionStore) SetLiveSessionLines(ctx context.Context, taskID string, lines int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE live_sessions SET lines = $2 WHERE task_id = $1`, taskID, lines)
	return err
}

func (s *sessionStore) SetLiveSessionDeadline(ctx context.Context, taskID, owner string, deadline time.Time, added time.Duration, budget float64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE live_sessions SET deadline = $3, time_added_ns = $4, budget_eur = $5 WHERE task_id = $1 AND owner = $2`,
		taskID, owner, deadline, added, budget)
	return err
}

func (s *sessionStore) SetLiveSessionPod(ctx context.Context, taskID, owner, uid, node, boot string, running, deadline time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE live_sessions SET pod_uid = $3, node = $4, boot_id = $5, running_at = $6, deadline = $7 WHERE task_id = $1 AND owner = $2`,
		taskID, owner, uid, node, boot, running, deadline)
	return err
}

func (s *sessionStore) SetLiveSessionStopping(ctx context.Context, taskID, owner string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE live_sessions SET stopping_at = $3 WHERE task_id = $1 AND owner = $2`, taskID, owner, at)
	return err
}

func (s *sessionStore) SetLiveSessionBriefed(ctx context.Context, taskID, owner string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE live_sessions SET briefed = true WHERE task_id = $1 AND owner = $2`, taskID, owner)
	return err
}

func (s *sessionStore) LiveSession(ctx context.Context, taskID string) (sessionfacts.LiveSession, bool, error) {
	var l sessionfacts.LiveSession
	err := s.db.QueryRowContext(ctx, `SELECT task_id, session_id, namespace, pod, message_token, started_at, deadline, lines, spent_at_start, owner, activity, time_added_ns, budget_eur, pod_uid, node, boot_id, stopping_at, running_at, briefed
		FROM live_sessions WHERE task_id = $1`, taskID).Scan(&l.TaskID, &l.SessionID, &l.Namespace, &l.Pod, &l.MessageToken, &l.StartedAt, &l.Deadline, &l.Lines, &l.SpentAtStart, &l.Owner, &l.Activity, &l.TimeAdded, &l.BudgetEUR, &l.PodUID, &l.Node, &l.BootID, &l.StoppingAt, &l.RunningAt, &l.Briefed)
	if errors.Is(err, sql.ErrNoRows) {
		return sessionfacts.LiveSession{}, false, nil
	}
	return l, err == nil, err
}

func (s *sessionStore) ReleaseLiveSession(ctx context.Context, taskID, owner string) (bool, error) {
	return s.rowChanged(ctx, `DELETE FROM live_sessions WHERE task_id = $1 AND owner = $2`, taskID, owner)
}

func (s *sessionStore) TakeLiveSession(ctx context.Context, taskID, from, to string) (bool, error) {
	return s.rowChanged(ctx, `UPDATE live_sessions SET owner = $3 WHERE task_id = $1 AND owner = $2`, taskID, from, to)
}

func (s *sessionStore) rowChanged(ctx context.Context, query string, args ...any) (bool, error) {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *sessionStore) DeleteLiveSession(ctx context.Context, taskID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM live_sessions WHERE task_id = $1`, taskID)
	return err
}

// ErrSessionBriefStored refuses a second text for a session that stored
// one: a session's worker builds its text once, so the first stays the
// record of what the session read.
type ErrSessionBriefStored struct {
	Task    string
	Session int
}

func (e ErrSessionBriefStored) Error() string {
	return fmt.Sprintf("session %d of %s stored the text it got already", e.Session, e.Task)
}
