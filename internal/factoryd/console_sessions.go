package factoryd

import (
	"time"
)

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
