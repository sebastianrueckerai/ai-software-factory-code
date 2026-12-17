package factoryd

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// Notes is a project's scratchpad (roadmap 239): working notes every
// thread of its chat reads and writes, which steer nothing.
type Notes struct {
	Content string
	At      time.Time
	By      string
}

// Hash is the content's sha256, the base a write carries.
func (n Notes) Hash() string { return ContentHash(n.Content) }

// ContentHash is text's sha256 in hex.
func ContentHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}
