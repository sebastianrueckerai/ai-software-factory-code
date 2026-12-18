package alerts

import (
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// StepEvent is the timeline step every event is recorded under.
const StepEvent = "event"

// IssueObjective is the objective of a card whose issue has title and
// body: the title, then the body after a blank line.
func IssueObjective(title, body string) string {
	if body == "" {
		return title
	}
	return title + "\n\n" + body
}

// The model rungs a card starts on (roadmap 222, item 5): the ladder's
// start, or its stronger alias.
const (
	RungCheap    = "cheap"
	RungFrontier = "frontier"
)

// isRulingID: a design decision's C-entry id, "C20" in any case.
func isRulingID(s string) bool {
	if len(s) < 2 || (s[0] != 'C' && s[0] != 'c') {
		return false
	}
	for _, r := range s[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// FactoryPRSourceList are the sources of the card of a pull request
// factoryd opened itself: no session works on it, so like a roll it runs
// the direct track's class outside the work bound (plans.UnboundSources).
var FactoryPRSourceList = []string{kernel.SourceGitHubSync, kernel.SourceSchemaCopy, kernel.SourceTemplateUpdate, kernel.SourceRevert, kernel.SourceFollow, kernel.SourceBump, kernel.SourceRulesSwitch}

// MechanicalSource: factoryd wrote the whole change (a roll, a revert, a
// template update, a schema copy, a switch of structure rules), so the
// merge gate ignores class and review. A GitHub sync brings code committed
// on GitHub and is no such source.
func MechanicalSource(source string) bool {
	return source == kernel.SourceRoll || source == kernel.SourceRevert || source == kernel.SourceSchemaCopy || source == kernel.SourceTemplateUpdate ||
		source == kernel.SourceRulesSwitch
}

// The final reasons of a task whose issue a human closed; the merge state
// may be unknown.
const (
	ReasonIssueClosed  = "issue closed"
	ReasonMergeUnknown = "; merge state unknown: "
)

// Stamp is t as a row or a face writes an instant: UTC in RFC 3339.
func Stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }
