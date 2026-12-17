package factoryd

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// AddChatToken stores t and answers its id. Created is the store's now.
func (s *consoleStore) AddChatToken(ctx context.Context, t ChatToken) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `INSERT INTO chat_tokens (hash, login, repository, name, sealed, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`, t.Hash, t.Login, t.Repository, t.Name, t.Sealed, t.Expires).Scan(&id)
	return id, err
}

// ChatTokenByHash is the token with hash, revoked or not; ok false when none.
func (s *consoleStore) ChatTokenByHash(ctx context.Context, hash string) (ChatToken, bool, error) {
	t, err := scanChatToken(s.db.QueryRowContext(ctx, `SELECT `+chatTokenColumns+` FROM chat_tokens WHERE hash = $1`, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return ChatToken{}, false, nil
	}
	return t, err == nil, err
}

// ChatTokensOf are login's tokens not revoked, newest first.
func (s *consoleStore) ChatTokensOf(ctx context.Context, login string) ([]ChatToken, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+chatTokenColumns+` FROM chat_tokens
		WHERE login = $1 AND revoked_at IS NULL ORDER BY created_at DESC, id DESC`, login)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatToken
	for rows.Next() {
		t, err := scanChatToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeChatToken revokes login's token id at now; false when the token
// is not login's or is revoked already.
func (s *consoleStore) RevokeChatToken(ctx context.Context, id int64, login string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE chat_tokens SET revoked_at = $3 WHERE id = $1 AND login = $2 AND revoked_at IS NULL`, id, login, now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// TouchChatToken moves the token's last use to now when it is older than
// a minute.
func (s *consoleStore) TouchChatToken(ctx context.Context, id int64, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chat_tokens SET last_used = $2::timestamptz
		WHERE id = $1 AND (last_used IS NULL OR last_used < $2::timestamptz - interval '1 minute')`, id, now)
	return err
}

// ClaimChatTokenConversation gives the token thread n when it has none
// and answers the thread in force.
func (s *consoleStore) ClaimChatTokenConversation(ctx context.Context, id, n int64) (int64, error) {
	var got int64
	err := s.db.QueryRowContext(ctx, `UPDATE chat_tokens SET conversation = CASE WHEN conversation = 0 THEN $2 ELSE conversation END
		WHERE id = $1 RETURNING conversation`, id, n).Scan(&got)
	return got, err
}

// SideConversation opens a thread titled title one past login's highest
// on repository (never below 2: conversation 1 is chat_messages' legacy
// default) and answers its number. The current thread stays the current
// one, and an empty current thread is never reused: a current thread with
// no row yet gets its row first, as EnsureInbox does, so the side thread
// never takes its number. Two callers racing for one number retry on the
// unique violation.
func (s *consoleStore) SideConversation(ctx context.Context, repository, login, title string) (int64, error) {
	var n int64
	var err error
	for range 3 {
		n, err = s.sideConversation(ctx, repository, login, title)
		var pe *pgconn.PgError
		if !errors.As(err, &pe) || pe.Code != "23505" {
			break
		}
	}
	return n, err
}

func (s *consoleStore) sideConversation(ctx context.Context, repository, login, title string) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	if _, err := tx.ExecContext(ctx, `INSERT INTO chat_conversations (repository, login, conversation, current)
		SELECT $1, $2, `+CurrentConversationSQL+`, true
		WHERE NOT EXISTS (SELECT 1 FROM chat_conversations WHERE repository = $1 AND login = $2 AND current)
		ON CONFLICT DO NOTHING`, repository, login); err != nil {
		return 0, err
	}
	var n int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO chat_conversations (repository, login, conversation, title, current)
		SELECT $1, $2, coalesce(max(conversation), 1) + 1, $3, false FROM chat_conversations WHERE repository = $1 AND login = $2
		RETURNING conversation`, repository, login, title).Scan(&n); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// consoleStore is the console part's store: its SQL on the base's pool.
type consoleStore struct {
	*storeBase
	*chainStore
	*workflowStore
}

// SaveConsoleSession stores the row s, replacing the row of the same hash.
func (s *consoleStore) SaveConsoleSession(ctx context.Context, sess ConsoleSession) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO console_sessions (id_hash, login, csrf, access, refresh, token_expiry, created_at, last_seen, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (id_hash) DO UPDATE SET login = EXCLUDED.login, csrf = EXCLUDED.csrf, access = EXCLUDED.access,
			refresh = EXCLUDED.refresh, token_expiry = EXCLUDED.token_expiry, created_at = EXCLUDED.created_at,
			last_seen = EXCLUDED.last_seen, expires_at = EXCLUDED.expires_at`,
		sess.IDHash, sess.Login, sess.CSRF, sess.Access, sess.Refresh, sess.TokenExpiry, sess.CreatedAt, sess.LastSeen, sess.ExpiresAt)
	return err
}

// ConsoleSessionByHash reads the row of the hash; false when there is
// none. An expired row is refused and deleted here, so a lookup both
// reads and sweeps its own row.
func (s *consoleStore) ConsoleSessionByHash(ctx context.Context, hash string) (ConsoleSession, bool, error) {
	var sess ConsoleSession
	var expiry sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT id_hash, login, csrf, access, refresh, token_expiry, created_at, last_seen, expires_at
		FROM console_sessions WHERE id_hash = $1 AND expires_at >= now()`, hash).
		Scan(&sess.IDHash, &sess.Login, &sess.CSRF, &sess.Access, &sess.Refresh, &expiry, &sess.CreatedAt, &sess.LastSeen, &sess.ExpiresAt)
	switch {
	case err == nil:
		sess.TokenExpiry = expiry.Time
		return sess, true, nil
	case errors.Is(err, sql.ErrNoRows):
		if _, delErr := s.db.ExecContext(ctx, `DELETE FROM console_sessions WHERE id_hash = $1 AND expires_at < now()`, hash); delErr != nil {
			return ConsoleSession{}, false, delErr
		}
		return ConsoleSession{}, false, nil
	default:
		return ConsoleSession{}, false, err
	}
}

// DeleteConsoleSession removes the row of the hash (a logout).
func (s *consoleStore) DeleteConsoleSession(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM console_sessions WHERE id_hash = $1`, hash)
	return err
}

// TouchConsoleSession moves the row's last_seen to now when the row still
// says seenAt, the value the caller read; false when it did not move (the
// row is gone, or its last_seen already moved since that read). The gate
// is an equality on the read's own value, not a clock comparison: Postgres
// rounds a stored timestamptz to microseconds while Go reads back
// nanoseconds, so an "older than" test against either clock would hinge on
// rounding. A caller holding the value it read touches once per change of
// the column, however many processes share the table (roadmap 164).
func (s *consoleStore) TouchConsoleSession(ctx context.Context, hash string, seenAt time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE console_sessions SET last_seen = now() WHERE id_hash = $1 AND last_seen = $2`,
		hash, seenAt.UTC().Truncate(time.Microsecond))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// UpdateConsoleSessionTokens stores the login's new tokens on every row of
// the login.
func (s *consoleStore) UpdateConsoleSessionTokens(ctx context.Context, login, access, refresh string, expiry time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE console_sessions SET access = $2, refresh = $3, token_expiry = $4 WHERE login = $1`,
		login, access, refresh, expiry)
	return err
}

// PurgeConsoleSessions deletes the rows expired before at and answers how
// many.
func (s *consoleStore) PurgeConsoleSessions(ctx context.Context, at time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM console_sessions WHERE expires_at < $1`, at)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// fillAsks sets the ask of every task in tasks that has a live ask case:
// the stop's words, the agent's choices and the five-part question, read
// from the case, read by its key, and its newest question_asked row, which
// the board's query already joined by the card's own task id, by the one
// derivation the readers of the cases take (cases.AskBody, askChoices,
// cases.QuestionOfAsk).
func (s *consoleStore) fillAsks(ctx context.Context, tasks []BoardTask) error {
	var ids []int64
	for _, b := range tasks {
		if b.AskCase != 0 {
			ids = append(ids, b.AskCase)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	found, err := s.QueryCases(ctx, `SELECT `+CasesColumns+` FROM cases WHERE id = ANY($1::bigint[])`, ids)
	if err != nil {
		return err
	}
	for i := range tasks {
		j := slices.IndexFunc(found, func(c cases.Case) bool { return c.ID == tasks[i].AskCase })
		if j < 0 {
			continue
		}
		tasks[i].Escalation, tasks[i].Choices, tasks[i].Question = BoardAsk(found[j], tasks[i].askRow)
		tasks[i].AskKind = found[j].Kind
	}
	return nil
}

// BoardTasks lists repository's open tasks for the console's board, most
// urgent first; a chat task and a helper task are no card. A merged task
// is open: its card waits until the chain runs its change live. The
// escalation reason comes from the escalation's intake event, so a poll
// reads no timeline object.
func (s *consoleStore) BoardTasks(ctx context.Context, repository string) ([]BoardTask, error) {
	tasks, err := s.boardTasks(ctx, `
		 WHERE repository = $2 AND kind <> $1 AND status NOT IN ('done', 'failed', 'closed') AND tasks.source NOT IN `+reportSourcesSQL+`
		 ORDER BY priority DESC, finished_at DESC NULLS LAST, tasks.id`, kernel.KindChat, repository)
	if err != nil {
		return nil, err
	}
	setSlotWaits(tasks)
	return tasks, s.fillCards(ctx, tasks)
}

// boardTasks reads the tasks where, the WHERE and ORDER BY of
// boardTaskQuery with its args, names.
func (s *consoleStore) boardTasks(ctx context.Context, where string, args ...any) ([]BoardTask, error) {
	rows, err := s.db.QueryContext(ctx, boardTaskQuery+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []BoardTask
	for rows.Next() {
		b, err := scanBoardTask(rows.Scan)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, b)
	}
	return tasks, rows.Err()
}

// fillCards fills the merge queue places, the holds and the asks of the
// cards in tasks and puts on each its helper tasks that have not ended,
// oldest first, with their asks.
func (s *consoleStore) fillCards(ctx context.Context, tasks []BoardTask) error {
	if len(tasks) == 0 {
		return nil
	}
	places, err := s.MergeQueuePlaces(ctx)
	if err != nil {
		return err
	}
	var held []string
	for i := range tasks {
		p, ok := places[tasks[i].ID]
		switch {
		case ok && p.Ahead > 0 && p.HeadIssue > 0:
			tasks[i].MergeBehind = p.HeadIssue
		case !ok && tasks[i].Gate == gateresults.GateMergeQueue && tasks[i].Status == "in-review":
			held = append(held, tasks[i].ID)
		}
	}
	if err := s.fillHeldFor(ctx, tasks, held); err != nil {
		return err
	}
	if err := s.fillHolds(ctx, tasks); err != nil {
		return err
	}
	if err := s.fillAsks(ctx, tasks); err != nil {
		return err
	}
	ids := make([]string, len(tasks))
	for i, b := range tasks {
		ids[i] = b.ID
	}
	helpers, err := s.boardTasks(ctx, ` WHERE tasks.parent_task = ANY($1::text[]) AND tasks.source IN `+reportSourcesSQL+`
		 AND tasks.status NOT IN ('done', 'failed', 'closed') ORDER BY tasks.created_at, tasks.id`, ids)
	if err == nil {
		err = s.fillAsks(ctx, helpers)
	}
	for i := range tasks {
		t := &tasks[i]
		for _, h := range helpers {
			if h.Parent == t.ID {
				t.Helpers = append(t.Helpers, h)
			}
		}
	}
	return err
}

// fillHolds sets HoldView on the cards of tasks a human holds.
func (s *consoleStore) fillHolds(ctx context.Context, tasks []BoardTask) error {
	for i := range tasks {
		if !tasks[i].Held() {
			continue
		}
		v, err := holdView(ctx, s, tasks[i].Task)
		if err != nil {
			return err
		}
		tasks[i].HoldView = v
	}
	return nil
}

// fillHeldFor sets HeldFor on the cards of tasks named in held, from the
// plan issue of each one's newest queue_group_wait event.
func (s *consoleStore) fillHeldFor(ctx context.Context, tasks []BoardTask, held []string) error {
	if len(held) == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ON (task_id) task_id, COALESCE((detail->>'issue')::bigint, 0)
		FROM events WHERE task_id = ANY($1) AND kind = 'queue_group_wait' ORDER BY task_id, id DESC`, held)
	if err != nil {
		return err
	}
	defer rows.Close()
	issues := map[string]int64{}
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			return err
		}
		issues[id] = n
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range tasks {
		tasks[i].HeldFor = issues[tasks[i].ID]
	}
	return nil
}

// RollCarries are the cards the requests of roll task id carry: those
// whose pull request one of them lists, by issue.
func (s *consoleStore) RollCarries(ctx context.Context, id string) ([]kernel.Task, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE EXISTS (SELECT 1 FROM roll_requests rr
		WHERE (rr.task_id = $1 OR $1 = ANY(rr.failed_tasks)) AND `+rollCarries+`) ORDER BY tasks.issue_number, tasks.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kernel.Task
	for rows.Next() {
		t, err := scanTask(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// FinishedTasks lists the page q asks for, and how many cards the read
// leaves from the page on, the page's own included; a chat task is no
// card, nor a helper task. A human card that ended stands in Done with the
// agents' cards, so a human sees why it left Needs you. A done card whose
// change is not live yet is no finished card: it waits in the board's
// progress (roadmap 296). A card whose helper task has not ended stays
// past the window, so the helper's ask has its card to stand on.
func (s *consoleStore) FinishedTasks(ctx context.Context, q FinishedQuery) ([]BoardTask, int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+boardTaskColumns+`, count(*) OVER ()`+boardTaskFrom+`
		 WHERE repository = $1 AND status = ANY($2) AND kind <> $3 AND tasks.source NOT IN `+reportSourcesSQL+`
		   AND (finished_at > $4 OR status = 'failed' AND plan_key IS NOT NULL AND EXISTS (SELECT 1 FROM task_deps td JOIN tasks w ON w.id = td.task_id
		       WHERE td.depends_on = tasks.id AND w.status = 'waiting-deps') OR `+liveHelper+`)
		   AND (status <> 'done' OR `+deployLive+`)
		   AND ($6 = '' OR COALESCE(finished_at, created_at) = $5 AND tasks.id > $6
		       OR CASE WHEN $7 THEN COALESCE(finished_at, created_at) > $5 ELSE COALESCE(finished_at, created_at) < $5 END)
		 ORDER BY CASE WHEN $7 THEN COALESCE(finished_at, created_at) END, COALESCE(finished_at, created_at) DESC, tasks.id
		 LIMIT NULLIF($8, 0)`,
		q.Repository, q.Statuses, kernel.KindChat, q.Since, q.After.At, q.After.ID, q.Oldest, q.Limit)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var tasks []BoardTask
	rest := 0
	for rows.Next() {
		b, err := scanBoardTask(func(dest ...any) error { return rows.Scan(append(dest, &rest)...) })
		if err != nil {
			return nil, 0, err
		}
		tasks = append(tasks, b)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return tasks, rest, s.fillCards(ctx, tasks)
}

// BoardTask is task id as BoardTasks reads it, whether or not the board
// lists it; false when there is no such task, or it is a chat task.
func (s *consoleStore) BoardTask(ctx context.Context, id string) (BoardTask, bool, error) {
	b, err := scanBoardTask(s.db.QueryRowContext(ctx, boardTaskQuery+` WHERE tasks.id = $1 AND kind <> $2`,
		id, kernel.KindChat).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return BoardTask{}, false, nil
	}
	if err != nil {
		return b, false, err
	}
	one := []BoardTask{b}
	err = s.fillCards(ctx, one)
	return one[0], err == nil, err
}

// ChainFacts reads the chain behind repository's pull request pr: its
// carry row with the head row of main and the stall ladder on it, the
// newest green run, and the chain's acting cards. Zero facts without a
// carry row: the chain has not picked the change up, so there is nothing
// to read.
func (s *consoleStore) ChainFacts(ctx context.Context, repository string, pr int64) (ChainFacts, error) {
	var f ChainFacts
	var headRun sql.NullInt64
	var headStatus sql.NullString
	var headAt, rerunAt, greenAt sql.NullTime
	var dismissed sql.NullBool
	err := s.db.QueryRowContext(ctx, `SELECT c.run_index, c.status, c.updated_at,
			h.run_index, h.status, h.updated_at, h.rerun_at, h.dismissed_at,
			COALESCE((SELECT max(g.run_index) FROM chain_runs g WHERE g.repository = $1 AND g.status = 'success'), 0),
			(SELECT g.updated_at FROM chain_runs g WHERE g.repository = $1 AND g.status = 'success' ORDER BY g.run_id DESC, g.pr_number LIMIT 1)
		FROM chain_runs c LEFT JOIN chain_runs h ON h.repository = c.repository AND h.pr_number = 0
		WHERE c.repository = $1 AND c.pr_number = $2`, repository, pr).
		Scan(&f.CarryRun, &f.CarryStatus, &f.CarryAt, &headRun, &headStatus, &headAt, &rerunAt, &dismissed, &f.GreenRun, &greenAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ChainFacts{}, nil
	}
	if err != nil {
		return ChainFacts{}, err
	}
	f.HeadRun, f.HeadStatus, f.HeadAt, f.RerunAt, f.GreenAt = headRun.Int64, headStatus.String, headAt.Time, rerunAt.Time, greenAt.Time
	for _, actor := range []struct {
		source string
		into   **kernel.Task
	}{{kernel.SourceChainStall, &f.Stall}, {kernel.SourceChainRepair, &f.Repair}} {
		card, ok, err := s.ChainCard(ctx, repository, actor.source)
		if err != nil {
			return ChainFacts{}, err
		}
		if ok {
			*actor.into = &card
		}
	}
	return f, nil
}
