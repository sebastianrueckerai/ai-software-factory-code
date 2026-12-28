package factoryd

import (
	"cmp"
	"context"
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

// readCard reads task taskID's rows; ErrNotFound when there is no such
// task.
func (r *digest) readCard(ctx context.Context, taskID string) (cardfaces.CardRows, error) {
	t, ok, err := r.store.Task(ctx, taskID)
	if err != nil {
		return cardfaces.CardRows{}, err
	}
	if !ok {
		return cardfaces.CardRows{}, fmt.Errorf("task %s: %w", taskID, kernel.ErrNotFound)
	}
	rows := cardfaces.CardRows{Task: t}
	if rows.Events, err = r.store.TaskEvents(ctx, taskID, carddigest.CardDigestEvents); err != nil {
		return cardfaces.CardRows{}, err
	}
	slices.Reverse(rows.Events)
	if rows.Deps, err = r.store.Dependencies(ctx, taskID); err != nil {
		return cardfaces.CardRows{}, err
	}
	if rows.Cases, err = r.store.CasesOf(ctx, taskID); err != nil {
		return cardfaces.CardRows{}, err
	}
	for _, c := range rows.Cases {
		if c.Status != cases.CaseOpen && c.Status != cases.CaseAtHuman {
			continue
		}
		steps, err := r.store.CaseSteps(ctx, c.ID)
		if err != nil {
			return cardfaces.CardRows{}, err
		}
		rows.CaseSteps = append(rows.CaseSteps, steps...)
	}
	children, err := r.store.TasksByParent(ctx, taskID)
	if err != nil {
		return cardfaces.CardRows{}, err
	}
	for _, h := range children {
		if kernel.IsReport(h) {
			rows.Helpers = append(rows.Helpers, h)
		}
	}
	if rows.Timeline, err = r.objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl"); err != nil {
		return cardfaces.CardRows{}, fmt.Errorf("read the timeline: %w", err)
	}
	home := taskID
	var plan plans.Plan
	if kernel.IsPlanCard(t) {
		if plan, _, err = planOfStore(ctx, r.store, t.Parent, taskID); err != nil {
			return cardfaces.CardRows{}, err
		}
		if stageIntegration(plan, t.PlanKey) {
			rows.Criteria = plan.Criteria
		}
		if home, err = verdictHome(ctx, r.store, t, plan); err != nil {
			return cardfaces.CardRows{}, err
		}
	}
	if rows.Verdicts, err = r.store.CriteriaVerdicts(ctx, home); err != nil {
		return cardfaces.CardRows{}, err
	}
	if rows.Criteria != nil && t.Gate == gateresults.GateApproval {
		proofs, err := r.store.PlanProofs(ctx, t.Parent)
		if err != nil {
			return cardfaces.CardRows{}, err
		}
		rows.Runnable = runIDs(runnableRuns(plan, proofs, rows.Verdicts, r.autonomyOf(t)))
	}
	if t.Track != policy.TrackPlan {
		return rows, nil
	}
	s, err := r.planProofState(ctx, taskID)
	if err != nil || s.wanted == 0 {
		return rows, err
	}
	rows.ProofsStored, rows.ProofsWanted = s.stored, s.wanted
	rows.Judged = map[string]gateresults.PlanProof{}
	for _, pp := range s.rows {
		if pp.Judgment == gateresults.JudgmentCannotPass {
			rows.Judged[proofEntry(pp)] = pp
		}
	}
	prover, open, err := r.store.ReportOf(ctx, taskID, kernel.SourceProver)
	if err != nil {
		return rows, err
	}
	if open && kernel.Final(prover.Status) {
		again, err := r.proverReopens(ctx, taskID, prover, s)
		if err != nil {
			return rows, err
		}
		rows.ProverEnded = !again
	}
	card, named, err := r.foundationCard(ctx, taskID, s.plan)
	if err != nil || named {
		if card.Status == "done" && card.FinishedAt != nil {
			rows.ProverDue = *card.FinishedAt
		}
		return rows, err
	}
	cards, err := r.store.PlanCards(ctx, taskID)
	stage := stageCards(s.plan)
	for _, c := range cards {
		if slices.ContainsFunc(stage, func(pc plans.PlanCard) bool { return pc.Key == c.PlanKey }) && (rows.ProverDue.IsZero() || c.CreatedAt.Before(rows.ProverDue)) {
			rows.ProverDue = c.CreatedAt
		}
	}
	return rows, err
}

// cardDigest builds the digest of the card rows hold.
func (r *digest) cardDigest(ctx context.Context, rows cardfaces.CardRows) (carddigest.CardDigest, error) {
	t := rows.Task
	head, err := r.digestHead(ctx, t, rows.Events)
	if err != nil {
		return carddigest.CardDigest{}, err
	}
	head.ProofsStored, head.ProofsWanted = rows.ProofsStored, rows.ProofsWanted
	head.Criteria = len(rows.Criteria)
	for _, c := range rows.Criteria {
		if v, ok := StandingRow(rows.Verdicts, c); ok && v.Verdict == "met" && v.Source == CriteriaSourceGate {
			if state, _ := GateEvidence(c.ID, v.Evidence); state == proofBlind {
				head.Blind++
			}
		}
	}
	lines, err := r.timelineSteps(ctx, t.ID, rows.Timeline)
	if err != nil {
		return carddigest.CardDigest{}, err
	}
	budget := t.BudgetEUR
	if !cardfaces.CopiesBudget(t, rows.Events) {
		if budget, err = r.expectedBudget(ctx, t, rows.Events); err != nil {
			return carddigest.CardDigest{}, err
		}
	}
	steps := slices.Concat([]carddigest.DigestStep{cardfaces.FiledStep(t, rows.Deps)}, eventSteps(r.Scrub, t, rows.Events, rows.Cases, rows.Deps), lines, criteriaSteps(rows.Verdicts),
		helperSteps(r.Scrub, rows.Helpers))
	slices.SortStableFunc(steps, func(a, b carddigest.DigestStep) int { return a.At.Compare(b.At) })
	for i := range steps {
		steps[i].N, steps[i].Count = i+1, 1
	}
	d := carddigest.CardDigest{Head: head, Steps: steps, Waits: r.cfg.Policy().WaitsOf(t.Repository), CaseSteps: rows.CaseSteps, At: time.Now(), Cases: rows.Cases,
		IssueCloses: finishClosesIssue(t, t.Status, cardfaces.MergedBefore(rows.Events)),
		IssueClosed: slices.ContainsFunc(rows.Events, func(e kernel.Event) bool { return e.Kind == kernel.EventIssueClosed }), Judged: rows.Judged}
	newest := cardfaces.NewestLine(rows.Timeline, "")
	d.LastStep, d.LastStepAt = newest.Step, newest.Time
	if t.Status == "running" {
		if d.LastCallAt, err = r.store.NewestCallAt(ctx, t.ID); err != nil {
			return carddigest.CardDigest{}, err
		}
		if refused := cardfaces.NewestLine(rows.Timeline, cardfaces.StepProviderRefused); !refused.Time.IsZero() {
			d.RefusedAt = refused.Time
			d.RefusedBackoff = refused.Backoff()
			d.RetryDue = refused.Time.Add(d.RefusedBackoff)
		}
	}
	d.Freezes = cardfaces.FreezeSpans(rows.Timeline)
	// a promise a human judges is asked on the merge's own pages
	d.Flags = digestFlags(r.Scrub, d, rows, budget, rows.Runnable)
	return d, nil
}

// digestHead is card t's head. Its events, oldest first, give its
// status's since.
func (r *digest) digestHead(ctx context.Context, t kernel.Task, events []kernel.Event) (carddigest.DigestHead, error) {
	h := carddigest.DigestHead{Issue: int(t.IssueNumber), BudgetEUR: t.BudgetEUR, SpentEUR: t.SpentEUR, SlotHeld: HoldsSlot(t),
		Status: t.Status, Gate: t.Gate, StatusSince: t.CreatedAt, QueueReason: t.QueueReason, QueueFactory: t.QueueFactory, QueueSince: t.QueueSince}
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
		s := carddigest.DigestStep{At: e.At, Actor: e.Actor, Ref: carddigest.DigestRef{Event: strconv.FormatInt(e.ID, 10)}}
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
			s.Kind, s.Outcome = "answer", cardfaces.ScrubbedLine(scrub, cmp.Or(word("answer"), word("decision"), "answered"))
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
			s.Kind, s.Outcome, s.Message = "replanned", "asked for a new plan", cardfaces.MessageText(scrub, word("comment"))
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
			s = cardfaces.JudgedStep(s, e)
		case kernel.EventProofsSentBack:
			sent, _ := e.Detail["proofs"].([]any)
			var ids []string
			for _, id := range sent {
				ids = append(ids, fmt.Sprint(id))
			}
			by, _ := e.Detail["by"].(string)
			s.Kind, s.Actor, s.Outcome = "judged", cmp.Or(by, kernel.FactoryDecider), "sent back to the prover: "+textutil.AndList(ids)
		case kernel.EventProofOpened:
			s = cardfaces.OpenedStep(s, e)
		case kernel.EventCriterionDecided:
			if word("verb") != "not_met" {
				continue
			}
			s.Kind, s.Outcome = "criteria", word("criterion")+" not met"
		case kernel.EventCardHeld:
			s.Kind, s.Outcome = "held", cardfaces.ScrubbedLine(scrub, word("reason"))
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
			if n := number("in_place_of"); n > 0 {
				s.Outcome += fmt.Sprintf(" in place of #%d", n)
			}
			if why := word("reason"); why != "" {
				s.Outcome += ": " + why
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
				s.Outcome += ": " + cardfaces.ScrubbedLine(scrub, why)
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
		out = append(out, carddigest.DigestStep{At: h.CreatedAt, Kind: h.Source, Outcome: cardfaces.ScrubbedLine(scrub, outcome)})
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

// proofsEventStep is a proofs_filed or proofs_stored event's step: a
// filing's refusals, or that it is stored for its run, by the prover; a
// run's results at main, by the prover; the store's count, by factoryd; a
// detail that does not decode says so.
func proofsEventStep(s carddigest.DigestStep, e kernel.Event) carddigest.DigestStep {
	d, ok := cardfaces.ReadProofsEvent(e)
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
		if d.Run > 0 {
			parts = slices.Insert(parts, 0, fmt.Sprintf("run %d", d.Run))
		}
		s.Actor, s.Outcome = "prover", fmt.Sprintf("filing %d: %s", d.Filing, cmp.Or(strings.Join(parts, ", "), "stored for its run at main"))
		return s
	}
	s.Actor, s.Outcome = kernel.FactoryDecider, fmt.Sprintf("%d stored", len(d.Stored))
	return s
}

// askOutcome is an ask's case kind and what the case asks, its problem:
// case i of cases when the ask names one that holds a problem, else the
// case the events writer files for it (caseFromAsk).
func askOutcome(scrub *redact.Scrubber, t kernel.Task, e kernel.Event, ofCard []cases.Case, i int) string {
	if i >= 0 && ofCard[i].Problem != "" {
		out := string(ofCard[i].Kind) + ": " + cardfaces.ScrubbedLine(scrub, ofCard[i].Problem)
		if why := cardfaces.FactoryClosedReason(ofCard[i]); why != "" {
			out += "; closed by the factory: " + cardfaces.ScrubbedLine(scrub, why)
		}
		return out
	}
	c, err := CaseFromAsk(t, e, "")
	if err != nil {
		return "an ask with no words"
	}
	return string(c.Kind) + ": " + cardfaces.ScrubbedLine(scrub, c.Problem)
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
			out = append(out, carddigest.DigestStep{At: v.CreatedAt, Kind: "criteria", Actor: cardfaces.CriteriaActor(v)})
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
