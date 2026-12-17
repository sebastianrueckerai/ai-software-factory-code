package factoryd

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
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
	// LastStep is the step of the timeline's newest line, caseSteps are
	// the steps of the card's live cases, and at is when the digest was
	// built, the time its waits are aged to. A running card's lastCallAt
	// is its newest model call's time, and its retryDue the time the
	// newest provider_refused line's backoff ends. refusedAt and
	// refusedBackoff are that line's time and backoff, and freezes the
	// card's provider-limit freezes (freezeSpans). cases are the card's
	// cases, issueCloses whether Finish closes the issue of the card's end
	// (finishClosesIssue), and issueClosed whether its events hold its
	// issue's close, which the webhook records on an ended card. passedBy
	// is the card the queue started ahead of it (cardRows.passedBy).
	LastStep       string
	caseSteps      []cases.CaseStep
	at             time.Time
	lastCallAt     time.Time
	retryDue       time.Time
	refusedAt      time.Time
	refusedBackoff time.Duration
	freezes        []freezeSpan
	cases          []cases.Case
	issueCloses    bool
	issueClosed    bool
	passedBy       int64
	judged         map[string]gateresults.PlanProof // a plan's proofs judged cannot_pass, by id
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
	Offset               time.Duration
	Kind, Actor, Outcome string
	CostEUR              float64
	Findings             []string
	// Message is the text a supervisor sent the session, scrubbed and cut
	Message string
	Ref     DigestRef
	Count   int
	// state is the word the flags read: a session's outcome, "" while it
	// runs; a review's verdict; a check-in's decision, "" when it was cut;
	// a proofs store's flagged ids, space-joined
	state string
	// calls are a session's model calls, by the audit rows
	calls int
	// notRun is why an ended session's agent never ran (notRunOf), ""
	// when it ran or still runs
	notRun string
	// commit is the head a checks, proofs, review or audit line judged
	commit string
	// gate is a gate run's entries
	gate []gateresults.GateProof
	// texts are the finding texts of a checks, proofs, review or audit line,
	// in the order the gate raised them
	texts []string
	// atFile are the ids of an audit line's findings at a file, the ones a
	// confirmation covers
	atFile []string
	// refused marks a check-in whose every call was refused, which ended
	// as a handover with no note
	refused bool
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

// CardDigest builds task taskID's digest; ErrNotFound when there is no
// such task. A card with no timeline object digests from its rows alone.
func (r *digest) CardDigest(ctx context.Context, taskID string) (CardDigest, error) {
	rows, err := r.readCard(ctx, taskID)
	if err != nil {
		return CardDigest{}, err
	}
	return r.cardDigest(ctx, rows)
}

// cardRows are the rows a card's digest is read from: the task, its
// events oldest first, its dependencies, its cases, the steps of its
// live cases, its criteria verdicts, its helper tasks and its timeline
// object, nil when it has none; a plan task's proofs (planProofCounts) and since when
// its prover is due: its foundation card's end done, or for a plan
// without a foundation card its first card's filing, at its
// confirmation; zero while the foundation is not done, no card is filed
// or the plan owes no proof.
type cardRows struct {
	task                       kernel.Task
	events                     []kernel.Event
	deps                       []plans.Dependency
	cases                      []cases.Case
	caseSteps                  []cases.CaseStep
	verdicts                   []gateresults.CriterionVerdict
	helpers                    []kernel.Task
	timeline                   []byte
	proofsStored, proofsWanted int
	proverDue                  time.Time
	judged                     map[string]gateresults.PlanProof // CardDigest.judged
	criteria                   []plans.PlanCriterion
	// runnable are the promises of the plan of an integration card at its
	// merge approval no verdict judged that a run of the factory checks
	runnable []string
	// passedBy is the card the queue started ahead of a card that waits
	// for a work slot (PassedOver)
	passedBy int64
}

// slotWaiter reports whether queued card t waits for a work slot, a
// resumed card among them, not for a dependency, a hold, an issue or the
// project's month cap.
func slotWaiter(t kernel.Task) bool {
	return t.Status == "queued" && t.QueueSince != nil && t.Hold == nil &&
		(strings.HasPrefix(t.QueueReason, kernel.WorkBoundReason) || strings.HasPrefix(t.QueueReason, ResumedWaitReason))
}

// readCard reads task taskID's rows; ErrNotFound when there is no such
// task.
func (r *digest) readCard(ctx context.Context, taskID string) (cardRows, error) {
	t, ok, err := r.store.Task(ctx, taskID)
	if err != nil {
		return cardRows{}, err
	}
	if !ok {
		return cardRows{}, fmt.Errorf("task %s: %w", taskID, kernel.ErrNotFound)
	}
	rows := cardRows{task: t}
	if rows.events, err = r.store.TaskEvents(ctx, taskID, CardDigestEvents); err != nil {
		return cardRows{}, err
	}
	if slotWaiter(t) {
		if rows.passedBy, err = r.store.PassedOver(ctx, t, *t.QueueSince); err != nil {
			return cardRows{}, err
		}
	}
	slices.Reverse(rows.events)
	if rows.deps, err = r.store.Dependencies(ctx, taskID); err != nil {
		return cardRows{}, err
	}
	if rows.cases, err = r.store.CasesOf(ctx, taskID); err != nil {
		return cardRows{}, err
	}
	for _, c := range rows.cases {
		if c.Status != cases.CaseOpen && c.Status != cases.CaseAtHuman {
			continue
		}
		steps, err := r.store.CaseSteps(ctx, c.ID)
		if err != nil {
			return cardRows{}, err
		}
		rows.caseSteps = append(rows.caseSteps, steps...)
	}
	children, err := r.store.TasksByParent(ctx, taskID)
	if err != nil {
		return cardRows{}, err
	}
	for _, h := range children {
		if kernel.IsReport(h) {
			rows.helpers = append(rows.helpers, h)
		}
	}
	if rows.timeline, err = r.objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl"); err != nil {
		return cardRows{}, fmt.Errorf("read the timeline: %w", err)
	}
	home := taskID
	var plan plans.Plan
	if kernel.IsPlanCard(t) {
		if plan, _, err = planOfStore(ctx, r.store, t.Parent, taskID); err != nil {
			return cardRows{}, err
		}
		if gateresults.RoleOf(plan, t.PlanKey) == kernel.RoleIntegration {
			rows.criteria = plan.Criteria
		}
		if home, err = verdictHome(ctx, r.store, t, plan); err != nil {
			return cardRows{}, err
		}
	}
	if rows.verdicts, err = r.store.CriteriaVerdicts(ctx, home); err != nil {
		return cardRows{}, err
	}
	if rows.criteria != nil && t.Gate == gateresults.GateApproval {
		proofs, err := r.store.PlanProofs(ctx, t.Parent)
		if err != nil {
			return cardRows{}, err
		}
		rows.runnable = runIDs(runnableRuns(plan, proofs, rows.verdicts))
	}
	if t.Track != policy.TrackPlan {
		return rows, nil
	}
	s, err := r.planProofState(ctx, taskID)
	if err != nil || s.wanted == 0 {
		return rows, err
	}
	rows.proofsStored, rows.proofsWanted = s.stored, s.wanted
	rows.judged = map[string]gateresults.PlanProof{}
	for _, pp := range s.rows {
		if pp.Judgment == gateresults.JudgmentCannotPass {
			rows.judged[proofEntry(pp)] = pp
		}
	}
	card, named, err := r.foundationCard(ctx, taskID, s.plan)
	if err != nil || named {
		if card.Status == "done" && card.FinishedAt != nil {
			rows.proverDue = *card.FinishedAt
		}
		return rows, err
	}
	cards, err := r.store.PlanCards(ctx, taskID)
	for _, c := range cards {
		if rows.proverDue.IsZero() || c.CreatedAt.Before(rows.proverDue) {
			rows.proverDue = c.CreatedAt
		}
	}
	return rows, err
}

// cardDigest builds the digest of the card rows hold.
func (r *digest) cardDigest(ctx context.Context, rows cardRows) (CardDigest, error) {
	t := rows.task
	head, err := r.digestHead(ctx, t, rows.events)
	if err != nil {
		return CardDigest{}, err
	}
	head.ProofsStored, head.ProofsWanted = rows.proofsStored, rows.proofsWanted
	head.Criteria = len(rows.criteria)
	for _, c := range rows.criteria {
		if v, ok := StandingRow(rows.verdicts, c); ok && v.Verdict == "met" && v.Source == CriteriaSourceGate {
			if state, _ := GateEvidence(c.ID, v.Evidence); state == proofBlind {
				head.Blind++
			}
		}
	}
	lines, err := r.timelineSteps(ctx, t.ID, rows.timeline)
	if err != nil {
		return CardDigest{}, err
	}
	budget := t.BudgetEUR
	if !copiesBudget(t, rows.events) {
		if budget, err = r.expectedBudget(ctx, t, rows.events); err != nil {
			return CardDigest{}, err
		}
	}
	steps := slices.Concat([]DigestStep{filedStep(t, rows.deps)}, eventSteps(r.Scrub, t, rows.events, rows.cases, rows.deps), lines, criteriaSteps(rows.verdicts),
		helperSteps(r.Scrub, rows.helpers))
	slices.SortStableFunc(steps, func(a, b DigestStep) int { return a.At.Compare(b.At) })
	for i := range steps {
		steps[i].N, steps[i].Offset, steps[i].Count = i+1, steps[i].At.Sub(steps[0].At), 1
	}
	d := CardDigest{Head: head, Steps: steps, Waits: r.cfg.Policy().WaitsOf(t.Repository), caseSteps: rows.caseSteps, at: time.Now(), cases: rows.cases, passedBy: rows.passedBy,
		issueCloses: finishClosesIssue(t, t.Status, mergedBefore(rows.events)),
		issueClosed: slices.ContainsFunc(rows.events, func(e kernel.Event) bool { return e.Kind == kernel.EventIssueClosed }), judged: rows.judged}
	newest := newestLine(rows.timeline, "")
	d.LastStep, d.LastStepAt = newest.Step, newest.Time
	if t.Status == "running" {
		if d.lastCallAt, err = r.store.NewestCallAt(ctx, t.ID); err != nil {
			return CardDigest{}, err
		}
		if refused := newestLine(rows.timeline, StepProviderRefused); !refused.Time.IsZero() {
			d.refusedAt = refused.Time
			d.refusedBackoff = refused.backoff()
			d.retryDue = refused.Time.Add(d.refusedBackoff)
		}
	}
	d.freezes = freezeSpans(rows.timeline)
	// a promise a human judges is asked on the merge's own pages
	d.Flags = digestFlags(r.Scrub, d, rows, budget, rows.runnable)
	return d, nil
}

// digestHead is card t's head. Its events, oldest first, give its
// status's since.
func (r *digest) digestHead(ctx context.Context, t kernel.Task, events []kernel.Event) (DigestHead, error) {
	h := DigestHead{Issue: int(t.IssueNumber), BudgetEUR: t.BudgetEUR, SpentEUR: t.SpentEUR, SlotHeld: HoldsSlot(t),
		Status: t.Status, Gate: t.Gate, StatusSince: t.CreatedAt, QueueReason: t.QueueReason, QueueSince: t.QueueSince}
	if t.GateSince != nil {
		h.Since = *t.GateSince
	}
	if t.Held() {
		v, err := holdView(ctx, r.store, t)
		if err != nil {
			return DigestHead{}, err
		}
		h.Hold = v.Line
	}
	for _, e := range events {
		if e.Kind == kernel.EventTaskStatus {
			h.StatusSince = e.At
		}
	}
	if t.Track == policy.TrackPlan {
		h.Plan, h.PlanName = h.Issue, t.PlanName
	}
	if t.Parent != "" {
		p, ok, err := r.store.Task(ctx, t.Parent)
		if err != nil {
			return DigestHead{}, err
		}
		if ok && p.Track == policy.TrackPlan {
			h.Plan, h.PlanName = int(p.IssueNumber), p.PlanName
		}
	}
	own, _, err := r.store.Free(ctx, policy.HoldRequest{TaskID: t.ID, ProjectEUR: math.Inf(1)}, time.Now())
	if err != nil {
		return DigestHead{}, err
	}
	h.HoldsEUR = own.Held
	places, err := r.store.MergeQueuePlaces(ctx)
	if err != nil {
		return DigestHead{}, err
	}
	if p, ok := places[t.ID]; ok {
		h.MergeQueue = &p
	}
	return h, nil
}

// HoldsSlot is CountAdmitted's rule for one card.
func HoldsSlot(t kernel.Task) bool {
	if defaultKind(t.Kind) != "agent" || IsSlotFree(t) {
		return false
	}
	switch t.Status {
	case "running", "closing":
		return true
	case "in-review":
		return t.Gate != gateresults.GateApproval
	}
	return t.Status == "queued" && t.AdmittedAt != nil && t.ResumedAt == nil
}

// filedStep is the card's filing: by its source, against its plan
// revision, on its dependencies with their statuses.
func filedStep(t kernel.Task, deps []plans.Dependency) DigestStep {
	var parts []string
	if t.PlanRevision > 0 {
		parts = append(parts, fmt.Sprintf("revision %d", t.PlanRevision))
	}
	if len(deps) > 0 {
		on := make([]string, len(deps))
		for i, d := range deps {
			on[i] = fmt.Sprintf("#%d (%s)", d.Issue, d.Status)
		}
		parts = append(parts, "depends on "+strings.Join(on, ", "))
	}
	by := cmp.Or(t.Source, kernel.FactoryDecider)
	if t.Source == kernel.SourcePlan {
		by = "planner"
	}
	return DigestStep{At: t.CreatedAt, Kind: "filed", Actor: by, Outcome: cmp.Or(strings.Join(parts, ", "), "direct card")}
}

// eventSteps are the steps the card's events, oldest first, record. A
// status move to waiting-human is the ask's, and a final one the
// task_ended row's when the card has one.
func eventSteps(scrub *redact.Scrubber, t kernel.Task, events []kernel.Event, ofCard []cases.Case, deps []plans.Dependency) []DigestStep {
	ended := slices.ContainsFunc(events, func(e kernel.Event) bool { return e.Kind == kernel.EventTaskEnded })
	issueOf := func(id string) string {
		if i := slices.IndexFunc(deps, func(d plans.Dependency) bool { return d.TaskID == id }); i >= 0 {
			return fmt.Sprintf("#%d", deps[i].Issue)
		}
		return id
	}
	var out []DigestStep
	status := ""
	for _, e := range events {
		word := func(k string) string { s, _ := e.Detail[k].(string); return s }
		number := func(k string) int { n, _ := sessionfacts.ToInt(e.Detail[k]); return n }
		amount, _ := e.Detail["amount_eur"].(float64)
		s := DigestStep{At: e.At, Actor: eventActor(e), Ref: DigestRef{Event: strconv.FormatInt(e.ID, 10)}}
		comment := number("comment")
		if comment > 0 {
			s.Ref.Comment = strconv.Itoa(comment)
		}
		switch e.Kind {
		case kernel.EventQuestionAsked:
			i := askCaseIndex(t, e, ofCard)
			s.Kind, s.Actor, s.Outcome = "ask", "", askOutcome(scrub, t, e, ofCard, i)
			if i >= 0 {
				s.Ref.Case = strconv.FormatInt(ofCard[i].ID, 10)
			}
		case kernel.EventQuestionAnswered, kernel.EventPlanQuestionAnswered:
			s.Kind, s.Outcome = "answer", digestText(scrub, cmp.Or(word("answer"), word("decision"), "answered"))
		case kernel.EventSessionGranted:
			s.Kind, s.Outcome = "granted", "one more session"
		case kernel.EventCardFunded:
			s.Kind, s.Outcome = "funded", fmt.Sprintf("%s EUR", textutil.EUR(amount))
			if ceiling, ok := e.Detail["ceiling_eur"].(float64); ok {
				s.Kind, s.Outcome = "ceiling", fmt.Sprintf("raised to %s EUR", textutil.EUR(ceiling))
			}
		case kernel.EventCardExtended:
			parts := []string{textutil.Plural(number("sessions"), "session", "sessions")}
			if seconds := number("agent_time_s"); seconds > 0 {
				parts = append(parts, cases.MinutesWord(time.Duration(seconds)*time.Second)+" of agent time")
			}
			if from := word("inherited_from"); from != "" {
				if ceiling, ok := e.Detail["ceiling_eur"].(float64); ok && ceiling > 0 {
					parts = append(parts, fmt.Sprintf("ceiling %s EUR", textutil.EUR(ceiling)))
				}
				s.Kind, s.Outcome = "extended", fmt.Sprintf("inherited from #%d: %s", number("inherited_issue"), strings.Join(parts, ", "))
				break
			}
			s.Kind, s.Outcome = "extended", strings.Join(append(parts, fmt.Sprintf("%s EUR", textutil.EUR(amount))), ", ")
		case kernel.EventCardRetried:
			s.Kind, s.Outcome = "retried", fmt.Sprintf("as #%d", number("replacement"))
		case kernel.EventCardReplanned:
			s.Kind, s.Outcome = "replanned", "asked for a new plan"
		case kernel.EventCut:
			into, _ := e.Detail["into"].([]any)
			issues := make([]string, len(into))
			for i, n := range into {
				v, _ := sessionfacts.ToInt(n)
				issues[i] = fmt.Sprintf("#%d", v)
			}
			s.Kind, s.Outcome = "cut", fmt.Sprintf("revision %d into %s at session %d", number("revision"), strings.Join(issues, ", "), number("session"))
		case kernel.EventProofsFiled, kernel.EventProofsStored:
			s = proofsEventStep(s, e)
		case kernel.EventProofsJudged:
			s = judgedStep(s, e)
		case kernel.EventProofOpened:
			s = openedStep(s, e)
		case kernel.EventCriterionDecided:
			if word("verb") != "not_met" {
				continue
			}
			s.Kind, s.Outcome = "criteria", word("criterion")+" not met"
		case kernel.EventCardHeld:
			s.Kind, s.Outcome = "held", digestText(scrub, word("reason"))
			if n := number("release"); n > 0 {
				s.Outcome = fmt.Sprintf("until #%d is merged or done: %s", n, s.Outcome)
			}
		case kernel.EventCardHoldEnded:
			s.Kind, s.Outcome = "hold ended", "released"
			if n := number("release"); n > 0 {
				s.Outcome = fmt.Sprintf("#%d %s", n, word("status"))
			}
			if moved := word("card_status"); moved != "" {
				s.Outcome = "the card moved to " + moved
			}
		case kernel.EventDependencySet:
			s.Kind, s.Outcome = "dependency", "depends on "+issueOf(word("depends_on"))
			if removed, _ := e.Detail["removed"].(bool); removed {
				s.Outcome = "no longer " + s.Outcome
			}
		case kernel.EventApprovalRequested:
			parts := []string{word("kind")}
			if pr := number("pr"); pr > 0 {
				parts = append(parts, fmt.Sprintf("pull request #%d", pr))
			}
			if rev := number("revision"); rev > 0 {
				parts = append(parts, fmt.Sprintf("revision %d", rev))
			}
			s.Kind, s.Actor, s.Outcome = "approval", "", strings.Join(parts, ", ")
		case kernel.EventTaskEnded:
			s.Kind, s.Actor, s.Outcome = "ended", "", word("state")
			if why := word("reason"); why != "" {
				s.Outcome += ": " + digestText(scrub, why)
			}
		case kernel.EventTaskStatus:
			to := word("status")
			moved := to != status
			status = to
			s.Actor = ""
			switch {
			case !moved || to == "waiting-human" || (kernel.Final(to) && ended):
				continue
			case to == "merged":
				s.Kind, s.Outcome = "merged", fmt.Sprintf("pull request #%d", t.PRNumber)
			case kernel.Final(to):
				s.Kind, s.Outcome = "ended", to
			default:
				s.Kind, s.Outcome = "status", statusText(to, word("gate"))
			}
		default:
			continue
		}
		out = append(out, s)
	}
	return out
}

// helperSteps are the card's helper tasks as steps of its life: each when
// it was filed, by its source, with where it stands and what it spent, a
// finished one with its result.
func helperSteps(scrub *redact.Scrubber, helpers []kernel.Task) []DigestStep {
	var out []DigestStep
	for _, h := range helpers {
		outcome := statusText(h.Status, h.Gate)
		if h.SpentEUR > 0 {
			outcome += fmt.Sprintf(", %s EUR", textutil.EUR(h.SpentEUR))
		}
		if result := helperResult(h); kernel.Final(h.Status) && result != "" {
			outcome += ": " + result
		}
		out = append(out, DigestStep{At: h.CreatedAt, Kind: h.Source, Outcome: digestText(scrub, outcome)})
	}
	return out
}

// helperResult is helper task h's report on one line: a screening's
// verdict with its first reason, else the report's first line; "" for
// none.
func helperResult(h kernel.Task) string {
	report := strings.TrimSpace(h.AgentSummary)
	switch {
	case report == "":
		return ""
	case h.Source == kernel.SourceScreening:
		res := parseScreening(report)
		return strings.Join(append([]string{res.Verdict}, res.Reasons...)[:min(2, len(res.Reasons)+1)], ": ")
	}
	return textutil.FirstLine(report)
}

// openedStep is a proof_opened event's step: the criterion that opened,
// why, at the head the gate judged, its failure on one line.
func openedStep(s DigestStep, e kernel.Event) DigestStep {
	word := func(k string) string { v, _ := e.Detail[k].(string); return v }
	outcome := word("outcome")
	if outcome == gateresults.ProofFailed {
		outcome = "red"
	}
	s.Kind, s.Actor = "opened", "gate"
	s.Outcome = fmt.Sprintf("%s: %s at %s", word("criterion"), outcome, textutil.ShortSHA(word("head")))
	if line := failureLine(word("message")); line != "" {
		s.Outcome += ": " + line
	}
	return s
}

// failureLine is a proof's message as one line: its first line that is
// not a go test's banner or a passing sibling, a leading "<file>.go:<n>: "
// cut.
func failureLine(message string) string {
	for _, line := range strings.Split(message, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "Failed" || strings.HasPrefix(line, "=== RUN") ||
			strings.HasPrefix(line, "--- PASS") || strings.HasPrefix(line, "--- FAIL") || strings.HasPrefix(line, "--- SKIP") {
			continue
		}
		if file, rest, ok := strings.Cut(line, ": "); ok && goTestFile(file) {
			line = rest
		}
		return line
	}
	return ""
}

// goTestFile says whether s is a go test's "<file>.go:<n>".
func goTestFile(s string) bool {
	i := strings.LastIndex(s, ".go:")
	return i > 0 && s[i+len(".go:"):] != "" && strings.Trim(s[i+len(".go:"):], "0123456789") == ""
}

// proofsEvent is a proofs_filed or proofs_stored event's detail.
type proofsEvent struct {
	Prover string `json:"prover"`
	Commit string `json:"commit"`
	Filing int    `json:"filing"`
	Proofs []struct {
		Criterion string `json:"criterion"`
		Path      string `json:"path"`
		Suite     string `json:"suite"`
		Name      string `json:"name"`
		Outcome   string `json:"outcome"`
	} `json:"proofs"`
	Refusals []string `json:"refusals"`
	Stored   []string `json:"stored"`
	Flagged  []struct {
		Criterion string `json:"criterion"`
		Flag      string `json:"flag"`
	} `json:"flagged"`
}

// readProofsEvent is e's detail as a proofsEvent, as written or as its row
// reads back; ok false for a detail that does not decode.
func readProofsEvent(e kernel.Event) (d proofsEvent, ok bool) {
	b, err := json.Marshal(e.Detail)
	if err == nil {
		err = json.Unmarshal(b, &d)
	}
	return d, err == nil
}

// proofsEventStep is a proofs_filed or proofs_stored event's step: a
// filing's results at main and its refusals, by the prover; the store's
// count and its flags, by factoryd, the flagged ids its state; a detail
// that does not decode says so.
func proofsEventStep(s DigestStep, e kernel.Event) DigestStep {
	d, ok := readProofsEvent(e)
	s.Kind = "proofs"
	switch {
	case !ok && e.Kind == kernel.EventProofsFiled:
		s.Actor, s.Outcome = "prover", fmt.Sprintf("filing %d: unreadable detail", detailNumber(e.Detail["filing"]))
		return s
	case !ok:
		s.Actor, s.Outcome = kernel.FactoryDecider, "unreadable detail"
		return s
	}
	var parts []string
	counted := func(n int, what string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, what))
		}
	}
	if e.Kind == kernel.EventProofsFiled {
		at := map[string]int{}
		for _, p := range d.Proofs {
			if p.Outcome != "" {
				at[p.Outcome]++
			}
		}
		for _, o := range slices.Sorted(maps.Keys(at)) {
			counted(at[o], o+" at main")
		}
		counted(len(d.Refusals), "refused")
		s.Actor, s.Outcome = "prover", fmt.Sprintf("filing %d: %s", d.Filing, cmp.Or(strings.Join(parts, ", "), "no entry"))
		return s
	}
	flags := map[string]int{}
	ids := make([]string, len(d.Flagged))
	for i, f := range d.Flagged {
		flags[f.Flag]++
		ids[i] = f.Criterion
	}
	parts = []string{fmt.Sprintf("%d stored", len(d.Stored))}
	for _, f := range slices.Sorted(maps.Keys(flags)) {
		counted(flags[f], "flagged "+f)
	}
	s.Actor, s.Outcome, s.state = kernel.FactoryDecider, strings.Join(parts, ", "), strings.Join(ids, " ")
	return s
}

// askOutcome is an ask's case kind and what the case asks, its problem:
// case i of cases when the ask names one that holds a problem, else the
// case the events writer files for it (caseFromAsk).
func askOutcome(scrub *redact.Scrubber, t kernel.Task, e kernel.Event, ofCard []cases.Case, i int) string {
	if i >= 0 && ofCard[i].Problem != "" {
		out := string(ofCard[i].Kind) + ": " + digestText(scrub, ofCard[i].Problem)
		if why := factoryClosedReason(ofCard[i]); why != "" {
			out += "; closed by the factory: " + digestText(scrub, why)
		}
		return out
	}
	c, err := CaseFromAsk(t, e, "")
	if err != nil {
		return "an ask with no words"
	}
	return string(c.Kind) + ": " + digestText(scrub, c.Problem)
}

// factoryClosedReason is why the factory ended case c itself, on rung 0:
// withdrawn or resolved, "" for any other end.
func factoryClosedReason(c cases.Case) string {
	if r := c.Resolution; r != nil && r.By == kernel.FactoryDecider && r.Rung == 0 && (c.Status == cases.CaseWithdrawn || c.Status == cases.CaseResolved) {
		return r.Reason
	}
	return ""
}

// askCaseIndex is the index among cases of the case ask e opened or
// asked again, -1 for none: the case it names, else the case of its
// comment when it has one, else the newest of its kind and words opened by
// the time it was asked, as a plan question's or a human card's ask, which
// have no comment.
func askCaseIndex(t kernel.Task, e kernel.Event, ofCard []cases.Case) int {
	if id, _ := sessionfacts.ToInt(e.Detail["case_id"]); id > 0 {
		return slices.IndexFunc(ofCard, func(c cases.Case) bool { return c.ID == int64(id) })
	}
	if comment, _ := sessionfacts.ToInt(e.Detail["comment"]); comment > 0 {
		return slices.IndexFunc(ofCard, func(c cases.Case) bool { return c.CommentID == int64(comment) })
	}
	want, err := CaseFromAsk(t, e, "")
	if err != nil {
		return -1
	}
	for i, c := range slices.Backward(ofCard) {
		if c.Kind == want.Kind && c.Problem == want.Problem && !c.OpenedAt.After(e.At) {
			return i
		}
	}
	return -1
}

// criteriaSteps are the card's criteria verdicts, one step per write of a
// source: who decided, and each criterion's verdict.
func criteriaSteps(rows []gateresults.CriterionVerdict) []DigestStep {
	type write struct {
		source string
		at     int64
	}
	var out []DigestStep
	at := map[write]int{}
	for _, v := range rows {
		w := write{v.Source, v.CreatedAt.UnixNano()}
		i, ok := at[w]
		if !ok {
			i, at[w] = len(out), len(out)
			out = append(out, DigestStep{At: v.CreatedAt, Kind: "criteria", Actor: criteriaActor(v)})
		} else {
			out[i].Outcome += ", "
		}
		word := cmp.Or(v.Verdict, "undecided")
		if state, _ := GateEvidence(v.Criterion, v.Evidence); v.Verdict == "met" && v.Source == CriteriaSourceGate && state != "" {
			word += " (" + state + ")"
		}
		out[i].Outcome += v.Criterion + " " + word
	}
	return out
}

// criteriaActor is who wrote a verdict row as the digest names it: the
// source for the factory's rows, else the human.
func criteriaActor(v gateresults.CriterionVerdict) string {
	if v.DecidedBy == kernel.FactoryDecider || v.DecidedBy == "" {
		return v.Source
	}
	return v.DecidedBy
}

// digestText is the first line of s, scrubbed by scrub and then cut to fit
// a digest line, so a cut never leaves part of a credential.
func digestText(scrub *redact.Scrubber, s string) string { return cases.FirstLineCut(scrub.String(s)) }

// FindingID names a finding by its words alone: the first 12 hex of the
// sha256 of its text lowercased, runs of white space one space, trimmed.
// A review's finding and a check-in's verdict on it get the same id.
func FindingID(text string) string {
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(strings.ToLower(text)), " ")))
	return hex.EncodeToString(sum[:])[:12]
}
