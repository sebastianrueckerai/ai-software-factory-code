package factoryd

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// StateRefused is the state label of an issue the intake made no card
// for: the heal pass leaves it be until the issue is edited or reopened.
const StateRefused = "state/refused"

// Refusal is the insert's refusal of a card whose issue or roadmap item a
// card already holds: the intake tells the issue why, once.
type Refusal struct {
	Kind        string // "issue" or "roadmap"
	Holder      string
	Status      string // the holder's
	HolderIssue int64  // the roadmap holder's issue
	Item        int
	IssueNo     int64
	Repository  string
	Block       *alerts.CardError // the card block the issue carries and the factory cannot read
}

const (
	RefusalIssue   = "issue"
	RefusalRoadmap = "roadmap"
	RefusalBlock   = "block"
)

func (r *Refusal) Error() string {
	if r.Kind == RefusalBlock {
		return r.Block.Error()
	}
	if r.Kind == RefusalRoadmap {
		return fmt.Sprintf("card %s already builds roadmap item %d of %s", r.Holder, r.Item, r.Repository)
	}
	return fmt.Sprintf("card %s already holds issue %d of %s and is still %s", r.Holder, r.IssueNo, r.Repository, r.Status)
}

// Key tells one reason from another on the same issue: the holder and
// how it holds the item, since the way forward differs by that and by
// nothing else.
func (r *Refusal) Key() string {
	if r.Kind == RefusalBlock {
		sum := sha256.Sum256([]byte(r.Block.Error()))
		return r.Kind + " " + hex.EncodeToString(sum[:6])
	}
	return r.Kind + " " + r.Holder + " " + RoadmapHold(r.Status)
}

// RoadmapHold is how a card holds a roadmap item: "open" while it works,
// "ended" once closed or failed, "built" once its change is in main
// (merged or done).
func RoadmapHold(status string) string {
	switch status {
	case "closed", "failed":
		return "ended"
	case "done", "merged":
		return "built"
	}
	return "open"
}

// IntakeRefusal is a recorded refusal: its key, the text the issue got,
// when it was last refused and the hash of the issue's text then.
type IntakeRefusal struct {
	Key, Reason, BodySHA string
	At                   time.Time
}

// IssueSHA is the hash of an issue's title and body, to tell an edit.
func IssueSHA(title, body string) string {
	sum := sha256.Sum256([]byte(alerts.IssueObjective(title, body)))
	return hex.EncodeToString(sum[:])
}
