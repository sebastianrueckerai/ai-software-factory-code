package factoryd

import (
	"database/sql"
	"time"
)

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
