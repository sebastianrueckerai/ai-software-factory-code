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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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

// digestFlags are the patterns the card's life d shows, by name: one pass
// over its steps, then t's cases, its row, its dependencies, its owned
// wait, its events oldest first, and a plan's proofs, all read from
// rows. Unproven are the plan's criteria no verdict row holds.
func digestFlags(scrub *redact.Scrubber, d carddigest.CardDigest, rows cardRows, budget float64, unproven []string) []carddigest.DigestFlag {
	t, cardCases, deps := rows.task, rows.cases, rows.deps
	events, now := rows.events, d.At
	var flags []carddigest.DigestFlag
	add := func(name, detail string) { flags = append(flags, carddigest.DigestFlag{Name: name, Detail: detail}) }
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
			for _, id := range strings.Fields(s.State) {
				add("prover_refused_thrice", id)
			}
		case "judged":
			if s.State != "" {
				// one case for the plan, each proof a line of it
				add("proof_cannot_pass", s.State)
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
			if s.State == "" || s.NotRun != "" {
				continue
			}
			attempt, _, _ := strings.Cut(s.Actor, " ")
			name := "session " + attempt
			if s.State == string(activityio.OutcomePushed) {
				granted = false
			} else if granted && afterNoPush == "" && s.State != "reported" && !d.FrozenOver(s.At, next) {
				afterNoPush = name
			}
			if s.State != string(activityio.OutcomeNoPush) {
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
			if s.Refused && !d.FrozenAt(s.At) {
				refusedAt = carddigest.OffsetText(s.Offset)
			}
			if s.State == "" {
				add("checkin_cut", carddigest.OffsetText(s.Offset))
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
		if s.Kind != "proofs" || len(s.Gate) == 0 {
			continue
		}
		newest = i
		for _, p := range s.Gate {
			if p.State != proofOpen || p.Met {
				continue
			}
			if redAt[p.ID] == nil {
				redAt[p.ID] = map[string]bool{}
			}
			redAt[p.ID][s.Commit] = true
		}
	}
	for id, heads := range redAt {
		if len(heads) > 1 {
			add("opened_proof_red_twice", id)
		}
	}
	if newest >= 0 {
		for _, p := range steps[newest].Gate {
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
			return o.ID < c.ID && o.Status == cases.CaseResolved && o.StateKey == c.StateKey && !(o.ResolvedAt != nil && d.NoneRan(*o.ResolvedAt, c.OpenedAt))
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
	if w, ok := d.OwnedWait(); ok && w.Kind != "provider_limit" && (w.Kind == "rung_answer" || d.At.Sub(w.Since) > d.Waits.Bound(w.Kind)) {
		since := " since " + carddigest.OffsetText(w.Since.Sub(steps[0].At))
		add("wait_over_bound", w.Kind+since)
		if detail := d.PassedOver(w.Since); w.Kind == "queued" && detail != "" {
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
	slices.SortFunc(flags, func(a, b carddigest.DigestFlag) int {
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
