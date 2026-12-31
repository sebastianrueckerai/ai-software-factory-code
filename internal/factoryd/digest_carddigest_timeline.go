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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// timelineSteps are the steps of the card's timeline tl: its sessions,
// with their cost and calls from the audit rows, check-ins, handovers,
// checks, the criteria gate's runs, reviews, audits and the revision a
// plan's session filed. A line of a kind the digest does not read, or one
// it cannot parse, is skipped; the asks and approvals there are the
// events' too, and come from them.
func (r *digest) timelineSteps(ctx context.Context, taskID string, tl []byte) ([]carddigest.DigestStep, error) {
	out, sessions := LineSteps(r.Scrub, tl)
	for i, s := range sessions {
		var next *cardfaces.DigestSession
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
func LineSteps(scrub *redact.Scrubber, tl []byte) ([]carddigest.DigestStep, []*cardfaces.DigestSession) {
	var out []carddigest.DigestStep
	var sessions []*cardfaces.DigestSession
	byID := map[string]*cardfaces.DigestSession{}
	session := func(l cardfaces.TimelineLine, line int) *cardfaces.DigestSession {
		s := byID[l.Session]
		if s == nil {
			started, _ := time.Parse(time.RFC3339Nano, l.Started)
			s = &cardfaces.DigestSession{ID: l.Session, Start: cmp.Or(started, l.Time), Line: line}
			byID[l.Session] = s
			sessions = append(sessions, s)
		}
		s.Model, s.Attempt, s.Role = cmp.Or(s.Model, l.Model), cmp.Or(s.Attempt, l.Attempt), cmp.Or(s.Role, l.Role)
		return s
	}
	for i, raw := range bytes.Split(tl, []byte("\n")) {
		var l cardfaces.TimelineLine
		if json.Unmarshal(raw, &l) != nil {
			continue
		}
		step := carddigest.DigestStep{At: l.Time, Ref: carddigest.DigestRef{Session: l.Session, Step: strconv.Itoa(i + 1)}, Commit: l.Commit}
		switch l.Step {
		case "session_start":
			s := session(l, i+1)
			s.Start, s.Line = l.Time, i+1
			continue
		case "session_end":
			s := session(l, i+1)
			s.End, s.Outcome, s.Cause = l.Time, l.Outcome, l.Cause
			continue
		case "pushed":
			if s := byID[l.Session]; s != nil {
				s.Commit = l.Commit
			}
			continue
		case "checkin":
			step = cardfaces.CheckinStep(scrub, step, l)
		case plans.StepReplan:
			step.Kind, step.Outcome = "replan", "asked for a new plan"
			if l.Card != "" {
				step.Outcome += " after card " + l.Card
			}
			work := l.Work
			if _, guidance, ok := strings.Cut(work, replanGuidanceMarker); ok {
				work = guidance
			}
			step.Message = cardfaces.MessageText(scrub, work)
		case "plan_revision":
			step.Kind, step.Outcome = "revision", fmt.Sprintf("revision %d, %s", l.Revision, textutil.Plural(l.Cards, "card", "cards"))
		case "handover":
			step.Kind, step.Outcome = "handover", cardfaces.ScrubbedLine(scrub, l.Handover)
		case "checks":
			step.Kind, step.Findings, step.Texts = "checks", cardfaces.FindingIDs(l.Findings), cardfaces.FindingList(l.Findings)
			step.Outcome = cardfaces.WithFindings(fmt.Sprintf("%s at %s", l.State, textutil.ShortSHA(l.Commit)), step.Findings)
		case "stage_findings":
			if !activityio.SentBack(l.Stage, l.To) {
				continue
			}
			step.Kind, step.Outcome = "sent_back", scrub.String(cardfaces.FoundLine(l.Stage, cardfaces.FindingList(l.Findings)))
		case "gate_criteria":
			if len(l.Proofs) == 0 && l.StartFailed == "" {
				continue
			}
			step = proofsStep(scrub, step, l)
		case "judgement":
			step.Kind, step.Actor = "judgement", policy.AliasOf(l.Model)
			step.Outcome, step.CostEUR = cmp.Or(l.Verdict, "no verdict")+": "+cardfaces.ScrubbedLine(scrub, l.Reason), l.Cost
		case "proofs_at_main":
			step.Kind, step.Actor, step.Commit = "proofs", "runner", l.Head
			step.Outcome = mainStepOutcome(scrub, l)
		case "model_review":
			step.Kind, step.Findings, step.State, step.Texts = "review", cardfaces.FindingIDs(l.Findings), l.Verdict, cardfaces.FindingList(l.Findings)
			step.Outcome = cardfaces.WithFindings(cmp.Or(l.Verdict, "no verdict"), step.Findings)
			// a follow-up holds nothing: the step counts them, its line holds them
			if n := len(l.FollowUps); n > 0 {
				step.Outcome += ", " + textutil.Plural(n, "follow-up", "follow-ups")
			}
		case StepFindingAnswer:
			var a FindingAnswerStep
			_ = json.Unmarshal(raw, &a)
			step.Kind, step.Actor, step.State, step.Findings = StepFindingAnswer, a.By, a.Answer, []string{a.Finding}
			step.Outcome, step.Message = a.Answer+" "+a.Finding, cardfaces.MessageText(scrub, a.Why)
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
			step.Kind, step.Findings, step.Texts, step.AtFile = "audit", cardfaces.TextIDs(items), items, cardfaces.TextIDs(atFile)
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

// sessionStep is session s's step: by its role and model when it has a
// role, else by its attempt and model; its outcome, with the head it
// pushed, and its cost and calls from the task's audit rows between its
// start and its end. A session with no end ran up to the next session's
// start, next, or runs still when it is the last.
func (r *digest) sessionStep(ctx context.Context, taskID string, s, next *cardfaces.DigestSession) (carddigest.DigestStep, error) {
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
		return carddigest.DigestStep{}, err
	}
	if s.Outcome == string(activityio.OutcomePushed) && s.Commit != "" {
		outcome += " " + textutil.ShortSHA(s.Commit)
	}
	if s.Cause != "" {
		outcome += ": " + s.Cause
	}
	actor := fmt.Sprintf("%d %s", s.Attempt, policy.AliasOf(s.Model))
	if s.Role != "" {
		actor = s.Role + " " + policy.AliasOf(s.Model)
	}
	return carddigest.DigestStep{At: s.Start, Kind: "session", Actor: strings.TrimSpace(actor),
		Outcome: outcome, CostEUR: w.EUR, Ref: carddigest.DigestRef{Session: s.ID, Step: strconv.Itoa(s.Line)}, State: s.Outcome, Calls: w.Calls, NotRun: cardfaces.NotRunOf(s, w)}, nil
}

// proofsStep is a gate_criteria line's step: actor gate, its head, the
// blind and open counts of a run whose entries carry a state, else the
// test criteria met and unmet, each invariant's state, the findings' ids.
// It stands at the gate's start, as the gate writes its verdict rows
// before its line.
func proofsStep(scrub *redact.Scrubber, step carddigest.DigestStep, l cardfaces.TimelineLine) carddigest.DigestStep {
	started, _ := time.Parse(time.RFC3339Nano, l.Started)
	step.At = cmp.Or(started, l.Time)
	step.Kind, step.Actor, step.Findings, step.Texts = "proofs", "gate", cardfaces.FindingIDs(l.Findings), cardfaces.FindingList(l.Findings)
	outcome := "the sandbox did not start: " + cardfaces.ScrubbedLine(scrub, l.StartFailed)
	if l.StartFailed == "" {
		var proofs []gateresults.GateProof
		_ = json.Unmarshal(l.Proofs, &proofs)
		step.Gate = proofs
		if slices.ContainsFunc(proofs, func(p gateresults.GateProof) bool { return p.State != "" }) {
			outcome = strings.Join(gateParts(proofs), ", ")
		} else {
			outcome = strings.Join(cardfaces.UnstatedParts(proofs), ", ")
		}
	}
	if l.ProofsS > 0 {
		outcome += fmt.Sprintf(" (pod started in %s, proofs ran %s)", textutil.DurationText(time.Duration(l.PodStartS)*time.Second), textutil.DurationText(time.Duration(l.ProofsS)*time.Second))
	}
	step.Outcome = cardfaces.WithFindings("at "+textutil.ShortSHA(l.Commit)+": "+outcome, step.Findings)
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
	return append(parts, cardfaces.InvariantParts(proofs)...)
}

// mainStepOutcome is a proofs_at_main line's outcome: how many of its
// criteria passed, or why its sandbox never started.
func mainStepOutcome(scrub *redact.Scrubber, l cardfaces.TimelineLine) string {
	at := textutil.ShortSHA(l.Head)
	if l.StartFailed != "" {
		return fmt.Sprintf("at main %s: the sandbox did not start: %s", at, cardfaces.ScrubbedLine(scrub, l.StartFailed))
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
