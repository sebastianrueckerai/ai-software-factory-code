package kernel

import (
	"strings"
	"time"
)

// Event is one row of the events table: what happened, to which card or
// project, who did it, and how it reached the factory. Repository is
// owner/name, the project the event belongs to; TaskID and IssueNumber are
// empty for a project-level event. Detail is free-form JSON. IdentityKey
// is the fact's identity, the metrics contracts' one-row-per-fact key;
// empty leaves the row unkeyed, as every row before the contracts is.
// The key is written, never read back: reads go by kind and detail.
type Event struct {
	ID          int64
	At          time.Time
	Repository  string
	TaskID      string
	IssueNumber int64
	Kind        string
	Actor       string
	Via         string
	Detail      map[string]any
	IdentityKey string
}

// TurnOf is the detail key of the project agent's act in a chat turn: the
// human whose thread the turn ran on, who typed its line or whose thread a
// wake woke, beside the agent as the event's actor.
const TurnOf = "turn_of"

// IdentityKey is the events row's identity: the kind and the fields
// that make its fact one fact.
func IdentityKey(kind string, fields ...string) string {
	return strings.Join(append([]string{kind}, fields...), " ")
}
