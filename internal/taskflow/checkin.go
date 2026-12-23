package taskflow

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// checkinAsk is what the next session's check-in answers (plan D): the
// findings waiting on it, each with where it came from and the priors its
// guards read, the last review's verdict, and the gates that raised them.
// parent: the session whose work the findings judge.
func (t *taskRun) checkinAsk(parent string, findings, sources []string, g gateresults.GateResults) *gateresults.CheckInAsk {
	ask := &gateresults.CheckInAsk{Moment: sessionfacts.CheckInGate, ParentSession: parent, Gates: &g}
	byID := workflow.GetVersion(t.ctx, "checkin-priors", workflow.DefaultVersion, versionCheckinPriors) >= versionCheckinPriors
	var groups map[string]*sessionfacts.PriorFinding
	var alias map[string]string
	if byID {
		ask.Priors, groups, alias = t.priorFindings()
	}
	for i, f := range findings {
		c := sessionfacts.CheckFinding{Text: f}
		if i < len(sources) {
			c.Source = sources[i]
		}
		if byID {
			c.Group = canonicalFinding(alias, carddigest.FindingID(f))
			if p := groups[c.Group]; p != nil {
				c.PriorConfirmed, c.PriorDropped = p.Confirmed, p.Dropped
			} else {
				c.Group = ""
			}
		} else {
			for _, verdicts := range t.checkinVerdicts {
				switch verdicts[f].State {
				case sessionfacts.CheckConfirmed:
					c.PriorConfirmed++
				case sessionfacts.CheckDropped:
					c.PriorDropped++
				}
			}
		}
		ask.Findings = append(ask.Findings, c)
	}
	if vs := gateresults.LastVerdict(t.reviews); vs != nil {
		ask.Review = &vs[0]
	}
	return ask
}

// priorFindings groups every check-in's verdicts by the finding they judged:
// a verdict counts under its finding id, or under the id of the finding it
// repeats. A check-in's verdicts on one finding count once. It returns the
// maxPriorFindings groups judged most recently, newest first, all groups by
// id, and the aliases that made them.
func (t *taskRun) priorFindings() (list []sessionfacts.PriorFinding, groups map[string]*sessionfacts.PriorFinding, alias map[string]string) {
	groups, alias = map[string]*sessionfacts.PriorFinding{}, map[string]string{}
	var order []string
	for _, verdicts := range t.checkinVerdicts {
		for _, text := range slices.Sorted(maps.Keys(verdicts)) {
			if id := carddigest.FindingID(text); verdicts[text].Repeats != "" && verdicts[text].Repeats != id {
				alias[id] = verdicts[text].Repeats
			}
		}
	}
	for _, verdicts := range t.checkinVerdicts {
		counted := map[string]bool{}
		for _, text := range slices.Sorted(maps.Keys(verdicts)) {
			id := canonicalFinding(alias, carddigest.FindingID(text))
			p := groups[id]
			if p == nil {
				p = &sessionfacts.PriorFinding{ID: id, Text: text}
				groups[id] = p
			}
			if counted[id] {
				continue
			}
			counted[id] = true
			order = append(slices.DeleteFunc(order, func(o string) bool { return o == id }), id)
			switch verdicts[text].State {
			case sessionfacts.CheckConfirmed:
				p.Confirmed++
			case sessionfacts.CheckDropped:
				p.Dropped++
			}
		}
	}
	slices.Reverse(order)
	for _, id := range order[:min(len(order), maxPriorFindings)] {
		list = append(list, *groups[id])
	}
	return list, groups, alias
}

// maxPriorFindings bounds the earlier findings a statement lists: the most
// recently judged ones.
const maxPriorFindings = 20

// canonicalFinding is the id a finding counts under: the earlier finding a
// check-in named it a repeat of, followed to the first, else its own id.
func canonicalFinding(alias map[string]string, id string) string {
	for range len(alias) + 1 {
		next, ok := alias[id]
		if !ok || next == id {
			break
		}
		id = next
	}
	return id
}

// deadAsk is the dead moment's ask (plan E): no findings wait, the stop
// reason is what the last session stopped on, and the handover is the ask.
func (t *taskRun) deadAsk(stop string, gates *gateresults.GateResults) *gateresults.CheckInAsk {
	return &gateresults.CheckInAsk{Moment: sessionfacts.CheckInDead, ParentSession: t.deadFrom, Stop: stop, Gates: gates}
}

// recordCheckin keeps a check-in on the timeline beside the review it
// judged, and its handover note as its own step: a new run rebuilds the
// reviews' verdicts from the checkin steps (Reconcile).
func (t *taskRun) recordCheckin(res activityio.SessionResult) {
	ck := res.CheckIn
	detail := map[string]any{
		"round": len(t.reviews), "decision": t.momentDecision(ck), "reason_kind": ck.ReasonKind, "reason": ck.Reason,
	}
	if len(ck.Verdicts) > 0 {
		detail["verdicts"] = ck.Verdicts
	}
	if ck.Record != nil {
		detail["record"] = ck.Record
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "checkin", detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record check-in", "error", err)
	}
	if t.momentDecision(ck) != sessionfacts.CheckHandover {
		return
	}
	handover := map[string]any{"handover": ck.Handover, "session": res.SessionID}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "handover", handover).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record handover", "error", err)
	}
}

// momentDecision is the one place the run reads a moment's decision, on
// the rungs' action names behind the checkin-decision change id. A run
// from before the change carries the moments' own names — human,
// dropped_all, message — which fold onto hand_up, reverify and a continue
// that carries its guidance; the handover, the one decision the run acts
// on, kept its name and value on both sides, so a history from before
// replays the same steps.
func (t *taskRun) momentDecision(ck *gateresults.CheckInOutcome) string {
	if t.checkinDecision >= versionCheckinDecision {
		return ck.Decision
	}
	switch ck.Decision {
	case "human":
		return cases.RungHandUp
	case "dropped_all":
		return cases.ActReverify
	case "message":
		return cases.ActContinue
	}
	return ck.Decision
}

// checkinAnswer takes a human's answer to a check-in stop whose session
// started from head and pushed pushed, "" for nothing. from is the head
// the card goes on from: the session's own push.
// verify: the answer verifies from again instead of buying the session,
// as a spend stop's does with the pull request open;
// the call cap's and the time cap's buys the session.
func (t *taskRun) checkinAnswer(u *kernel.TaskUsage, s checkinStop, open bool, pushed, head string) (from string, verify bool) {
	head = cmp.Or(pushed, head)
	switch {
	case s.callCap:
		t.lastCheckinStop.Granted = true
	case s.spend && open:
		return head, true
	}
	return head, false
}

// checkinStop is a check-in stop as its answer reads it: under spend, and
// of those the call cap or the time cap reached.
type checkinStop struct{ spend, callCap bool }

// checkinStopOf is the cap the check-in of res stopped at (CheckinStop*),
// the kind of its own outcome, "" for any other stop.
func checkinStopOf(res activityio.SessionResult) string {
	if res.CheckIn == nil {
		return ""
	}
	switch res.CheckIn.ReasonKind {
	case sessionfacts.CheckCallCap:
		return CheckinStopCallCap
	case sessionfacts.CheckTimeCap:
		return CheckinStopTimeCap
	}
	return ""
}

// marksKept: the run takes the checkin-mark change (versionCheckinMark),
// read where a check-in stop's mark is kept or a restored one is taken.
func (t *taskRun) marksKept() bool {
	return workflow.GetVersion(t.ctx, "checkin-mark", workflow.DefaultVersion, versionCheckinMark) >= versionCheckinMark
}

// RepeatAsk is the stop a check-in stop with mark asks instead of its
// own when it repeats the stop with prev, none (an empty reason) for none:
// the restart's unchanged head when prev's answer bought one, else the
// deadlock's when the branch's head and the card's sessions the console
// raised are unchanged. A failed check-in's repeat keeps its kind, any
// other's asks under spend.
func RepeatAsk(prev, mark activityio.CheckinStopMark) cases.Stop {
	if prev.Tip == "" || prev.Tip != mark.Tip {
		return cases.Stop{}
	}
	same := prev.RaisedSessions == mark.RaisedSessions
	sha := textutil.ShortSHA(mark.Tip)
	kind := sessionfacts.CheckSpend
	if sessionfacts.CheckinFailedKind(mark.Kind) {
		kind = mark.Kind
	}
	label := "check-in: " + kind + ": "
	switch {
	case prev.Granted:
		return checkinCase(kind, false, label+fmt.Sprintf("The restart produced no new commit — the head is still %s. What should the agent do?", sha))
	case same && !sessionfacts.CheckinFailedKind(mark.Kind):
		return checkinCase(kind, true, label+fmt.Sprintf("%s: the head %s and the card's limits are unchanged since the last stop. Give the card more room, overrule the review, end the card, or leave it waiting.", DeadlockAskMark, sha))
	}
	return cases.Stop{}
}

// CheckinReason is the stop of a check-in that stopped for a human: its
// kind, its reason and the work state, the findings and the review's
// verdict; capStop is the check-in spend stop it is (checkinStopOf).
// CheckinReason is the stop of a check-in of kind that asks reason, at the
// time cap when cap is the time cap's, with the work state of findings and
// review.
func CheckinReason(kind, reason string, cap time.Duration, findings []sessionfacts.CheckFinding, review *gateresults.Review) cases.Stop {
	s := checkinCase(kind, false, "check-in: "+kind+": "+reason+workStateLines(findings, review))
	if s.Kind == casekinds.CaseCheckinFailed && kind != sessionfacts.CheckUnreadable {
		s.Facts[cases.FactAtCap] = true
	}
	if cap > 0 {
		s.Facts[cases.FactCap] = cap.String()
	}
	return s
}

// checkinCase is the stop of a check-in of kind that asks reason: a failed
// check-in's, a spend stop's at capStop (checkinStopOf) as the cap's
// failure, the deadlock's of a repeat, the budget's share, a policy
// class's, else a check-in's that hands the card up.
func checkinCase(kind string, deadlock bool, reason string) cases.Stop {
	s := cases.Stop{Reason: reason, Kind: casekinds.CaseCheckinHuman, Facts: map[string]any{"reason_kind": kind}}
	switch {
	case sessionfacts.CheckinFailedKind(kind):
		s.Kind = casekinds.CaseCheckinFailed
	case deadlock:
		s.Kind, s.Facts = casekinds.CaseFindingsRepeated, nil
	case kind == sessionfacts.CheckSpend:
		s.Kind, s.Facts = casekinds.CaseCheckinShare, nil
	case kind == sessionfacts.CheckPolicyClass:
		s.Kind = casekinds.CasePolicyClass
	}
	return s
}

// dispute asks a human once about the findings the review kept against a
// refutation whose evidence code read: the models do not agree, and the
// review is the one place that decides no further. The ask is the
// findings-repeated one, whose face offers the overrule. The answer's
// overrule checks head again with the findings ended; room or no answer
// sends them back to the agent. stop: the answer decided the run's step.
func (t *taskRun) dispute(head string, disputed []gateresults.DisputedFinding) (verdict, bool) {
	fresh := slices.DeleteFunc(slices.Clone(disputed), func(d gateresults.DisputedFinding) bool { return t.disputesAsked[d.ID] })
	if len(fresh) == 0 {
		return verdict{}, false
	}
	if t.disputesAsked == nil {
		t.disputesAsked = map[string]bool{}
	}
	for _, d := range fresh {
		t.disputesAsked[d.ID] = true
	}
	final, why, changes := t.awaitHuman(DisputeStop(fresh), nil)
	reverify := t.resolution != nil && t.resolution.Action == cases.ActReverify
	if v, stop := t.gateAnswered(final, why, changes); stop {
		return v, true
	}
	if reverify {
		return t.verify(head), true
	}
	return verdict{}, false
}

// DisputeStop is the findings-repeated ask on findings the review kept
// against a refutation code read: each finding, its refutation with its
// evidence as code read it, and the review's why.
func DisputeStop(disputed []gateresults.DisputedFinding) cases.Stop {
	var b strings.Builder
	b.WriteString("The review kept a finding that was refuted with evidence code read: the review and the refutation disagree.")
	ids := make([]string, 0, len(disputed))
	for _, d := range disputed {
		ids = append(ids, d.ID)
		fmt.Fprintf(&b, "\n- finding %s: %s\n  refuted by %s: %s", d.ID, d.Text, activityio.Answerer(d.By), d.Refuted)
		for _, e := range d.Evidence {
			fmt.Fprintf(&b, "\n  evidence: %s", e)
		}
		fmt.Fprintf(&b, "\n  the review kept it: %s", d.Kept)
	}
	return cases.Stop{Reason: b.String(), Kind: casekinds.CaseFindingsRepeated, Facts: map[string]any{cases.FactDisputed: ids}}
}

// stopFamily is the kind the repeat guard compares: a stop recorded before
// the failures had kinds of their own carries spend on a cap and no kind on
// an unreadable answer.
func stopFamily(kind string) string {
	switch kind {
	case sessionfacts.CheckTimeCap, sessionfacts.CheckCallCap:
		return sessionfacts.CheckSpend
	case sessionfacts.CheckUnreadable:
		return ""
	}
	return kind
}

// checkinSpendKind says kind is a check-in stop on the card's spend or on a
// cap of the check-in itself, whose answer buys the session: a
// run recorded before the caps had kinds of their own carries CheckSpend
// on them.
func checkinSpendKind(kind string) bool {
	return kind == sessionfacts.CheckSpend || kind == sessionfacts.CheckTimeCap || kind == sessionfacts.CheckCallCap
}

// The check-in's spend stops, which a check-in spend case keeps in its
// facts as checkin_stop.
const (
	CheckinStopCallCap = "call_cap"
	CheckinStopTimeCap = "time_cap"
)

// DeadlockAskMark is the mark a repeated check-in's stop carries where it
// names an owner decision (the repeat guard, workflow.go): a stop that
// carries it offers the decision as the exits.
const (
	DeadlockAskMark = "No reply can change this"
)
