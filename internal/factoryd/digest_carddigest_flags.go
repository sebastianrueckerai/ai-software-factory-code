package factoryd

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// expectedBudget is the budget card t holds when nothing moved it but its
// events: its filing's budget plus every card_funded and card_extended
// amount. The filing's budget is the one its card_created row records.
// A card filed before the rows recorded it starts from the policy's
// (policy.CardBudget, as intake and the planner file a card).
func (r *digest) expectedBudget(ctx context.Context, t kernel.Task, events []kernel.Event) (float64, error) {
	var eur float64
	filed := false
	if i := slices.IndexFunc(events, func(e kernel.Event) bool { return e.Kind == kernel.EventCardCreated }); i >= 0 {
		eur, filed = events[i].Detail["budget_eur"].(float64)
	}
	if !filed {
		p, _, err := r.store.ProjectByRepository(ctx, t.Repository)
		if err != nil {
			return 0, err
		}
		asked := alerts.CardOf(t.Objective).BudgetEUR
		eur = policy.CardBudget(r.cfg.Policy().Document.Budget, p.Budget, t.Track, asked)
	}
	for _, e := range events {
		if e.Kind == kernel.EventCardFunded || e.Kind == kernel.EventCardExtended {
			amount, _ := e.Detail["amount_eur"].(float64)
			eur += amount
		}
	}
	return eur, nil
}

// copiesBudget reports whether card t took its budget from another card:
// a successor, or a retry's replacement, whose funding rows stay with the
// card it replaces.
func copiesBudget(t kernel.Task, events []kernel.Event) bool {
	return t.Source == kernel.SourceSuccessor || slices.ContainsFunc(events, func(e kernel.Event) bool {
		replaces, _ := e.Detail["replaces"].(string)
		return e.Kind == kernel.EventCardCreated && replaces != ""
	})
}

// ownedWait is a wait the AI owns: its kind, a policy.Waits key, the rung
// that owns it, and since when.
type ownedWait struct {
	Kind  string
	Rung  int
	Since time.Time
}

// ownedWait is the card's one wait the AI owns at d.at, the first row
// that holds. A failed merge waits for its retry in the merge gate, so
// its row comes before the gate's. A named provider limit freezes the
// card until the reset it named, so its row comes before the quiet one
// and carries no bound: the freeze card owns the one escalation. A
// ladder backoff ages from the time its retry is due. A queued card whose
// next session pod waits for a node's room (NodeWaitReason) owns no wait:
// the factory waits, not an agent. A run is quiet
// since it last moved, by a timeline line or a status move, or answered,
// by a model call: a session writes no line between its check-ins. A
// card in gate merge-queue owns the wait only at the front of its queue:
// one behind another, or held back by its plan, waits for a card that
// owns the wait. A wait at the human, a step at rung 3 among them, has
// no row, and neither has a card a human holds while it is parked, queued
// or in waiting-deps: a held card that runs or is in review holds a slot
// and can hang.
func (d CardDigest) ownedWait() (ownedWait, bool) {
	h := d.Head
	quiet := h.StatusSince
	for _, at := range []time.Time{d.LastStepAt, d.lastCallAt} {
		if at.After(quiet) {
			quiet = at
		}
	}
	switch {
	case h.Hold != "" && (h.Status == "queued" || h.Status == "waiting-deps"):
		return ownedWait{}, false
	case h.Status == "queued" && strings.HasPrefix(h.QueueReason, sessionfacts.NodeWaitReason):
		// the wait for a node's room is the factory's: no row, so no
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
		return ownedWait{"provider_limit", 0, d.refusedAt}, true
	case h.Status == "running" && d.providerRefused():
		return ownedWait{"provider_backoff", 0, cmp.Or(d.retryDue, d.LastStepAt)}, true
	case h.Status == "running" && d.at.Sub(quiet) > d.Waits.RunQuiet:
		return ownedWait{"run_quiet", 0, quiet}, true
	}
	var oldest *cases.CaseStep
	for i, s := range d.caseSteps {
		if s.Rung < 3 && s.Outcome == cases.StepInProgress && s.DueAt != nil && d.at.After(*s.DueAt) && (oldest == nil || s.StartedAt.Before(oldest.StartedAt)) {
			oldest = &d.caseSteps[i]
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
			return d.Steps[i].state == string(activityio.OutcomeProviderRefused)
		}
	}
	return false
}

// frozen: the card's newest refusal named a limit whose reset is still
// ahead — its backoff outlasts the ladder's longest — so the card waits
// on the provider-limit wait, owned by the freeze card's one escalation.
func (d CardDigest) frozen() bool {
	return limitAhead(d.refusedAt, d.refusedBackoff, d.at)
}

// frozenAt reports whether a freeze covers the moment at: a check-in the
// limit refused inside its interval. A check-in stands at its moment, so
// one a freeze only opens after still flags.
func (d CardDigest) frozenAt(at time.Time) bool {
	for _, f := range d.freezes {
		if !f.since.After(at) && at.Before(f.until) {
			return true
		}
	}
	return false
}

// frozenOver reports whether a freeze covers the moment at or opens
// between at and next: a session whose end the refusal froze the card
// on, though its step stands at its start. A session with no next runs
// to now, so a zero next bounds nothing.
func (d CardDigest) frozenOver(at, next time.Time) bool {
	for _, f := range d.freezes {
		if !f.since.After(at) && at.Before(f.until) {
			return true
		}
		if at.Before(f.since) && (next.IsZero() || !f.since.After(next)) {
			return true
		}
	}
	return false
}

// noneRan reports whether sessions started in (from, to] and the agent of
// none of them ran: what came after an answer then never tried it.
func (d CardDigest) noneRan(from, to time.Time) bool {
	tried, ran := false, false
	for _, s := range d.Steps {
		if s.Kind == "session" && s.At.After(from) && !s.At.After(to) {
			tried, ran = true, ran || s.notRun == ""
		}
	}
	return tried && !ran
}

// passedOver names how the queue passed over a card queued since since:
// a card with no issue, which admission always passes over, or a card the
// queue puts after it that started while it waited for a work slot. It is
// "" for a card that waits its turn, and for one that waits for its
// dependency or the project's month cap.
func (d CardDigest) passedOver(since time.Time) string {
	switch {
	case d.Head.QueueReason == kernel.QueueNoIssue:
		return kernel.QueueNoIssue + " for " + textutil.DurationText(d.at.Sub(since).Truncate(time.Minute))
	case d.passedBy > 0:
		return fmt.Sprintf("#%d started ahead of it", d.passedBy)
	}
	return ""
}

// digestFlags are the patterns the card's life d shows, by name: one pass
// over its steps, then t's cases, its row, its dependencies, its owned
// wait, its events oldest first, and a plan's proofs, all read from
// rows. Unproven are the plan's criteria no verdict row holds.
func digestFlags(scrub *redact.Scrubber, d CardDigest, rows cardRows, budget float64, unproven []string) []DigestFlag {
	t, cardCases, deps := rows.task, rows.cases, rows.deps
	events, now := rows.events, d.at
	var flags []DigestFlag
	add := func(name, detail string) { flags = append(flags, DigestFlag{name, detail}) }
	steps := d.Steps
	confirmed := map[string]int{}
	// a grant is open until a session pushes, or, on a plan, the planner's
	// session files a revision; afterNoPush names the first session after
	// it that ended without a push — never one a provider-limit freeze
	// emptied, which the limit bought, not the grant, and never a report
	// session that filed its report, which bought that report. A session
	// whose agent never ran is no work: it neither closes the grant nor
	// counts in a run without a push
	granted, afterNoPush := false, ""
	run, runFirst := 0, ""
	refusedAt := ""
	for i, s := range steps {
		next := time.Time{}
		if i+1 < len(steps) {
			next = steps[i+1].At
		}
		switch s.Kind {
		case "proofs":
			if s.Actor != kernel.FactoryDecider {
				continue
			}
			for _, id := range strings.Fields(s.state) {
				add("prover_refused_thrice", id)
			}
		case "judged":
			if s.state != "" {
				// one case for the plan, each proof a line of it
				add("proof_cannot_pass", s.state)
			}
		case "answer", "granted", "funded", "extended":
			if granted && afterNoPush != "" {
				add("grant_bought_nothing", afterNoPush)
			}
			granted, afterNoPush = true, ""
		case "revision":
			// the planner's session that filed a revision bought it: the
			// grant closes on the revision, as on a push
			granted, afterNoPush = false, ""
		case "session":
			if s.state == "" || s.notRun != "" {
				continue
			}
			attempt, _, _ := strings.Cut(s.Actor, " ")
			name := "session " + attempt
			if s.state == string(activityio.OutcomePushed) {
				granted = false
			} else if granted && afterNoPush == "" && s.state != "reported" && !d.frozenOver(s.At, next) {
				afterNoPush = name
			}
			if s.state != string(activityio.OutcomeNoPush) {
				run = 0
				continue
			}
			if run++; run == 1 {
				runFirst = name
			}
			if run == d.Waits.NoPushSessions {
				add("session_no_push", runFirst)
			}
		case "checkin":
			refusedAt = ""
			// a check-in inside a freeze the limit refused flags nothing:
			// the hold answered it, not the card — a check-in stands at its
			// moment, so only a freeze covering it quiets it
			if s.refused && !d.frozenAt(s.At) {
				refusedAt = OffsetText(s.Offset)
			}
			if s.state == "" {
				add("checkin_cut", OffsetText(s.Offset))
			}
			for _, id := range s.Findings {
				if confirmed[id]++; confirmed[id] == 2 {
					add("finding_confirmed_twice", id)
				}
			}
		}
	}
	if granted && afterNoPush != "" {
		add("grant_bought_nothing", afterNoPush)
	}
	if refusedAt != "" {
		add("checkin_refused", refusedAt)
	}
	redAt := map[string]map[string]bool{}
	newest := -1
	for i, s := range steps {
		if s.Kind != "proofs" || len(s.gate) == 0 {
			continue
		}
		newest = i
		for _, p := range s.gate {
			if p.State != proofOpen || p.Met {
				continue
			}
			if redAt[p.ID] == nil {
				redAt[p.ID] = map[string]bool{}
			}
			redAt[p.ID][s.commit] = true
		}
	}
	for id, heads := range redAt {
		if len(heads) > 1 {
			add("opened_proof_red_twice", id)
		}
	}
	if newest >= 0 {
		for _, p := range steps[newest].gate {
			if p.Changed {
				add("opened_proof_changed", p.ID+" "+p.Path)
			}
		}
	}
	for _, id := range unproven {
		add("criterion_unproven", id)
	}
	for _, c := range cardCases {
		if c.Status != cases.CaseOpen && c.Status != cases.CaseAtHuman {
			continue
		}
		if slices.ContainsFunc(cardCases, func(o cases.Case) bool {
			return o.ID < c.ID && o.Status == cases.CaseResolved && o.StateKey == c.StateKey && !(o.ResolvedAt != nil && d.noneRan(*o.ResolvedAt, c.OpenedAt))
		}) {
			add("answer_changed_nothing", c.StateKey)
		}
		if kernel.Final(t.Status) {
			add("issue_open_after_end", string(c.Kind))
		}
		own := slices.DeleteFunc(slices.Clone(rows.caseSteps), func(s cases.CaseStep) bool { return s.CaseID != c.ID })
		// the flag's own case is never flagged: a broken door would open one more each pass
		if c.Status == cases.CaseAtHuman && c.Facts["flag"] != "faced_unjudged" && doorRefusal(c, climbed(own)) != nil {
			add("faced_unjudged", fmt.Sprint(c.ID))
		}
	}
	for _, dep := range deps {
		if dep.Status == "failed" {
			add("dependency_failed", fmt.Sprintf("#%d", dep.Issue))
		}
	}
	switch since := now.Sub(rows.proverDue); {
	case rows.proofsStored > 0 && rows.proofsStored < rows.proofsWanted:
		add("proofs_missing", fmt.Sprintf("%d of %d wanted proofs without a store", rows.proofsWanted-rows.proofsStored, rows.proofsWanted))
	case rows.proofsStored == 0 && !rows.proverDue.IsZero() && since > time.Hour:
		add("proofs_missing", textutil.Plural(int(since/time.Hour), "hour", "hours"))
	}
	if defaultKind(t.Kind) == "agent" && kernel.Cents(t.BudgetEUR) != kernel.Cents(budget) {
		add("budget_moved_no_event", fmt.Sprintf("%s EUR not %s EUR", textutil.EUR(t.BudgetEUR), textutil.EUR(budget)))
	}
	// a rung's step is past its bound once its wait holds: it carries its
	// own due_at. A provider-limit freeze carries no bound: the freeze
	// card owns the one escalation, however long the provider holds.
	if w, ok := d.ownedWait(); ok && w.Kind != "provider_limit" && (w.Kind == "rung_answer" || d.at.Sub(w.Since) > d.Waits.Bound(w.Kind)) {
		since := " since " + OffsetText(w.Since.Sub(steps[0].At))
		add("wait_over_bound", w.Kind+since)
		if detail := d.passedOver(w.Since); w.Kind == "queued" && detail != "" {
			add("queued_over_bound", detail)
		}
	}
	// the newest review and audit rows on the head, the head a session's
	// newest push: the queue's merge of main moves the commit and runs
	// neither again
	var reviewRow, auditRow *kernel.Event
	for i, e := range events {
		switch e.Kind {
		case kernel.EventSessionPushed:
			reviewRow, auditRow = nil, nil
		case kernel.EventModelReview:
			reviewRow = &events[i]
		case kernel.EventGateAudit:
			auditRow = &events[i]
		}
	}
	for _, row := range []struct {
		stage, key string
		e          *kernel.Event
	}{{"review", "reviewed", reviewRow}, {"audit", "ran", auditRow}} {
		if row.e == nil || t.Status != "in-review" {
			continue
		}
		if ran, _ := row.e.Detail[row.key].(bool); !ran {
			reason, _ := row.e.Detail["reason"].(string)
			add("review_refused_not_run", row.stage+": "+digestText(scrub, strings.TrimPrefix(reason, reviewNotStarted)))
		}
	}
	slices.SortFunc(flags, func(a, b DigestFlag) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Detail, b.Detail))
	})
	return slices.Compact(flags)
}

// unreadGates lists the stages, review then audit, that have no row that
// ran among events oldest first: the approval's rule. Only rows since the
// newest session push count (a queue's merge of main moves the head and
// runs neither gate again), a stage the task skipped since then (disabled,
// not switched on for the project) is not required, as is a stage the card's
// process does not list (unlisted), and a gate row of a
// stage after its skip makes it required again.
func unreadGates(events []kernel.Event, unlisted map[string]bool) []string {
	ran := map[string]bool{}
	skipped := map[string]bool{}
	for _, e := range events {
		switch e.Kind {
		case kernel.EventSessionPushed:
			clear(ran)
			clear(skipped)
		case kernel.EventModelReview:
			ran["review"], _ = e.Detail["reviewed"].(bool)
			delete(skipped, "review")
		case kernel.EventGateAudit:
			ran["audit"], _ = e.Detail["ran"].(bool)
			delete(skipped, "audit")
		case metrics.EventStageSkipped:
			if stage, _ := e.Detail["stage"].(string); stage != "" {
				skipped[stage] = true
			}
		}
	}
	var out []string
	for _, stage := range []string{"review", "audit"} {
		if !ran[stage] && !skipped[stage] && !unlisted[stage] {
			out = append(out, stage)
		}
	}
	return out
}
