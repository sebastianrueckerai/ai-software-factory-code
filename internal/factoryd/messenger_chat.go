package factoryd

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// KindChat is the kind of a project's chat task: the standing task the
// project agent's model calls book under, its one capability
// policy.ClassChat. It runs no workflow and is no card: the board, the
// heal pass and the card actions leave it out.
const KindChat = "chat"

// ChatTaskID is project name's chat task in the UTC month of at: a new
// task each month, so its budget is the month's. In the month the
// project's registration began (registered), the id also names that
// start, so a project removed and registered again within one month gets
// a chat of its own.
func ChatTaskID(name string, registered, at time.Time) string {
	at = at.UTC()
	id := "t-chat-" + name + "-"
	if registered.After(time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, time.UTC)) {
		id += registered.UTC().Format("02T150405-")
	}
	return id + at.Format("2006-01")
}

// ChatMessage is one row of a member's conversation with the project
// agent: the member's text (role user), or the agent's text and the tool
// calls it made with their results (role assistant), in the member's
// conversation numbered Conversation.
type ChatMessage struct {
	ID           int64          `json:"id"`
	Role         string         `json:"role"`
	Content      string         `json:"content"`
	ToolCalls    []ChatToolCall `json:"tool_calls,omitempty"`
	At           time.Time      `json:"at"`
	Conversation int64          `json:"conversation"`
	// Kind names a row factoryd wrote itself: a deterministic poke, an
	// escalation's face; "" for a member's or a turn's row.
	Kind string `json:"kind,omitempty"`
	// Queued: the row waits for the turn before it to end (roadmap 263):
	// stored at once, it moves to the end of its thread when its place
	// comes, so no writer's rows land inside a turn.
	Queued bool `json:"queued,omitempty"`
	// Choices are a poke's or an escalation's answers, offered as buttons.
	Choices []string `json:"choices,omitempty"`
	// Decider names who acted on a poke's action, the level and the agent,
	// when the agent acted alone ("assisted level · started by the agent").
	Decider string `json:"decider,omitempty"`
	// TaskID is the card a poke is about, Repeats how often the same poke
	// came again after it (74's rule: repeats only count).
	TaskID  string `json:"task_id,omitempty"`
	Repeats int    `json:"repeats,omitempty"`
	// BirthKind is the kind of the event that wrote a poke, which tells
	// the row's family in the settle rule (the notification-settling
	// concept); "" for a row no event wrote.
	BirthKind string `json:"birth_kind,omitempty"`
	// Cards are the task ids of the cards a wake's row is about, as the
	// Waker passed them (WakeStarter): the turn's cards and the inbox
	// line's.
	Cards []string `json:"-"`
	// Cut marks an answer a member's stop cut short: the row keeps the
	// words that had arrived when the model call ended.
	Cut bool `json:"cut,omitempty"`
	// Presses is the row whose choice this human row pressed, 0 for typed
	// words: a press answers its own row alone (Answers).
	Presses int64 `json:"-"`
	// Asks is the label model's fact that a human's message asks a question,
	// set by the writer before the store takes the row, never stored.
	Asks bool `json:"-"`
	// Settled, Reason and SettledAt are the console's read of a poke row at
	// render: the row wants nothing any more, an ask with its reason
	// (ReasonLead) and the time that settled it, zero for a reason with no
	// time (SettleLine joins them). They are derived, never stored.
	Settled   bool      `json:"settled,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	SettledAt time.Time `json:"settled_at,omitzero"`
	// ReasonMoments are the instants the reason names.
	ReasonMoments kernel.Moments `json:"-"`
	// Moments are the instants its content names, stored beside it
	// (Moment): a screen shows them in the reader's zone.
	Moments kernel.Moments `json:"-"`
	// Line is the one line the inbox shows of a note to the agent with the
	// agent's reply to it, Short the opening of a long message above its
	// fold; both derived, never stored.
	Line  string `json:"line,omitempty"`
	Short string `json:"short,omitempty"`
	// Proposal is an ask row's binding token: the ask-kind proposal whose
	// bound choice's press runs its tool, "" for an ask without one.
	Proposal string `json:"proposal,omitempty"`
	// Thread is the conversation bound to the ask's card (the card door),
	// the reader's own; derived, never stored.
	Thread int64 `json:"thread,omitempty"`
	// ThreadOwner is that thread's member when it is another member's;
	// derived, never stored.
	ThreadOwner string `json:"thread_owner,omitempty"`
	// Attachments are the images this row's member sent with it, named
	// img1.., laid under the row at read; never stored on it.
	Attachments []ChatAttachment `json:"attachments,omitempty"`
	// Token names the chat token whose session wrote the row; "" for the
	// console.
	Token string `json:"token,omitempty"`
}

// ChatAttachment is an image a member sent with a chat message: the
// member's name for it (img1, img2, …), the file's own name, its sniffed
// type and size, its bytes in the object store under
// attachments/{conversation}/{id}.
type ChatAttachment struct {
	ID           int64     `json:"id"`
	Conversation int64     `json:"conversation"`
	MessageID    int64     `json:"message_id"`
	Name         string    `json:"name"`
	FileName     string    `json:"file_name"`
	ContentType  string    `json:"content_type"`
	Bytes        int64     `json:"bytes"`
	At           time.Time `json:"at"`
}

// ChatToolCall is one tool call of the agent and what it answered.
type ChatToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Result    string `json:"result"`
	// ReadAt is when the result was read: a later turn replays a read
	// without its result, for its time and age.
	ReadAt time.Time `json:"read_at,omitempty"`
	// At is when the call ran, Ms how long it took, the hard data of the
	// chat's tool work (roadmap 198).
	At time.Time `json:"at,omitempty"`
	Ms int64     `json:"ms,omitempty"`
	// Trail is the research tool's steps beside the thread, for the
	// human's audit: every step's call and answer. The model never reads
	// it; the report is the result.
	Trail string `json:"trail,omitempty"`
	// Handed is the skill whose text the call answered with in place of
	// running: the first call of a tool with instructions in its thread.
	Handed string `json:"handed,omitempty"`
	// Proposal is the token of a call proposed to the member.
	Proposal string `json:"proposal,omitempty"`
	// Status is the HTTP status a refused call answered, 0 for one that
	// ran: the machine fact behind the refusal's sentence, kept with the
	// row the history reads.
	Status int `json:"status,omitempty"`
}

// StampReadAt gives each of calls without one the time now, so every tool
// result a turn stores carries when it was read.
func StampReadAt(calls []ChatToolCall, now time.Time) []ChatToolCall {
	for i := range calls {
		if calls[i].ReadAt.IsZero() {
			calls[i].ReadAt = now
		}
	}
	return calls
}

// messengerStore is the messenger part's store: its SQL on the base's pool.
type messengerStore struct {
	*storeBase
	*chainStore
}

// EnsureChatTask is project name's chat task for the month of at, filed
// running with budget the first time: a later call that month raises the
// task's budget to budget when the policy's rose, and never lowers it, so
// a fund above the policy stays. An earlier month's task still running
// closes (finished now) as its month ended, so the settlement pass
// settles it and the gateway takes no more of its calls. The projects
// row's created_at is the registration's start.
func (s *messengerStore) EnsureChatTask(ctx context.Context, name, repository string, budget float64, at time.Time) (kernel.Task, error) {
	var registered time.Time
	if err := s.db.QueryRowContext(ctx, `SELECT created_at FROM projects WHERE name = $1`, name).Scan(&registered); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return kernel.Task{}, err
	}
	t := kernel.Task{ID: ChatTaskID(name, registered, at), Kind: KindChat, Status: "running", BudgetEUR: budget, Repository: repository,
		RequiredCapabilities: []string{policy.ClassChat},
		Objective:            "the project agent's chat of " + name + " in " + at.UTC().Format("2006-01"), Source: kernel.SourceChat}
	if err := s.InsertTask(ctx, t, `ON CONFLICT (id) DO UPDATE SET budget_eur = EXCLUDED.budget_eur WHERE tasks.budget_eur < EXCLUDED.budget_eur`); err != nil {
		return kernel.Task{}, err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET status = 'closed', finished_at = now(), closing_reason = 'its month ended'
		WHERE kind = $1 AND repository = $2 AND id <> $3 AND status = 'running'`, KindChat, repository, t.ID); err != nil {
		return kernel.Task{}, err
	}
	got, ok, err := s.Task(ctx, t.ID)
	if err == nil && !ok {
		err = fmt.Errorf("chat task %s not found after its insert", t.ID)
	}
	return got, err
}

// currentConversation is the current conversation of login $2 on
// repository $1: the thread they opened last; with none, one past their
// highest (1 before their first).
const currentConversation = `coalesce(
	(SELECT conversation FROM chat_conversations WHERE repository = $1 AND login = $2 AND current),
	(SELECT max(conversation) + 1 FROM chat_conversations WHERE repository = $1 AND login = $2), 1)`

// CurrentConversation is login's current conversation on repository.
func (s *messengerStore) CurrentConversation(ctx context.Context, repository, login string) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, `SELECT `+currentConversation, repository, login).Scan(&n)
	return n, err
}

// NewConversation makes a new thread login's current one on repository
// and answers its number, one past their highest; started again before a
// message, the empty current thread stays the one.
func (s *messengerStore) NewConversation(ctx context.Context, repository, login string) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	var cur int64
	var inbox bool
	var rows int64
	switch err := tx.QueryRowContext(ctx, `SELECT c.conversation, c.inbox,
		(SELECT count(*) FROM chat_messages m WHERE m.repository = c.repository AND m.login = c.login AND m.conversation = c.conversation)
		FROM chat_conversations c WHERE c.repository = $1 AND c.login = $2 AND c.current`, repository, login).Scan(&cur, &inbox, &rows); {
	case err == nil && !inbox && rows == 0:
		return cur, nil
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return 0, err
	}
	var n int64
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(conversation), 1) + 1 FROM chat_conversations WHERE repository = $1 AND login = $2`,
		repository, login).Scan(&n); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE chat_conversations SET current = false WHERE repository = $1 AND login = $2 AND current`, repository, login); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO chat_conversations (repository, login, conversation, current) VALUES ($1, $2, $3, true)`,
		repository, login, n); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// The states of a thread.
const (
	ThreadActive   = "active"
	ThreadArchived = "archived"
)

// ChatConversation is one thread of a member on a project (roadmap 239):
// its number, title, state, whether it is the member's inbox and their
// current thread, its first and last message's times (the thread's own
// when it has none), its rows, and its unread turns after the member's
// seen marker. Working is the console's: a turn runs on it now. NeedsYou
// and NewRows are the console's too: the settle rule's split of the
// unread turns, the open asks and the rest (the notification-settling
// concept).
type ChatConversation struct {
	// Login is the thread's owner, the member whose conversation number
	// it is; every listing fills it, the project's threads included.
	Login   string `json:"login,omitempty"`
	Number  int64  `json:"number"`
	Title   string `json:"title"`
	State   string `json:"state"`
	Inbox   bool   `json:"inbox,omitempty"`
	Current bool   `json:"current,omitempty"`
	// TaskID is the card the thread is bound to (the card door): a card
	// thread's title is "#"+it, never the naming call's.
	TaskID   string    `json:"task_id,omitempty"`
	FirstAt  time.Time `json:"first_at,omitzero"`
	LastAt   time.Time `json:"last_at,omitzero"`
	Messages int64     `json:"messages"`
	Unread   int64     `json:"unread"`
	Working  bool      `json:"working,omitempty"`
	NeedsYou int64     `json:"needs_you,omitempty"`
	NewRows  int64     `json:"new_rows,omitempty"`
	// WaitsYou is the thread's distinct cards with an open ask or poke
	// row, the tab title's count: what waits for the human now, unlike
	// NeedsYou, which counts the open asks and pokes with choices only.
	WaitsYou int64 `json:"waits_you,omitempty"`
	SeenUpto int64 `json:"-"`
	// ClearedUpto is the member's cleared marker: the console's Clear old
	// swept the rows up to it from view, the record keeps them. Cleared is
	// the console's count of the rows the marker hid on this read.
	ClearedUpto int64 `json:"-"`
	Cleared     int64 `json:"cleared,omitempty"`
	// Unswept counts the rows past the marker, the ones the next Clear old
	// sweeps; the console greys the button at none.
	Unswept int64 `json:"unswept,omitempty"`
	// Summary is the thread's running summary of its rows up to
	// SummaryUpto, which compaction keeps (roadmap 239); "" before the
	// first, and Compactions counts them.
	Summary     string    `json:"summary,omitempty"`
	SummaryUpto int64     `json:"summary_upto,omitempty"`
	SummaryAt   time.Time `json:"-"`
	Compactions int       `json:"compactions,omitempty"`
	// Tokens and CostEUR are the thread's model calls' totals, the
	// console's read of the audit.
	Tokens  int     `json:"tokens,omitempty"`
	CostEUR float64 `json:"cost_eur,omitempty"`
}

// unreadTurn is a row that ends a turn of the agent the member may not have
// read: an agent row of text or with a proposal, a poke, never a queued
// row.
const unreadTurn = `m.role = 'assistant' AND NOT m.queued AND (m.tool_calls IS NULL OR m.tool_calls @? '$[*].proposal')`

// seenUpto is the member's seen marker as every count reads it: a row
// their Clear old swept reads as read.
const seenUpto = `coalesce(greatest(seen.last_seen_message_id, seen.cleared_message_id), 0)`

const conversationSelect = `SELECT c.login, c.conversation, c.title, c.state, c.inbox, c.current, coalesce(c.task_id, ''), c.summary, c.summary_upto, coalesce(c.summary_at, 'epoch'), c.compact_count,
	coalesce(min(m.at), c.created_at), coalesce(max(m.at), c.created_at), count(m.id),
	count(m.id) FILTER (WHERE m.id > ` + seenUpto + ` AND ` + unreadTurn + `),
	` + seenUpto + `, coalesce(seen.cleared_message_id, 0),
	count(m.id) FILTER (WHERE m.id > coalesce(seen.cleared_message_id, 0))
	FROM chat_conversations c
	LEFT JOIN chat_messages m ON m.repository = c.repository AND m.login = c.login AND m.conversation = c.conversation
	LEFT JOIN chat_seen seen ON seen.repository = c.repository AND seen.login = c.login AND seen.conversation = c.conversation
	WHERE c.repository = $1`

// conversationGroup is every conversation query's grouping and order: the
// inbox first, then the threads by their last message, newest first, the
// archived last, each member's threads their own.
const conversationGroup = ` GROUP BY c.login, c.conversation, c.title, c.state, c.inbox, c.current, c.task_id, c.summary, c.summary_upto, c.summary_at, c.compact_count, c.created_at, seen.last_seen_message_id, seen.cleared_message_id
	ORDER BY c.inbox DESC, c.state = 'archived', coalesce(max(m.at), c.created_at) DESC, c.login DESC, c.conversation DESC`

func scanConversation(scan func(...any) error) (ChatConversation, error) {
	var c ChatConversation
	var at time.Time
	err := scan(&c.Login, &c.Number, &c.Title, &c.State, &c.Inbox, &c.Current, &c.TaskID, &c.Summary, &c.SummaryUpto, &at, &c.Compactions, &c.FirstAt, &c.LastAt, &c.Messages, &c.Unread, &c.SeenUpto, &c.ClearedUpto, &c.Unswept)
	if at.After(time.Unix(0, 0)) {
		c.SummaryAt = at
	}
	return c, err
}

// Conversations lists login's threads on repository: the inbox first,
// then the active by their last message, newest first, the archived last.
func (s *messengerStore) Conversations(ctx context.Context, repository, login string) ([]ChatConversation, error) {
	rows, err := s.db.QueryContext(ctx, conversationSelect+` AND c.login = $2`+conversationGroup, repository, login)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatConversation
	for rows.Next() {
		c, err := scanConversation(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ProjectConversations lists every member's threads on repository, each
// named by its owner, the busiest first; there are no private threads.
func (s *messengerStore) ProjectConversations(ctx context.Context, repository string) ([]ChatConversation, error) {
	rows, err := s.db.QueryContext(ctx, conversationSelect+conversationGroup, repository)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatConversation
	for rows.Next() {
		c, err := scanConversation(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Conversation is login's thread n on repository; false for none.
func (s *messengerStore) Conversation(ctx context.Context, repository, login string, n int64) (ChatConversation, bool, error) {
	c, err := scanConversation(s.db.QueryRowContext(ctx, conversationSelect+` AND c.login = $2 AND c.conversation = $3`+conversationGroup, repository, login, n).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return ChatConversation{}, false, nil
	}
	return c, err == nil, err
}

// OpenConversation makes thread n login's current one on repository;
// ErrNotFound for none and for the inbox, which is never current, the
// current thread left as it was.
func (s *messengerStore) OpenConversation(ctx context.Context, repository, login string, n int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	if _, err := tx.ExecContext(ctx, `UPDATE chat_conversations SET current = false WHERE repository = $1 AND login = $2 AND current`, repository, login); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE chat_conversations SET current = true WHERE repository = $1 AND login = $2 AND conversation = $3 AND NOT inbox`, repository, login, n)
	if err != nil {
		return err
	}
	if k, err := res.RowsAffected(); err != nil || k == 0 {
		return cmp.Or(err, kernel.ErrNotFound)
	}
	return tx.Commit()
}

// RenameConversation sets thread n's title; false for no such thread.
func (s *messengerStore) RenameConversation(ctx context.Context, repository, login string, n int64, title string) (bool, error) {
	return s.changeThread(ctx, `title = $4`, `true`, repository, login, n, title)
}

// ModelTitle writes the naming call's title to thread n while its title
// is still derived, the head the thread's first message wrote (roadmap
// 304): a member's rename in between, a card thread's "#task" or the
// inbox's title no longer match, so they win, and the model names a
// thread once. The inbox never takes a model's title. False when the
// title was someone's already.
func (s *messengerStore) ModelTitle(ctx context.Context, repository, login string, n int64, title, derived string) (bool, error) {
	return s.changeThread(ctx, `title = $4`, `title = $5 AND NOT inbox`, repository, login, n, title, derived)
}

// ArchiveConversation archives thread n, or restores it; the inbox stays.
// An archived thread is no one's current. False for no such thread.
func (s *messengerStore) ArchiveConversation(ctx context.Context, repository, login string, n int64, archived bool) (bool, error) {
	if archived {
		return s.changeThread(ctx, `state = 'archived', current = false`, `NOT inbox`, repository, login, n)
	}
	return s.changeThread(ctx, `state = 'active'`, `NOT inbox`, repository, login, n)
}

// changeThread updates thread n SET set WHERE where, its args after the
// thread's three; false when no row matched.
func (s *messengerStore) changeThread(ctx context.Context, set, where, repository, login string, n int64, args ...any) (bool, error) {
	q := `UPDATE chat_conversations SET ` + set + ` WHERE repository = $1 AND login = $2 AND conversation = $3 AND ` + where // #nosec G202 -- set and where are the callers' literals
	res, err := s.db.ExecContext(ctx, q, append([]any{repository, login, n}, args...)...)
	if err != nil {
		return false, err
	}
	k, err := res.RowsAffected()
	return k > 0, err
}

// DeleteConversation hard-deletes login's thread n on repository: its
// messages, its images' rows, its proposals and undos, its seen marker
// and the thread, and answers how many messages went with the ids of
// the images it removed, their objects the caller's to sweep. A chat
// token whose own thread it was has none again, so its next turn makes a
// fresh one rather than reuse the number. The inbox stays: ErrNotFound
// for it, as for no thread.
func (s *messengerStore) DeleteConversation(ctx context.Context, repository, login string, n int64) (int64, []int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	res, err := tx.ExecContext(ctx, `DELETE FROM chat_conversations WHERE repository = $1 AND login = $2 AND conversation = $3 AND NOT inbox`,
		repository, login, n)
	if err != nil {
		return 0, nil, err
	}
	if k, err := res.RowsAffected(); err != nil || k == 0 {
		return 0, nil, cmp.Or(err, kernel.ErrNotFound)
	}
	rows, err := tx.QueryContext(ctx, `DELETE FROM chat_attachments WHERE repository = $1 AND login = $2 AND conversation = $3 RETURNING id`, repository, login, n)
	if err != nil {
		return 0, nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close() // #nosec G104 -- best effort before the failed read returns its own error
			return 0, nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close() // #nosec G104 -- best effort before the failed read returns its own error
		return 0, nil, err
	}
	_ = rows.Close() // #nosec G104 -- the read is exhausted and rows.Err checked; Close repeats it at most
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat_open_questions WHERE repository = $1 AND login = $2 AND conversation = $3`, repository, login, n); err != nil {
		return 0, nil, err
	}
	res, err = tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE repository = $1 AND login = $2 AND conversation = $3`, repository, login, n)
	if err != nil {
		return 0, nil, err
	}
	gone, err := res.RowsAffected()
	if err != nil {
		return 0, nil, err
	}
	for _, q := range []string{`DELETE FROM chat_seen WHERE repository = $1 AND login = $2 AND conversation = $3`,
		`DELETE FROM chat_proposals WHERE repository = $1 AND login = $2 AND conversation = $3`,
		`UPDATE chat_tokens SET conversation = 0 WHERE repository = $1 AND login = $2 AND conversation = $3`} {
		if _, err := tx.ExecContext(ctx, q, repository, login, n); err != nil {
			return 0, nil, err
		}
	}
	return gone, ids, tx.Commit()
}

// AbandonChatMessage withdraws a stored message and its image rows — the
// console's rollback when an image of the message could not be stored —
// and answers the ids of the images it removed, the objects then
// swept the same way.
func (s *messengerStore) AbandonChatMessage(ctx context.Context, repository, login string, conversation, id int64) ([]int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	rows, err := tx.QueryContext(ctx, `DELETE FROM chat_attachments WHERE repository = $1 AND login = $2 AND conversation = $3 AND message_id = $4 RETURNING id`,
		repository, login, conversation, id)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close() // #nosec G104 -- best effort before the failed read returns its own error
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close() // #nosec G104 -- best effort before the failed read returns its own error
		return nil, err
	}
	_ = rows.Close() // #nosec G104 -- the read is exhausted and rows.Err checked; Close repeats it at most
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat_messages WHERE repository = $1 AND login = $2 AND conversation = $3 AND id = $4`,
		repository, login, conversation, id); err != nil {
		return nil, err
	}
	return ids, tx.Commit()
}

// ThreadSummary is one compaction's result (roadmap 239): the summary of
// the thread's rows up to Upto, the alias that wrote it, and the context's
// estimated tokens before and after.
type ThreadSummary struct {
	Text          string
	Model         string
	Upto          int64
	Before, After int
}

// SaveSummary stores compaction s on login's thread n on repository and
// counts it.
func (s *messengerStore) SaveSummary(ctx context.Context, repository, login string, n int64, sum ThreadSummary) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chat_conversations SET summary = $4, summary_model = $5, summary_upto = $6, summary_at = now(),
		compact_count = compact_count + 1, compact_tokens_before = $7, compact_tokens_after = $8
		WHERE repository = $1 AND login = $2 AND conversation = $3`, repository, login, n, sum.Text, sum.Model, sum.Upto, sum.Before, sum.After)
	return err
}

// ThreadTokens is the newest operator call of chat thread thread after
// since as the gateway's audit booked it: its prompt and its answer's
// tokens, which the thread's next prompt starts from; 0 for none.
func (s *messengerStore) ThreadTokens(ctx context.Context, thread string, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT coalesce((SELECT prompt_tokens + output_tokens FROM audit
		WHERE thread = $1 AND kind = $2 AND prompt_tokens > 0 AND ts > $3 ORDER BY ts DESC, id DESC LIMIT 1), 0)`,
		thread, policy.PurposeOperator, since).Scan(&n)
	return n, err
}

// ThreadTotals are chat thread thread's model calls' tokens and modeled
// cost, every purpose's.
func (s *messengerStore) ThreadTotals(ctx context.Context, thread string) (int, float64, error) {
	var tokens int
	var eur float64
	err := s.db.QueryRowContext(ctx, `SELECT coalesce(sum(prompt_tokens + output_tokens), 0)::int, coalesce(sum(call_cost_eur), 0)::float8
		FROM audit WHERE thread = $1`, thread).Scan(&tokens, &eur)
	return tokens, eur, err
}

// MarkSeen moves login's seen marker of thread n on repository to its
// newest row: the thread reads as read.
func (s *messengerStore) MarkSeen(ctx context.Context, repository, login string, n int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chat_seen (repository, login, conversation, last_seen_message_id)
		VALUES ($1, $2, $3, (SELECT coalesce(max(id), 0) FROM chat_messages WHERE repository = $1 AND login = $2 AND conversation = $3))
		ON CONFLICT (repository, login, conversation) DO UPDATE
		SET last_seen_message_id = greatest(chat_seen.last_seen_message_id, excluded.last_seen_message_id)`, repository, login, n)
	return err
}

// MarkCleared moves login's cleared marker of thread n on repository to
// its newest row: the console's Clear old sweeps the thread's old rows
// from the member's view, the record keeps them. An open ask never leaves
// with the sweep; the console's read keeps it whatever the marker says.
func (s *messengerStore) MarkCleared(ctx context.Context, repository, login string, n int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO chat_seen (repository, login, conversation, last_seen_message_id, cleared_message_id)
		VALUES ($1, $2, $3, (SELECT coalesce(max(id), 0) FROM chat_messages WHERE repository = $1 AND login = $2 AND conversation = $3),
			(SELECT coalesce(max(id), 0) FROM chat_messages WHERE repository = $1 AND login = $2 AND conversation = $3))
		ON CONFLICT (repository, login, conversation) DO UPDATE
		SET cleared_message_id = greatest(chat_seen.cleared_message_id, excluded.cleared_message_id)`, repository, login, n)
	return err
}

// InboxTitle is the inbox thread's title until the member renames it.
const InboxTitle = "Inbox"

// EnsureInbox is login's inbox thread on repository, created the first
// time one past their highest: the one thread the agent and factoryd
// speak in uninvited (roadmap 239). It never becomes their current one:
// a current thread with no row yet gets its row first, so the inbox never
// takes its number.
func (s *messengerStore) EnsureInbox(ctx context.Context, repository, login string) (int64, error) {
	return ensureInbox(ctx, s.db, repository, login)
}

// sqlRunner is a database or a transaction.
type sqlRunner interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func ensureInbox(ctx context.Context, db sqlRunner, repository, login string) (int64, error) {
	if _, err := db.ExecContext(ctx, `INSERT INTO chat_conversations (repository, login, conversation, current)
		SELECT $1, $2, `+currentConversation+`, true
		WHERE NOT EXISTS (SELECT 1 FROM chat_conversations WHERE repository = $1 AND login = $2 AND (current OR inbox))
		ON CONFLICT DO NOTHING`, repository, login); err != nil {
		return 0, err
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO chat_conversations (repository, login, conversation, title, inbox)
		SELECT $1, $2, coalesce(max(conversation), 0) + 1, $3, true FROM chat_conversations WHERE repository = $1 AND login = $2
		ON CONFLICT (repository, login) WHERE inbox DO NOTHING`, repository, login, InboxTitle); err != nil {
		return 0, err
	}
	var n int64
	err := db.QueryRowContext(ctx, `SELECT conversation FROM chat_conversations WHERE repository = $1 AND login = $2 AND inbox`,
		repository, login).Scan(&n)
	return n, err
}

// cardThreadOf answers the login and conversation of repository's thread
// bound to card taskID, if it has one.
func cardThreadOf(ctx context.Context, db sqlRunner, repository, taskID string) (string, int64, bool, error) {
	var login string
	var n int64
	err := db.QueryRowContext(ctx, `SELECT login, conversation FROM chat_conversations
		WHERE repository = $1 AND task_id = $2`, repository, taskID).Scan(&login, &n)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	return login, n, true, nil
}

// CardThreadFor answers the login and conversation of repository's thread
// bound to card taskID, if it has one.
func (s *messengerStore) CardThreadFor(ctx context.Context, repository, taskID string) (string, int64, bool, error) {
	return cardThreadOf(ctx, s.db, repository, taskID)
}

// CardThread is a card's bound thread: the member whose thread it is and
// its conversation number.
type CardThread struct {
	Login        string
	Conversation int64
}

// CardThreads is CardThreadFor over many cards at once: one query for the
// project's bindings. A card with no thread gets no entry.
func (s *messengerStore) CardThreads(ctx context.Context, repository string, ids []string) (map[string]CardThread, error) {
	out := map[string]CardThread{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT task_id, login, conversation FROM chat_conversations
		WHERE repository = $1 AND task_id = ANY($2)`, repository, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var c CardThread
		if err := rows.Scan(&id, &c.Login, &c.Conversation); err != nil {
			return nil, err
		}
		out[id] = c
	}
	return out, rows.Err()
}

// EnsureCardThread answers the conversation bound to repository's card
// taskID, making it for login when the card has none: the first caller
// binds the thread, titled #taskID, and every later caller, whoever they
// are, gets the same one (the card door).
func (s *messengerStore) EnsureCardThread(ctx context.Context, repository, login, taskID string) (int64, error) {
	for i := 0; i < 3; i++ {
		// another racing maker can eat this number; a card bound meanwhile
		// answers below
		if _, err := s.db.ExecContext(ctx, `INSERT INTO chat_conversations (repository, login, conversation, title, task_id)
			SELECT $1, $2, coalesce(max(conversation), 0) + 1, $3, $4 FROM chat_conversations WHERE repository = $1 AND login = $2
			ON CONFLICT DO NOTHING`, repository, login, "#"+taskID, taskID); err != nil {
			return 0, err
		}
		_, n, ok, err := cardThreadOf(ctx, s.db, repository, taskID)
		switch {
		case err != nil:
			return 0, err
		case ok:
			return n, nil
		}
	}
	return 0, fmt.Errorf("the thread of card %s on %s lost every race to be made", taskID, repository)
}

// ThreadTitle is a thread's title as it stands until the naming call
// lands (roadmap 304): the first message's words on one line, at most 80
// characters. insertChatMessage writes it for the thread's first row and
// the console's naming call hands it back, so the store can tell the
// model's write apart from a member's rename.
func ThreadTitle(content string) string {
	return textutil.Truncate(strings.Join(strings.Fields(content), " "), 80)
}

// OpenQuestionMax is the most characters of a human's message the thread's
// open question keeps.
const OpenQuestionMax = 400

// OpenedQuestion is the open question m opens, "" for none: a human's
// message that Asks, on one line.
func OpenedQuestion(m ChatMessage) string {
	if m.Role != "user" || m.Kind != "" || !m.Asks {
		return ""
	}
	return textutil.Truncate(strings.Join(strings.Fields(m.Content), " "), OpenQuestionMax)
}

// ChatOpenQuestion is the thread's open question, the last human message
// that asked one and that no reply has answered, and whether a reply has
// already passed it once (carried), which the next turn's prompt carries.
func (s *messengerStore) ChatOpenQuestion(ctx context.Context, repository, login string, conversation int64) (string, bool, error) {
	var question string
	var carried bool
	err := s.db.QueryRowContext(ctx, `SELECT question, carried FROM chat_open_questions
		WHERE repository = $1 AND login = $2 AND conversation = $3`, repository, login, conversation).Scan(&question, &carried)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return question, carried, err
}

// PutChatQuestion stores the thread's open question and its carried
// state; an empty question removes it.
func (s *messengerStore) PutChatQuestion(ctx context.Context, repository, login string, conversation int64, question string, carried bool) error {
	if question == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM chat_open_questions
			WHERE repository = $1 AND login = $2 AND conversation = $3`, repository, login, conversation)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO chat_open_questions (repository, login, conversation, question, carried)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (repository, login, conversation) DO UPDATE SET question = excluded.question, carried = excluded.carried`,
		repository, login, conversation, question, carried)
	return err
}

// ChatWatch is a member's stored subscription on a card: the card's
// moves wake the watching thread (the timers concept).
type ChatWatch struct {
	Repository   string
	Login        string
	Conversation int64
	TaskID       string
}

// ChatTimer is a stored one-shot timer: the Waker wakes its thread with
// its note when it comes due and the row is gone, so a rearm is a new
// row. TaskID binds it to a card, whose end takes it with the watch, and
// a thread holds one timer per card. WaitsFor is what the timer waits
// for, one of TimerWaits.
type ChatTimer struct {
	ID           int64
	Repository   string
	Login        string
	Conversation int64
	DueAt        time.Time
	Note         string
	TaskID       string
	WaitsFor     string
	// AskOpen says the thread holds an open ask (AskOpen) as the read of
	// the due timers found it.
	AskOpen bool
}

// What a timer waits for: its time alone, or the human's answer to its
// thread's open ask.
const (
	WaitsTime  = "time"
	WaitsHuman = "human"
)

// TimerWaits are the values of ChatTimer.WaitsFor: the set_timer tool's
// schema offers them, and chat_timers.waits_for's check holds them.
var TimerWaits = []string{WaitsTime, WaitsHuman}

// wakeCapped is the refusal of an add past a project's cap of watches
// and timers: it names the count, so the tool's answer carries it.
func wakeCapped(n int) error {
	return fmt.Errorf("%w: it holds %d of %d, end one first", ErrChatWakeCap, n, WakeTimersMax)
}

// WatchTakenError names the member whose watch already holds a card:
// one watch per card, a second member's row would wake nobody new.
type WatchTakenError struct{ Login string }

func (e *WatchTakenError) Error() string {
	return fmt.Sprintf("%s already watches this card", e.Login)
}

// AddChatWatch stores login's watch of taskID on the thread
// conversation, the row it already has for the card when there is one.
// A card another member watches is refused with the watcher named.
func (s *messengerStore) AddChatWatch(ctx context.Context, repository, login string, conversation int64, taskID string) error {
	var other string
	err := s.db.QueryRowContext(ctx, `SELECT login FROM chat_watches
		WHERE repository = $1 AND task_id = $2 AND login <> $3 LIMIT 1`,
		repository, taskID, login).Scan(&other)
	if err == nil {
		return &WatchTakenError{Login: other}
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// a watch the member already holds replaces itself, so it never meets
	// the cap
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM chat_watches WHERE repository = $1)
		+ (SELECT count(*) FROM chat_timers WHERE repository = $1)
		- count(*) FROM chat_watches WHERE repository = $1 AND login = $2 AND task_id = $3`,
		repository, login, taskID).Scan(&n); err != nil {
		return err
	}
	if n >= WakeTimersMax {
		return wakeCapped(n)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO chat_watches (repository, login, conversation, task_id)
		VALUES ($1, $2, $3, $4) ON CONFLICT (repository, login, task_id) DO UPDATE SET conversation = excluded.conversation`,
		repository, login, conversation, taskID)
	return err
}

// RemoveChatWatch ends login's watch of taskID and says whether there
// was one.
func (s *messengerStore) RemoveChatWatch(ctx context.Context, repository, login, taskID string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM chat_watches WHERE repository = $1 AND login = $2 AND task_id = $3`,
		repository, login, taskID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// AddChatTimer stores a one-shot timer that wakes the thread
// conversation with its note at due, waiting for waitsFor, one of
// TimerWaits: the column's check refuses any other value. A timer with a
// taskID is bound to that card and replaces the thread's timer on the
// card in place (the unique index chat_timers_thread_card), whose note it
// answers as replaced. The replaced timer's slot is
// inside the cap.
func (s *messengerStore) AddChatTimer(ctx context.Context, repository, login string, conversation int64, due time.Time, note, taskID, waitsFor string) (replaced string, err error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM chat_watches WHERE repository = $1)
		+ (SELECT count(*) FROM chat_timers WHERE repository = $1)
		- (SELECT count(*) FROM chat_timers WHERE repository = $1 AND login = $2 AND conversation = $3 AND task_id = $4)`,
		repository, login, conversation, taskID).Scan(&n); err != nil {
		return "", err
	}
	if n >= WakeTimersMax {
		return "", wakeCapped(n)
	}
	err = s.db.QueryRowContext(ctx, `WITH old AS (
			SELECT note FROM chat_timers WHERE repository = $1 AND login = $2 AND conversation = $3 AND task_id = $6
		), added AS (
			INSERT INTO chat_timers (repository, login, conversation, due_at, note, task_id, waits_for)
			VALUES ($1, $2, $3, $4, $5, nullif($6, ''), $7)
			ON CONFLICT (repository, login, conversation, task_id) DO UPDATE
			SET due_at = EXCLUDED.due_at, note = EXCLUDED.note, waits_for = EXCLUDED.waits_for, created_at = now()
		)
		SELECT coalesce((SELECT note FROM old), '')`, repository, login, conversation, due, note, taskID, waitsFor).Scan(&replaced)
	return replaced, err
}

// DueChatTimers answers repository's timers due by now, the oldest
// first, each with whether its thread holds an open ask (ChatTimer
// .AskOpen, askClosedSQL in SQL), which a timer that waits for the human
// reads.
func (s *messengerStore) DueChatTimers(ctx context.Context, repository string, now time.Time) ([]ChatTimer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, t.repository, t.login, t.conversation, t.due_at, t.note, coalesce(t.task_id, ''), t.waits_for,
		EXISTS (SELECT 1 FROM chat_messages m WHERE m.repository = t.repository AND m.login = t.login
			AND m.conversation = t.conversation AND m.kind = 'ask' AND NOT `+askClosedSQL+`)
		FROM chat_timers t WHERE t.repository = $1 AND t.due_at <= $2 ORDER BY t.due_at, t.id`, repository, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ts []ChatTimer
	for rows.Next() {
		var t ChatTimer
		if err := rows.Scan(&t.ID, &t.Repository, &t.Login, &t.Conversation, &t.DueAt, &t.Note, &t.TaskID, &t.WaitsFor, &t.AskOpen); err != nil {
			return nil, err
		}
		ts = append(ts, t)
	}
	return ts, rows.Err()
}

// DeleteChatTimer takes repository's timer id, the fired row.
func (s *messengerStore) DeleteChatTimer(ctx context.Context, repository string, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM chat_timers WHERE repository = $1 AND id = $2`, repository, id)
	return err
}

// ChatWatchesFor answers repository's watches of taskID's card, the
// oldest first.
func (s *messengerStore) ChatWatchesFor(ctx context.Context, repository, taskID string) ([]ChatWatch, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT repository, login, conversation, task_id
		FROM chat_watches WHERE repository = $1 AND task_id = $2 ORDER BY id`, repository, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ws []ChatWatch
	for rows.Next() {
		var w ChatWatch
		if err := rows.Scan(&w.Repository, &w.Login, &w.Conversation, &w.TaskID); err != nil {
			return nil, err
		}
		ws = append(ws, w)
	}
	return ws, rows.Err()
}

// DeleteChatWatchesOfTask ends every watch of taskID's card on
// repository and takes the timers bound to the card with them.
func (s *messengerStore) DeleteChatWatchesOfTask(ctx context.Context, repository, taskID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM chat_watches WHERE repository = $1 AND task_id = $2`, repository, taskID); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM chat_timers WHERE repository = $1 AND task_id = $2`, repository, taskID)
	return err
}

// AddChatMessage appends m to login's thread m.Conversation on
// repository, their current one for 0, and answers its id; the thread's
// row is made with its first message's title when it has none, the
// member's current one when they have none.
func (s *messengerStore) AddChatMessage(ctx context.Context, repository, login string, m ChatMessage) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	id, err := insertChatMessage(ctx, tx, repository, login, m)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// insertChatMessage inserts m through tx as AddChatMessage stores it. It
// refuses a birth kind BirthKinds lacks: every chat row passes here.
func insertChatMessage(ctx context.Context, tx sqlRunner, repository, login string, m ChatMessage) (int64, error) {
	if m.BirthKind != "" && !slices.Contains(BirthKinds(), m.BirthKind) {
		return 0, fmt.Errorf("a chat row of birth kind %q is refused: BirthKinds lists no such kind, add it there", m.BirthKind)
	}
	calls := any(nil)
	if len(m.ToolCalls) > 0 {
		b, err := json.Marshal(StampReadAt(m.ToolCalls, time.Now()))
		if err != nil {
			return 0, err
		}
		calls = b
	}
	choices := any(nil)
	if len(m.Choices) > 0 {
		b, err := json.Marshal(m.Choices)
		if err != nil {
			return 0, err
		}
		choices = b
	}
	conv := m.Conversation
	if conv <= 0 {
		if err := tx.QueryRowContext(ctx, `SELECT `+currentConversation, repository, login).Scan(&conv); err != nil {
			return 0, err
		}
	}
	title := ""
	if m.Role == "user" || m.Kind != "" {
		title = ThreadTitle(m.Content)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO chat_conversations (repository, login, conversation, title, current, last_turn_at)
		VALUES ($1, $2, $3, $4, NOT EXISTS (SELECT 1 FROM chat_conversations WHERE repository = $1 AND login = $2 AND current), now())
		ON CONFLICT (repository, login, conversation) DO UPDATE SET last_turn_at = now(),
			title = CASE WHEN chat_conversations.title = '' THEN excluded.title ELSE chat_conversations.title END`,
		repository, login, conv, title); err != nil {
		return 0, err
	}
	var id int64
	cards := any(nil)
	if len(m.Cards) > 0 {
		b, err := json.Marshal(m.Cards)
		if err != nil {
			return 0, err
		}
		cards = b
	}
	err := tx.QueryRowContext(ctx, `INSERT INTO chat_messages (repository, login, role, content, tool_calls, conversation, kind, choices, decider, task_id, queued, birth_kind, proposal, cut, token, moments, cards, presses)
		VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7, $8::jsonb, $9, $10, $11, $12, $13, $14, $15, $16::jsonb, $17::jsonb, $18) RETURNING id`,
		repository, login, m.Role, m.Content, calls, conv, m.Kind, choices, m.Decider, m.TaskID, m.Queued, m.BirthKind, m.Proposal, m.Cut, m.Token, MomentsJSON(m.Moments), cards, m.Presses).Scan(&id)
	if err != nil {
		return 0, err
	}
	// a human message that asks a question opens the thread's open
	// question, whatever stood there before (card #1345); the console's
	// turn end carries it and clears it
	if m.Role == "user" && m.Kind == "" {
		if q := OpenedQuestion(m); q != "" {
			if _, err := tx.ExecContext(ctx, `INSERT INTO chat_open_questions (repository, login, conversation, question, carried)
				VALUES ($1, $2, $3, $4, false)
				ON CONFLICT (repository, login, conversation) DO UPDATE SET question = excluded.question, carried = false`,
				repository, login, conv, q); err != nil {
				return 0, err
			}
		}
	}
	return id, nil
}

// StartQueued lands queued row id in its place: the row takes the next
// id, after every row of the turns before it, and is queued no longer.
// The row's pending delivery rows follow it to the landing id, so a
// notification born mid-turn still names a row the console shows. It
// answers the landed row's new id, 0 when another turn already landed
// it.
func (s *messengerStore) StartQueued(ctx context.Context, repository, login string, id int64) (int64, error) {
	var landed int64
	err := s.db.QueryRowContext(ctx, `WITH landed AS (
		UPDATE chat_messages SET id = nextval(pg_get_serial_sequence('chat_messages', 'id')), queued = false, at = now()
		WHERE id = $1 AND repository = $2 AND login = $3 AND queued RETURNING id),
		moved AS (
		UPDATE notify_deliveries SET message_id = (SELECT id FROM landed) WHERE message_id = $1)
		SELECT coalesce(max(id), 0) FROM landed`, id, repository, login).Scan(&landed)
	return landed, err
}

// RequeueChatMessage puts landed row id back to the queue a turn that
// read it and failed left: the retry turn reads it first.
func (s *messengerStore) RequeueChatMessage(ctx context.Context, repository, login string, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE chat_messages SET queued = true WHERE id = $1 AND repository = $2 AND login = $3 AND NOT queued`,
		id, repository, login)
	return err
}

// ChatMessages are the newest limit messages of login's conversation on
// repository, oldest first: the current one for conversation 0.
func (s *messengerStore) ChatMessages(ctx context.Context, repository, login string, conversation int64, limit int) ([]ChatMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+chatMessageColumns+` FROM (
		SELECT * FROM chat_messages WHERE repository = $1 AND login = $2 AND conversation = coalesce(nullif($3::bigint, 0), `+currentConversation+`)
		ORDER BY id DESC LIMIT $4) newest ORDER BY id`,
		repository, login, conversation, limit)
	if err != nil {
		return nil, err
	}
	return scanChatMessages(rows)
}

// ChatRequestsBefore are the rows of login's thread conversation on
// repository before row before, oldest first, that may still ask the
// human: an ask AskOpen leaves open, an escalation or a question's poke
// about a card, a poke with choices no press or words of the human
// followed. A view of the newest rows reads them too, so every request
// the thread list counts stays in view.
func (s *messengerStore) ChatRequestsBefore(ctx context.Context, repository, login string, conversation, before int64) ([]ChatMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+chatMessageColumns+` FROM chat_messages m
		WHERE m.repository = $1 AND m.login = $2 AND m.conversation = $3 AND m.id < $4 AND (
			m.kind = 'ask' AND NOT `+askClosedSQL+`
			OR m.kind = $5 AND m.task_id <> ''
			OR m.kind = $6 AND m.task_id <> '' AND m.birth_kind = $7
			OR m.kind = $6 AND m.task_id <> '' AND m.choices IS NOT NULL AND NOT EXISTS (SELECT 1 FROM chat_messages u
				WHERE u.repository = m.repository AND u.login = m.login AND u.conversation = m.conversation AND u.id > m.id
					AND `+answersSQL+`))
		ORDER BY m.id`,
		repository, login, conversation, before, MessageEscalation, MessagePoke, kernel.EventQuestionAsked)
	if err != nil {
		return nil, err
	}
	return scanChatMessages(rows)
}

// ChatMessagesAfter is login's thread conversation on repository from
// the row after id after on, oldest first, at most limit rows: a reader
// behind by more than limit pages forward.
func (s *messengerStore) ChatMessagesAfter(ctx context.Context, repository, login string, conversation, after int64, limit int) ([]ChatMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+chatMessageColumns+` FROM chat_messages
		WHERE repository = $1 AND login = $2 AND conversation = $3 AND id > $4 ORDER BY id LIMIT $5`,
		repository, login, conversation, after, limit)
	if err != nil {
		return nil, err
	}
	return scanChatMessages(rows)
}

const chatMessageColumns = `id, role, content, tool_calls, at, conversation, kind, choices, decider, task_id, repeats, queued, birth_kind, proposal, cut, token, moments, cards, presses`

func scanChatMessages(rows *sql.Rows) ([]ChatMessage, error) {
	defer rows.Close()
	var out []ChatMessage
	for rows.Next() {
		var m ChatMessage
		var calls, choices, moments, cards []byte
		if err := rows.Scan(&m.ID, &m.Role, &m.Content, &calls, &m.At, &m.Conversation, &m.Kind, &choices, &m.Decider, &m.TaskID, &m.Repeats, &m.Queued, &m.BirthKind, &m.Proposal, &m.Cut, &m.Token, &moments, &cards, &m.Presses); err != nil {
			return nil, err
		}
		if len(cards) > 0 {
			if err := json.Unmarshal(cards, &m.Cards); err != nil {
				return nil, err
			}
		}
		if len(moments) > 0 {
			if err := json.Unmarshal(moments, &m.Moments); err != nil {
				return nil, err
			}
		}
		if len(calls) > 0 {
			if err := json.Unmarshal(calls, &m.ToolCalls); err != nil {
				return nil, err
			}
			// a row stored before read_at was written reads back with the
			// message's own time, so no result is ever undated
			StampReadAt(m.ToolCalls, m.At)
		}
		if len(choices) > 0 {
			if err := json.Unmarshal(choices, &m.Choices); err != nil {
				return nil, err
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// AddChatAttachment stores a, its MessageID and Conversation already set,
// and answers it with its id. The bytes stay in the object store; this is
// the meta row.
func (s *messengerStore) AddChatAttachment(ctx context.Context, repository, login string, a ChatAttachment) (ChatAttachment, error) {
	if err := s.db.QueryRowContext(ctx, `INSERT INTO chat_attachments (repository, login, conversation, message_id, name, file_name, content_type, bytes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id, created_at`,
		repository, login, a.Conversation, a.MessageID, a.Name, a.FileName, a.ContentType, a.Bytes).Scan(&a.ID, &a.At); err != nil {
		return ChatAttachment{}, err
	}
	return a, nil
}

// ChatAttachments are login's conversation's images on repository,
// oldest first, laid under their message rows at read.
func (s *messengerStore) ChatAttachments(ctx context.Context, repository, login string, conversation int64) ([]ChatAttachment, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, conversation, message_id, name, file_name, content_type, bytes, created_at
		FROM chat_attachments WHERE repository = $1 AND login = $2 AND conversation = $3 ORDER BY id`, repository, login, conversation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatAttachment
	for rows.Next() {
		var a ChatAttachment
		if err := rows.Scan(&a.ID, &a.Conversation, &a.MessageID, &a.Name, &a.FileName, &a.ContentType, &a.Bytes, &a.At); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ChatAttachmentByID is id's image row on repository — a row of any
// member's thread, as threads are project-visible — ok false when no
// such row is the project's.
func (s *messengerStore) ChatAttachmentByID(ctx context.Context, repository string, id int64) (ChatAttachment, bool, error) {
	var a ChatAttachment
	err := s.db.QueryRowContext(ctx, `SELECT id, conversation, message_id, name, file_name, content_type, bytes, created_at
		FROM chat_attachments WHERE repository = $1 AND id = $2`, repository, id).
		Scan(&a.ID, &a.Conversation, &a.MessageID, &a.Name, &a.FileName, &a.ContentType, &a.Bytes, &a.At)
	if errors.Is(err, sql.ErrNoRows) {
		return ChatAttachment{}, false, nil
	}
	if err != nil {
		return ChatAttachment{}, false, err
	}
	return a, true, nil
}

// ChatAsk is an escalation, poke or ask row as the settle rule reads it
// outside its thread: the row; for a poke with choices or an ask Pressed,
// the time of the human's first press or words after it in its thread, a
// user row no event wrote; for an ask Superseded, the time of the next
// ask in its thread. Zero times for none.
type ChatAsk struct {
	ChatMessage
	Pressed, Superseded time.Time
}

// ChatAsks are login's escalation and poke rows about a card on
// repository, every thread's, oldest first, with their choices: the rows
// whose state the settle rule derives at read (the notification-settling
// concept). The chat's asks are OpenChatAsks'.
func (s *messengerStore) ChatAsks(ctx context.Context, repository, login string) ([]ChatAsk, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.id, m.at, m.conversation, m.task_id, m.birth_kind, m.kind, m.content, m.choices,
		CASE WHEN m.kind = $4 AND m.choices IS NOT NULL THEN (SELECT u.at FROM chat_messages u
			WHERE u.repository = m.repository AND u.login = m.login AND u.conversation = m.conversation AND u.id > m.id
				AND `+answersSQL+` ORDER BY u.id LIMIT 1) END
		FROM chat_messages m WHERE m.repository = $1 AND m.login = $2 AND m.kind IN ($3, $4) AND m.task_id <> '' ORDER BY m.id`,
		repository, login, MessageEscalation, MessagePoke)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatAsk
	for rows.Next() {
		var a ChatAsk
		var choices []byte
		var pressed sql.NullTime
		if err := rows.Scan(&a.ID, &a.At, &a.Conversation, &a.TaskID, &a.BirthKind, &a.Kind, &a.Content, &choices, &pressed); err != nil {
			return nil, err
		}
		if len(choices) > 0 {
			if err := json.Unmarshal(choices, &a.Choices); err != nil {
				return nil, err
			}
		}
		a.Pressed = pressed.Time
		out = append(out, a)
	}
	return out, rows.Err()
}

// answersSQL is Answers' rule in SQL: row u is the human's typed words or
// their press of row m.
const answersSQL = `u.role = 'user' AND u.birth_kind = '' AND u.presses IN (0, m.id)`

// askClosedSQL is AskCloser's rule on ask row m in SQL: a later row of its
// thread that answers it (answersSQL), or a later ask.
const askClosedSQL = `EXISTS (SELECT 1 FROM chat_messages u
	WHERE u.repository = m.repository AND u.login = m.login AND u.conversation = m.conversation AND u.id > m.id
		AND (` + answersSQL + ` OR u.kind = 'ask'))`

// OpenChatAsks are login's ask rows on repository that stand open
// (AskOpen), every thread's, oldest first.
func (s *messengerStore) OpenChatAsks(ctx context.Context, repository, login string) ([]ChatMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT m.id, m.at, m.conversation, m.content, m.proposal FROM chat_messages m
		WHERE m.repository = $1 AND m.login = $2 AND m.kind = 'ask' AND NOT `+askClosedSQL+` ORDER BY m.id`, repository, login)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatMessage
	for rows.Next() {
		m := ChatMessage{Role: "assistant", Kind: MessageAsk}
		if err := rows.Scan(&m.ID, &m.At, &m.Conversation, &m.Content, &m.Proposal); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ChatAskByID is ask row id as ChatAsk.Settle reads it: the human's first
// press or words after it (Pressed) and the next ask (Superseded), each in
// its thread; false for no ask row id.
func (s *messengerStore) ChatAskByID(ctx context.Context, id int64) (ChatAsk, bool, error) {
	a := ChatAsk{ChatMessage: ChatMessage{ID: id, Role: "assistant", Kind: MessageAsk}}
	var pressed, superseded sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT m.at, m.conversation, m.content,
		(SELECT u.at FROM chat_messages u WHERE u.repository = m.repository AND u.login = m.login AND u.conversation = m.conversation
			AND u.id > m.id AND `+answersSQL+` ORDER BY u.id LIMIT 1),
		(SELECT u.at FROM chat_messages u WHERE u.repository = m.repository AND u.login = m.login AND u.conversation = m.conversation
			AND u.id > m.id AND u.kind = 'ask' ORDER BY u.id LIMIT 1)
		FROM chat_messages m WHERE m.id = $1 AND m.kind = 'ask'`, id).Scan(&a.At, &a.Conversation, &a.Content, &pressed, &superseded)
	if errors.Is(err, sql.ErrNoRows) {
		return ChatAsk{}, false, nil
	}
	if err != nil {
		return ChatAsk{}, false, err
	}
	a.Pressed, a.Superseded = pressed.Time, superseded.Time
	return a, true, nil
}

// BudgetStoppedThreads are repository's threads, the archived aside,
// whose newest row is the chat budget's stop (MessageBudget of birth kind
// EventChatBudgetSpent), the turns a fund resumes: each one's owner and
// number.
func (s *messengerStore) BudgetStoppedThreads(ctx context.Context, repository string) ([]ChatConversation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT n.login, n.conversation FROM (
			SELECT DISTINCT ON (login, conversation) login, conversation, kind, birth_kind FROM chat_messages
			WHERE repository = $1 ORDER BY login, conversation, id DESC) n
		JOIN chat_conversations c ON c.repository = $1 AND c.login = n.login AND c.conversation = n.conversation
		WHERE n.kind = $2 AND n.birth_kind = $3 AND c.state <> $4 ORDER BY n.login, n.conversation`,
		repository, MessageBudget, kernel.EventChatBudgetSpent, ThreadArchived)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatConversation
	for rows.Next() {
		var c ChatConversation
		if err := rows.Scan(&c.Login, &c.Number); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ErrNoAsk says a card has no ask row in the chat: nothing waits on a
// person there for an analysis to enrich.
var ErrNoAsk = errors.New("the card asks nothing")

// AskSettledError says the question an analysis targeted is settled
// already: Word the settling event's reason word, By its actor.
type AskSettledError struct{ Word, By string }

func (e *AskSettledError) Error() string {
	if e.By != "" {
		return fmt.Sprintf("the ask is %s by %s", e.Word, e.By)
	}
	return "the ask is " + e.Word
}

// AskUnshownError says the card's open question holds no case, so no face
// shows an analysis of it.
type AskUnshownError struct{}

func (e *AskUnshownError) Error() string { return "no case shows the question" }

// AttachAnalysis records what the chat agent found about the card's open
// ask (the main agent concept): e, the analysis_attached row on the spine
// with its repository, actor, via and detail, the store adding the card
// and the findings. The card's face shows the newest one beside its ask
// (CaseDesk), and no inbox row repeats it. The ask is the card's newest
// open question asked, a monitor's ask aside (a request's ask is its
// case's face); of a plan's newest open revision, its oldest open
// question, else its confirmation, as its card shows them; none open, the
// newest ask there is refuses as AskSettledError with its state, a card
// without an ask as ErrNoAsk. The row names the ask's case by its id; a
// question whose row names no case refuses as AskUnshownError.
func (s *messengerStore) AttachAnalysis(ctx context.Context, taskID, found, recommendation string, e kernel.Event) error {
	t, ok, err := s.Task(ctx, taskID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNoAsk
	}
	events, err := s.TaskEvents(ctx, taskID, 500)
	if err != nil {
		return err
	}
	pending, err := s.ApprovalRequests(ctx, "pending")
	if err != nil {
		return err
	}
	var ask, newest, plan *kernel.Event
	var newestState PokeSettle
	revision := func(e *kernel.Event) int { n, _ := toInt(e.Detail["revision"]); return n }
	for i := range events { // newest first
		e := &events[i]
		if e.Kind != kernel.EventQuestionAsked || e.Detail["case_kind"] == string(CaseMonitorFlag) {
			// a monitor's ask sits beside the card's own and is answered
			// by its case's number: the analysis is the card's own ask's
			continue
		}
		if revision(e) > 0 && e.Detail["case_kind"] == nil {
			// the planner's row: its case climbs, and its face's row asks
			continue
		}
		// the question is its own birth among the events: it settles
		// nothing. A criteria or merge case's face waits on its request
		st := SettleOf(ChatMessage{Kind: MessageEscalation, BirthKind: kernel.EventQuestionAsked, At: e.At},
			events, t.Status, ApprovalWaits(pending, taskID))
		if newest == nil {
			newest, newestState = e, st
		}
		if !st.Open {
			continue
		}
		if revision(e) > 0 && (plan == nil || revision(e) == revision(plan)) {
			// the card opens on the revision's first open question, the
			// oldest, and shows its confirmation last
			plan = cmp.Or(plan, e)
			if e.Detail["kind"] != QuestionConfirmation {
				ask = e
			}
			continue
		}
		ask = cmp.Or(ask, plan, e)
		break
	}
	ask = cmp.Or(ask, plan)
	if ask == nil {
		if newest == nil {
			return ErrNoAsk
		}
		return &AskSettledError{Word: newestState.Word, By: newestState.By}
	}
	ref := ask.Detail["case_id"]
	if ref == nil {
		return &AskUnshownError{}
	}
	e.Detail = maps.Clone(e.Detail)
	if e.Detail == nil {
		e.Detail = map[string]any{}
	}
	e.Detail["found"], e.Detail["source"], e.Detail["case_id"] = found, "agent", ref
	if recommendation != "" {
		e.Detail["recommendation"] = recommendation
	}
	e.TaskID, e.IssueNumber, e.Kind = taskID, t.IssueNumber, kernel.EventAnalysisAttached
	_, err = s.Record(ctx, e)
	return err
}

// ProposalState is a proposal's state as GET /chat answers it: pending
// while unused and unexpired, used once taken, expired otherwise, with
// the row's pool change as its safe preview while it holds one.
type ProposalState struct {
	Token string `json:"token"`
	State string `json:"state"`
	// Pool is the row's captured pool change as the member reads it —
	// the display fields alone, never the capture's source. A preview
	// rides every state of its row, pending, used or expired, and only
	// the owner's rows answer one.
	Pool *PoolPreview `json:"pool,omitempty"`
}

// ProposalStates is the state of each of tokens, login's proposals on
// repository, at now, in their order; a token with no such row is expired.
func (s *messengerStore) ProposalStates(ctx context.Context, repository, login string, tokens []string, now time.Time) ([]ProposalState, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT token, used_at, expires_at, pool FROM chat_proposals
		WHERE kind = 'proposal' AND repository = $1 AND login = $2 AND token = ANY($3)`, repository, login, tokens)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := map[string]ProposalState{}
	for rows.Next() {
		var token string
		var usedAt sql.NullTime
		var expiresAt time.Time
		var pool []byte
		if err := rows.Scan(&token, &usedAt, &expiresAt, &pool); err != nil {
			return nil, err
		}
		state := ProposalState{Token: token}
		switch {
		case usedAt.Valid:
			state.State = "used"
		case expiresAt.Before(now):
			state.State = "expired"
		default:
			state.State = "pending"
		}
		if capture, err := poolOf(pool); err == nil {
			state.Pool = capture.Preview()
		}
		found[token] = state
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]ProposalState, len(tokens))
	for i, t := range tokens {
		state, ok := found[t]
		if !ok {
			state = ProposalState{Token: t, State: "expired"}
		}
		out[i] = state
	}
	return out, nil
}

// ProjectSpend is a project's ledger spend in one UTC month: EUR is the
// project cap's count, from the project's newest reset in the month
// (Reset, nil without one), ChatEUR the part of it its chat tasks
// booked, and AllEUR the month's whole. Hit says the gateway refused a
// call at the project's month cap since its count started.
type ProjectSpend struct {
	EUR, ChatEUR, AllEUR float64
	Hit                  bool
	Reset                *policy.CapReset
}

// ProjectMonthSpend is repository's spend over the ledger in the UTC month
// of at, as the gateway's project headroom counts it.
func (s *messengerStore) ProjectMonthSpend(ctx context.Context, repository string, at time.Time) (ProjectSpend, error) {
	var p ProjectSpend
	r := policy.CapReset{Cap: policy.CapProject, Repository: repository}
	counted := policy.CountedSQL(policy.CapProject, "$1", "$2::timestamptz", "t.finished_at")
	err := s.db.QueryRowContext(ctx, `SELECT s.eur, s.chat, s.whole,
		EXISTS (SELECT 1 FROM audit a JOIN tasks r ON r.id = a.task_id
			WHERE a.decision = $4 AND r.repository = $1 AND a.ts >= `+policy.CapCountStartSQL(policy.CapProject, "$1", "$2::timestamptz")+`),
		COALESCE(n.id, 0), COALESCE(n.at, 'epoch'), COALESCE(n.login, ''), COALESCE(n.before_eur, 0)
		FROM (SELECT COALESCE(sum(l.eur) FILTER (WHERE `+counted+`), 0)::float8 AS eur,
				COALESCE(sum(l.eur) FILTER (WHERE t.kind = $3 AND `+counted+`), 0)::float8 AS chat,
				COALESCE(sum(l.eur), 0)::float8 AS whole
			FROM ledger l JOIN tasks t ON t.id = l.task_id
			WHERE t.repository = $1 AND l.day >= date_trunc('month', $2::timestamptz AT TIME ZONE 'UTC')::date
			AND l.day < (date_trunc('month', $2::timestamptz AT TIME ZONE 'UTC') + interval '1 month')::date) s
		LEFT JOIN LATERAL (`+policy.NewestResetSQL(policy.CapProject, "$1", "$2::timestamptz")+`) n ON true`,
		repository, at, KindChat, policy.RefusedProjectCap).Scan(&p.EUR, &p.ChatEUR, &p.AllEUR, &p.Hit, &r.ID, &r.At, &r.Login, &r.BeforeEUR)
	if err != nil {
		return ProjectSpend{}, err
	}
	if r.ID != 0 {
		p.Reset = &r
	}
	return p, nil
}

// TaskSpendSince is task id's ledger spend booked at or after since.
func (s *messengerStore) TaskSpendSince(ctx context.Context, id string, since time.Time) (float64, error) {
	var eur float64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(sum(eur), 0)::float8 FROM ledger WHERE task_id = $1 AND created_at >= $2`,
		id, since).Scan(&eur)
	return eur, err
}

// ChatProposal is a proposal of the project agent waiting for its
// member's Do it (kind proposal), an applied action's undo (kind undo),
// or an ask's bound action (kind ask): tool with args, bound to the
// member and the project until it expires. Description is a proposal's
// line for the member, or the name of the tool whose action an undo
// undoes.
type ChatProposal struct {
	Token, Kind, Repository, Login, Tool string
	Args                                 json.RawMessage
	Description                          string
	// ExpiresAt is zero for an ask's binding, which lives as long as its
	// ask stands open: until a press takes it.
	ExpiresAt time.Time
	// Conversation is the thread that raised it, where its Do it's or its
	// undo's row lands (roadmap 239); 0: the member's current one.
	Conversation int64
	// Choice is the ask binding's choice: the one of the ask row's
	// choices whose press runs Tool, as the ask tool bound it.
	Choice string
	// Pool is the pool change a set_pool row captured, a proposal's or
	// an ask binding's: what the row itself holds, so the member's Do
	// it — the amount the one thing it may correct — or their one
	// press of the bound choice writes the operation, the reason and
	// the baseline the offer read, not ones a request names. nil for
	// every other row and a row stored before the pool carried
	// captures.
	Pool *PoolCapture
}

// PoolCapture is the pool change a set_pool offer carries, a proposal's
// or an ask binding's: the action, the suggested amount and the reason
// of the call, with the blob sha of the project file and the pool in
// cents the offer read — the baseline the member's Do it or bound press
// writes against and a correction's amount is judged with.
type PoolCapture struct {
	Action string  `json:"action"`
	Reason string  `json:"reason"`
	Source string  `json:"source"`
	From   int64   `json:"from"`
	EUR    float64 `json:"eur"`
}

// poolOf is the row's stored pool capture, nil for none.
func poolOf(b []byte) (*PoolCapture, error) {
	if b == nil {
		return nil, nil
	}
	var p PoolCapture
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// poolActions are the two pool changes a capture holds, the words the
// proposal's own tool names.
const (
	poolActionSet   = "set"
	poolActionTopUp = "top_up"
)

// PoolPreview is a pool capture's safe display projection, the read-only
// half the member reads beside a proposal: the action, the suggested
// replacement (a set) or increment (a top-up) in EUR, the allowance the
// capture read, the ceiling the change would stand at and the reason,
// fixed at the capture. Derived, never stored, it exposes those five
// alone — never the capture's source blob, file content or anything
// else the row keeps to itself.
type PoolPreview struct {
	Action  string  `json:"action"`
	EUR     float64 `json:"eur"`
	FromEUR float64 `json:"from_eur"`
	ToEUR   float64 `json:"to_eur"`
	Reason  string  `json:"reason"`
}

// Preview is the capture as the display fields above, whole cents end
// to end: the suggested amount is checked exact as cents and of its
// action's sign before it is read back, and a top-up's ceiling is the
// captured allowance plus it with the sum checked to fit. A capture
// that fails a check — one no proposal's capture writes — previews nil
// rather than rounded, wrapped or nonsensical money.
func (p *PoolCapture) Preview() *PoolPreview {
	if p == nil || (p.Action != poolActionSet && p.Action != poolActionTopUp) ||
		math.IsNaN(p.EUR) || math.IsInf(p.EUR, 0) ||
		(p.Action == poolActionSet && p.EUR < 0) || (p.Action == poolActionTopUp && p.EUR <= 0) {
		return nil
	}
	cents := Cents(p.EUR)
	if float64(cents)/100 != p.EUR {
		return nil
	}
	to := cents
	if p.Action == poolActionTopUp {
		if cents > math.MaxInt64-p.From {
			return nil
		}
		to = p.From + cents
	}
	return &PoolPreview{Action: p.Action, EUR: float64(cents) / 100,
		FromEUR: float64(p.From) / 100, ToEUR: float64(to) / 100, Reason: p.Reason}
}

// TakeProposal's refusals.
var (
	ErrNoProposal     = errors.New("no such proposal or undo")
	ErrUsedProposal   = errors.New("the proposal or undo is used")
	ErrOthersProposal = errors.New("the proposal or undo is another human's")
)

// ErrProposalExpiry refuses a row whose expiry does not fit its kind: an
// ask's binding has none, as it lives as long as its ask stands open, and
// a proposal or an undo has one.
var ErrProposalExpiry = errors.New("an ask's binding has no expiry, and a proposal or an undo has one")

// PutProposal stores p, its expiry NULL for an ask's binding.
func (s *messengerStore) PutProposal(ctx context.Context, p ChatProposal) error {
	if (p.Kind == "ask") != p.ExpiresAt.IsZero() {
		return ErrProposalExpiry
	}
	var pool []byte
	if p.Pool != nil {
		b, err := json.Marshal(p.Pool)
		if err != nil {
			return err
		}
		pool = b
	}
	expires := sql.NullTime{Time: p.ExpiresAt, Valid: !p.ExpiresAt.IsZero()}
	_, err := s.db.ExecContext(ctx, `INSERT INTO chat_proposals (token, kind, repository, login, tool, args, description, expires_at, conversation, choice, pool)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8, $9, $10, $11::jsonb)`,
		p.Token, p.Kind, p.Repository, p.Login, p.Tool, []byte(p.Args), p.Description, expires, p.Conversation, p.Choice, pool)
	return err
}

// TakeProposal uses token of kind for login on repository at now, once:
// the row unused and unexpired, marked used. ErrOthersProposal for such a
// row of another login, which stays unused; ErrUsedProposal for one
// already used, ErrNoProposal for none.
func (s *messengerStore) TakeProposal(ctx context.Context, kind, token, repository, login string, now time.Time) (ChatProposal, error) {
	p := ChatProposal{Token: token, Kind: kind, Repository: repository, Login: login}
	var args, pool []byte
	var expires sql.NullTime
	err := s.db.QueryRowContext(ctx, `UPDATE chat_proposals SET used_at = $4
		WHERE token = $1 AND repository = $2 AND login = $3 AND used_at IS NULL AND (expires_at IS NULL OR expires_at >= $4) AND kind = $5
		RETURNING tool, args, description, expires_at, conversation, choice, pool`, token, repository, login, now, kind).
		Scan(&p.Tool, &args, &p.Description, &expires, &p.Conversation, &p.Choice, &pool)
	switch {
	case err == nil:
		p.Args, p.ExpiresAt = args, expires.Time
		p.Pool, err = poolOf(pool)
		if err != nil {
			return ChatProposal{}, err
		}
		return p, nil
	case !errors.Is(err, sql.ErrNoRows):
		return ChatProposal{}, err
	}
	var used, others bool
	if err := s.db.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM chat_proposals WHERE token = $1 AND repository = $2 AND used_at IS NULL AND (expires_at IS NULL OR expires_at >= $3) AND kind = $4),
		EXISTS (SELECT 1 FROM chat_proposals WHERE token = $1 AND repository = $2 AND used_at IS NOT NULL AND kind = $4)`, token, repository, now, kind).Scan(&others, &used); err != nil {
		return ChatProposal{}, err
	}
	switch {
	case others:
		return ChatProposal{}, ErrOthersProposal
	case used:
		return ChatProposal{}, ErrUsedProposal
	}
	return ChatProposal{}, ErrNoProposal
}

// ReadProposal is token's row of kind for login on repository at now,
// nothing spent: the stored proposal a correction is judged against
// before its token is taken. ErrOthersProposal for another login's row,
// which stays unused; ErrUsedProposal for one used, ErrNoProposal for
// none, an expired one or another kind's.
func (s *messengerStore) ReadProposal(ctx context.Context, kind, token, repository, login string, now time.Time) (ChatProposal, error) {
	p := ChatProposal{Token: token, Kind: kind, Repository: repository}
	var args, pool []byte
	var rowLogin string
	var expires, used sql.NullTime
	err := s.db.QueryRowContext(ctx, `SELECT tool, args, description, login, expires_at, used_at, conversation, choice, pool FROM chat_proposals
		WHERE token = $1 AND repository = $2 AND kind = $3`, token, repository, kind).
		Scan(&p.Tool, &args, &p.Description, &rowLogin, &expires, &used, &p.Conversation, &p.Choice, &pool)
	switch {
	case err == nil:
	case errors.Is(err, sql.ErrNoRows):
		return ChatProposal{}, ErrNoProposal
	default:
		return ChatProposal{}, err
	}
	switch {
	case rowLogin != login:
		return ChatProposal{}, ErrOthersProposal
	case used.Valid:
		return ChatProposal{}, ErrUsedProposal
	case expires.Valid && expires.Time.Before(now):
		return ChatProposal{}, ErrNoProposal
	}
	p.Login, p.Args, p.ExpiresAt = rowLogin, args, expires.Time
	if p.Pool, err = poolOf(pool); err != nil {
		return ChatProposal{}, err
	}
	return p, nil
}

// LiveAskBinds are the bindings of login's open asks (AskOpen) in
// conversation on repository at now, oldest first: the ask-kind proposals
// no press took yet, each with its tool and the choice whose press runs
// it. A binding lives as long as its ask stands open. One that the rule
// before it stored with an expiry lives no longer than that. The tool
// park of a bound ask reads here.
func (s *messengerStore) LiveAskBinds(ctx context.Context, repository, login string, conversation int64, now time.Time) ([]ChatProposal, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT p.token, p.login, p.tool, p.description, p.choice, p.conversation FROM chat_proposals p
		JOIN chat_messages m ON m.proposal = p.token AND m.kind = 'ask' AND m.repository = p.repository AND m.login = p.login AND m.conversation = p.conversation
		WHERE p.repository = $1 AND p.login = $2 AND p.conversation = $3 AND p.kind = 'ask' AND p.used_at IS NULL
			AND (p.expires_at IS NULL OR p.expires_at >= $4) AND NOT `+askClosedSQL+` ORDER BY p.created_at, p.token`, repository, login, conversation, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChatProposal
	for rows.Next() {
		var p ChatProposal
		if err := rows.Scan(&p.Token, &p.Login, &p.Tool, &p.Description, &p.Choice, &p.Conversation); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PurgeProposals deletes the rows expired before before, but a used
// proposal, which stays so the conversation reads it used, and the
// bindings of closed asks (AskOpen), and answers how many. The binding of
// an open ask stays.
func (s *messengerStore) PurgeProposals(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM chat_proposals WHERE expires_at < $1 AND (used_at IS NULL OR kind = 'undo')
		OR kind = 'ask' AND token IN (SELECT m.proposal FROM chat_messages m WHERE m.kind = 'ask' AND m.proposal <> '' AND `+askClosedSQL+`)`, before)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// DropHumanTimers takes the timers of login's thread conversation that
// wait for the human: a human's row that starts the thread's turn is the
// wake they stood for, so none of them fires a second turn.
func (s *messengerStore) DropHumanTimers(ctx context.Context, repository, login string, conversation int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM chat_timers WHERE repository = $1 AND login = $2 AND conversation = $3 AND waits_for = $4`,
		repository, login, conversation, WaitsHuman)
	return err
}
