package factoryd

import (
	"time"
)

// Backstop is LiteLLM's proxy-wide budget, the absolute monthly limit
// behind the policy's caps: the spend of its budget period and its
// max_budget, in USD, and ResetAt, when LiteLLM resets the spend
// (budget_reset_at), zero when LiteLLM names no moment in RFC 3339.
type Backstop struct {
	SpendUSD, MaxUSD float64
	ResetAt          time.Time
}

// backstopTTL is how long a read of the backstop serves.
const backstopTTL = time.Minute

type liteKey struct {
	Token    string         `json:"token"`
	Blocked  bool           `json:"blocked"`
	Spend    float64        `json:"spend"`
	Metadata map[string]any `json:"metadata"`
}

type keyList struct {
	Keys       []liteKey `json:"keys"`
	TotalPages int       `json:"total_pages"`
}
