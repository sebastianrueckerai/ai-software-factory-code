package factoryd

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// IssueSHA is the hash of an issue's title and body, to tell an edit.
func IssueSHA(title, body string) string {
	sum := sha256.Sum256([]byte(alerts.IssueObjective(title, body)))
	return hex.EncodeToString(sum[:])
}
