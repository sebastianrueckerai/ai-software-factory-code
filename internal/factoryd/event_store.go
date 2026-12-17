package factoryd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// Events is the event spine: one function records every event, whatever
// the input. The console holds it as a port like the other stores;
// factoryd's Timeline writes a row beside each timeline line. A nil
// recorder records nothing and lists none.
type Events interface {
	// Record inserts e and returns its id, or 0 and no error when e
	// names an answer comment already recorded for its task.
	Record(ctx context.Context, e kernel.Event) (int64, error)
	// ProjectEvents lists repository's events newest first: those with an
	// id above after (0 = every event), at most limit, the pulse's own
	// (historical) kinds aside.
	ProjectEvents(ctx context.Context, repository string, after int64, limit int) ([]kernel.Event, error)
	// TaskEvents lists task id's events newest first, at most limit.
	TaskEvents(ctx context.Context, id string, limit int) ([]kernel.Event, error)
	// TaskEventsOfKind lists task id's events of kind newest first, at
	// most limit, however many events of other kinds follow them.
	TaskEventsOfKind(ctx context.Context, id, kind string, limit int) ([]kernel.Event, error)
	// TaskEventsFor is TaskEvents over many cards at once, keyed by task
	// id. A card with no event gets no entry.
	TaskEventsFor(ctx context.Context, ids []string, limit int) (map[string][]kernel.Event, error)
	// NewestTaskEvents are the newest event of each of tasks, keyed by task
	// id: what the board's cards read their failure and stale ring from. A
	// task with no event gets no entry.
	NewestTaskEvents(ctx context.Context, tasks []string) (map[string]kernel.Event, error)
	// ClosedAsks lists the cards of tasks whose newest ask or answer is the
	// factory's withdrawal of an ask with a reason, keyed by task id.
	ClosedAsks(ctx context.Context, tasks []string) (map[string]ClosedAsk, error)
}

func (s *storeBase) Record(ctx context.Context, e kernel.Event) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	e, inserted, err := s.InsertEventTx(ctx, tx, e)
	if err != nil || !inserted {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	s.Publish(e)
	return e.ID, nil
}

// Publish hands e to the event bus once its row is committed; a store
// with no bus (SetBus) publishes nothing.
func (s *storeBase) Publish(e kernel.Event) {
	if s.bus != nil {
		s.bus.Publish(e)
	}
}

// rowQuerier is the one-row query of a database or a transaction.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// InsertEventTx writes e as a row of tx, and the cases it opens, appends
// to or ends (casesFromEvent); inserted is false for the row a conflict
// dropped, which touches no case.
func (s *storeBase) InsertEventTx(ctx context.Context, tx *sql.Tx, e kernel.Event) (_ kernel.Event, inserted bool, _ error) {
	if e.Repository == "" || e.Kind == "" {
		return e, false, errors.New("event: repository and kind are required")
	}
	if e.Kind == kernel.EventPlanClosed && e.TaskID != "" {
		// the plan's task row serializes its closers: one plan_closed row
		var stands bool
		if _, err := tx.ExecContext(ctx, `SELECT 1 FROM tasks WHERE id = $1 FOR UPDATE`, e.TaskID); err != nil {
			return e, false, err
		}
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE task_id = $1 AND kind = $2)`, e.TaskID, kernel.EventPlanClosed).Scan(&stands); err != nil || stands {
			return e, false, err
		}
	}
	detail := any(nil)
	if e.Detail != nil {
		b, err := json.Marshal(e.Detail)
		if err != nil {
			return e, false, err
		}
		detail = b
	}
	// a second row naming an identity another row already holds — the
	// answer comment of 20261011170500_events_grant_once.sql, the
	// IdentityKey of the metrics-identity migration — conflicts and
	// drops; every unique index on events is such an identity
	err := tx.QueryRowContext(ctx,
		`INSERT INTO events (at, repository, task_id, issue_number, kind, actor, via, detail, identity_key)
		 VALUES (COALESCE($1, now()), $2, NULLIF($3, ''), NULLIF($4, 0), $5, $6, $7, $8::jsonb, NULLIF($9, ''))
		 ON CONFLICT DO NOTHING
		 RETURNING id, at`,
		nullTime(e.At), e.Repository, e.TaskID, e.IssueNumber, e.Kind, e.Actor, e.Via, detail, e.IdentityKey).Scan(&e.ID, &e.At)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return e, false, nil
	case err != nil:
		return e, false, err
	}
	if err := s.casesFromEvent(ctx, tx, e); err != nil {
		return e, false, err
	}
	return e, true, nil
}

// nullTime is t, or SQL NULL for the zero time.
func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// EventColumns are the columns of an events row a query returns for
// QueryEvents, in its order.
const EventColumns = `id, at, repository, COALESCE(task_id, ''), COALESCE(issue_number, 0), kind, actor, via, detail`

func scanEvent(scan func(dest ...any) error) (kernel.Event, error) {
	var e kernel.Event
	var detail []byte
	if err := scan(&e.ID, &e.At, &e.Repository, &e.TaskID, &e.IssueNumber, &e.Kind, &e.Actor, &e.Via, &detail); err != nil {
		return kernel.Event{}, err
	}
	if len(detail) > 0 {
		if err := json.Unmarshal(detail, &e.Detail); err != nil {
			return kernel.Event{}, err
		}
	}
	return e, nil
}

func (s *storeBase) ProjectEvents(ctx context.Context, repository string, after int64, limit int) ([]kernel.Event, error) {
	return s.QueryEvents(ctx, `SELECT `+EventColumns+` FROM events WHERE repository = $1 AND id > $2
		AND kind NOT IN ('`+kernel.EventPulse+`', '`+kernel.EventPulseComputing+`') ORDER BY id DESC LIMIT $3`,
		repository, after, limit)
}

// Filing is the console's card_filed row of an issue as the intake reads
// it: By, the human a chat filing was made for, Unchecked, a brief that
// filed on its writer's last try with its refusals standing, and Chat,
// the project agent wrote the card's text, whoever confirmed it.
type Filing struct {
	By        string
	Unchecked bool
	Chat      bool
}

// FiledFor is the console's card_filed row of repository's issue.
func (s *storeBase) FiledFor(ctx context.Context, repository string, issue int64) (Filing, bool, error) {
	var f Filing
	err := s.db.QueryRowContext(ctx, `SELECT actor, COALESCE((detail->>'brief_unchecked')::boolean, false), via = $4 FROM events
		WHERE repository = $1 AND issue_number = $2 AND kind = $3 ORDER BY id LIMIT 1`,
		repository, issue, kernel.EventCardFiled, kernel.ViaChat).Scan(&f.By, &f.Unchecked, &f.Chat)
	if errors.Is(err, sql.ErrNoRows) {
		return Filing{}, false, nil
	}
	return f, err == nil, err
}

// MarkChatFiled gives the card of repository's issue its chat filing's
// marks, when the issue's card_filed row is a chat filing's: the card is
// the project agent's, unchecked as the row says, and its why line the
// filing's own, why, in place of the one a human's issue takes from its
// text, and the row's code memory, the project agent's reads, becomes the
// card's. The console records its row after it posts the issue, so the
// intake may make the card first; both call it once the card or the row
// is theirs, and whichever comes second marks the card.
func (s *storeBase) MarkChatFiled(ctx context.Context, repository string, issue int64, why string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET chat_filed = true, brief_unchecked = f.unchecked, why = $5
		FROM (SELECT via, COALESCE((detail->>'brief_unchecked')::boolean, false) AS unchecked FROM events
			WHERE repository = $1 AND issue_number = $2 AND kind = $3 ORDER BY id LIMIT 1) f
		WHERE f.via = $4 AND tasks.repository = $1 AND tasks.issue_number = $2 AND NOT tasks.chat_filed`,
		repository, issue, kernel.EventCardFiled, kernel.ViaChat, why)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO code_memories (task_id, memory)
		SELECT tasks.id, jsonb_build_object('directories', '[]'::jsonb, 'conventions', '[]'::jsonb, 'check', '', 'memory', f.memory)
		FROM tasks, (SELECT via, detail->'memory' AS memory FROM events
			WHERE repository = $1 AND issue_number = $2 AND kind = $3 ORDER BY id LIMIT 1) f
		WHERE f.via = $4 AND jsonb_typeof(f.memory) = 'array' AND tasks.repository = $1 AND tasks.issue_number = $2
		ON CONFLICT (task_id) DO NOTHING`, repository, issue, kernel.EventCardFiled, kernel.ViaChat)
	return err
}

func (s *storeBase) TaskEvents(ctx context.Context, id string, limit int) ([]kernel.Event, error) {
	return s.QueryEvents(ctx, `SELECT `+EventColumns+` FROM events WHERE task_id = $1 ORDER BY id DESC LIMIT $2`, id, limit)
}

// TaskEventsOfKind is task id's events of kind newest first, at most limit.
func (s *storeBase) TaskEventsOfKind(ctx context.Context, id, kind string, limit int) ([]kernel.Event, error) {
	return s.QueryEvents(ctx, `SELECT `+EventColumns+` FROM events WHERE task_id = $1 AND kind = $2 ORDER BY id DESC LIMIT $3`, id, kind, limit)
}

// TaskEventsFor is TaskEvents over many cards at once, keyed by task id:
// one query, each card its own newest-first rows under its own limit. A
// card with no event gets no entry.
func (s *storeBase) TaskEventsFor(ctx context.Context, ids []string, limit int) (map[string][]kernel.Event, error) {
	out := map[string][]kernel.Event{}
	if len(ids) == 0 {
		return out, nil
	}
	// each card's newest rows off the (task_id, id) index, not its whole
	// history
	rows, err := s.db.QueryContext(ctx, `SELECT `+EventColumns+` FROM unnest($1::text[]) AS card(task),
		LATERAL (SELECT * FROM events WHERE task_id = card.task ORDER BY id DESC LIMIT $2) newest
		ORDER BY task_id, id DESC`, ids, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		e, err := scanEvent(rows.Scan)
		if err != nil {
			return nil, err
		}
		out[e.TaskID] = append(out[e.TaskID], e)
	}
	return out, rows.Err()
}

// FiledPR reads project name's last project_filed event: the infra pull
// request the console last filed the project with; false for none.
func (s *storeBase) FiledPR(ctx context.Context, name string) (int64, bool, error) {
	var pr int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE((detail->>'pr')::bigint, 0) FROM events WHERE repository = $1 AND kind = $2
		ORDER BY id DESC LIMIT 1`, name+"/"+name, kernel.EventProjectFiled).Scan(&pr)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return pr, err == nil && pr > 0, err
}

// QueryEvents runs query, which returns EventColumns, and scans its rows.
func (s *storeBase) QueryEvents(ctx context.Context, query string, args ...any) ([]kernel.Event, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []kernel.Event
	for rows.Next() {
		e, err := scanEvent(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *storeBase) NewestTaskEvents(ctx context.Context, tasks []string) (map[string]kernel.Event, error) {
	out := map[string]kernel.Event{}
	if len(tasks) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT ON (task_id) `+EventColumns+` FROM events WHERE task_id = ANY($1) ORDER BY task_id, id DESC`, tasks)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		e, err := scanEvent(rows.Scan)
		if err != nil {
			return nil, err
		}
		out[e.TaskID] = e
	}
	return out, rows.Err()
}

// A ClosedAsk is the factory's close of a card's ask at the human: when it
// closed it, its reason, the moments the reason names and how many distinct
// statuses the card's task_status rows have named since.
type ClosedAsk struct {
	At       time.Time
	Reason   string
	Moments  kernel.Moments
	Statuses int
}

// ClosedAsks is read as the Events interface says: a card is in the map
// when its newest question_asked or settling event is a question_withdrawn
// by factoryd with a reason.
func (s *storeBase) ClosedAsks(ctx context.Context, tasks []string) (map[string]ClosedAsk, error) {
	out := map[string]ClosedAsk{}
	if len(tasks) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT t.id, w.at, w.detail,
		(SELECT count(DISTINCT s.detail->>'status') FROM events s WHERE s.task_id = t.id AND s.kind = $4 AND s.id > w.id)
		FROM unnest($1::text[]) AS t(id)
		CROSS JOIN LATERAL (SELECT id, at, kind, actor, detail FROM events
			WHERE task_id = t.id AND kind = ANY($2) ORDER BY id DESC LIMIT 1) w
		WHERE w.kind = $3 AND w.actor = $5 AND COALESCE(w.detail->>'reason', '') <> ''`,
		tasks, append([]string{kernel.EventQuestionAsked}, AnswerKinds...), kernel.EventQuestionWithdrawn, kernel.EventTaskStatus, kernel.FactoryDecider)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var c ClosedAsk
		var raw []byte
		if err := rows.Scan(&id, &c.At, &raw, &c.Statuses); err != nil {
			return nil, err
		}
		var detail map[string]any
		if err := json.Unmarshal(raw, &detail); err != nil {
			return nil, err
		}
		c.Reason, _ = detail["reason"].(string)
		c.Moments = cases.MomentsOf(detail)
		out[id] = c
	}
	return out, rows.Err()
}

// SessionsStartedSince counts the session_started rows of every card after
// since.
func (s *storeBase) SessionsStartedSince(ctx context.Context, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE kind = $1 AND at > $2`, kernel.EventSessionStarted, since).Scan(&n)
	return n, err
}

// eventRecorder is the Timeline's sink: the store that turns factoryd's own
// events into rows beside their timeline lines. A nil recorder records
// nothing, so a Timeline without one keeps writing only timeline lines.
type eventRecorder interface {
	Record(ctx context.Context, e kernel.Event) (int64, error)
}

// AnswerKinds are the events that settle an escalation: an answer on any
// venue, or factoryd's withdrawal of the question. The first one after
// the escalation wins.
var AnswerKinds = []string{kernel.EventQuestionAnswered, kernel.EventSessionGranted, kernel.EventMergeApproved, kernel.EventMergeDenied,
	kernel.EventPlanChangesRequested, kernel.EventCardClosed, kernel.EventQuestionWithdrawn, kernel.EventPlanClosed}
