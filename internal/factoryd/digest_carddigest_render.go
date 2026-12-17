package factoryd

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
)

// DigestText is d rendered, or, when err stopped its read, one line that
// says why, scrubbed by scrub: a card read keeps the rest of what it read.
func DigestText(scrub *redact.Scrubber, d carddigest.CardDigest, err error) string {
	if err != nil {
		return "digest unreadable: " + scrub.String(err.Error()) + "\n"
	}
	return d.Render()
}
