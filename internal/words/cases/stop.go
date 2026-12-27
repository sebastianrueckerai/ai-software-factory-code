package cases

import (
	"maps"
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// Stop is a stop that asks a human, as the code that words it names it:
// the reason, the kind of the case it opens and the facts that kind reads.
// Again marks the ask of a card's standing question again (AgainRestart,
// AgainAskless), which has no kind of its own: its trip takes the kind of
// the stop it asks again (healedTrip).
type Stop struct {
	Reason string
	Kind   casekinds.CaseKind
	Facts  map[string]any
	Again  string
	// Asked are the typed facts of the question, nil for a stop that
	// carries none: the case keeps them under FactAsked.
	Asked *casekinds.AskFacts
}

// Input is the trip of stop s, for the caller to add the card and the run's
// own.
func (s Stop) Input() TripInput {
	return TripInput{Reason: s.Reason, Kind: s.Kind, Extra: maps.Clone(s.Facts), Again: s.Again, Asked: s.Asked}
}

// Served says the answer to stop s buys no session: the live loop answers
// these waits with the next session alone, at a session's or the agent
// time's cap, a budget's floor, a cap the run's floor refused before a
// session started, a model the floor cannot price, a start that failed, a
// provider's refusal or a platform's fault. A cap that refused a session's
// first call at the gateway took an attempt, which the answer gives back
// (FactCapAtCall).
func (s Stop) Served() bool {
	switch {
	case s.Kind == casekinds.CaseOther:
		return s.Facts[casekinds.FactFloorUnread] == true
	case KindRow(s.Kind).SpendCap:
		return s.Facts[FactCapAtCall] != true
	}
	return KindRow(s.Kind).Served
}

// Spend says stop s is a check-in's spend stop, whose answer verifies the
// open head or buys a session (checkinAnswer): the budget's share, the
// deadlock's repeat, or a failed check-in's cap.
func (s Stop) Spend() bool {
	if s.Kind == casekinds.CaseCheckinShare || s.Kind == casekinds.CaseFindingsRepeated {
		return true
	}
	return s.Kind == casekinds.CaseCheckinFailed && (s.Facts["reason_kind"] == sessionfacts.CheckCallCap || s.Facts["reason_kind"] == sessionfacts.CheckTimeCap)
}

// CallCapped says stop s is a failed check-in's cap's own ask (FactAtCap),
// at the cap of the check-in's calls or time, whose answer buys the
// session, as a repeat's verifies the head.
func (s Stop) CallCapped() bool {
	return s.Spend() && s.Kind == casekinds.CaseCheckinFailed && s.Facts[FactAtCap] == true
}

// Verifies says the answer to stop s takes the pull request's head through
// the gates again, as the live gate does: a verification gate's stop past
// its bound, a red head's leaving the merge queue, and a reproduction
// sandbox that could not start.
func (s Stop) Verifies() bool {
	switch {
	case s.Kind == casekinds.CaseGateStop:
		gate, _ := s.Facts["gate"].(string)
		return s.Facts[FactLeftQueue] == true || slices.Contains(stepnames.VerifyingGates, gate)
	case s.Kind == casekinds.CaseOther:
		return s.Facts["gate"] == stepnames.ActivityGateReproduction
	}
	return false
}

// ScreenStop says stop s is the screening gate's stop: its answer runs the
// screening again, as the live gate's does, and buys no session.
func (s Stop) ScreenStop() bool {
	return s.Kind == casekinds.CaseGateStop && s.Facts["gate"] == stepnames.ActivityScreen
}

const AgainRestart = "restart"

// TripInput is what the run knows when it stops: the stop's reason, the
// kind of its case, the choices, and the head when it has one. The facts
// are read on the head. The state key comes from the kind (tripKey) unless
// the caller sets it.
type TripInput struct {
	TaskID  string
	Reason  string
	Choices []string
	Head    string
	// CheckinStop is the check-in spend stop the trip is (CheckinStop*),
	// "" for any other stop: its repeat's ask no longer names it.
	CheckinStop string
	// Kind is the case's kind, which every trip but one that asks again
	// names (healedTrip finds it). Extra are facts the case carries beside
	// the card's: the kind's own among them.
	Kind     casekinds.CaseKind
	StateKey string
	Extra    map[string]any
	// Again is how the trip asks the card's standing question again
	// (AgainRestart, AgainAskless), "" for a stop of its own.
	Again string `json:",omitempty"`
	// Death is the death record of the session before the stop, nil for
	// none: the case's facts carry it.
	Death *kube.DeathRecord `json:",omitempty"`
	// Model is the model the run's next session opens on, whose opening
	// floor the facts weigh; "" from a run that reads no floor (the plan
	// loop) or from before versionTripModel.
	Model string `json:",omitempty"`
	// Asked are the typed facts of the question, nil for a stop that
	// carries none: the case keeps them under FactAsked.
	Asked *casekinds.AskFacts `json:",omitempty"`
	// Live says the caller read a live case on the key, which the trip
	// finishes and opens none beside: one that ended since stays ended.
	Live bool `json:",omitempty"`
}

// TripOutcome is what the run gets back: the case, the comment the human
// face posted (0 when rung 0 resolved it and nobody was asked), and the
// resolution when rung 0 resolved it in place. Rung is the rung that holds
// the case: 0 when it resolved it or holds it until the wake it set, 1 when
// rung 1 works on it in the background and the run waits on its
// resolution, 3 when the case waits on the human.
type TripOutcome struct {
	CaseID     int64
	Comment    int64
	Resolution *Resolution
	Rung       int
}

// The facts a stop's kind reads beside the card's own, which the code that
// words the stop sets (Stop.Facts): a red head's leaving the merge queue, a
// model the floor cannot price, the sessions a stop counts in a row, a gate
// stop's try, bound and diagnosis, the refused review a gate's stop
// overrules, a check-in's time cap, and the tool card an image wait waits
// for with its tool.
const (
	FactLeftQueue     = "left_queue"
	FactInARow        = "in_a_row"
	FactAttempt       = "attempt"
	FactBound         = "bound"
	FactDiagnosis     = "diagnosis"
	FactReviewRefused = "review_refused"
	// FactDisputed holds the ids of the findings the review kept against a
	// refutation code read, on the findings-repeated ask that asks a human
	// to decide between them
	FactDisputed = "disputed"
	FactCap      = "cap"
	FactToolCard = "tool_card"
	FactTool     = "tool"
	// FactWaitsFor is what a case rung 0 holds waits for, in the board's
	// words: the criteria gate's wait for the proofs its plan owes
	FactWaitsFor = "waits_for"
	// FactNoKeep says that the change a revert takes back cannot stay
	// (CaseFacts.NoKeep)
	FactNoKeep = "no_keep"
	// FactCapAtCall says a cap refused a session's first call at the
	// gateway: the session took an attempt the answer gives back. FactAtCap
	// says a failed check-in's stop is the cap's own ask, whose answer buys
	// the session, not a repeat's, which verifies the head.
	FactCapAtCall = "cap_at_call"
	FactAtCap     = "at_cap"
)

// FactString is fact key of case c as a string.
func FactString(c Case, key string) string {
	s, _ := c.Facts[key].(string)
	return s
}
