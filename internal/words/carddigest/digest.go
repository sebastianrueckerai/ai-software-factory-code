// Package carddigest holds a card's digest: its head, its steps and the
// flags the steps raise, and the lines a human reads it in (the card's
// life, a step's line, a flag's text). It sits below the run engine (internal/factoryd) and imports no part and
// not the engine, so any package may import it.
package carddigest

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// CardDigest is a card's whole life read from every row it is written in
// (the task row, its events, its timeline, the gateway's audit rows, its
// cases and its criteria): where it stands, its steps in time order, and
// the patterns the steps show. It is built on demand only, never on a
// board render.
type CardDigest struct {
	Head  DigestHead
	Steps []DigestStep // pre-fold, N is 1-based
	Flags []DigestFlag
	// LastStepAt is the time of the timeline's newest line, zero for a
	// card with none.
	LastStepAt time.Time
	// Waits are the bounds of the card's project.
	Waits policy.Waits
	// LastStep is the step of the timeline's newest line, CaseSteps are
	// the steps of the card's live cases, and At is when the digest was
	// built, the time its waits are aged to. A running card's LastCallAt
	// is its newest model call's time, and its RetryDue the time the
	// newest provider_refused line's backoff ends. RefusedAt and
	// RefusedBackoff are that line's time and backoff, and Freezes the
	// card's provider-limit freezes (freezeSpans). Cases are the card's
	// cases, IssueCloses whether Finish closes the issue of the card's end
	// (finishClosesIssue), and IssueClosed whether its events hold its
	// issue's close, which the webhook records on an ended card.
	LastStep       string
	CaseSteps      []cases.CaseStep                 `json:"-"`
	At             time.Time                        `json:"-"`
	LastCallAt     time.Time                        `json:"-"`
	RetryDue       time.Time                        `json:"-"`
	RefusedAt      time.Time                        `json:"-"`
	RefusedBackoff time.Duration                    `json:"-"`
	Freezes        []FreezeSpan                     `json:"-"`
	Cases          []cases.Case                     `json:"-"`
	IssueCloses    bool                             `json:"-"`
	IssueClosed    bool                             `json:"-"`
	Judged         map[string]gateresults.PlanProof `json:"-"` // a plan's proofs judged cannot_pass, by id
}

// OwnedWait is the card's one wait the AI owns at d.At, the first row
// that holds. A failed merge waits for its retry in the merge gate, so
// its row comes before the gate's. A named provider limit freezes the
// card until the reset it named, so its row comes before the quiet one
// and carries no bound: the freeze card owns the one escalation. A
// ladder backoff ages from the time its retry is due. A queued card whose
// next session pod, or a gate's runner pod in review, waits for a node's
// room (NodeWaitReason), and one that waits for a part's move
// (PartWaitReason), owns no wait: the factory waits, not an agent. A run is quiet
// since it last moved, by a timeline line or a status move, or answered,
// by a model call: a session writes no line between its check-ins. A
// card in gate merge-queue owns the wait only at the front of its queue:
// one behind another, or held back by its plan, waits for a card that
// owns the wait. A wait at the human, a step at rung 3 among them, has
// no row, and neither has a card a human holds while it is parked, queued
// or in waiting-deps: a held card that runs or is in review holds a slot
// and can hang.
func (d CardDigest) OwnedWait() (ownedWait, bool) {
	h := d.Head
	quiet := h.StatusSince
	for _, at := range []time.Time{d.LastStepAt, d.LastCallAt} {
		if at.After(quiet) {
			quiet = at
		}
	}
	switch {
	case h.Hold != "" && (h.Status == "queued" || h.Status == "waiting-deps"):
		return ownedWait{}, false
	case (h.Status == "queued" || h.Status == "in-review") && (strings.HasPrefix(h.QueueReason, sessionfacts.NodeWaitReason) || strings.HasPrefix(h.QueueReason, sessionfacts.PartWaitReason)):
		// the wait for a node's room, or for a part's move, is the factory's: no row, so no
		// queued_over_bound and no run_quiet
		return ownedWait{}, false
	case h.Status == "queued" && h.QueueReason != "" && h.QueueSince != nil:
		return ownedWait{"queued", 0, *h.QueueSince}, true
	case h.Status == "waiting-deps":
		return ownedWait{"dependency", 0, h.StatusSince}, true
	case h.Status == "in-review" && d.LastStep == "merge_failed":
		return ownedWait{"merge_retry", 0, d.LastStepAt}, true
	case h.Status == "in-review" && h.Gate == gateresults.GateMergeQueue && h.MergeQueue != nil && h.MergeQueue.Ahead == 0:
		return ownedWait{"gate", 0, cmp.Or(h.Since, h.StatusSince)}, true
	case h.Status == "in-review" && h.Gate != gateresults.GateApproval && h.Gate != gateresults.GateMergeQueue:
		return ownedWait{"gate", 0, cmp.Or(h.Since, h.StatusSince)}, true
	case h.Status == "running" && d.providerRefused() && d.frozen():
		return ownedWait{"provider_limit", 0, d.RefusedAt}, true
	case h.Status == "running" && d.providerRefused():
		return ownedWait{"provider_backoff", 0, cmp.Or(d.RetryDue, d.LastStepAt)}, true
	case h.Status == "running" && d.At.Sub(quiet) > d.Waits.RunQuiet:
		return ownedWait{"run_quiet", 0, quiet}, true
	}
	var oldest *cases.CaseStep
	for i, s := range d.CaseSteps {
		if s.Rung < 3 && s.Outcome == cases.StepInProgress && s.DueAt != nil && d.At.After(*s.DueAt) && (oldest == nil || s.StartedAt.Before(oldest.StartedAt)) {
			oldest = &d.CaseSteps[i]
		}
	}
	if oldest == nil {
		return ownedWait{}, false
	}
	return ownedWait{"rung_answer", oldest.Rung, oldest.StartedAt}, true
}

// providerRefused: the card's newest session ended on a provider refusal,
// by its session_end's outcome.
func (d CardDigest) providerRefused() bool {
	for i := len(d.Steps) - 1; i >= 0; i-- {
		if d.Steps[i].Kind == "session" {
			return d.Steps[i].State == string(activityio.OutcomeProviderRefused)
		}
	}
	return false
}

// frozen: the card's newest refusal named a limit whose reset is still
// ahead — its backoff outlasts the ladder's longest — so the card waits
// on the provider-limit wait, owned by the freeze card's one escalation.
func (d CardDigest) frozen() bool {
	return limitAhead(d.RefusedAt, d.RefusedBackoff, d.At)
}

// FrozenAt reports whether a freeze covers the moment at: a check-in the
// limit refused inside its interval. A check-in stands at its moment, so
// one a freeze only opens after still flags.
func (d CardDigest) FrozenAt(at time.Time) bool {
	for _, f := range d.Freezes {
		if !f.Since.After(at) && at.Before(f.Until) {
			return true
		}
	}
	return false
}

// FrozenOver reports whether a freeze covers the moment at or opens
// between at and next: a session whose end the refusal froze the card
// on, though its step stands at its start. A session with no next runs
// to now, so a zero next bounds nothing.
func (d CardDigest) FrozenOver(at, next time.Time) bool {
	for _, f := range d.Freezes {
		if !f.Since.After(at) && at.Before(f.Until) {
			return true
		}
		if at.Before(f.Since) && (next.IsZero() || !f.Since.After(next)) {
			return true
		}
	}
	return false
}

// NoneRan reports whether sessions started in (from, to] and the agent of
// none of them ran: what came after an answer then never tried it.
func (d CardDigest) NoneRan(from, to time.Time) bool {
	tried, ran := false, false
	for _, s := range d.Steps {
		if s.Kind == "session" && s.At.After(from) && !s.At.After(to) {
			tried, ran = true, ran || s.NotRun == ""
		}
	}
	return tried && !ran
}

// PassedOver names how the queue passes over a card queued since since:
// it has no issue, which admission always passes over. It is "" for a card
// that waits its turn, since the queue starts the oldest first
// (slotWait), and for one that waits for its dependency or the project's
// month cap.
func (d CardDigest) PassedOver(since time.Time) string {
	if d.Head.QueueReason == kernel.QueueNoIssue {
		return kernel.QueueNoIssue + " for " + textutil.DurationText(d.At.Sub(since).Truncate(time.Minute))
	}
	return ""
}

// NewestGate is the entries of the newest proofs step that has any: the
// gate's run on the newest head it judged.
func (d CardDigest) NewestGate() []gateresults.GateProof {
	for _, s := range slices.Backward(d.Steps) {
		if s.Kind == "proofs" && len(s.Gate) > 0 {
			return s.Gate
		}
	}
	return nil
}

// Folded is the steps with each run of steps in a row of the same kind,
// actor and outcome folded into its first, a session's attempt aside:
// Count is the run's length, CostEUR and the calls the run's.
func (d CardDigest) Folded() []DigestStep {
	var out []DigestStep
	for _, s := range d.Steps {
		if n := len(out); n > 0 && foldActor(out[n-1]) == foldActor(s) && out[n-1].Kind == s.Kind && out[n-1].Outcome == s.Outcome && out[n-1].Message == s.Message {
			out[n-1].Count++
			out[n-1].CostEUR += s.CostEUR
			out[n-1].Calls += s.Calls
			continue
		}
		out = append(out, s)
	}
	return out
}

// Render is the digest as text: the head, one line per folded step under
// a line for its UTC day, and the flags.
func (d CardDigest) Render() string {
	h := d.Head
	head := []string{fmt.Sprintf("#%d", h.Issue)}
	if h.Plan > 0 {
		head = append(head, strings.TrimSpace(fmt.Sprintf("plan #%d %s", h.Plan, h.PlanName)))
	}
	if h.ProofsWanted > 0 {
		head = append(head, fmt.Sprintf("proofs %d of %d stored", h.ProofsStored, h.ProofsWanted))
	}
	head = append(head, fmt.Sprintf("budget %s spent %s holds %s EUR", textutil.EUR(h.BudgetEUR), textutil.EUR(h.SpentEUR), textutil.EUR(h.HoldsEUR)))
	if h.SlotHeld {
		head = append(head, "slot held")
	}
	head = append(head, StatusText(h.Status, h.Gate))
	if h.MergeQueue != nil && h.MergeQueue.Ahead > 0 && h.MergeQueue.HeadIssue > 0 {
		head = append(head, fmt.Sprintf("waits to merge behind #%d", h.MergeQueue.HeadIssue))
	}
	if h.Hold != "" {
		head = append(head, h.Hold)
	}
	var b strings.Builder
	b.WriteString(strings.Join(head, " · ") + "\n")
	day := ""
	for _, s := range d.Folded() {
		if dt := DayText(s.At); dt != day {
			day = dt
			b.WriteString(day + "\n")
		}
		b.WriteString(DigestLine(s))
		if s.Message != "" {
			fmt.Fprintf(&b, "%s message: %s\n", strings.Repeat(" ", 4), s.Message)
		}
	}
	b.WriteString("flags: " + cmp.Or(FlagsText(d.Flags), "none") + "\n")
	return b.String()
}

// Life is the digest as a human reads it, one line per folded step: the
// log Render gives the agents, in words, with a count for the finding
// ids and no hash.
func (d CardDigest) Life() []LifeLine {
	var out []LifeLine
	for _, s := range d.Folded() {
		l := LifeLine{At: s.At, Text: lifeText(s), Quote: s.Message}
		if slices.Contains(lifeWriters, s.Kind) && s.Outcome != "" {
			l.Quote, s.Outcome = s.Outcome, ""
			l.Text = strings.TrimSuffix(lifeText(s), ".") + ":"
		}
		out = append(out, l)
	}
	return out
}

// DigestHead is where the card stands: its issue, its plan's issue and
// name, a plan task's proofs (its rows stored or opened, and what its
// prover owes), its money, whether it holds a work slot, and its status
// and gate since Since, the gate's start. StatusSince is the newest
// task_status event's time, else the filing's. QueueReason and
// QueueSince are the task row's: why admit last refused the queued
// card, and since when.
type DigestHead struct {
	Issue, Plan                   int
	PlanName                      string
	ProofsStored, ProofsWanted    int
	BudgetEUR, SpentEUR, HoldsEUR float64
	SlotHeld                      bool
	Status, Gate                  string
	Since, StatusSince            time.Time
	QueueReason                   string
	QueueSince                    *time.Time
	Blind, Criteria               int
	// MergeQueue is the card's place in its project's merge queue, nil
	// when it holds no queue row.
	MergeQueue *activityio.QueuePlace
	// Hold is the line of a human's hold on the card (HoldView), "" when
	// none holds it: the wait is the human's, no owned one.
	Hold string
}

// DigestStep is one step of the card's life. Actor is who acted; for a
// session it is the attempt, or its role, and the model, for a check-in
// its moment.
// A session's Outcome leaves out its cost and calls, which Render adds.
// Findings are the ids (findingID) of the findings a review, checks or an
// audit raised, or a check-in confirmed. Count is how many identical steps
// in a row the step stands for: 1 before Folded.
type DigestStep struct {
	N                    int
	At                   time.Time
	Kind, Actor, Outcome string
	CostEUR              float64
	Findings             []string
	// Message is the text a supervisor sent the session, scrubbed and cut
	Message string
	Ref     DigestRef
	Count   int
	// State is the word the flags read: a session's outcome, "" while it
	// runs; a review's verdict; a check-in's decision, "" when it was cut;
	// a proofs store's flagged ids, space-joined
	State string `json:"-"`
	// Calls are a session's model calls, by the audit rows
	Calls int `json:"-"`
	// NotRun is why an ended session's agent never ran (notRunOf), ""
	// when it ran or still runs
	NotRun string `json:"-"`
	// Commit is the head a checks, proofs, review or audit line judged
	Commit string `json:"-"`
	// Gate is a gate run's entries
	Gate []gateresults.GateProof `json:"-"`
	// Texts are the finding texts of a checks, proofs, review or audit line,
	// in the order the gate raised them
	Texts []string `json:"-"`
	// AtFile are the ids of an audit line's findings at a file, the ones a
	// confirmation covers
	AtFile []string `json:"-"`
	// Refused marks a check-in that judged nothing because the provider
	// refused its every call. A start check-in that gave no answer in its
	// time is no such check-in: the session went on, as unjudged, and no
	// human is asked
	Refused bool `json:"-"`
}

// DigestRef names the rows a step was read from, whichever apply: its
// session, its issue comment, its case, its event and its timeline line
// (1-based).
type DigestRef struct{ Session, Comment, Case, Event, Step string }

// DigestFlag is a pattern the digest found in the card's life, by name,
// with what it points at.
type DigestFlag struct{ Name, Detail string }

// CardDigestEvents bounds the event rows a digest reads, far above what
// one card's life writes.
const CardDigestEvents = 5000

// FindingID names a finding by its words alone: the first 12 hex of the
// sha256 of its text lowercased, runs of white space one space, trimmed.
// A review's finding and a check-in's verdict on it get the same id.
func FindingID(text string) string {
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(strings.ToLower(text)), " ")))
	return hex.EncodeToString(sum[:])[:12]
}

// ResetLayout is the layout a line says the time at of a reset in: dated
// when that was on another UTC day than now's.
func ResetLayout(at, now time.Time) string {
	if at.UTC().Format(time.DateOnly) != now.UTC().Format(time.DateOnly) {
		return kernel.LayoutDay
	}
	return kernel.LayoutClock
}

// ownedWait is a wait the AI owns: its kind, a policy.Waits key, the rung
// that owns it, and since when.
type ownedWait struct {
	Kind  string
	Rung  int
	Since time.Time
}
