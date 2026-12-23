package plans

import "time"

// IntentEntry is one entry of a plan's intent: a human's own words, as
// they were written. Only a human adds to the intent, and nothing changes
// or removes an entry. Ref names where the words came from: "issue",
// "chat", "r<revision>q<index>", or the door and the time.
type IntentEntry struct {
	Seq    int       `json:"seq"`
	Kind   string    `json:"kind"`
	Author string    `json:"author"`
	Text   string    `json:"text"`
	Ref    string    `json:"ref"`
	At     time.Time `json:"at"`
}

// The kinds of an intent entry: the plan's request; a human's answer to
// one of its questions or to an ask of its card; a human's change request
// or replan note; a human's message to its running planner session.
const (
	IntentRequest = "request"
	IntentAnswer  = "answer"
	IntentComment = "comment"
	IntentMessage = "message"
)

// The intent question's choices: keep files the revision as it is, undo
// puts the plan's draft back to the revision before the change and sends
// the planner back to it.
const (
	IntentKeep = "Keep the change"
	IntentUndo = "Undo the change"
)
