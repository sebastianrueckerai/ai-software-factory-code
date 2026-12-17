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

// HoldPlan is one open plan of a held production as the roll-held case's
// facts carry it: its name, its merged and total cards and the cards it
// waits on.
type HoldPlan struct {
	Issue   int64      `json:"issue"`
	Name    string     `json:"name,omitempty"`
	Merged  int        `json:"merged"`
	Total   int        `json:"total"`
	WaitsOn []HoldWait `json:"waits_on"`
}

// HoldWait is one card a held plan waits on.
type HoldWait struct {
	Issue  int64  `json:"issue"`
	Status string `json:"status"`
}
