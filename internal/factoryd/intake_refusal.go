package factoryd

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// StateRefused is the state label of an issue the intake made no card
// for: the heal pass leaves it be until the issue is edited or reopened.
const StateRefused = "state/refused"

// IssueSHA is the hash of an issue's title and body, to tell an edit.
func IssueSHA(title, body string) string {
	sum := sha256.Sum256([]byte(alerts.IssueObjective(title, body)))
	return hex.EncodeToString(sum[:])
}
