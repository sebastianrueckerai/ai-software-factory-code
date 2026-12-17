package factoryd

import (
	"cmp"
	"context"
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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// CardDigest builds task taskID's digest; ErrNotFound when there is no
// such task. A card with no timeline object digests from its rows alone.
func (r *digest) CardDigest(ctx context.Context, taskID string) (carddigest.CardDigest, error) {
	rows, err := r.readCard(ctx, taskID)
	if err != nil {
		return carddigest.CardDigest{}, err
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
		(strings.HasPrefix(t.QueueReason, kernel.WorkBoundReason) || strings.HasPrefix(t.QueueReason, cardfaces.ResumedWaitReason))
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
	if rows.events, err = r.store.TaskEvents(ctx, taskID, carddigest.CardDigestEvents); err != nil {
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
func (r *digest) cardDigest(ctx context.Context, rows cardRows) (carddigest.CardDigest, error) {
	t := rows.task
	head, err := r.digestHead(ctx, t, rows.events)
	if err != nil {
		return carddigest.CardDigest{}, err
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
		return carddigest.CardDigest{}, err
	}
	budget := t.BudgetEUR
	if !copiesBudget(t, rows.events) {
		if budget, err = r.expectedBudget(ctx, t, rows.events); err != nil {
			return carddigest.CardDigest{}, err
		}
	}
	steps := slices.Concat([]carddigest.DigestStep{filedStep(t, rows.deps)}, eventSteps(r.Scrub, t, rows.events, rows.cases, rows.deps), lines, criteriaSteps(rows.verdicts),
		helperSteps(r.Scrub, rows.helpers))
	slices.SortStableFunc(steps, func(a, b carddigest.DigestStep) int { return a.At.Compare(b.At) })
	for i := range steps {
		steps[i].N, steps[i].Offset, steps[i].Count = i+1, steps[i].At.Sub(steps[0].At), 1
	}
	d := carddigest.CardDigest{Head: head, Steps: steps, Waits: r.cfg.Policy().WaitsOf(t.Repository), CaseSteps: rows.caseSteps, At: time.Now(), Cases: rows.cases, PassedBy: rows.passedBy,
		IssueCloses: finishClosesIssue(t, t.Status, mergedBefore(rows.events)),
		IssueClosed: slices.ContainsFunc(rows.events, func(e kernel.Event) bool { return e.Kind == kernel.EventIssueClosed }), Judged: rows.judged}
	newest := newestLine(rows.timeline, "")
	d.LastStep, d.LastStepAt = newest.Step, newest.Time
	if t.Status == "running" {
		if d.LastCallAt, err = r.store.NewestCallAt(ctx, t.ID); err != nil {
			return carddigest.CardDigest{}, err
		}
		if refused := newestLine(rows.timeline, cardfaces.StepProviderRefused); !refused.Time.IsZero() {
			d.RefusedAt = refused.Time
			d.RefusedBackoff = refused.backoff()
			d.RetryDue = refused.Time.Add(d.RefusedBackoff)
		}
	}
	d.Freezes = freezeSpans(rows.timeline)
	// a promise a human judges is asked on the merge's own pages
	d.Flags = digestFlags(r.Scrub, d, rows, budget, rows.runnable)
	return d, nil
}

// digestHead is card t's head. Its events, oldest first, give its
// status's since.
func (r *digest) digestHead(ctx context.Context, t kernel.Task, events []kernel.Event) (carddigest.DigestHead, error) {
	h := carddigest.DigestHead{Issue: int(t.IssueNumber), BudgetEUR: t.BudgetEUR, SpentEUR: t.SpentEUR, SlotHeld: HoldsSlot(t),
		Status: t.Status, Gate: t.Gate, StatusSince: t.CreatedAt, QueueReason: t.QueueReason, QueueSince: t.QueueSince}
	if t.GateSince != nil {
		h.Since = *t.GateSince
	}
	if t.Held() {
		v, err := holdView(ctx, r.store, t)
		if err != nil {
			return carddigest.DigestHead{}, err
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
			return carddigest.DigestHead{}, err
		}
		if ok && p.Track == policy.TrackPlan {
			h.Plan, h.PlanName = int(p.IssueNumber), p.PlanName
		}
	}
	own, _, err := r.store.Free(ctx, policy.HoldRequest{TaskID: t.ID, ProjectEUR: math.Inf(1)}, time.Now())
	if err != nil {
		return carddigest.DigestHead{}, err
	}
	h.HoldsEUR = own.Held
	places, err := r.store.MergeQueuePlaces(ctx)
	if err != nil {
		return carddigest.DigestHead{}, err
	}
	if p, ok := places[t.ID]; ok {
		h.MergeQueue = &p
	}
	return h, nil
}

// filedStep is the card's filing: by its source, against its plan
// revision, on its dependencies with their statuses.
func filedStep(t kernel.Task, deps []plans.Dependency) carddigest.DigestStep {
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
	return carddigest.DigestStep{At: t.CreatedAt, Kind: "filed", Actor: by, Outcome: cmp.Or(strings.Join(parts, ", "), "direct card")}
}

// eventSteps are the steps the card's events, oldest first, record. A
// status move to waiting-human is the ask's, and a final one the
// task_ended row's when the card has one.
func eventSteps(scrub *redact.Scrubber, t kernel.Task, events []kernel.Event, ofCard []cases.Case, deps []plans.Dependency) []carddigest.DigestStep {
	ended := slices.ContainsFunc(events, func(e kernel.Event) bool { return e.Kind == kernel.EventTaskEnded })
	issueOf := func(id string) string {
		if i := slices.IndexFunc(deps, func(d plans.Dependency) bool { return d.TaskID == id }); i >= 0 {
			return fmt.Sprintf("#%d", deps[i].Issue)
		}
		return id
	}
	var out []carddigest.DigestStep
	status := ""
	for _, e := range events {
		word := func(k string) string { s, _ := e.Detail[k].(string); return s }
		number := func(k string) int { n, _ := sessionfacts.ToInt(e.Detail[k]); return n }
		amount, _ := e.Detail["amount_eur"].(float64)
		s := carddigest.DigestStep{At: e.At, Actor: eventActor(e), Ref: carddigest.DigestRef{Event: strconv.FormatInt(e.ID, 10)}}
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
				s.Kind, s.Outcome = "status", carddigest.StatusText(to, word("gate"))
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
func helperSteps(scrub *redact.Scrubber, helpers []kernel.Task) []carddigest.DigestStep {
	var out []carddigest.DigestStep
	for _, h := range helpers {
		outcome := carddigest.StatusText(h.Status, h.Gate)
		if h.SpentEUR > 0 {
			outcome += fmt.Sprintf(", %s EUR", textutil.EUR(h.SpentEUR))
		}
		if result := helperResult(h); kernel.Final(h.Status) && result != "" {
			outcome += ": " + result
		}
		out = append(out, carddigest.DigestStep{At: h.CreatedAt, Kind: h.Source, Outcome: digestText(scrub, outcome)})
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
func openedStep(s carddigest.DigestStep, e kernel.Event) carddigest.DigestStep {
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
func proofsEventStep(s carddigest.DigestStep, e kernel.Event) carddigest.DigestStep {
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
	s.Actor, s.Outcome, s.State = kernel.FactoryDecider, strings.Join(parts, ", "), strings.Join(ids, " ")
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
func criteriaSteps(rows []gateresults.CriterionVerdict) []carddigest.DigestStep {
	type write struct {
		source string
		at     int64
	}
	var out []carddigest.DigestStep
	at := map[write]int{}
	for _, v := range rows {
		w := write{v.Source, v.CreatedAt.UnixNano()}
		i, ok := at[w]
		if !ok {
			i, at[w] = len(out), len(out)
			out = append(out, carddigest.DigestStep{At: v.CreatedAt, Kind: "criteria", Actor: criteriaActor(v)})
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

// GateEvidence is the evidence of criterion id's row in its parts, as
// gateRows and criterionLine write it: its state, blind or open ("" for
// none), and its line without the state and the "criterion <id>: " it
// leads with. A row of another writer is its line whole.
func GateEvidence(id, evidence string) (state, line string) {
	line = evidence
	for _, s := range []string{proofBlind, proofOpen} {
		if rest, ok := strings.CutPrefix(line, s+": "); ok {
			state, line = s, rest
			break
		}
	}
	return state, strings.TrimPrefix(line, "criterion "+id+": ")
}

// judgedStep is a proofs_judged event's step: the judgments by count, and
// whether the criteria the cards cannot meet went back to the planner. Its
// state is the ids that climb, each a proof_cannot_pass flag.
func judgedStep(s carddigest.DigestStep, e kernel.Event) carddigest.DigestStep {
	var d struct {
		Judged []struct {
			Judgment string `json:"judgment"`
		} `json:"judged"`
		Climbs    []string `json:"climbs"`
		Replanned bool     `json:"replanned"`
		Refused   string   `json:"replan_refused"`
		Spent     bool     `json:"replan_spent"`
	}
	b, err := json.Marshal(e.Detail)
	if err == nil {
		err = json.Unmarshal(b, &d)
	}
	s.Kind, s.Actor = "judged", kernel.FactoryDecider
	if err != nil {
		s.Outcome = "unreadable detail"
		return s
	}
	n := map[string]int{}
	for _, j := range d.Judged {
		n[j.Judgment]++
	}
	var parts []string
	for _, k := range []string{gateresults.JudgmentCanPass, gateresults.JudgmentCannotPass, gateresults.JudgmentUnclear} {
		if n[k] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n[k], k))
		}
	}
	switch {
	case d.Replanned:
		parts = append(parts, "the plan went back to its planner")
	case d.Refused != "":
		parts = append(parts, "the plan took no replan")
	case d.Spent:
		parts = append(parts, "a judgment of this plan had its planner round already")
	}
	s.Outcome, s.State = strings.Join(parts, ", "), strings.Join(d.Climbs, " ")
	return s
}

// mergedBefore reports whether a card's events hold its move to merged: a
// card that ends done after it finishes after its merge.
func mergedBefore(events []kernel.Event) bool {
	return slices.ContainsFunc(events, func(e kernel.Event) bool { return e.Kind == kernel.EventTaskStatus && e.Detail["status"] == "merged" })
}
