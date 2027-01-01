// Package alerts holds the words of the factory's alerts and of a card's
// issue text: the alert kinds and their texts, the fields a card's issue
// body carries, and the reads of a card's timeline that an alert's text
// needs. It sits below the run engine (internal/factoryd) and imports no part and
// not the engine, so any package may import it.
package alerts

import (
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// Alert kinds: an activity past its policy bound, a session
// supervisor trip, an agent asking the issue author.
const (
	AlertGateBound      = "gate_bound"
	AlertSupervisorTrip = "supervisor_trip"
	AlertInfoRequest    = "info_request"
	// AlertSigNoz is a SigNoz alert in a project's namespace, filed as a
	// bug issue (Task 70).
	AlertSigNoz = "alert"
	// AlertConfigRejected is a commit of the configuration tree factoryd
	// refused, filed as a human-lane issue on the tree's repository.
	AlertConfigRejected = "config_rejected"
	// AlertScreening is the screening stage's suspect verdict:
	// real when a human closes the issue, noise when one lets it run.
	AlertScreening = "screening"
	// AlertMonthCap is the month's variable spend at 50, 80 and 100 percent
	// of budget.month_eur, one row each per UTC month (fingerprint
	// month/percent); the cap's also files a human-lane issue.
	AlertMonthCap = "month_cap"
	// AlertChainRed and AlertChainStalled are the chain poller's rules:
	// a repository's head run concluded red, or its chain sat past the
	// stall bound — one open row per project (fingerprint the
	// repository), resolved when a green head concludes.
	AlertChainRed     = "chain_red"
	AlertChainStalled = "chain_stalled"
	// AlertChainUncarried is a merged card the chain never carried past the
	// project's stall bound, one open row per card (fingerprint repository
	// and id), resolved when the card gains a carry row or leaves merged.
	AlertChainUncarried = "chain_uncarried"
	// AlertImage is the imager's: an invalid factory/images.yaml (source
	// file), an image above policy.MaxImageBytes (size), a pin pull request
	// it will not or cannot merge (pin), a pinned digest the images key did
	// not sign (unsigned); one row per fingerprint, ever.
	AlertImage = "image"
)

// An alert's verdict: it pointed at a real problem, or it was noise.
const (
	VerdictReal  = "real"
	VerdictNoise = "noise"
	// VerdictUnjudged closes an info_request alert whose task ended before
	// an approver judged it.
	VerdictUnjudged = "unjudged"
	// VerdictSameCause marks an alert that joined another card for its cause:
	// its detail's same_as names that card's task. The escalation alerts
	// before the case hold it too.
	VerdictSameCause = "same_cause"
)

// Alert is an alerts row. A machine that decides at once (the supervisor)
// writes the verdict with the row; an info request's verdict is a human's.
type Alert struct {
	ID   int64
	Kind string
	// Source is gate_bound's activity, supervisor_trip's detector,
	// month_cap's percent, and the asker of the escalation alerts before
	// the case (escalationSource), which stay readable.
	Source     string
	TaskID     string
	RaisedAt   time.Time
	BoundS     int // gate_bound only
	ResolvedAt *time.Time
	Verdict    string // "" while open
	ResolvedBy string
	// Fingerprint is the SigNoz alert's (kind alert), the refused commit
	// (kind config_rejected).
	Fingerprint string
	Detail      map[string]any
}

// Held reports whether a is a firing that a rollout's window, its rule's hold
// (CardHold) or a CronJob's next run held, not filed and not judged yet: the
// alert intake files the first two once nothing holds them and they still
// fire, and judges them noise when they end before; a CronJob's it judges by
// the next run.
func (a Alert) Held() bool {
	return a.Verdict == "" && (a.Detail["roll_window"] != nil || a.Detail["card_hold"] != nil || a.Detail["job_hold"] != nil) && a.Detail["issue"] == nil
}

// Joined reports whether a stands on another card than the one of its own rule,
// as the same cause.
func (a Alert) Joined() bool { return a.Verdict == VerdictSameCause }

// JudgedBy is when the alert intake has judged a, a firing it holds, at the
// latest.
func (a Alert) JudgedBy() time.Time {
	if a.Event() {
		return a.RaisedAt.Add(JobHeldJudged)
	}
	return a.RaisedAt.Add(HeldJudged)
}

// Event reports whether a tells what happened, such as a failed Job, and not
// what stands: no resolve clears it.
func (a Alert) Event() bool { return a.Detail["event"] == true }

// ProviderLabel is the label of a rule that measures a model or tool
// provider's failures, outside the factory's own code: its alert tells and
// judges no change, so it never counts against a roll or a part's move.
const ProviderLabel = "provider"

// NoChangeLabel, "true" on an alert that factoryd raises itself, marks a cause
// that no release and no part's move brings: the nodes are full, or a project
// was not removed.
const NoChangeLabel = "no_change"

// JudgesNoChange reports whether a, as the firing carried its labels, says
// nothing about a change that went live before it (ProviderLabel,
// NoChangeLabel).
func (a Alert) JudgesNoChange() bool {
	l, _ := a.Detail["labels"].(map[string]any)
	return l[ProviderLabel] == "true" || l[NoChangeLabel] == "true"
}

// TripVerdict is a supervisor decision as an alert verdict: a continue or
// a gate's wait found the trip was noise, every other action acted on a
// real problem.
func TripVerdict(a sessionfacts.SupervisorAction) string {
	if a == sessionfacts.ActionContinue || a == sessionfacts.ActionWait {
		return VerdictNoise
	}
	return VerdictReal
}
