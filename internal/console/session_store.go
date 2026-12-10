package console

// The console's logins live in console_sessions so they survive a restart
// of factoryd (roadmap 164). The cookie's id is stored only as its
// SHA-256 hex. The human's Forgejo OAuth tokens are stored sealed with the
// scheme of internal/sealed: AES-256-GCM under the key derived from the
// session key with a fixed label, a random nonce per value and the login as
// additional data. They are never in clear and never logged. Forgejo keeps
// one grant per human and app, and each token it issues voids the refresh
// token before, so every row of a login holds the login's one live pair.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sealed"
)

// sessionTokenKeyLabel derives the token key from Config.SessionKey: a
// change of the label changes every key, so the label is fixed.
const sessionTokenKeyLabel = "console-session-tokens-v1"

// errSealedToken: the stored value is not a sealed token of this key.
var errSealedToken = fmt.Errorf("console: %w", sealed.ErrSealed)

// sessionIDHash is the SHA-256 hex of the cookie's id; the raw id is
// never stored.
func sessionIDHash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

// sealToken encrypts tok with AES-256-GCM under the key of the session
// key sessionKey, with a fresh nonce and the login as additional data,
// base64url without padding; "" is stored as "". The additional data binds
// the sealed token to the human: a copy under another login does not open.
func sealToken(sessionKey []byte, tok, login string) (string, error) {
	return sealed.Seal(sessionKey, sessionTokenKeyLabel, tok, login)
}

// openToken is sealToken's inverse; "" opens to "". The login must match
// the one used when sealing, or the token does not open.
func openToken(sessionKey []byte, sealedTok, login string) (string, error) {
	tok, err := sealed.Open(sessionKey, sessionTokenKeyLabel, sealedTok, login)
	if errors.Is(err, sealed.ErrSealed) {
		return "", errSealedToken
	}
	return tok, err
}

// sealTokens returns s's access and refresh tokens sealed for the row;
// the empty token seals to "". The caller holds s's mutex.
func (c *Console) sealTokens(s *session) (access, refresh string, err error) {
	if access, err = sealToken(c.cfg.SessionKey, s.access, s.user); err != nil {
		return "", "", err
	}
	refresh, err = sealToken(c.cfg.SessionKey, s.refresh, s.user)
	return access, refresh, err
}
