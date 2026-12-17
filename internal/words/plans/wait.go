package plans

import (
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// CapRefusal is the gateway's refusal of a model call of a task's session
// at the day's, the month's or the project's cap, when its audit row was
// written, and whether the gateway allowed a model call of the session's
// agent before.
type CapRefusal struct {
	policy.Refusal
	At      time.Time
	Allowed bool `json:",omitempty"`
}

// ProviderWait is a provider_refused session's wait: the provider's
// status and the worker's message. Until and Words carry a named limit's
// reset (versionProviderFreeze): the moment the provider lifts the limit
// and its words, both empty for a refusal the ladder answers.
type ProviderWait struct {
	Status  int
	Reason  string
	Backoff time.Duration
	Until   time.Time `json:",omitzero"`
	Words   string    `json:",omitempty"`
}
