package factoryd

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"slices"
	"time"
)

// The messengers (roadmap 145): a member connects Telegram or Discord once
// and sets a level per project; the poke writer copies each inbox row their
// level passes into the outbox, and the sender carries it to the venue as
// one line with a link to the card (the plan of 2026-10-14).

// The venues a chat connects on.
const (
	VenueTelegram = "telegram"
	VenueDiscord  = "discord"
)

// The notification levels: off pages nothing, needs-you the asks, all the
// asks and the informs.
const (
	LevelOff      = "off"
	LevelNeedsYou = "needs-you"
	LevelAll      = "all"
)

// MessengerLink is one connected chat: venue, its address (the Telegram
// chat or the Discord DM channel) and the member it belongs to.
type MessengerLink struct {
	ID        int64
	Login     string
	Venue     string
	Address   string
	VenueUser string
	CreatedAt time.Time
}

// codeLife is how long a connect code lives.
const codeLife = 10 * time.Minute

// IssueMessengerCode makes sebastian's one-time connect code: 128 random
// bits in base64url, stored as its hash, one live code per login.
func (s *messengerStore) IssueMessengerCode(ctx context.Context, login string) (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	code := base64.RawURLEncoding.EncodeToString(raw)
	_, err := s.db.ExecContext(ctx, `DELETE FROM messenger_codes WHERE login = $1`, login)
	if err != nil {
		return "", err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO messenger_codes (code_hash, login, expires_at) VALUES ($1, $2, now() + $3)`,
		CodeHash(code), login, codeLife)
	return code, err
}

// CodeHash is the code's stored form.
func CodeHash(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// ConsumeMessengerCode binds venue's chat address to the member whose code
// this is, with their venue user id, and answers their login; false for a
// code that is missing, used or expired. The bind replaces the member's
// earlier link on the venue and steals the address from another member.
func (s *messengerStore) ConsumeMessengerCode(ctx context.Context, code, venue, address, venueUser string) (string, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	var login string
	err = tx.QueryRowContext(ctx, `DELETE FROM messenger_codes WHERE code_hash = $1 AND expires_at > now() RETURNING login`,
		CodeHash(code)).Scan(&login)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, err
	}
	if err := bindLink(ctx, tx, login, venue, address, venueUser); err != nil {
		return "", false, err
	}
	return login, true, tx.Commit()
}

// BindMessenger binds venue's chat address to login, with their venue
// user id, the way a consumed code does.
func (s *messengerStore) BindMessenger(ctx context.Context, login, venue, address, venueUser string) error {
	return bindLink(ctx, s.db, login, venue, address, venueUser)
}

// execer is what *sql.DB and *sql.Tx share; the caller owns the
// transaction, if any.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// bindLink replaces login's link on venue and steals the address from
// another member.
func bindLink(ctx context.Context, ex execer, login, venue, address, venueUser string) error {
	if _, err := ex.ExecContext(ctx, `DELETE FROM messenger_links WHERE venue = $1 AND address = $2`, venue, address); err != nil {
		return err
	}
	_, err := ex.ExecContext(ctx, `INSERT INTO messenger_links (login, venue, address, venue_user) VALUES ($1, $2, $3, $4)
		ON CONFLICT (login, venue) DO UPDATE SET address = excluded.address, venue_user = excluded.venue_user, created_at = now()`,
		login, venue, address, venueUser)
	return err
}

// MessengerLinks are the member's connected chats.
func (s *messengerStore) MessengerLinks(ctx context.Context, login string) ([]MessengerLink, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, login, venue, address, venue_user, created_at FROM messenger_links WHERE login = $1 ORDER BY venue`, login)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MessengerLink
	for rows.Next() {
		var l MessengerLink
		if err := rows.Scan(&l.ID, &l.Login, &l.Venue, &l.Address, &l.VenueUser, &l.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// MessengerLinkOf is the link bound to venue's chat address, if one is.
func (s *messengerStore) MessengerLinkOf(ctx context.Context, venue, address string) (MessengerLink, bool, error) {
	var l MessengerLink
	err := s.db.QueryRowContext(ctx, `SELECT id, login, venue, address, venue_user, created_at FROM messenger_links WHERE venue = $1 AND address = $2`,
		venue, address).Scan(&l.ID, &l.Login, &l.Venue, &l.Address, &l.VenueUser, &l.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return l, false, nil
	}
	if err != nil {
		return l, false, err
	}
	return l, true, nil
}

// UnlinkMessenger drops the member's link on venue (a disconnect).
func (s *messengerStore) UnlinkMessenger(ctx context.Context, login, venue string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM messenger_links WHERE login = $1 AND venue = $2`, login, venue)
	return err
}

// SetNotifyLevel stores the member's level for a project.
func (s *messengerStore) SetNotifyLevel(ctx context.Context, login, repository, level string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO notify_levels (login, repository, level) VALUES ($1, $2, $3)
		ON CONFLICT (login, repository) DO UPDATE SET level = excluded.level`, login, repository, level)
	return err
}

// NotifyLevelsOf are the member's explicit level rows, by repository.
func (s *messengerStore) NotifyLevelsOf(ctx context.Context, login string) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT repository, level FROM notify_levels WHERE login = $1`, login)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var repo, level string
		if err := rows.Scan(&repo, &level); err != nil {
			return nil, err
		}
		out[repo] = level
	}
	return out, rows.Err()
}

// DeleteNotifyLevel drops the member's level row for a project (a lost
// read).
func (s *messengerStore) DeleteNotifyLevel(ctx context.Context, login, repository string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM notify_levels WHERE login = $1 AND repository = $2`, login, repository)
	return err
}

// PokeRecipients are a poke's recipients on repository: base plus every
// member whose explicit level row (needs-you or all) joins them. A member
// of base keeps their rows whatever their level.
func (s *messengerStore) PokeRecipients(ctx context.Context, repository string, base []string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT login FROM notify_levels WHERE repository = $1 AND level IN ($2, $3)
		AND login <> ALL($4) ORDER BY login`, repository, LevelNeedsYou, LevelAll, base)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	joined := slices.Clone(base)
	for rows.Next() {
		var login string
		if err := rows.Scan(&login); err != nil {
			return nil, err
		}
		joined = append(joined, login)
	}
	return joined, rows.Err()
}

// rowOf is one human's inbox row that a write queues the messenger copy
// of: ID 0 for a repeat, which sends nothing new.
type rowOf struct {
	Login string
	ID    int64
}

// queueDeliveries writes one pending outbox row per connection whose
// human's effective level passes plan's row level, inside the poke's
// transaction, so a notification is never lost between the event and the
// send. The explicit level row wins; without one the derived default is
// needs-you inside plan's notify list, off outside it.
func queueDeliveries(ctx context.Context, tx *sql.Tx, repository string, to []rowOf, plan PokeDelivery) error {
	if plan.RowLevel == "" || !plan.On {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT l.id, l.login, v.level FROM messenger_links l
		LEFT JOIN notify_levels v ON v.login = l.login AND v.repository = $1`, repository)
	if err != nil {
		return err
	}
	defer rows.Close()
	links, explicit := map[string][]int64{}, map[string]string{}
	for rows.Next() {
		var id int64
		var login string
		var level sql.NullString
		if err := rows.Scan(&id, &login, &level); err != nil {
			return err
		}
		links[login] = append(links[login], id)
		if level.Valid {
			explicit[login] = level.String
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	row := levelRank(plan.RowLevel)
	for _, r := range to {
		login := r.Login
		if r.ID == 0 {
			continue
		}
		member := explicit[login]
		if member == "" {
			member = LevelOff
			if slices.Contains(plan.Derived, login) {
				member = LevelNeedsYou
			}
		}
		if levelRank(member) < row {
			continue
		}
		for _, link := range links[login] {
			if _, err := tx.ExecContext(ctx, `INSERT INTO notify_deliveries (message_id, link_id) VALUES ($1, $2)`, r.ID, link); err != nil {
				return err
			}
		}
	}
	return nil
}

// AddAsk appends the chat's ask row m to login's thread m.Conversation on
// repository as AddChatMessage does, and queues its messenger copy to
// login under plan (AskPlan) in the same write, so a notification is never
// lost between the ask and the send. A repeat sends nothing: when m
// supersedes an open ask with the same question and choices, that ask's
// copies stand for m (askRepeat). It answers the row's id.
func (s *messengerStore) AddAsk(ctx context.Context, repository, login string, m ChatMessage, plan PokeDelivery) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	id, err := insertChatMessage(ctx, tx, repository, login, m)
	if err != nil {
		return 0, err
	}
	repeated, err := askRepeat(ctx, tx, repository, login, m.Conversation, id)
	if err != nil {
		return 0, err
	}
	if !repeated {
		if err := queueDeliveries(ctx, tx, repository, []rowOf{{login, id}}, plan); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

// askRepeat moves the messenger copies of the ask that ask row id
// supersedes onto id, when that ask stood open and says the same question
// with the same choices, and reports whether one moved. A copy pending or
// sent then stands for the new ask: the sender edits it when the new ask
// closes. A failed copy stays with its row.
func askRepeat(ctx context.Context, tx *sql.Tx, repository, login string, conversation, id int64) (bool, error) {
	res, err := tx.ExecContext(ctx, `UPDATE notify_deliveries d SET message_id = $4
		FROM chat_messages n, (SELECT id, repository, login, conversation, content, choices FROM chat_messages WHERE repository = $1 AND login = $2 AND conversation = $3 AND id < $4
			AND kind = 'ask' ORDER BY id DESC LIMIT 1) m
		WHERE n.id = $4 AND d.message_id = m.id AND m.content = n.content AND m.choices IS NOT DISTINCT FROM n.choices
			AND NOT EXISTS (SELECT 1 FROM chat_messages u WHERE u.repository = m.repository AND u.login = m.login AND u.conversation = m.conversation
				AND u.id > m.id AND u.id < $4 AND `+answersSQL+`)
			AND d.state <> 'failed' AND d.edited_at IS NULL`, repository, login, conversation, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// levelRank orders the levels for a row's pass check.
func levelRank(level string) int {
	switch level {
	case LevelAll:
		return 2
	case LevelNeedsYou:
		return 1
	}
	return 0
}

// Delivery is one outbox row with what its send needs: the link, the inbox
// row and its thread, the project it copies and its card's issue number,
// 0 for none.
type Delivery struct {
	ID           int64
	MessageID    int64
	LinkID       int64
	Login        string
	Venue        string
	Address      string
	Repository   string
	Conversation int64
	Content      string
	Kind         string
	BirthKind    string
	TaskID       string
	Issue        int64
	At           time.Time
	Tries        int
	LastError    string
	Ref          string
}

// QueueDelivery adds a pending outbox row for inbox row message on link.
func (s *messengerStore) QueueDelivery(ctx context.Context, message, link int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO notify_deliveries (message_id, link_id) VALUES ($1, $2)`, message, link)
	return err
}

const deliveryColumns = `d.id, d.message_id, d.link_id, l.login, l.venue, l.address, m.repository, m.conversation, m.content, m.kind, m.birth_kind, m.task_id,
	COALESCE((SELECT t.issue_number FROM tasks t WHERE t.id = m.task_id), 0), m.at, d.tries, d.last_error, d.ref`

// DeliveriesDue are the pending rows whose next try has come, oldest
// first, at most limit, each joined with its link and its landed inbox
// row; a row still queued in the inbox is not due.
func (s *messengerStore) DeliveriesDue(ctx context.Context, limit int) ([]Delivery, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+deliveryColumns+` FROM notify_deliveries d
		JOIN messenger_links l ON l.id = d.link_id
		JOIN chat_messages m ON m.id = d.message_id
		WHERE d.state = 'pending' AND d.next_try <= now() AND NOT m.queued
		ORDER BY d.next_try LIMIT $1`, limit)
	return scanDeliveries(rows, err)
}

// DeliveriesSent are the sent rows within window whose settle edit has
// not landed, oldest first.
func (s *messengerStore) DeliveriesSent(ctx context.Context, window time.Duration) ([]Delivery, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+deliveryColumns+` FROM notify_deliveries d
		JOIN messenger_links l ON l.id = d.link_id
		JOIN chat_messages m ON m.id = d.message_id
		WHERE d.state = 'sent' AND d.edited_at IS NULL AND d.sent_at > now() - $1::interval
		ORDER BY d.sent_at`, window)
	return scanDeliveries(rows, err)
}

func scanDeliveries(rows *sql.Rows, err error) ([]Delivery, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Delivery
	for rows.Next() {
		var d Delivery
		if err := rows.Scan(&d.ID, &d.MessageID, &d.LinkID, &d.Login, &d.Venue, &d.Address, &d.Repository, &d.Conversation, &d.Content,
			&d.Kind, &d.BirthKind, &d.TaskID, &d.Issue, &d.At, &d.Tries, &d.LastError, &d.Ref); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// RecordDeliverySent marks the row sent with its venue message id ref.
func (s *messengerStore) RecordDeliverySent(ctx context.Context, id int64, ref string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notify_deliveries SET state = 'sent', ref = $2, sent_at = now(), next_try = 'infinity' WHERE id = $1`, id, ref)
	return err
}

// RetryDelivery counts a failed try and waits before the next.
func (s *messengerStore) RetryDelivery(ctx context.Context, id int64, wait time.Duration, why string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notify_deliveries SET tries = tries + 1, next_try = now() + $2, last_error = $3 WHERE id = $1`, id, wait, why)
	return err
}

// DeferDelivery waits before the next try without counting one, for a
// rate limit that is not the row's fault.
func (s *messengerStore) DeferDelivery(ctx context.Context, id int64, wait time.Duration) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notify_deliveries SET next_try = now() + $2 WHERE id = $1`, id, wait)
	return err
}

// FailDelivery closes the row after its last try.
func (s *messengerStore) FailDelivery(ctx context.Context, id int64, why string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notify_deliveries SET state = 'failed', tries = tries + 1, last_error = $2 WHERE id = $1`, id, why)
	return err
}

// DropDelivery removes a pending row that will never send (its ask settled
// first).
func (s *messengerStore) DropDelivery(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM notify_deliveries WHERE id = $1`, id)
	return err
}

// MarkDeliveryEdited stamps the settle edit.
func (s *messengerStore) MarkDeliveryEdited(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE notify_deliveries SET edited_at = now() WHERE id = $1`, id)
	return err
}

// SameSecret reports two equal secrets without leaking where they differ.
func SameSecret(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
