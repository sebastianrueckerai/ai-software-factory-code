package factoryd

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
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
func (s *consoleStore) fillAsks(ctx context.Context, tasks []cardfaces.BoardTask) error {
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
		tasks[i].Escalation, tasks[i].Choices, tasks[i].Question = BoardAsk(found[j], tasks[i].AskRow)
		tasks[i].AskKind = found[j].Kind
	}
	return nil
}

// BoardTasks lists repository's open tasks for the console's board, most
// urgent first; a chat task and a helper task are no card. A merged task
// is open: its card waits until the chain runs its change live. The
// escalation reason comes from the escalation's intake event, so a poll
// reads no timeline object.
func (s *consoleStore) BoardTasks(ctx context.Context, repository string) ([]cardfaces.BoardTask, error) {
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
func (s *consoleStore) boardTasks(ctx context.Context, where string, args ...any) ([]cardfaces.BoardTask, error) {
	rows, err := s.db.QueryContext(ctx, boardTaskQuery+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []cardfaces.BoardTask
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
func (s *consoleStore) fillCards(ctx context.Context, tasks []cardfaces.BoardTask) error {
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
func (s *consoleStore) fillHolds(ctx context.Context, tasks []cardfaces.BoardTask) error {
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
func (s *consoleStore) fillHeldFor(ctx context.Context, tasks []cardfaces.BoardTask, held []string) error {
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
func (s *consoleStore) FinishedTasks(ctx context.Context, q FinishedQuery) ([]cardfaces.BoardTask, int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+boardTaskColumns+`, count(*) OVER ()`+boardTaskFrom+`
		 WHERE repository = $1 AND status = ANY($2) AND kind <> $3 AND tasks.source NOT IN `+reportSourcesSQL+`
		   AND (finished_at > $4 OR status = 'failed' AND plan_key IS NOT NULL AND EXISTS (SELECT 1 FROM task_deps td JOIN tasks w ON w.id = td.task_id
		       WHERE td.depends_on = tasks.id AND w.status = 'waiting-deps') OR `+liveHelper+`)
		   AND (status <> 'done' OR `+deployLive+`)
		   AND ($6 = '' OR COALESCE(finished_at, created_at) = $5 AND tasks.id > $6
		       OR CASE WHEN $7 THEN COALESCE(finished_at, created_at) > $5 ELSE COALESCE(finished_at, created_at) < $5 END)
		 ORDER BY CASE WHEN $7 THEN COALESCE(finished_at, created_at) END, COALESCE(finished_at, created_at) DESC, tasks.id
		 LIMIT NULLIF($8, 0)`,
		q.Repository, q.Statuses, kernel.KindChat, q.Since, q.After.At, q.After.ID, q.Oldest, q.Limit) // #nosec G202 -- every clause is a package-level constant; the values are bind parameters
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var tasks []cardfaces.BoardTask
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
func (s *consoleStore) BoardTask(ctx context.Context, id string) (cardfaces.BoardTask, bool, error) {
	b, err := scanBoardTask(s.db.QueryRowContext(ctx, boardTaskQuery+` WHERE tasks.id = $1 AND kind <> $2`,
		id, kernel.KindChat).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return cardfaces.BoardTask{}, false, nil
	}
	if err != nil {
		return b, false, err
	}
	one := []cardfaces.BoardTask{b}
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

// waitsForSlot reports whether card t is one admit judges: a queued agent
// card in the bound's reach, not admitted yet.
func waitsForSlot(t kernel.Task) bool {
	return t.Kind == "agent" && !plans.IsUnbound(t) && t.Status == "queued" && t.AdmittedAt == nil && t.ResumedAt == nil
}

// CurrentConversationSQL is the current conversation of login $2 on
// repository $1: the thread they opened last; with none, one past their
// highest (1 before their first).
const CurrentConversationSQL = `coalesce(
	(SELECT conversation FROM chat_conversations WHERE repository = $1 AND login = $2 AND current),
	(SELECT max(conversation) + 1 FROM chat_conversations WHERE repository = $1 AND login = $2), 1)`

// ChatToken is a human's chat token: the bearer's hash, the human it acts
// as and the project it reaches, the human's Forgejo token sealed by the
// console, and the thread of its own.
type ChatToken struct {
	ID                int64
	Hash              string // SHA-256 hex of the bearer
	Login, Repository string
	Name              string
	Sealed            string // the human's Forgejo token, sealed by the console
	Conversation      int64  // the token's own thread; 0 before its first turn
	Created, Expires  time.Time
	LastUsed, Revoked time.Time // zero: never
}

const chatTokenColumns = `id, hash, login, repository, name, sealed, conversation, created_at, expires_at, last_used, revoked_at` // #nosec G101 -- column names

func scanChatToken(row interface{ Scan(...any) error }) (ChatToken, error) {
	var t ChatToken
	var used, revoked sql.NullTime
	if err := row.Scan(&t.ID, &t.Hash, &t.Login, &t.Repository, &t.Name, &t.Sealed, &t.Conversation, &t.Created, &t.Expires, &used, &revoked); err != nil {
		return ChatToken{}, err
	}
	t.LastUsed, t.Revoked = used.Time, revoked.Time
	return t, nil
}

// ConsoleSession is one row of console_sessions: a login of the console,
// kept so it survives a restart of factoryd (roadmap 164). IDHash is the
// SHA-256 hex of the cookie's id, never the id. Access and Refresh are
// the human's Forgejo OAuth tokens encrypted with AES-256-GCM under a
// key derived from the console's session key, the same on every row of
// the login; TokenExpiry is when the
// access token runs out. LastSeen moves at most once a minute.
type ConsoleSession struct {
	IDHash      string
	Login       string
	CSRF        string
	Access      string
	Refresh     string
	TokenExpiry time.Time
	CreatedAt   time.Time
	LastSeen    time.Time
	ExpiresAt   time.Time
}

// deployLive is the SQL test that a finished card's change runs on the
// cluster (roadmap 297): a card that never opened a pull request, or that
// a green run covers — the run that carried its change is recorded and
// the newest green run on main, the head row, the green row or any card's
// carry row, sits at or after it, so a green run later than its own red
// carry deploys it — or that no chain names at all and that finished before the
// chain began recording runs (none recorded yet: every card, while none
// is; a done card only — a merged one is live through coverage alone).
// A carry run with no green run at or after it keeps the card
// waiting; every row's status is its commit's verdict — the runs AND
// the required contexts — so coverage demands them too.
const deployLive = `(tasks.pr_number = 0
	OR ` + chainCovers + `
	OR tasks.status = 'done'
	   AND NOT EXISTS (SELECT 1 FROM chain_runs cr WHERE cr.repository = tasks.repository AND cr.pr_number = tasks.pr_number)
	   AND COALESCE((SELECT min(updated_at) FROM chain_runs WHERE repository = tasks.repository), 'infinity'::timestamptz) > COALESCE(tasks.finished_at, tasks.created_at))`

// rollCarries is the SQL test that request rr lists the card's pull request.
const rollCarries = `tasks.pr_number > 0 AND rr.repository = tasks.repository AND rr.prs @> ARRAY[tasks.pr_number]::bigint[]`

// boardTaskQuery reads tasks as BoardTasks; the caller adds the WHERE.
var boardTaskQuery = `SELECT ` + boardTaskColumns + boardTaskFrom

// boardTaskColumns and boardTaskFrom are boardTaskQuery's two halves, so
// FinishedTasks reads one column more.
var boardTaskColumns = kernel.TaskColumns + `, esc.at, esc.ask, COALESCE(esc.case_id, 0),
		        CASE WHEN status = 'waiting-deps' THEN COALESCE((SELECT string_agg('#' || d.issue_number, ', ' ORDER BY d.issue_number)
		        FROM task_deps td JOIN tasks d ON d.id = td.depends_on WHERE td.task_id = tasks.id AND d.status <> 'done'), '') ELSE '' END,
		        COALESCE((SELECT json_agg(json_build_object('task_id', d.id, 'issue', d.issue_number, 'status', d.status) ORDER BY d.issue_number, d.id)
		        FROM task_deps td JOIN tasks d ON d.id = td.depends_on WHERE td.task_id = tasks.id AND d.status <> 'done'), '[]'),
		        COALESCE((SELECT count(o.task_id) FROM merge_queue me LEFT JOIN merge_queue o ON o.project = me.project
		        AND (o.entered_at, o.task_id) < (me.entered_at, me.task_id) WHERE me.task_id = tasks.id GROUP BY me.task_id), -1),
		        COALESCE(esc.comment_id, 0),
		        (SELECT count(*) FROM intake_events ans WHERE ans.task_id = tasks.id AND ans.kind = 'issue_comment'
		        AND ans.trusted AND NOT ans.signalled AND ans.created_at > COALESCE(esc.at, 'infinity')),
		        COALESCE((SELECT cr.status FROM chain_runs cr WHERE tasks.pr_number > 0 AND cr.repository = tasks.repository AND cr.pr_number = tasks.pr_number
		        ORDER BY cr.run_id DESC LIMIT 1), ''),
		        (` + deployLive + `),
		        COALESCE((SELECT cr.run_index FROM chain_runs cr WHERE tasks.pr_number > 0 AND cr.repository = tasks.repository AND cr.pr_number = tasks.pr_number), 0),
		        ` + chainGreen + `,
		        (SELECT g.updated_at FROM chain_runs g WHERE g.repository = tasks.repository AND g.status = 'success' ORDER BY g.run_id DESC, g.pr_number LIMIT 1),
		        COALESCE(rl.roll_id, ''), COALESCE(rl.roll_issue, 0)`

var boardTaskFrom = `
		 FROM tasks LEFT JOIN LATERAL (SELECT roll.id AS roll_id, roll.issue_number AS roll_issue FROM roll_requests rr JOIN tasks roll ON roll.id = rr.task_id
		        WHERE tasks.status = 'merged' AND ` + rollCarries + ` AND rr.state IN ('opened', 'merged')
		        ORDER BY rr.created_at DESC LIMIT 1) rl ON true
		 LEFT JOIN LATERAL (SELECT c.id AS case_id, a.at, a.detail AS ask, case_face_comment(c.id) AS comment_id
		        FROM cases c LEFT JOIN LATERAL (SELECT ev.at, ev.detail FROM events ev WHERE ev.task_id = c.task_id AND ev.kind = '` + kernel.EventQuestionAsked + `'
		            AND ev.detail->>'case_id' = c.id::text ORDER BY ev.id DESC LIMIT 1) a ON true
		        WHERE c.task_id = tasks.id AND c.status IN ` + cases.CaseLiveStatuses + ` AND c.kind NOT IN ` + ownAnswerKindsSQL + `
		        ORDER BY c.id DESC LIMIT 1) esc ON true`

func scanBoardTask(scan func(dest ...any) error) (cardfaces.BoardTask, error) {
	var b cardfaces.BoardTask
	var at, greenAt sql.NullTime
	var ask, deps []byte
	t, err := scanTask(func(dest ...any) error {
		return scan(append(dest, &at, &ask, &b.AskCase, &b.WaitingOn, &deps, &b.QueueAhead, &b.QuestionComment, &b.AnswersPending,
			&b.ChainState, &b.ChainLive, &b.ChainRun, &b.ChainGreen, &greenAt, &b.RollID, &b.RollIssue)...)
	})
	if err != nil {
		return b, err
	}
	b.ChainGreenAt = greenAt.Time
	b.Task, b.EscalatedAt = t, at.Time
	if err := json.Unmarshal(deps, &b.Dependencies); err != nil {
		return b, err
	}
	if len(ask) > 0 {
		if err := json.Unmarshal(ask, &b.AskRow); err != nil {
			return b, err
		}
	}
	return b, nil
}

// BoardAsk is what a board card shows of its live ask case c, whose newest
// question_asked row is ask: the stop's words, the premade answers and the
// question.
func BoardAsk(c cases.Case, ask map[string]any) (escalation string, choices []string, q *cases.HumanQuestion) {
	return cases.AskBody(c), askChoices(c, ask), cases.QuestionOfAsk(ask)
}

// liveHelper is the SQL test that the card has a helper task that has not
// ended.
var liveHelper = `EXISTS (SELECT 1 FROM tasks h WHERE h.parent_task = tasks.id AND h.source IN ` + reportSourcesSQL + `
	AND h.status NOT IN ('done', 'failed', 'closed'))`

// setSlotWaits words the wait of every card in tasks, one project's live
// cards, that queues for a work slot, in the queue's line
// (Store.QueuedLine).
func setSlotWaits(tasks []cardfaces.BoardTask) {
	live := 0
	var resumed, fresh []int
	for i, b := range tasks {
		switch {
		case HoldsSlot(b.Task):
			live++
		case b.Held():
		case b.Status == "queued" && b.ResumedAt != nil:
			resumed = append(resumed, i)
		case waitsForSlot(b.Task) && strings.HasPrefix(b.QueueReason, kernel.WorkBoundReason):
			fresh = append(fresh, i)
		}
	}
	slices.SortFunc(resumed, func(a, b int) int {
		return cmp.Or(tasks[a].ResumedAt.Compare(*tasks[b].ResumedAt), strings.Compare(tasks[a].ID, tasks[b].ID))
	})
	slices.SortFunc(fresh, func(a, b int) int {
		x, y := tasks[a], tasks[b]
		return cmp.Or(waitedSince(x).Compare(waitedSince(y)), x.CreatedAt.Compare(y.CreatedAt), cmp.Compare(x.IssueNumber, y.IssueNumber), strings.Compare(x.ID, y.ID))
	})
	for n, i := range slices.Concat(resumed, fresh) {
		words := cardfaces.SlotWaitWords(tasks[i].QueueReason)
		if !strings.Contains(tasks[i].QueueReason, kernel.CIJobsFirst) && cardfaces.OtherFirst(tasks[i].QueueReason) == "" {
			// the jobs or the other project's card that keep it are what it
			// waits for, not the cards ahead
			words += fmt.Sprintf(", %d ahead", n)
		}
		tasks[i].SlotWait = fmt.Sprintf("%s (%d running)", words, live)
	}
}

// waitedSince is when card b began to wait for a slot, zero for never.
func waitedSince(b cardfaces.BoardTask) time.Time {
	if b.QueueSince == nil {
		return time.Time{}
	}
	return *b.QueueSince
}

// FinishedQuery asks for a page of one project's finished cards on the
// board: those in Statuses finished after Since, or failed holding a plan
// key while a card waits on them (their Retry), by arrival, newest first
// (oldest first with Oldest), ties by id; the page after the card After
// names, at most Limit of them, all for 0.
type FinishedQuery struct {
	Repository string
	Statuses   []string
	Since      time.Time
	Oldest     bool
	After      Cursor
	Limit      int
}

// Cursor names the card a page of finished cards ends with: its arrival
// and its id; the zero Cursor is before the first.
type Cursor struct {
	At time.Time
	ID string
}

// ChainFacts are the chain behind one card's change (C38): the run that
// carries its pull request with its verdict and its moment, main's head
// row with the stall ladder on it, the newest green run with its moment,
// and the chain's own cards that act — the repair card a red head files,
// the stall card a stalled one asks with, nil while none stands. A zero
// CarryRun names a change the chain has not carried yet.
type ChainFacts struct {
	CarryRun      int64
	CarryStatus   string
	CarryAt       time.Time
	HeadRun       int64
	HeadStatus    string
	HeadAt        time.Time
	RerunAt       time.Time
	Dismissed     bool
	GreenRun      int64
	GreenAt       time.Time
	Stall, Repair *kernel.Task
}

// HoldsSlot is CountAdmitted's rule for one card.
func HoldsSlot(t kernel.Task) bool {
	if defaultKind(t.Kind) != "agent" || IsSlotFree(t) {
		return false
	}
	switch t.Status {
	case "running", "closing":
		return true
	case "in-review":
		return t.Gate != gateresults.GateApproval
	}
	return t.Status == "queued" && t.AdmittedAt != nil && t.ResumedAt == nil
}

// holdView reads where card t's hold stands; t holds one.
func holdView(ctx context.Context, store interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
}, t kernel.Task) (cases.HoldView, error) {
	h := t.Hold
	if h.Release == "" {
		return cases.HoldView{Line: "on hold: " + h.Reason}, nil
	}
	rel, _, err := store.Task(ctx, h.Release)
	if err != nil {
		return cases.HoldView{}, err
	}
	name, err := releaseName(ctx, store, rel)
	if err != nil {
		return cases.HoldView{}, err
	}
	v := cases.HoldView{Line: fmt.Sprintf("on hold until %s is merged or done: %s", name, h.Reason), Release: rel}
	switch {
	case rel.Track == policy.TrackPlan:
		v.Line = fmt.Sprintf("on hold: its release card %s became a plan, which is done once it files its cards, before their work lands, so a human releases the hold or holds the card on the plan's last card: %s",
			name, h.Reason)
	case rel.Status == "done" || rel.Status == "merged":
		v.Released = true
	case rel.Status == "failed" || rel.Status == "closed":
		fit := "releases the hold or holds the card on another card"
		if rel.Status == "failed" {
			fit = fmt.Sprintf("retries #%d, whose retry takes the hold over, releases the hold or holds the card on another card", rel.IssueNumber)
		}
		v.Line = fmt.Sprintf("on hold: its release card %s ended %s and releases nothing, so a human %s: %s", name, rel.Status, fit, h.Reason)
	}
	return v, nil
}

// releaseName is how a hold names its release card rel: its issue, and its
// plan's when it is a plan's card.
func releaseName(ctx context.Context, store interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
}, rel kernel.Task) (string, error) {
	name := fmt.Sprintf("#%d", rel.IssueNumber)
	if rel.Parent == "" {
		return name, nil
	}
	p, ok, err := store.Task(ctx, rel.Parent)
	if err != nil {
		return "", err
	}
	if ok && p.Track == policy.TrackPlan {
		name += fmt.Sprintf(" (plan #%d)", p.IssueNumber)
	}
	return name, nil
}

// ownAnswerKindsSQL is the kinds with OwnAnswer as an SQL list.
var ownAnswerKindsSQL = func() string {
	kinds := kindsWhere(func(r cases.CaseKindRow) bool { return r.OwnAnswer })
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = string(k)
	}
	return "('" + strings.Join(names, "', '") + "')"
}()

// IsSlotFree reports whether agent card t is left out of the work bound's
// slots.
func IsSlotFree(t kernel.Task) bool { return slices.Contains(slotFreeSources, t.Source) }

// kernel.ReportSources are the sources of the report tasks; reportSourcesSQL
// is the same list in SQL.
var (
	reportSourcesSQL = "('" + strings.Join(kernel.ReportSources, "', '") + "')"
)
