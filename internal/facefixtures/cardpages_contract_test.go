package facefixtures_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/facefixtures"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// requestStates are the states of the rows of fixture fx's request that a
// face reads, each named: a merge with and without a human promise
// waiting for its verdict and with its red checks healed; a plan with its
// confirmation alone, with an extra promise waiting, with an open question
// and answered; a criteria request with its promises unjudged, one not
// met, a human's waiting, all settled, before and after delivery, and
// every promise met by the gate; and a rerun request in each state of the
// run of its tests.
func requestStates(fx facefixtures.Fixture) map[string]factoryd.Request {
	a := *fx.Approval
	base := factoryd.Request{ApprovalRequest: a}
	out := map[string]factoryd.Request{"as filed": base}
	var plan plans.Plan
	if fx.Plan != nil {
		plan = *fx.Plan
	}
	rows := func(verdict func(c plans.PlanCriterion) string) []factoryd.PromiseRow {
		var out []factoryd.PromiseRow
		for _, c := range plan.Criteria {
			out = append(out, factoryd.PromiseRow{PlanCriterion: c, Verdict: verdict(c)})
		}
		return out
	}
	switch a.Kind {
	case kernel.ApprovalMerge:
		if err := json.Unmarshal(a.Spec, &base.Merge); err != nil {
			panic(err)
		}
		human := plans.PlanCriterion{ID: "panels_read_on_a_phone", Kind: plans.CriterionHuman, Claim: "the panels read well on a phone",
			Promise: "The panels read well on a phone.", Evidence: "Open /metrics at 390 px wide"}
		waiting := base
		waiting.Promises, waiting.Unsettled, waiting.Integration = []factoryd.PromiseRow{{PlanCriterion: human}}, []string{human.ID}, "t-integration"
		healed := base
		healed.Healed = base.Merge.RedChecks
		out["as filed"], out["a human promise waits"], out["healed"] = base, waiting, healed
	case kernel.ApprovalPlan:
		base.Plan, base.PlanSpec = plan, plans.PlanSpec{Revision: 1}
		confirm := plans.PlanQuestion{Kind: plans.QuestionConfirmation, Text: factoryd.ConfirmationQuestion(1, plan, nil)}
		question := plans.PlanQuestion{Text: "How far back does the feed page by default?", Choices: []string{"One day", "The 500 newest rows"}}
		alone := base
		alone.PlanQuestions = []plans.PlanQuestion{confirm}
		extra := alone
		extra.HoldoutRows = []cardfaces.HoldoutRow{{PlanProof: gateresults.PlanProof{Idx: 1, Round: 1, Origin: gateresults.ProofOriginHoldout,
			Claim: "The feed shows a deleted card's events.", State: gateresults.ProofProposed}, Index: 1, Decides: true}}
		asking := base
		asking.PlanQuestions = []plans.PlanQuestion{question, confirm}
		out["the confirmation alone"], out["an extra promise waits"], out["an open question"] = alone, extra, asking
	case kernel.ApprovalCriteria, kernel.ApprovalCriteriaRerun:
		var spec factoryd.CriteriaSpec
		if err := json.Unmarshal(a.Spec, &spec); err != nil {
			panic(err)
		}
		base.CriteriaSpec, base.Plan = spec, plan
		state := func(delivered bool, verdict func(c plans.PlanCriterion) string, run *cardfaces.RunFact) factoryd.Request {
			r := base
			r.Delivered, r.Promises, r.Run = delivered, rows(verdict), run
			return r
		}
		none := func(plans.PlanCriterion) string { return "" }
		gate := base
		gate.Delivered = true
		for _, c := range plan.Criteria {
			c.Kind = plans.CriterionTest
			gate.Promises = append(gate.Promises, factoryd.PromiseRow{PlanCriterion: c, Verdict: "met", Evidence: "blind: criterion " + c.ID + ": its test passed"})
		}
		out["every promise met by the gate"] = gate
		for _, delivered := range []bool{false, true} {
			at := fmt.Sprintf(" (delivered %v)", delivered)
			out["unjudged"+at] = state(delivered, none, nil)
			out["one not met"+at] = state(delivered, func(c plans.PlanCriterion) string {
				if c.ID == plan.Criteria[0].ID {
					return "not_met"
				}
				return "met"
			}, nil)
			settled := state(delivered, func(plans.PlanCriterion) string { return "waived" }, nil)
			settled.ClosesItself = true
			out["all settled"+at] = settled
			if a.Kind == kernel.ApprovalCriteriaRerun {
				for _, outcome := range []string{"asked", "started", "ran", "cut", "no_room"} {
					out["a run "+outcome+at] = state(delivered, none, &cardfaces.RunFact{Outcome: outcome, By: "sebastian", At: time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)})
				}
			}
		}
	}
	return out
}

// caseOf is fixture fx's case, the zero case for none.
func caseOf(fx facefixtures.Fixture) cases.Case {
	if fx.Case == nil {
		return cases.Case{}
	}
	return *fx.Case
}

// Every page a card can show offers 2 to 4 answers, on the card's case and with no case to
// hold it. A page no case holds offers no Not now that keeps a note, for nothing keeps one.
func TestEveryPageOffersTwoToFourAnswers(t *testing.T) {
	type holder struct {
		name  string
		card  cardfaces.BoardTask
		cases []cases.Case
	}
	for _, fx := range facefixtures.All() {
		if fx.Case == nil && fx.Approval == nil {
			continue
		}
		var holders []holder
		if fx.Case != nil {
			holders = append(holders, holder{"its card's", cardfaces.BoardTask{Task: fx.Task}, []cases.Case{*fx.Case}})
			if fx.Task.Kind == "human" {
				waits := cardfaces.BoardTask{Task: fx.Task, Dependencies: []cases.DepFact{{TaskID: "t-dep", Issue: 1999, Status: "queued"}}}
				holders = append(holders, holder{"on a card that waits for #1999", waits, []cases.Case{*fx.Case}})
			}
			if fx.Task.Kind == "agent" && fx.Approval == nil {
				helper := fx.Task
				helper.Source, helper.Parent = kernel.SourceScreening, "t-parent"
				parent := cardfaces.BoardTask{Task: kernel.Task{ID: "t-parent", Kind: "agent", Status: "running", Repository: fx.Task.Repository, IssueNumber: 1998,
					Objective: "Board export: import a snapshot back"}, Helpers: []cardfaces.BoardTask{{Task: helper}}}
				holders = append(holders, holder{"a helper's", parent, []cases.Case{*fx.Case}})
			}
		}
		if fx.Approval != nil {
			holders = append(holders, holder{"no case's", cardfaces.BoardTask{Task: fx.Task}, nil})
		}
		states := map[string]factoryd.Request{"no request": {}}
		_, promise := cardfaces.PromiseOn(caseOf(fx))
		_, holdout := cardfaces.HoldoutOn(caseOf(fx))
		switch {
		case fx.Approval != nil && (promise || holdout):
			// a page the fixture made already: its request's rows as the
			// page holds them
			states = map[string]factoryd.Request{"as paged": {ApprovalRequest: *fx.Approval}}
		case fx.Approval != nil:
			states = requestStates(fx)
		}
		for state, r := range states {
			var pending []kernel.ApprovalRequest
			if fx.Approval != nil {
				pending = []kernel.ApprovalRequest{*fx.Approval}
			}
			read := func(kernel.ApprovalRequest) factoryd.Request { return r }
			for _, h := range holders {
				asks := map[int64]cases.CaseAsk{}
				if fx.Ask != nil && fx.Case != nil {
					asks[fx.Case.ID] = *fx.Ask
				}
				for _, p := range factoryd.CardPages(h.card, h.cases, asks, pending, read) {
					var labels []string
					for _, o := range p.Face.Offers {
						labels = append(labels, o.Label)
					}
					if want := answersWrong(fx.Task.Source, p.Case, labels); want != "" {
						t.Errorf("%s/%s, %s, %s case, page %s (%s): %q offers %q, want %s",
							fx.Group, fx.Kind, state, h.name, p.Key(), p.Case.Kind, p.Face.Ask, labels, want)
					}
					if p.Case.ID <= 0 && slices.ContainsFunc(p.Face.Offers, func(o cases.AskOffer) bool { return o.Value == cases.ActNote }) {
						t.Errorf("%s/%s, %s, %s case, page %s (%s): %q offers a Not now that keeps a note, and no case holds the page",
							fx.Group, fx.Kind, state, h.name, p.Key(), p.Case.Kind, p.Face.Ask)
					}
				}
			}
		}
	}
}
