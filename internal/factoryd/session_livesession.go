package factoryd

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// LiveSession is a running session's sandbox: the pod a factoryd that
// restarts reattaches to (roadmap 222, item 2), the token its message port
// takes, the deadline the session keeps, and how many of the pod's log
// lines the session loop consumed, so the reattached loop reads on from
// there.
type LiveSession struct {
	TaskID, SessionID, Namespace, Pod, MessageToken string
	// Owner names the RunSession attempt that runs the session: a retry
	// that reattaches takes the row over, and the attempt it replaced,
	// which Temporal may have timed out while its goroutine still runs,
	// leaves the pod, the namespace and the credentials alone.
	Owner string
	// Activity is the RunSession activity the session belongs to, its
	// workflow run and activity id, the same across the activity's retries:
	// only that activity reattaches to the pod and reads its result.
	Activity            string
	StartedAt, Deadline time.Time
	Lines               int
	// SpentAtStart is the card's enforced spend when the session started;
	// nil where it could not be read.
	SpentAtStart *float64
	// TimeAdded is the agent time added to the card's cap that Deadline
	// counts, BudgetEUR the card's budget the session last took; nil in a
	// row an older factoryd wrote.
	TimeAdded *time.Duration
	BudgetEUR *float64
	// PodUID, Node and BootID name the pod, the node it sits on and that
	// node's boot at the session's start; empty where they were not read.
	PodUID, Node, BootID string
	// StoppingAt is when factoryd sent its stop to the pod, nil before.
	StoppingAt *time.Time
	// RunningAt is when the session's agent time began: its pod running,
	// moved past a start check-in; nil while the pod is Pending.
	RunningAt *time.Time
}

func (s *sessionStore) PutLiveSession(ctx context.Context, l LiveSession) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO live_sessions (task_id, session_id, namespace, pod, message_token, started_at, deadline, lines, spent_at_start, owner, activity, time_added_ns, budget_eur, pod_uid, node, boot_id, stopping_at, running_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)
		ON CONFLICT (task_id) DO UPDATE SET session_id = EXCLUDED.session_id, namespace = EXCLUDED.namespace, pod = EXCLUDED.pod,
		message_token = EXCLUDED.message_token, started_at = EXCLUDED.started_at, deadline = EXCLUDED.deadline, lines = EXCLUDED.lines,
		spent_at_start = EXCLUDED.spent_at_start, owner = EXCLUDED.owner, activity = EXCLUDED.activity, time_added_ns = EXCLUDED.time_added_ns,
		budget_eur = EXCLUDED.budget_eur, pod_uid = EXCLUDED.pod_uid, node = EXCLUDED.node, boot_id = EXCLUDED.boot_id, stopping_at = EXCLUDED.stopping_at,
		running_at = EXCLUDED.running_at`,
		l.TaskID, l.SessionID, l.Namespace, l.Pod, l.MessageToken, l.StartedAt, l.Deadline, l.Lines, l.SpentAtStart, l.Owner, l.Activity, l.TimeAdded, l.BudgetEUR, l.PodUID, l.Node, l.BootID, l.StoppingAt, l.RunningAt)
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

func (s *sessionStore) LiveSession(ctx context.Context, taskID string) (LiveSession, bool, error) {
	var l LiveSession
	err := s.db.QueryRowContext(ctx, `SELECT task_id, session_id, namespace, pod, message_token, started_at, deadline, lines, spent_at_start, owner, activity, time_added_ns, budget_eur, pod_uid, node, boot_id, stopping_at, running_at
		FROM live_sessions WHERE task_id = $1`, taskID).Scan(&l.TaskID, &l.SessionID, &l.Namespace, &l.Pod, &l.MessageToken, &l.StartedAt, &l.Deadline, &l.Lines, &l.SpentAtStart, &l.Owner, &l.Activity, &l.TimeAdded, &l.BudgetEUR, &l.PodUID, &l.Node, &l.BootID, &l.StoppingAt, &l.RunningAt)
	if errors.Is(err, sql.ErrNoRows) {
		return LiveSession{}, false, nil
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
