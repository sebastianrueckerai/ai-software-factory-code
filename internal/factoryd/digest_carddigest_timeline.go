package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// timelineLine is the part of a timeline line the digest reads.
type timelineLine struct {
	Step        string                               `json:"step"`
	Time        time.Time                            `json:"time"`
	Session     string                               `json:"session"`
	Model       string                               `json:"model"`
	Role        string                               `json:"role"`
	Attempt     int                                  `json:"attempt"`
	Outcome     string                               `json:"outcome"`
	Cause       string                               `json:"cause"`
	Started     string                               `json:"started"`
	Commit      string                               `json:"commit"`
	State       string                               `json:"state"`
	Verdict     string                               `json:"verdict"`
	Findings    json.RawMessage                      `json:"findings"`
	Decision    string                               `json:"decision"`
	Moment      string                               `json:"moment"`
	Verdicts    map[string]sessionfacts.CheckVerdict `json:"verdicts"`
	Record      *sessionfacts.CheckInRecord          `json:"record"`
	Handover    string                               `json:"handover"`
	Proofs      json.RawMessage                      `json:"proofs"`
	StartFailed string                               `json:"start_failed"`
	Criterion   string                               `json:"criterion"`
	Artifact    string                               `json:"artifact"`
	PromptHash  string                               `json:"prompt_hash"`
	Reason      string                               `json:"reason"`
	Guidance    string                               `json:"guidance"`
	Work        string                               `json:"work"`
	Card        string                               `json:"card"`
	Head        string                               `json:"head"`
	Cost        float64                              `json:"cost"`
	Criteria    json.RawMessage                      `json:"criteria"`
	Opened      json.RawMessage                      `json:"opened"`
	Revision    int                                  `json:"revision"`
	Cards       int                                  `json:"cards"`
}

// DigestSession is one session the timeline records: its start, its end,
// its push, and its role, "" for a card's session.
type DigestSession struct {
	ID, Model, Outcome, cause, Commit, role string
	Attempt, line                           int
	Start, End                              time.Time
}

// timelineSteps are the steps of the card's timeline tl: its sessions,
// with their cost and calls from the audit rows, check-ins, handovers,
// checks, the criteria gate's runs, reviews, audits and the revision a
// plan's session filed. A line of a kind the digest does not read, or one
// it cannot parse, is skipped; the asks and approvals there are the
// events' too, and come from them.
func (r *digest) timelineSteps(ctx context.Context, taskID string, tl []byte) ([]DigestStep, error) {
	out, sessions := LineSteps(r.Scrub, tl)
	for i, s := range sessions {
		var next *DigestSession
		if i+1 < len(sessions) {
			next = sessions[i+1]
		}
		step, err := r.sessionStep(ctx, taskID, s, next)
		if err != nil {
			return nil, err
		}
		out = append(out, step)
	}
	return out, nil
}

// LineSteps are the steps of timeline tl's lines other than its
// sessions, in line order, and its sessions in the order its lines first
// name them.
func LineSteps(scrub *redact.Scrubber, tl []byte) ([]DigestStep, []*DigestSession) {
	var out []DigestStep
	var sessions []*DigestSession
	byID := map[string]*DigestSession{}
	session := func(l timelineLine, line int) *DigestSession {
		s := byID[l.Session]
		if s == nil {
			started, _ := time.Parse(time.RFC3339Nano, l.Started)
			s = &DigestSession{ID: l.Session, Start: cmp.Or(started, l.Time), line: line}
			byID[l.Session] = s
			sessions = append(sessions, s)
		}
		s.Model, s.Attempt, s.role = cmp.Or(s.Model, l.Model), cmp.Or(s.Attempt, l.Attempt), cmp.Or(s.role, l.Role)
		return s
	}
	for i, raw := range bytes.Split(tl, []byte("\n")) {
		var l timelineLine
		if json.Unmarshal(raw, &l) != nil {
			continue
		}
		step := DigestStep{At: l.Time, Ref: DigestRef{Session: l.Session, Step: strconv.Itoa(i + 1)}, commit: l.Commit}
		switch l.Step {
		case "session_start":
			s := session(l, i+1)
			s.Start, s.line = l.Time, i+1
			continue
		case "session_end":
			s := session(l, i+1)
			s.End, s.Outcome, s.cause = l.Time, l.Outcome, l.Cause
			continue
		case "pushed":
			if s := byID[l.Session]; s != nil {
				s.Commit = l.Commit
			}
			continue
		case "checkin":
			step = checkinStep(scrub, step, l)
		case plans.StepReplan:
			step.Kind, step.Outcome = "replan", "asked for a new plan"
			if l.Card != "" {
				step.Outcome += " after card " + l.Card
			}
			work := l.Work
			if _, guidance, ok := strings.Cut(work, replanGuidanceMarker); ok {
				work = guidance
			}
			step.Message = messageText(scrub, work)
		case "plan_revision":
			step.Kind, step.Outcome = "revision", fmt.Sprintf("revision %d, %s", l.Revision, textutil.Plural(l.Cards, "card", "cards"))
		case "handover":
			step.Kind, step.Outcome = "handover", digestText(scrub, l.Handover)
		case "checks":
			step.Kind, step.Findings, step.texts = "checks", findingIDs(l.Findings), findingList(l.Findings)
			step.Outcome = withFindings(fmt.Sprintf("%s at %s", l.State, textutil.ShortSHA(l.Commit)), step.Findings)
		case "gate_criteria":
			if len(l.Proofs) == 0 && l.StartFailed == "" {
				continue
			}
			step = proofsStep(scrub, step, l)
		case "judgement":
			step.Kind, step.Actor = "judgement", policy.AliasOf(l.Model)
			step.Outcome, step.CostEUR = cmp.Or(l.Verdict, "no verdict")+": "+digestText(scrub, l.Reason), l.Cost
		case "proofs_at_main":
			step.Kind, step.Actor, step.commit = "proofs", "runner", l.Head
			step.Outcome = mainStepOutcome(scrub, l)
		case "model_review":
			step.Kind, step.Findings, step.state, step.texts = "review", findingIDs(l.Findings), l.Verdict, findingList(l.Findings)
			step.Outcome = withFindings(cmp.Or(l.Verdict, "no verdict"), step.Findings)
		case "audit":
			var found []gateresults.AuditFinding
			_ = json.Unmarshal(l.Findings, &found)
			items := make([]string, len(found))
			var atFile []string
			for k, f := range found {
				items[k] = f.Text()
				if f.File != "" {
					atFile = append(atFile, items[k])
				}
			}
			step.Kind, step.Findings, step.texts, step.atFile = "audit", textIDs(items), items, textIDs(atFile)
			step.Outcome = cmp.Or(l.Verdict, "no verdict")
			if len(step.Findings) > 0 {
				step.Outcome = "findings " + strings.Join(step.Findings, " ")
			}
		default:
			continue
		}
		out = append(out, step)
	}
	return out, sessions
}

// lineMark is a timeline line as the waits read it: its step, its time
// and a provider_refused line's backoff in seconds.
type lineMark struct {
	Step     string    `json:"step"`
	Time     time.Time `json:"time"`
	BackoffS float64   `json:"backoff_s"`
}

// ladderBackoffMax is the longest backoff the refusal ladder waits. A
// provider_refused line whose backoff runs past it is the provider-limit
// wait's, whose BackoffS names the seconds from the refusal to the reset
// the provider set.
const ladderBackoffMax = 30 * time.Minute

// backoff is a provider_refused line's backoff.
func (l lineMark) backoff() time.Duration { return time.Duration(l.BackoffS * float64(time.Second)) }

// limitAhead reports whether a provider refusal at at, waiting backoff,
// is the provider-limit wait's — its backoff outlasts the ladder's longest
// — and its reset lies after now.
func limitAhead(at time.Time, backoff time.Duration, now time.Time) bool {
	return backoff > ladderBackoffMax && !at.IsZero() && now.Before(at.Add(backoff))
}

// freezeSpan is one provider-limit freeze of a card's life: from the
// refusal that named a reset, to that reset.
type freezeSpan struct{ since, until time.Time }

// freezeSpans are the freezes timeline tl records, oldest first: every
// provider_refused line whose backoff outlasts the ladder's longest
// opens one, held to the reset its backoff names.
func freezeSpans(tl []byte) []freezeSpan {
	var out []freezeSpan
	for _, raw := range bytes.Split(tl, []byte("\n")) {
		var l lineMark
		if json.Unmarshal(raw, &l) != nil || l.Step != StepProviderRefused || l.Time.IsZero() {
			continue
		}
		if backoff := l.backoff(); backoff > ladderBackoffMax {
			out = append(out, freezeSpan{since: l.Time, until: l.Time.Add(backoff)})
		}
	}
	return out
}

// newestLine is timeline tl's newest line that has a time and, when step
// is not "", that step. It is the zero mark when no line is.
func newestLine(tl []byte, step string) lineMark {
	lines := bytes.Split(tl, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		var l lineMark
		if json.Unmarshal(lines[i], &l) == nil && !l.Time.IsZero() && (step == "" || l.Step == step) {
			return l
		}
	}
	return lineMark{}
}

// sessionStep is session s's step: by its role and model when it has a
// role, else by its attempt and model; its outcome, with the head it
// pushed, and its cost and calls from the task's audit rows between its
// start and its end. A session with no end ran up to the next session's
// start, next, or runs still when it is the last.
func (r *digest) sessionStep(ctx context.Context, taskID string, s, next *DigestSession) (DigestStep, error) {
	end, outcome := s.End, strings.ReplaceAll(cmp.Or(s.Outcome, "ended"), "_", " ")
	switch {
	case !end.IsZero():
	case next != nil:
		end, outcome = next.Start, "no end"
	default:
		end, outcome = time.Now(), "running"
	}
	w, err := r.store.SpendAndCallsBetween(ctx, taskID, s.Start, end)
	if err != nil {
		return DigestStep{}, err
	}
	if s.Outcome == string(activityio.OutcomePushed) && s.Commit != "" {
		outcome += " " + textutil.ShortSHA(s.Commit)
	}
	if s.cause != "" {
		outcome += ": " + s.cause
	}
	actor := fmt.Sprintf("%d %s", s.Attempt, policy.AliasOf(s.Model))
	if s.role != "" {
		actor = s.role + " " + policy.AliasOf(s.Model)
	}
	return DigestStep{At: s.Start, Kind: "session", Actor: strings.TrimSpace(actor),
		Outcome: outcome, CostEUR: w.EUR, Ref: DigestRef{Session: s.ID, Step: strconv.Itoa(s.line)}, state: s.Outcome, calls: w.Calls, notRun: notRunOf(s, w)}, nil
}

// notRunCut is notRunOf's word for a session that ended before the
// model answered any call of its agent, with no call refused.
const notRunCut = "cut"

// notRunOf is why session s, ended, whose calls w holds, never ran: the
// gateway's decision on the first call it refused, OutcomeNotStarted when
// its pod never started, else notRunCut. It is "" when the model answered
// one of the agent's calls or the session pushed, and for a session with
// no end line.
func notRunOf(s *DigestSession, w CallWindow) string {
	switch {
	case s.End.IsZero() || w.Answered > 0 || s.Outcome == string(activityio.OutcomePushed):
		return ""
	case w.Refused != "":
		return w.Refused
	case s.Outcome == string(activityio.OutcomeNotStarted):
		return s.Outcome
	}
	return notRunCut
}

// messageCut is the most runes of a supervisor's message a digest line
// carries.
const messageCut = 400

// messageText is a message's text for a digest line: masked, its white space
// one space, cut to messageCut runes.
func messageText(scrub *redact.Scrubber, text string) string {
	text = strings.Join(strings.Fields(scrub.String(text)), " ")
	if r := []rune(text); len(r) > messageCut {
		return string(r[:messageCut]) + "…"
	}
	return text
}

// checkinStep is a check-in's step: its moment, its verdicts by state
// and its decision, the record's when it has one. A record with no
// decision is a cut conversation: its state stays empty for the flags,
// and its outcome names the cut with the decision the line carries.
func checkinStep(scrub *redact.Scrubber, step DigestStep, l timelineLine) DigestStep {
	decision, moment := l.Decision, l.Moment
	if l.Record != nil {
		decision, moment, step.CostEUR = l.Record.Decision, cmp.Or(l.Record.Moment, moment), l.Record.CostEUR
		step.Ref.Session = cmp.Or(step.Ref.Session, l.Record.Session)
	}
	byState := map[string][]string{}
	for text, v := range l.Verdicts {
		byState[v.State] = append(byState[v.State], FindingID(text))
	}
	var parts []string
	for _, state := range []string{sessionfacts.CheckConfirmed, sessionfacts.CheckDropped, sessionfacts.CheckRemark} {
		if found := byState[state]; len(found) > 0 {
			slices.Sort(found)
			parts = append(parts, state+" "+strings.Join(found, " "))
		}
	}
	shown := cmp.Or(decision, "no decision")
	if decision == "" && l.Decision != "" {
		shown = "cut, " + l.Decision
	}
	step.Kind, step.Actor, step.Findings, step.state = "checkin", moment, byState[sessionfacts.CheckConfirmed], decision
	reason := l.Reason
	if l.Record != nil {
		reason = cmp.Or(l.Record.Reason, reason)
	}
	step.refused = strings.HasPrefix(reason, CheckinRefusedReason)
	step.Message = messageText(scrub, l.Guidance)
	step.Outcome = strings.Join(append(parts, shown), ", ")
	return step
}

// proofsStep is a gate_criteria line's step: actor gate, its head, the
// blind and open counts of a run whose entries carry a state, else the
// test criteria met and unmet, each invariant's state, the findings' ids.
// It stands at the gate's start, as the gate writes its verdict rows
// before its line.
func proofsStep(scrub *redact.Scrubber, step DigestStep, l timelineLine) DigestStep {
	started, _ := time.Parse(time.RFC3339Nano, l.Started)
	step.At = cmp.Or(started, l.Time)
	step.Kind, step.Actor, step.Findings, step.texts = "proofs", "gate", findingIDs(l.Findings), findingList(l.Findings)
	outcome := "the sandbox did not start: " + digestText(scrub, l.StartFailed)
	if l.StartFailed == "" {
		var proofs []gateresults.GateProof
		_ = json.Unmarshal(l.Proofs, &proofs)
		step.gate = proofs
		if slices.ContainsFunc(proofs, func(p gateresults.GateProof) bool { return p.State != "" }) {
			outcome = strings.Join(gateParts(proofs), ", ")
		} else {
			outcome = strings.Join(unstatedParts(proofs), ", ")
		}
	}
	step.Outcome = withFindings("at "+textutil.ShortSHA(l.Commit)+": "+outcome, step.Findings)
	return step
}

// gateParts are a stateful gate run's parts: the blind try's counts with
// its opened proofs, the opened proofs' counts, the held runs, each
// invariant's state.
func gateParts(proofs []gateresults.GateProof) []string {
	var parts []string
	for _, g := range []struct{ state, unmetWord string }{{proofBlind, "opened"}, {proofOpen, "unmet"}} {
		met, other := 0, 0
		for _, p := range proofs {
			if p.Kind == plans.CriterionTest && !p.Holdout && p.State == g.state {
				if p.Met {
					met++
				} else {
					other++
				}
			}
		}
		var terms []string
		if met > 0 {
			terms = append(terms, fmt.Sprintf("%d met", met))
		}
		if other > 0 {
			terms = append(terms, fmt.Sprintf("%d %s", other, g.unmetWord))
		}
		if len(terms) > 0 {
			parts = append(parts, g.state+" "+strings.Join(terms, " "))
		}
	}
	held := 0
	for _, p := range proofs {
		if p.State == "" && p.Outcome == "" {
			held++
		}
	}
	if held > 0 {
		parts = append(parts, fmt.Sprintf("%d held", held))
	}
	return append(parts, invariantParts(proofs)...)
}

// unstatedParts are a gate run's parts when no entry carries a state.
func unstatedParts(proofs []gateresults.GateProof) []string {
	var parts []string
	met, unmet := 0, 0
	for _, p := range proofs {
		switch {
		case p.Kind == plans.CriterionInvariant:
		case p.Met:
			met++
		default:
			unmet++
		}
	}
	if met+unmet > 0 {
		parts = append(parts, fmt.Sprintf("%d met, %d unmet", met, unmet))
	}
	parts = append(parts, invariantParts(proofs)...)
	if len(proofs) == 0 {
		parts = append(parts, "no criterion ran")
	}
	return parts
}

// invariantParts are the run's invariants, each with its state.
func invariantParts(proofs []gateresults.GateProof) []string {
	var invariants []string
	for _, p := range proofs {
		if p.Kind != plans.CriterionInvariant {
			continue
		}
		state := cmp.Or(p.Outcome, "not run")
		if p.Met {
			state = "green"
		}
		invariants = append(invariants, "invariant "+cmp.Or(p.Suite, p.ID)+" "+state)
	}
	return invariants
}

// mainStepOutcome is a proofs_at_main line's outcome: how many of its
// criteria passed, or why its sandbox never started.
func mainStepOutcome(scrub *redact.Scrubber, l timelineLine) string {
	at := textutil.ShortSHA(l.Head)
	if l.StartFailed != "" {
		return fmt.Sprintf("at main %s: the sandbox did not start: %s", at, digestText(scrub, l.StartFailed))
	}
	var entries []mainOutcome
	_ = json.Unmarshal(l.Criteria, &entries)
	met := 0
	for _, c := range entries {
		if c.Outcome == gateresults.ProofPassed {
			met++
		}
	}
	return fmt.Sprintf("at main %s: %d of %d met", at, met, len(entries))
}

// withFindings is outcome followed by the finding ids, if any.
func withFindings(outcome string, ids []string) string {
	if len(ids) == 0 {
		return outcome
	}
	return outcome + ", findings " + strings.Join(ids, " ")
}

// findingIDs are the sorted ids of the findings raw, a JSON list of
// finding texts.
func findingIDs(raw json.RawMessage) []string {
	var texts []string
	_ = json.Unmarshal(raw, &texts)
	return textIDs(texts)
}

// findingList is the texts of raw, a JSON list of findings.
func findingList(raw json.RawMessage) []string {
	var texts []string
	_ = json.Unmarshal(raw, &texts)
	return texts
}

// textIDs are the sorted ids of texts, each once.
func textIDs(texts []string) []string {
	var out []string
	for _, t := range texts {
		out = append(out, FindingID(t))
	}
	slices.Sort(out)
	return slices.Compact(out)
}
