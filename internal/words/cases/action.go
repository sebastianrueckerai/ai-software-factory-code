package cases

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The actions a case is answered with: what every rung picks from, and
// what the human's buttons and the chat's tools do.
const (
	ActResume        = "resume"
	ActContinue      = "continue"
	ActHandover      = "handover" // args: model = same | stronger | cheaper
	ActReverify      = "reverify"
	ActRouteApproval = "route_approval"
	ActRerunChecks   = "rerun_checks"
	ActWaitChecks    = "wait_checks"   // runs a stopped checks wait again: no session, no agent time
	ActConfirmAudit  = "confirm_audit" // args: findings, their ids, one per line; note: the reason
	ActExtend        = "extend"        // args: sessions, 1 to MaxRoomSessions; money, true when left out
	ActSuccessor     = "successor"
	ActRetry         = "retry"  // args: task_id of the failed dependency
	ActReplan        = "replan" // args: task_id of a failed dependency, whose work its plan's planner takes (impasse)
	ActClose         = "close"
	ActDeployNow     = "deploy_now"   // releases a held production: the roll-held case's own
	ActSalvage       = "salvage"      // ends a run that neither moves nor answers and files its successor: the human's alone
	ActDropPromise   = "drop_promise" // args: holdouts, the numbers of the ask's extra promises it takes off their plan
	ActReturnTest    = "return_test"  // args: holdouts, the numbers of the ask's extra promises whose tests go back to the prover; note: for the prover
	ActWithdraw      = "withdraw"
	ActNote          = "note"   // records a step and resolves nothing
	ActSettle        = "settle" // ends a case alone; the card goes on: a monitor flag's own, or a park's

	// the board's actions: the console's code does their work (ActInput.Work)
	ActApproveMerge     = "approve_merge"
	ActDenyMerge        = "deny_merge"        // note: the reason; args: action = request_changes | reject
	ActSetDependency    = "set_dependency"    // args: depends_on, task_id (the card, else the case's)
	ActRemoveDependency = "remove_dependency" // args: as set_dependency
	ActFileCard         = "file_card"         // args: title, why, summary, body, track
	ActRestartPlan      = "restart_plan"      // note: the shape the new plan takes
	ActAnswerCriteria   = "answer_criteria"   // args: criterion, verdict = met | not_met | waive; note: the reason
	ActGrantCriteria    = "grant_criteria"    // one more bounded card for the open criteria of a criteria request
	ActConfirmCriteria  = "confirm_criteria"  // the delivered cards meet the criteria: every open one met, the note the evidence
	ActRunCriteria      = "run_criteria"      // runs the tests of a plan's promises that no test checked yet and records each result
)

// ActHandBack returns a plan's work card for a human to its planner with
// the human's note: the human cannot do the work as it was cut.
const ActHandBack = "hand_back"

// The roll-revert case's own answers: ActMergeRevert lands the revert of a
// roll that did not hold once more, ActKeepRoll closes its pull request
// and ends the roll done.
const (
	ActMergeRevert = "merge_revert"
	ActKeepRoll    = "keep_roll"
)

// Resolution is one answer on a case: the action with its arguments, an
// optional room that rides beside it, and a note.
type Resolution struct {
	Action string         `json:"action"`
	Args   map[string]any `json:"args,omitempty"`
	Room   *RoomAsk       `json:"room,omitempty"`
	Note   string         `json:"note,omitempty"`
	// Moments are the instants Note names.
	Moments kernel.Moments `json:"moments,omitempty"`
	// Overrule marks a human's overrule of the review: every review finding
	// that stands ends, the note its reason (a face's press alone sets it)
	Overrule bool `json:"overrule,omitempty"`
}

// roomWords says the room r asks for: "2 sessions' worth", "1 session's
// worth without money"; "" for none.
func (r Resolution) roomWords() string {
	ask, asked, why := r.RoomAsk()
	switch {
	case !asked || why != "":
		return ""
	case !ask.Money:
		return worthWords(ask.Sessions) + " without money"
	}
	return worthWords(ask.Sessions)
}

// Sentence says r in a few words: its action and the room it asks for.
func (r Resolution) Sentence() string {
	if said := r.roomWords(); said != "" {
		return AnswerWords(r.Action) + ": " + said
	}
	return AnswerWords(r.Action)
}

// RoomAsk is the room r asks for: an extend's own count and money, its
// money true when left out, else the room beside its action. why refuses
// a count that is no whole number from 1 to MaxRoomSessions, and a money
// that is neither true nor false.
func (r Resolution) RoomAsk() (ask RoomAsk, asked bool, why string) {
	if r.Action != ActExtend {
		if r.Room == nil {
			return RoomAsk{}, false, ""
		}
		if r.Room.Sessions < 1 || r.Room.Sessions > MaxRoomSessions {
			return *r.Room, true, RoomCountRefusal
		}
		return *r.Room, true, ""
	}
	n, ok := sessionfacts.ToInt(r.Args["sessions"])
	if f, fraction := r.Args["sessions"].(float64); fraction && f != math.Trunc(f) || !ok || n < 1 || n > MaxRoomSessions {
		return RoomAsk{}, true, RoomCountRefusal
	}
	ask = RoomAsk{Sessions: n, Money: true}
	if m, set := r.Args["money"]; set {
		if ask.Money, ok = m.(bool); !ok {
			return ask, true, "a room's money is true or false"
		}
	}
	return ask, true, ""
}

// RoomRefusal is why the room r asks for is none a decider may ask for, ""
// when it is one or r asks for none: Act's own check of the count and the
// money, which a door runs before it offers the ask to a human.
func (r Resolution) RoomRefusal() string {
	_, _, why := r.RoomAsk()
	return why
}

// GivenRoom is the room r gives on f: an extend's, or the one beside its
// action; false for none, or for an ask roomAsk refuses.
func (r Resolution) GivenRoom(f CaseFacts) (Room, bool) {
	ask, asked, why := r.RoomAsk()
	if !asked || why != "" {
		return Room{}, false
	}
	return RoomFor(f, ask.Sessions, ask.Money), true
}

// Action is one row of the action table.
type Action struct {
	Name  string
	Rungs [4]bool // which rungs may pick it; index 3 is the human
	// Applies is "" when the action applies to the facts, else why not, in
	// a sentence. The bounds of the draw an answer makes are DrawWithin's,
	// by rung.
	Applies func(f CaseFacts, r Resolution) string
	InRun   bool // the run carries it out on case_resolved; false: Act runs it
	// Final: its effect cannot be undone. The chat's result says so, and
	// the project agent's answer with it runs on its call with confirm.
	Final bool
}

// OfferRefusal is why a is not on offer to rung on f, "" when it is: the
// action tried with the smallest answer (its probe). An extend is on offer
// when a room of 1 passes with its money or without it. A handover at the
// cap is on offer to rung 1 alone, the one rung whose answer carries a
// session draw, while the card's draw bound holds a session (handoverDraw).
func (a Action) OfferRefusal(f CaseFacts, rung int) string {
	p := Probe(a, f)
	res := Resolution{Action: a.Name, Args: p.Args, Note: p.Note}
	why := a.Refusal(f, rung, res)
	if why != "" && a.Name == ActExtend && a.Refusal(f, rung, Resolution{Action: a.Name, Args: moneylessRoom}) == "" {
		return ""
	}
	if _, ok := a.HandoverDraw(f, rung); why != "" && ok {
		return ""
	}
	return why
}

// HandoverDraw is the room of 1 session's worth, with its money where that
// passes and else without it, that rung 1's answer may draw for a, the
// handover refused at the cap for want of a session; false when a is no
// such handover or neither room makes it pass.
func (a Action) HandoverDraw(f CaseFacts, rung int) (RoomAsk, bool) {
	if rung != 1 || a.Name != ActHandover {
		return RoomAsk{}, false
	}
	p := Probe(a, f)
	res := Resolution{Action: a.Name, Args: p.Args, Note: p.Note}
	if a.Refusal(f, rung, res) == "" {
		return RoomAsk{}, false
	}
	for _, money := range []bool{true, false} {
		res.Room = &RoomAsk{Sessions: 1, Money: money}
		if a.Refusal(f, rung, res) == "" {
			return *res.Room, true
		}
	}
	return RoomAsk{}, false
}

// Refusal is why rung may not answer f with r by a, "" when it may: a's
// rungs, its Applies, and the room r gives. Money is drawn only on the
// rungs of moneyRungs and the spend limit raised only on those of
// limitRungs. A room is refused while the reads it is weighed on failed,
// below rung 3 after a draw that bought nothing (a human's answer says so,
// BoughtNothingLine), past the project's money left this
// month, and past the bounds of its rung (DrawWithin), each refusal with
// the largest count that fits.
func (a Action) Refusal(f CaseFacts, rung int, r Resolution) string {
	if rung < 0 || rung > 3 {
		return fmt.Sprintf("there is no decider %d", rung)
	}
	// rung 0 closes what an ended card left open, and no live card; the
	// architect at rung 1 closes the card its plan replaces
	ended := rung == 0 && a.Name == ActClose && f.Final != ""
	replaced := rung == 1 && a.Name == ActClose && f.Kind == casekinds.CaseArchitecture
	if !a.Rungs[rung] && !ended && !replaced {
		return fmt.Sprintf("%s may not pick `%s`: %s may", casekinds.Who(rung), a.Name, rungsText(a.Rungs))
	}
	if why := holdRefusal(f, rung, a.Name, r.Args); why != "" {
		return why
	}
	if _, _, why := r.RoomAsk(); why != "" {
		return why
	}
	// Act's rule for an ended card's case (EndedRefusal), read before a cap
	// stands in for the case's kind; a press with no case is the card's own
	onCase := f.Kind != ""
	if rung == 1 && a.Name == ActWithdraw && f.Kind != casekinds.CaseMonitorFlag {
		return "A withdrawal (`withdraw`) ends a monitor flag's ask alone: the card's run waits on this ask, so the check-in answers it or hands it up"
	}
	if f.Kind == casekinds.CaseMonitorFlag {
		switch {
		case a.Name == ActClose && f.Final == "" && !f.NoIssue:
			return "`close` ends the card, not the flag's ask: answer it with `settle`, which ends the ask, and the card goes on"
		case a.Name == ActReverify && !r.Overrule, a.Name != ActClose && a.Name != ActReverify && !slices.Contains(monitorActions, a.Name):
			return "`" + a.Name + "` would do nothing on a monitor flag's ask: the card's run waits on none"
		}
	}
	switch {
	case rung < 3 && !f.AtHuman && KindRow(f.Kind).Question && a.Name == ActExtend:
		// a rung working the case by itself: a draw would leave it open
		// with nobody on it
		const waits = ". A human's draw waits until the question reaches the human"
		if lifts(f.AtCap(), r) {
			return "this ask is the agent's question, which a draw does not answer: hand it up with the draw as your recommendation" + waits
		}
		return "this ask is the agent's question, which a draw does not answer: answer it, or hand it up" + waits
	case rung == 3 || f.AtHuman:
		// a question at the human is weighed at its cap, whoever presses
		f = f.AtCap()
	}
	if slices.Contains(rerunGates, a.Name) && slices.Contains(f.Partial, PartialTimeline) {
		return factsUnread("the card's timeline", "the pull request still merges into main", a.Name, rung)
	}
	if id, _ := r.Args["task_id"].(string); a.Name == ActRetry && id == "" && f.Final == "" && a.Applies(f, r) != "" {
		switch {
		case f.Stage == gateresults.GateProvider && slices.Contains(f.Partial, PartialTimeline):
			return factsUnread("the card's timeline", "a provider freeze holds the card", a.Name, rung)
		case slices.Contains(f.Partial, PartialFreeze):
			return factsUnread("the class's freeze cards", "a provider freeze holds the card", a.Name, rung)
		}
	}
	if why := CriteriaWordRefusal(f.Kind, f.Autonomy); rung == 2 && slices.Contains(humanWordActions, a.Name) && criteriaCaseRefusal(f, a.Name) == "" && why != "" {
		return why
	}
	if why := promiseDropRefusal(f, rung, a.Name); why != "" {
		return why
	}
	if why := FactoryMergeRefusal(f, rung, a.Name); why != "" {
		return why
	}
	if why := MergeRuleRefusal(f, rung, a.Name); why != "" {
		return why
	}
	if why := a.Applies(f, r); why != "" {
		return why
	}
	if why := checksRunRefusal(f, rung, a.Name, r.Args); why != "" {
		return why
	}
	if why := EndedRefusal(f.Final, EndedAlso(f.Kind, f.Planner, f.Flag), a.Name); onCase && why != "" {
		return "the card " + why
	}
	if a.Name == ActRetry && rung < 2 && EndsFreeze(f, r) {
		return casekinds.Who(rung) + " ends no provider freeze, which a human's press or the factory agent's ends: hand it up (`hand_up`) with `retry` as the recommendation"
	}
	if i := slices.IndexFunc(f.Partial, func(p string) bool { return strings.HasPrefix(p, PartialHumanClasses) }); rung == 2 && a.Name == ActApproveMerge && i >= 0 {
		return fmt.Sprintf("the classes that keep a human on a merge could not be read (%s), so the factory agent cannot tell whether class %s keeps one: hand it up (`hand_up`) with `approve_merge` as the recommendation",
			strings.TrimPrefix(f.Partial[i], PartialHumanClasses+": "), f.RiskClass)
	}
	if rung == 2 && a.Name == ActApproveMerge && f.Kept != "" {
		return "a human approves this merge, whatever the autonomy. " + f.Kept + " `approve_merge` is the human's alone, so hand it up (`hand_up`) with `approve_merge` as the recommendation"
	}
	if rung == 2 && a.Name == ActApproveMerge && f.KeepsHuman() {
		return fmt.Sprintf("risk class %s keeps a human on its merge, whatever the autonomy: `approve_merge` is the human's alone, so hand it up (`hand_up`) with `approve_merge` as the recommendation", f.RiskClass)
	}
	if rung == 2 && a.Name == ActApproveMerge && len(f.UnreadGates) > 0 {
		return (&gateresults.UnreviewedMergeError{Stages: f.UnreadGates}).Error()
	}
	if i := slices.IndexFunc(f.Partial, func(p string) bool { return strings.HasPrefix(p, PartialApprovedCases) }); rung == 2 && a.Name == ActApproveMerge && i >= 0 {
		return fmt.Sprintf("the earlier cases of this merge could not be read (%s), so rung 2 cannot tell whether it approved head `%s` before: hand the case up (`hand_up`) with `approve_merge` as the recommendation",
			strings.TrimPrefix(f.Partial[i], PartialApprovedCases+": "), f.Head[:min(7, len(f.Head))])
	}
	if rung == 2 && a.Name == ActApproveMerge && f.ApprovedOn != 0 {
		return fmt.Sprintf("rung 2 approved head `%s` of pull request #%d on case %d and its merge did not land: hand the case up (`hand_up`) with what the merge said",
			f.Head[:min(7, len(f.Head))], f.PR, f.ApprovedOn)
	}
	if rung == 2 && a.Name == ActRestartPlan && !rungTwoWaives(f.Autonomy) && slices.Contains(f.Partial, "open criteria") {
		return "the plan's open criteria could not be read, so the factory agent cannot tell whether a restart's close waives any, and below full auto a waiver is the human's: hand it up (`hand_up`) with `restart_plan` as the recommendation"
	}
	if rung == 2 && a.Name == ActRestartPlan && !rungTwoWaives(f.Autonomy) && f.OpenCriteria > 0 {
		return fmt.Sprintf("the plan holds %s, which a restart's close waives, and below full auto a waiver drops a requirement of the spec, which is the human's: hand it up (`hand_up`) with `restart_plan` as the recommendation",
			plans.OpenCriteriaPhrase(f.OpenCriteria))
	}
	if slices.Contains(mergeDecisions, a.Name) && r.Room != nil {
		return "`" + a.Name + "` decides the merge request alone: it draws nothing"
	}
	if a.Name == ActWaitChecks && rung < 3 && f.Checks != "green" {
		switch {
		case f.WaitedOnHead:
			return "the checks wait on this head was run again once already, and its checks are not green"
		case slices.Contains(f.Partial, "cases"):
			return factsUnread("the card's cases", "the checks wait on this head ran again already", a.Name, rung)
		}
	}
	room, asked := r.GivenRoom(f)
	if !asked {
		return ""
	}
	unread := slices.IndexFunc(f.Partial, func(p string) bool { return p == "events" || p == "checks" })
	switch {
	case slices.Contains(f.Partial, "config"):
		return "the card's agent-time cap could not be read, so its room cannot be worked out: try again in a minute"
	case room.Money && slices.Contains(f.Partial, "floor"):
		return "the money a session of the card needs to open could not be read, so the room's money cannot be worked out: try again in a minute, or give the room without its money"
	case room.EUR > 0 && !moneyRungs[rung]:
		return fmt.Sprintf("%s may not draw money: %s may", casekinds.Who(rung), rungsText(moneyRungs))
	case room.Limit > 0 && !limitRungs[rung]:
		return "only the factory agent or a human raises the spend limit: " + fitWords(f, room, "fits under it", func(o Room) bool { return o.Limit == 0 })
	case unread >= 0:
		return fmt.Sprintf("the card's %s could not be read, so a draw cannot be weighed against the last one: try again in a minute, or close the card", f.Partial[unread])
	case rung < 3 && boughtNothing(f):
		return boughtNothingText(f)
	}
	if why := monthWithin(f, room); why != "" {
		return why
	}
	return DrawWithin(f, rung, room)
}

// RoomAsk is a room asked for: a count of sessions' worth and whether its
// money is in it.
type RoomAsk struct {
	Sessions int  `json:"sessions"`
	Money    bool `json:"money"`
}

// ActionByName is the row of the action table named name.
func ActionByName(name string) (Action, bool) {
	i := slices.IndexFunc(Actions, func(a Action) bool { return a.Name == name })
	if i < 0 {
		return Action{}, false
	}
	return Actions[i], true
}

// FinalAction says the action named name cannot be undone (Action.Final).
func FinalAction(name string) bool {
	a, ok := ActionByName(name)
	return ok && a.Final
}

// Actions is the action table, in the order Offered lists it. init sets
// it: a row's refusal at a stop lists the stop's answers, which it
// weighs on the table.
var Actions []Action

func init() {
	Actions = []Action{
		{Name: ActResume, Rungs: rungs(0, 1, 2, 3), InRun: true, Applies: func(f CaseFacts, r Resolution) string { return sessionRoom(f.withDraw(r)) }},
		{Name: ActContinue, Rungs: rungs(1, 2, 3), InRun: true, Applies: func(f CaseFacts, r Resolution) string {
			switch {
			case strings.TrimSpace(r.Note) == "":
				return "the answer carries no note for the session"
			case f.Running:
				return ""
			}
			return sessionRoom(f.authorGranted().withDraw(r))
		}},
		{Name: ActHandover, Rungs: rungs(0, 1, 2, 3), InRun: true, Applies: func(f CaseFacts, r Resolution) string {
			if f.Report {
				return reportRuns
			}
			if why := sessionRoom(f.withDraw(r)); why != "" {
				return why
			}
			if model, _ := r.Args["model"].(string); !slices.Contains(HandoverModels, model) {
				return fmt.Sprintf("a handover names its model as same, stronger or cheaper, not %q", model)
			}
			return ""
		}},
		{Name: ActRouteApproval, Rungs: rungs(0, 1, 2), InRun: true, Applies: func(f CaseFacts, _ Resolution) string {
			switch {
			case f.MergeConflict != "":
				return conflictRefusal(f, ActRouteApproval)
			case f.Kind == casekinds.CaseGateStop && f.Gate == stepnames.ActivityWaitChecks:
				return "a checks wait's stop does not go to the approval (`route_approval`): it goes on with `wait_checks`"
			case !f.PROpen:
				return "no pull request is open"
			case f.Checks != "green":
				return fmt.Sprintf("the checks on the head are %s, not green", cmp.Or(f.Checks, "not known yet"))
			case !f.ReviewApproved && f.Kind != casekinds.CasePolicyClass:
				return "the newest review of the head did not approve it"
			}
			return ""
		}},
		{Name: ActReverify, Rungs: rungs(0, 1, 2, 3), InRun: true, Applies: func(f CaseFacts, r Resolution) string {
			switch {
			case r.Overrule && len(f.ReviewFindings) == 0:
				return "no review finding stands, so there is nothing to overrule"
			case f.Kind == casekinds.CaseMonitorFlag && r.Overrule:
				// a flag's overrule ends the findings alone: the card's run,
				// running or waiting, reads them ended at its next review
				return ""
			case f.MergeConflict != "":
				return conflictRefusal(f, ActReverify)
			case !f.PROpen:
				return "no pull request is open"
			case f.Head == "":
				return "no head reached the gates"
			case f.Running:
				return sessionRuns
			}
			return ""
		}},
		{Name: ActRerunChecks, Rungs: rungs(0, 1, 2, 3), InRun: true, Applies: func(f CaseFacts, _ Resolution) string {
			switch {
			case !f.PROpen:
				return "no pull request is open"
			case f.Checks != "red":
				return fmt.Sprintf("the checks on the head are %s, so there is nothing to run again", cmp.Or(f.Checks, "not known yet"))
			case f.RerunOnHead:
				return "the checks on this head were run again once already"
			case slices.Contains(f.Partial, PartialTimeline) || slices.Contains(f.Partial, "cases"):
				return "the card's record could not be read, so it is unknown whether the checks on this head ran again already, which `" + ActRerunChecks + "` needs: try again in a minute"
			}
			return ""
		}},
		{Name: ActWaitChecks, Rungs: rungs(0, 1, 2, 3), InRun: true, Applies: func(f CaseFacts, _ Resolution) string {
			switch {
			case f.Kind != casekinds.CaseGateStop || f.Gate != stepnames.ActivityWaitChecks:
				return "`wait_checks` runs a stopped checks wait again, and this ask is no checks wait's stop"
			case !f.PROpen:
				return "no pull request is open"
			}
			return ""
		}},
		// The human's alone, and never a machine's: the audit's checklist says
		// the human decides whether a finding is a fixture.
		{Name: ActConfirmAudit, Rungs: rungs(3), Applies: func(f CaseFacts, r Resolution) string {
			switch {
			case slices.Contains(f.Partial, PartialTimeline):
				return "the card's timeline could not be read, so the head's audit findings and whether the pull request still merges into main are unknown: try again in a minute"
			case f.MergeConflict != "":
				return conflictRefusal(f, ActConfirmAudit)
			case len(f.AuditConfirmable) == 0:
				return "the head's newest audit holds no finding at a file a human could confirm: reverify runs the audit on the head again"
			case strings.TrimSpace(r.Note) == "":
				return "give a one-line reason"
			case len(ConfirmAuditFindings(r.Args)) == 0:
				return "no finding is ticked: tick at least one finding to clear"
			}
			for _, id := range ConfirmAuditFindings(r.Args) {
				switch {
				case !slices.Contains(f.AuditFindings, id) || f.FindingTexts[id] == "":
					return fmt.Sprintf("finding %s is not open on the head's newest audit: open the card again and tick the findings it shows now", id)
				case !slices.Contains(f.AuditConfirmable, id):
					return fmt.Sprintf("finding %s names no file, which no confirmation covers: tick the findings at a file", id)
				}
			}
			return ""
		}},
		{Name: ActExtend, Rungs: rungs(0, 1, 2, 3), InRun: true, Applies: func(f CaseFacts, r Resolution) string {
			ask, _, _ := r.RoomAsk()
			switch {
			case f.Final != "":
				return "this card ended " + f.Final + ": more room buys nothing, file a new card"
			case KindRow(f.Kind).SpendCap:
				return capLiftsNot
			case f.Kind != "" && !KindRow(f.Kind).Extend && !lacksRoom(f):
				return "this card asked a question, not for room: answer it, or give room at its cap"
			case !ask.Money && f.Unfunded():
				return "this card lacks the money to open a session: give the room with its money"
			}
			return ""
		}},
		{Name: ActSuccessor, Rungs: rungs(0, 1, 2, 3), InRun: true, Applies: func(f CaseFacts, _ Resolution) string {
			if !f.PROpen && !f.Pushed && f.Head == "" && f.BranchHead == "" {
				return "no pull request is open and the card's branch holds no work"
			}
			return ""
		}},
		{Name: ActRetry, Rungs: rungs(0, 1, 2, 3), Applies: func(f CaseFacts, r Resolution) string {
			id, _ := r.Args["task_id"].(string)
			if id == "" {
				switch {
				case f.FreezeCard != "" || slices.ContainsFunc(f.Dependencies, func(d DepFact) bool { return RetryRefusal(d) == "" }):
					return ""
				case f.NoFreeze != "":
					return f.NoFreeze
				}
				return "no failed dependency is open to a retry, and no provider freeze holds the card: retry files a failed dependency again or ends a freeze, so pick the action the card's wait needs"
			}
			if _, ok := RetriedAs(f, id); ok {
				return ""
			}
			i := slices.IndexFunc(f.Dependencies, func(d DepFact) bool { return d.TaskID == id })
			if i < 0 {
				return "the card does not depend on " + id
			}
			return RetryRefusal(f.Dependencies[i])
		}},
		{Name: ActReplan, Rungs: rungs(0, 1, 2, 3), Final: true, Applies: func(f CaseFacts, r Resolution) string {
			if f.Report {
				return reportRuns
			}
			if id, _ := r.Args["task_id"].(string); id != "" {
				i := slices.IndexFunc(f.Dependencies, func(d DepFact) bool { return d.TaskID == id })
				switch {
				case f.Plan == "":
					return "the card is in no plan, so no planner takes the work of " + id + ": retry it instead"
				case i < 0:
					return "the card does not depend on " + id + ": name a failed dependency's task id, or replan the card itself with no task id"
				case f.Dependencies[i].Status != "failed":
					return fmt.Sprintf("dependency #%d is %s, not failed, so the planner has none of its work to take: replan the card itself with no task id",
						f.Dependencies[i].Issue, f.Dependencies[i].Status)
				}
				return ""
			}
			if f.Plan == "" && f.Running {
				return "a session is running on this direct card: wait for it to end, then answer again"
			}
			if f.Planner && f.PlanStatus != "done" && f.PlanStatus != "failed" {
				return "the plan has not filed its cards yet, so its planner has no plan to send back: give it another session (`" + ActExtend + "`)"
			}
			return ""
		}},
		{Name: ActClose, Rungs: rungs(2, 3), Final: true, Applies: applyAlways},
		{Name: ActMergeRevert, Rungs: rungs(3), InRun: true, Applies: rollRevertOnly(ActMergeRevert)},
		{Name: ActKeepRoll, Rungs: rungs(3), InRun: true, Applies: keepRoll},
		{Name: ActApproveMerge, Rungs: rungs(2, 3), Applies: func(f CaseFacts, _ Resolution) string {
			switch {
			case f.Kind != casekinds.CaseMergeApproval:
				return "`approve_merge` decides a merge request, and this ask is no merge approval"
			case !f.PROpen:
				return "the pull request is not open, so there is nothing to approve"
			case f.Checks != "green":
				return fmt.Sprintf("the checks on %s are %s, not green: `approve_merge` waits for green checks on the head", textutil.ShortSHA(cmp.Or(f.ChecksHead, f.Head)), cmp.Or(f.Checks, "not known yet"))
			}
			return ""
		}},
		{Name: ActDenyMerge, Rungs: rungs(2, 3), Applies: func(f CaseFacts, r Resolution) string {
			switch a, _ := r.Args["action"].(string); {
			case f.Kind != casekinds.CaseMergeApproval:
				return "`deny_merge` decides a merge request, and this ask is no merge approval"
			case !f.PROpen:
				return "the pull request is not open, so there is nothing to deny"
			case strings.TrimSpace(r.Note) == "":
				return "a denial carries its reason: the note"
			case a != "" && a != "request_changes" && a != "reject":
				return "`deny_merge` needs its action: `request_changes` or `reject`"
			}
			return ""
		}},
		{Name: ActSetDependency, Rungs: rungs(2, 3), Applies: func(f CaseFacts, r Resolution) string {
			switch {
			case f.Kind != "" && !KindRow(f.Kind).Dependency, f.Final != "" || f.Running || f.Attempts > 0:
				return "`set_dependency` makes a card that has not started wait for another"
			case strings.TrimSpace(argString(r.Args, "depends_on")) == "":
				return "`set_dependency` names the card to wait for (`depends_on`)"
			}
			return ""
		}},
		{Name: ActRemoveDependency, Rungs: rungs(2, 3), Applies: func(f CaseFacts, r Resolution) string {
			switch {
			case f.Kind != "" && !KindRow(f.Kind).Dependency, f.Final != "" || f.Running || f.Attempts > 0:
				return "`remove_dependency` frees a card that has not started"
			case len(f.Dependencies) == 0 && argString(r.Args, "task_id") == "":
				return "the card waits on no dependency, so there is no edge to remove"
			case strings.TrimSpace(argString(r.Args, "depends_on")) == "":
				return "`remove_dependency` names the dependency to remove (`depends_on`)"
			}
			return ""
		}},
		{Name: ActFileCard, Rungs: rungs(2, 3), Applies: func(f CaseFacts, r Resolution) string {
			switch {
			case !KindRow(f.Kind).FileCard:
				return "`file_card` files the work of a root cause outside the card, and this ask names none"
			case strings.TrimSpace(argString(r.Args, "title")) == "":
				return "`file_card` needs a title"
			}
			return ""
		}},
		{Name: ActRestartPlan, Rungs: rungs(2, 3), Final: true, Applies: func(f CaseFacts, r Resolution) string {
			switch {
			case f.Plan == "":
				return "`restart_plan` ends a plan and files it anew, and this card is neither a plan nor a plan's card"
			case !plans.ClosablePlan(kernel.Task{Track: policy.TrackPlan, Status: f.PlanStatus}):
				return "the plan is not at rest, so it cannot be closed to restart it: wait for its cards to end, or replan it"
			case strings.TrimSpace(r.Note) == "":
				return "`restart_plan` needs a note: the shape of the new plan"
			}
			return ""
		}},
		{Name: ActAnswerCriteria, Rungs: rungs(2, 3), Applies: func(f CaseFacts, r Resolution) string {
			switch verdict := argString(r.Args, "verdict"); {
			case criteriaCaseRefusal(f, ActAnswerCriteria) != "":
				return criteriaCaseRefusal(f, ActAnswerCriteria)
			case verdict != "met" && verdict != "not_met" && verdict != "waive":
				return "an answer to a promise needs one verdict: `answer_criteria` with `met`, `answer_criteria` with `not_met` or `answer_criteria` with `waive`"
			case argString(r.Args, "criterion") == "":
				return "`answer_criteria` names the criterion"
			case verdict != "met" && strings.TrimSpace(r.Note) == "":
				return "a promise judged not met or waived carries its reason (`not_met` or `waive`): the note"
			}
			return ""
		}},
		{Name: ActGrantCriteria, Rungs: rungs(2, 3), Applies: func(f CaseFacts, r Resolution) string {
			return criteriaCaseRefusal(f, ActGrantCriteria)
		}},
		{Name: ActConfirmCriteria, Rungs: rungs(2, 3), Applies: func(f CaseFacts, r Resolution) string {
			return cmp.Or(criteriaCaseRefusal(f, ActConfirmCriteria), noEvidenceRefusal(f, r.Note))
		}},
		{Name: ActRunCriteria, Rungs: rungs(2, 3), Applies: func(f CaseFacts, _ Resolution) string {
			switch {
			case f.Kind == casekinds.CaseMonitorFlag && f.Flag == "criterion_unproven":
			case f.Kind != casekinds.CasePlanCriteria || f.ApprovalKind != kernel.ApprovalCriteriaRerun:
				return "Run the tests now runs the tests of a plan's promises no test checked, and this ask asks about none"
			case len(f.Runnable) == 0:
				return "no promise of this plan has a test the factory can run: build the missing part, or drop the promise"
			}
			return ""
		}},
		{Name: ActDeployNow, Rungs: rungs(2, 3), Applies: func(f CaseFacts, _ Resolution) string {
			if f.Kind != casekinds.CaseRollHeld {
				return "`deploy_now` releases a held production, and this ask is no roll hold's"
			}
			return ""
		}},
		// settle is a monitor flag's own and a park's: it ends the case
		// alone and leaves the card going on, where close would end the
		// card itself. A park's settle carries the choice it settled as its
		// park arg, so the table offers settle on a monitor flag's case
		// alone.
		{Name: ActSettle, Rungs: rungs(0, 1, 2, 3), Applies: func(f CaseFacts, r Resolution) string {
			if f.Kind != casekinds.CaseMonitorFlag && f.Kind != casekinds.CasePlanHeld && argString(r.Args, "park") == "" {
				return "settle ends a monitor flag's ask alone, a held plan's ask, or the ask a park settles, and this ask is none of them"
			}
			if f.Flag == "proof_cannot_pass" && len(f.Holdouts) > 0 {
				return keepsRefusal(f, r)
			}
			return ""
		}},
		{Name: ActSalvage, Rungs: rungs(3), Applies: func(f CaseFacts, _ Resolution) string {
			switch {
			case f.Final != "":
				return "this card ended " + f.Final + " and no run of it is left to end"
			case f.Report:
				return "a report card pushes no branch, so no new card can go on from it: resume it or close it"
			case f.Part:
				return "the job part-guard may still hold this move of a part, and only the card's own run asks it before the end: close the card, and that run ends the move. A run that is gone starts again by itself"
			case f.Kind == casekinds.CaseMonitorFlag && (f.Flag == "wait_over_bound" && f.Wait == "run_quiet"), f.RunGone:
				return ""
			}
			return "`salvage` answers only a run that neither moves nor answers: the monitor's flag of a quiet run, or a live card whose run is gone"
		}},
		// withdraw is the factory's own: Act signals no run for it, so neither
		// the chat's agent nor the human takes it
		{Name: ActDropPromise, Rungs: rungs(2, 3), Final: true, Applies: func(f CaseFacts, r Resolution) string {
			switch {
			case len(f.Holdouts) > 0:
				return holdoutsRefusal(f, r, "those to drop")
			case f.Flag == "proof_cannot_pass":
				return "this ask names no extra promise, so there is none to drop: send the plan back to its planner (`" + ActReplan + "`) or settle the ask"
			}
			return "`" + ActDropPromise + "` drops the extra promises whose tests the plan's cards cannot make pass: those of a judgment's ask, or those the card's criteria gate opened and none found met, and this ask has none"
		}},
		{Name: ActReturnTest, Rungs: rungs(2, 3), Applies: func(f CaseFacts, r Resolution) string {
			switch {
			case f.Flag != "proof_cannot_pass":
				return "`" + ActReturnTest + "` sends the tests of a judgment's ask back to the prover, and this ask is no judgment's: answer the ask"
			case len(f.Holdouts) == 0:
				return "this ask names no extra promise, so no test of one goes back: send the plan back to its planner (`" + ActReplan + "`) or settle the ask"
			case len(f.Returnable) == 0:
				return "no extra promise of this ask has a stored test that never went back to the prover, so none goes back: send the plan back (`" + ActReplan + "`) or drop the promises (`" + ActDropPromise + "`)"
			case strings.TrimSpace(r.Note) == "":
				return "`" + ActReturnTest + "` needs a note in `text` that says what the prover should check in each test"
			}
			return holdoutsRefusal(f, r, "those whose tests go back")
		}},
		{Name: ActWithdraw, Rungs: rungs(0, 1), Applies: applyAlways},
		// a note with no words is the human's "Not now": the press is the record
		{Name: ActNote, Rungs: rungs(2, 3), Applies: applyAlways},
		{Name: ActHandBack, Rungs: rungs(3), Final: true, Applies: func(f CaseFacts, r Resolution) string {
			switch {
			case !ChoiceKind(f.Kind):
				return "`hand_back` returns a human's work card to its planner, and this ask is no human card's: answer the ask"
			case f.Plan == "":
				return "this card is in no plan, so no planner takes it back: have the factory do it, or end the card with your note"
			case strings.TrimSpace(r.Note) == "":
				return "`hand_back` carries what stops you, for the planner: the note"
			}
			return ""
		}},
	}
}

// lifts reports whether r's room lifts the cap f stops at: starts the
// session cap, agent time the agent time cap, money the budget floor.
func lifts(f CaseFacts, r Resolution) bool {
	room, ok := r.GivenRoom(f)
	switch f.Kind {
	case casekinds.CaseSessionCap:
		return ok && room.Starts > 0
	case casekinds.CaseAgentTimeCap:
		return ok && room.AgentTime > 0
	case casekinds.CaseBudgetFloor:
		return ok && room.EUR > 0
	}
	return false
}

// reportRuns refuses a handover and a replan on a report card: its run
// takes neither, and runs the report again on its own model.
const reportRuns = "a report card runs its report again on its own model, and it allows no handover or replan: resume it, continue it with a note as guidance, give it room when it lacks it, or close it"

// lacksRoom says the card's next session lacks the room an extend gives
// (sessionRoom): sessions, agent time or money, never a spending cap's.
// A stop of any kind takes an extend then, a report card's too.
func lacksRoom(f CaseFacts) bool {
	return !f.Running && f.CapDecision == "" && sessionRoom(f) != ""
}

// HandoverModels are the rungs a handover names, against the session's.
var HandoverModels = []string{"same", "stronger", "cheaper"}

// capLiftsNot is the refusal of room for a card at a spending limit.
const capLiftsNot = "this card waits on a spending limit of the factory or the project, which more room for the card does not lift: reset the limit's count in the console's status panel, raise the limit by a commit, or wait for it to reset"

// conflictRefusal refuses action, which runs the gates again, on a head
// that no longer merges into main: the merge queue's turn meets the same
// refusal, and only a session that merges main clears it (ConflictFit).
func conflictRefusal(f CaseFacts, action string) string {
	return fmt.Sprintf("the pull request no longer merges into main (Forgejo refused to merge main into %s), so `%s` only runs the gates into the same refusal at the merge queue: "+
		"%s, or the card closes as superseded when main already carries its work", textutil.ShortSHA(f.Head), action, ConflictFit(f))
}

// rerunGates are the answers that run the gates again, which a head that
// no longer merges into main only runs into the merge queue's refusal.
var rerunGates = []string{ActRouteApproval, ActReverify}

// factsUnread refuses rung the action while what, a read of the case's
// facts that says what action needs to know, failed: whether unknown, a
// merge conflict for rerunGates in the card's timeline, a freeze for a
// retry in the timeline or the class's freeze cards. Try again, or a rung
// below the human hands it up.
func factsUnread(what, unknown, action string, rung int) string {
	why := what + " could not be read, so it is unknown whether " + unknown + ", which `" + action + "` needs: try again in a minute"
	if rung < 3 {
		why += ", or hand it up"
	}
	return why
}

// checksRunRefusal refuses a rung below the human the replan of the card
// itself while the checks on the head of its open pull request run, or
// could not be read: the replan closes the pull request before they judge
// its work.
func checksRunRefusal(f CaseFacts, rung int, action string, args map[string]any) string {
	if action != ActReplan || rung >= 3 || argString(args, "task_id") != "" || !f.PROpen {
		return ""
	}
	switch {
	case slices.Contains(f.Partial, "checks"):
		return factsUnread("the checks on the head", "they still run", action, rung)
	case f.Checks == "pending":
		return fmt.Sprintf("the checks on %s are pending: a replan would close pull request #%d before they judge its work, so %s cannot use `replan` until they settle. "+
			"Once they settle red on a test outside the diff, `rerun_checks` runs them again", textutil.ShortSHA(f.Head), f.PR, casekinds.Who(rung))
	}
	return ""
}

// ConflictFit is what a merge conflict needs, by the stop's kind: a
// session that merges main, with the answers a stop on sessions, agent
// time or money holds, an extend at the other stops an extend answers, the
// cap's own turn at a cap wait, else a continue with a note.
func ConflictFit(f CaseFacts) string {
	const session = "the card needs a session that merges main into the branch"
	switch {
	case f.Kind == casekinds.CaseSessionCap || f.Kind == casekinds.CaseAgentTimeCap || f.Kind == casekinds.CaseBudgetFloor:
		return session + stopAnswers(f.Kind, f)
	case KindRow(f.Kind).Extend:
		return session + ", which `" + ActExtend + "` buys"
	case f.Kind == casekinds.CaseDayCap || f.Kind == casekinds.CaseMonthCap || f.Kind == casekinds.CaseProjectCap:
		return "the card's next session, once the cap turns, merges main into the branch"
	}
	return "continue the card with a note for a session that merges main into the branch"
}

// monitorActions are the actions a monitor flag's case takes: those Act carries
// out itself, since the card's run waits on no such case and drops its
// resolution.
var monitorActions = []string{ActNote, ActSettle, ActSalvage, ActRetry, ActReplan, ActWithdraw, ActRunCriteria, ActDropPromise, ActReturnTest}

// rungs marks the rungs of in a row's Rungs.
func rungs(of ...int) [4]bool {
	var out [4]bool
	for _, n := range of {
		out[n] = true
	}
	return out
}

func applyAlways(CaseFacts, Resolution) string { return "" }

// probes are the smallest answers Offered tries the actions that need
// arguments or a note with: one session's worth, the same model, one note.
var probes = map[string]Resolution{
	ActHandover: {Args: map[string]any{"model": "same"}}, ActExtend: {Args: map[string]any{"sessions": 1}},
	ActContinue:         {Note: "probe"},
	ActDenyMerge:        {Note: "probe"},
	ActSetDependency:    {Args: map[string]any{"depends_on": "probe"}},
	ActRemoveDependency: {Args: map[string]any{"depends_on": "probe"}},
	ActFileCard:         {Args: map[string]any{"title": "probe"}},
	ActRestartPlan:      {Note: "probe"},
	ActAnswerCriteria:   {Args: map[string]any{"criterion": "probe", "verdict": "met"}},
	ActConfirmAudit:     {Note: "probe"},
	ActReturnTest:       {Note: "probe"},
}

// criteriaCaseRefusal is why action has no criteria to decide on f, "" when
// it has: answer_criteria judges those of a plan_criteria case or of a
// criteria card's merge, and a criteria request's decisions need a
// plan_criteria case, which alone holds one; one more card builds only
// what is open, and the work is enough only once the plan's cards are
// delivered.
func criteriaCaseRefusal(f CaseFacts, action string) string {
	switch {
	case action == ActAnswerCriteria && f.Kind != casekinds.CasePlanCriteria && !(f.Kind == casekinds.CaseMergeApproval && f.Criteria):
		return "`answer_criteria` judges a plan's criteria, and this ask holds none"
	case action != ActAnswerCriteria && f.Kind != casekinds.CasePlanCriteria:
		return "`" + action + "` answers a plan's criteria request, and this ask is none"
	case action == ActGrantCriteria && f.Settled:
		return "every promise is met or dropped, so no card is left to build"
	case action == ActConfirmCriteria && f.Undelivered:
		return "a card of the plan is not delivered yet, so the work is not done"
	}
	return ""
}

// noEvidenceRefusal refuses a confirmation with no note over a plan a
// card of which ended closed.
func noEvidenceRefusal(f CaseFacts, note string) string {
	if f.ClosedCard && strings.TrimSpace(note) == "" {
		return "a card of the plan ended closed, so the work is enough only with your evidence: the note"
	}
	return ""
}

// MergeRuleRefusal is why rung may not take action, a decision of merge
// approval f, "" when it may: below full auto the merge rule is human, and
// rung 2 hands the merge up with its recommendation.
// promiseDropRefusal is the plan guard's rule for drop_promise on rung 2
// (HoldoutRefusal): an extra promise is the human's to drop, and the
// factory agent's at full auto alone. "" where the rung may drop one.
func promiseDropRefusal(f CaseFacts, rung int, action string) string {
	if action != ActDropPromise || rung != 2 || plans.HoldoutRefusal(rung, f.Autonomy, true) == "" {
		return ""
	}
	return "below full auto an extra promise is the human's to drop: hand the case up (`hand_up`) with `" + ActDropPromise + "` as the recommendation"
}

func MergeRuleRefusal(f CaseFacts, rung int, action string) string {
	if rung != 2 || f.Kind != casekinds.CaseMergeApproval || action != ActApproveMerge && action != ActDenyMerge || f.Autonomy == policy.AutonomyFullAuto {
		return ""
	}
	return "the merge rule is human at `" + f.Autonomy + "`: hand the case up (`hand_up`) with `" + ActApproveMerge + "` or `" + ActDenyMerge + "` as the recommendation"
}

// FactoryMergeRefusal is rung 2's refusal of action on the merge ask of
// a pull request the factory opened whose class keeps a human, or whose
// classes that keep one could not be read, "" for another case or rung,
// and for rerun_checks: its approval, its denial, its close and its
// card's other answers end the pull request or decide it, which is a
// person's word, and a re-run of its red checks decides nothing.
func FactoryMergeRefusal(f CaseFacts, rung int, action string) string {
	unread := slices.ContainsFunc(f.Partial, func(p string) bool { return strings.HasPrefix(p, PartialHumanClasses) })
	if rung != 2 || f.Kind != casekinds.CaseMergeApproval || !f.Factory || !f.KeepsHuman() && !unread || action == ActRerunChecks {
		return ""
	}
	why := "class " + f.RiskClass + " keeps a human on the merge of a pull request the factory opened"
	if !f.KeepsHuman() {
		why = "the classes that keep a human on a merge could not be read, and class " + f.RiskClass + " may keep one on this pull request the factory opened"
	}
	return why + ", so `" + ActRerunChecks + "` on its red checks, once per head, is the factory agent's one action on it: hand it up (`hand_up`) with the answer you recommend"
}

// humanWordActions settle a plan's criteria by word: a verdict on a
// criterion, a waiver among them, a confirmation and a denial. Rung 2
// takes them on a plan's criteria case at full auto, and else hands them
// up (CriteriaWordRefusal).
var humanWordActions = []string{ActAnswerCriteria, ActConfirmCriteria}

// rungTwoWaives says rung 2 waives a plan's criteria at autonomy: at full
// auto alone.
func rungTwoWaives(autonomy string) bool { return autonomy == policy.AutonomyFullAuto }

// CriteriaWordRefusal is rung 2's refusal of a plan's criteria settled by
// word on a case of kind k at autonomy, which names what rung 2 may do
// instead: on a plan's criteria case below full auto the grant or the
// hand-up, on a criteria card's merge the hand-up. "" on a plan's
// criteria case at full auto, where rung 2 settles them.
func CriteriaWordRefusal(k casekinds.CaseKind, autonomy string) string {
	const human = "settling a plan's criteria by word is the human's: "
	switch {
	case k == casekinds.CasePlanCriteria && rungTwoWaives(autonomy):
		return ""
	case k == casekinds.CasePlanCriteria:
		return "below full auto, " + human + "take `" + ActGrantCriteria + "` for one more bounded card, or hand the case up (`hand_up`) with `" +
			ActAnswerCriteria + "` (waive) or `" + ActConfirmCriteria + "` as the recommendation"
	}
	return human + "hand the case up (`hand_up`) with `" + ActAnswerCriteria + "` as the recommendation"
}

// DropHoldouts is the holdouts argument of drop_promise, return_test and
// settle: the numbers of the extra promises it takes; false for one that is
// no list of numbers.
func DropHoldouts(args map[string]any) ([]int, bool) {
	var out []int
	b, err := json.Marshal(args["holdouts"])
	return out, err == nil && json.Unmarshal(b, &out) == nil
}

// HoldoutName names extra promise n as drop_promise's statement, refusals
// and result do; its `holdouts` argument takes n.
func HoldoutName(n int) string { return fmt.Sprintf("holdout %d", n) }

// holdoutsRefusal is why r takes none of the extra promises f's ask names,
// "" when it names some and no other: an answer that drops them or sends
// their tests back names them by number, those, and its refusal what the
// ask's other answers do.
func holdoutsRefusal(f CaseFacts, r Resolution, those string) string {
	named, why := askedHoldouts(f, r, those)
	if why != "" || len(named) > 0 {
		return why
	}
	others := []string{"`" + ActContinue + "` keeps them, and the card goes on with your note"}
	if f.Kind == casekinds.CaseMonitorFlag {
		others[0] = "`" + ActSettle + "` with all of them in `holdouts` keeps them and ends the ask"
	}
	replan, _ := ActionByName(ActReplan)
	switch {
	case replan.Applies(f, Resolution{}) == "":
		others = append(others, "`"+ActReplan+"` keeps them and has the planner change the cards")
	case f.Planner:
		others = append(others, "a replan is pending, so the plan is back at its planner already")
	}
	return fmt.Sprintf("this answer lists no extra promise in `holdouts`: list %s among %s; %s", those, holdoutNames(f.Holdouts), strings.Join(others, "; "))
}

// askedHoldouts are the extra promises r names by number, those, and why
// they are no list of numbers of f's ask, "" when they are.
func askedHoldouts(f CaseFacts, r Resolution, those string) (named []int, why string) {
	named, ok := DropHoldouts(r.Args)
	i := slices.IndexFunc(named, func(n int) bool { return !slices.Contains(f.Holdouts, n) })
	switch {
	case !ok:
		return nil, fmt.Sprintf("this answer's `holdouts` is no list of integers: list in it the numbers of %s among %s, such as [%d] for %s",
			those, holdoutNames(f.Holdouts), f.Holdouts[0], HoldoutName(f.Holdouts[0]))
	case i >= 0:
		return nil, fmt.Sprintf("this ask names no extra promise %s: list in `holdouts` the numbers of %s among %s", HoldoutName(named[i]), those, holdoutNames(f.Holdouts))
	}
	return named, ""
}

// holdoutNames are the extra promises ns by name, as one list.
func holdoutNames(ns []int) string {
	var names []string
	for _, n := range ns {
		names = append(names, HoldoutName(n))
	}
	return textutil.AndList(names)
}

// keepsRefusal is why settle r does not end the ask of f, whose tests it
// keeps: its list must hold every extra promise of the ask, so an answer
// that means to change one learns here which answer does.
func keepsRefusal(f CaseFacts, r Resolution) string {
	named, why := askedHoldouts(f, r, "the tests to keep")
	if why != "" {
		return why
	}
	out := slices.DeleteFunc(slices.Clone(f.Holdouts), func(n int) bool { return slices.Contains(named, n) })
	if len(out) == 0 {
		return ""
	}
	numbers := func(ns []int) string { return strings.ReplaceAll(fmt.Sprint(ns), " ", ", ") }
	it, its, stay := "it", "its test", ""
	if len(out) > 1 {
		it, its = "them", "their tests"
	}
	if len(named) > 0 {
		stay = ": the others stay"
	}
	why = fmt.Sprintf("`%s` keeps every test of this ask, and your list leaves out %s. To take %s off the plan, answer `%s` with `holdouts` %s%s. ",
		ActSettle, holdoutNames(out), it, ActDropPromise, numbers(out), stay)
	if !slices.ContainsFunc(out, func(n int) bool { return !slices.Contains(f.Returnable, n) }) {
		why += fmt.Sprintf("To send %s back to the prover, answer `%s` with `holdouts` %s and a note. ", its, ActReturnTest, numbers(out))
	}
	return why + fmt.Sprintf("To keep %s, add %s to the list", it, it)
}

// argString is args' key as a string, "" for none.
func argString(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

// ConfirmAuditFindings is confirm_audit's findings argument: the ids of
// the findings a person confirms, one per line.
func ConfirmAuditFindings(args map[string]any) []string {
	var out []string
	for _, line := range strings.Split(argString(args, "findings"), "\n") {
		if p := strings.TrimSpace(line); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// RequestEnds are the actions whose request's decision ends the case, by
// the decision's status: a merge's approval and denial. A grant decides its
// request too, but its work leaves the case to Act.
var RequestEnds = []string{ActApproveMerge, ActDenyMerge}

// mergeDecisions are the actions that decide an approval request alone.
var mergeDecisions = append(slices.Clone(RequestEnds), ActGrantCriteria)

// Probe is action a's smallest answer on facts f: its probe, the
// clearing of the audit's first finding, and every extra promise the ask
// names for the actions that name them.
func Probe(a Action, f CaseFacts) Resolution {
	p := probes[a.Name]
	if a.Name == ActConfirmAudit && len(f.AuditConfirmable) > 0 {
		p.Args = map[string]any{"findings": f.AuditConfirmable[0]}
	}
	if (a.Name == ActDropPromise || a.Name == ActReturnTest || a.Name == ActSettle) && len(f.Holdouts) > 0 {
		p.Args = map[string]any{"holdouts": f.Holdouts}
	}
	return p
}

// moneylessRoom is the extend's probe without its money.
var moneylessRoom = map[string]any{"sessions": 1, "money": false}

// moneyRungs are the deciders who draw money for a card, limitRungs those
// who raise its spend limit.
var (
	moneyRungs = rungs(1, 2, 3)
	limitRungs = rungs(2, 3)
)

// worthWords says n sessions' worth: "1 session's worth", "2 sessions'
// worth".
func worthWords(n int) string {
	if n == 1 {
		return "1 session's worth"
	}
	return fmt.Sprintf("%d sessions' worth", n)
}

// moreWorthWords says n more sessions' worth: "1 more session's worth".
func moreWorthWords(n int) string { return strings.Replace(worthWords(n), " ", " more ", 1) }

// Below are the rooms on f of the counts under room's, with its money,
// smallest first: the counts a refusal tries, from the one asked down to 1.
func Below(f CaseFacts, room Room) []Room {
	var out []Room
	for n := 1; n < room.N; n++ {
		out = append(out, RoomFor(f, n, room.Money))
	}
	return out
}

// RoomCountRefusal refuses a count of sessions' worth outside 1 to
// MaxRoomSessions.
var RoomCountRefusal = fmt.Sprintf("a room counts 1 to %d sessions' worth", MaxRoomSessions)

// AlertNoLongerFires is the reason an alert card ends with when its alert
// stopped firing before its first session (the alert pre-check).
const AlertNoLongerFires = "alert no longer fires"

// terminalEnds mark the end reasons no retry can fix: the policy gate's
// class forbidden to agents, the issue a human closed and the alert that
// stopped firing.
var terminalEnds = []string{RefusedToAgents, alerts.ReasonIssueClosed, AlertNoLongerFires}

// retryableEnd reports whether a card that ended for why may be retried:
// why names none of terminalEnds.
func retryableEnd(why string) bool {
	return !slices.ContainsFunc(terminalEnds, func(end string) bool { return strings.Contains(why, end) })
}

// EndsFreeze reports whether retry r on facts f ends the provider freeze
// that holds the card: no task_id and no failed dependency open to a
// retry, the freeze card set.
func EndsFreeze(f CaseFacts, r Resolution) bool {
	id, _ := r.Args["task_id"].(string)
	return id == "" && f.FreezeCard != "" && !slices.ContainsFunc(f.Dependencies, func(d DepFact) bool { return RetryRefusal(d) == "" })
}

// RefusedToAgents is in the reason of a card the policy gate refused as an
// agent's change to a class forbidden to agents.
const RefusedToAgents = " is forbidden to agents: "

// endedCardActions are the actions a case of an ended card still takes: they
// run or draw nothing for the card's work. A plan's criteria are judged, its
// extra promises are dropped or their tests sent back and its restart is
// taken once the plan is done.
var endedCardActions = []string{ActClose, ActNote, ActSettle, ActWithdraw, ActRestartPlan,
	ActAnswerCriteria, ActGrantCriteria, ActConfirmCriteria, ActRunCriteria, ActDropPromise, ActReturnTest}

// EndedRefusal is why a case of a card in status takes no action: an
// ended card does no more work, so its case takes endedCardActions alone,
// and also, the further actions its kind takes (EndedAlso). "" for a live
// card, or an action the case takes. Act and every face read it.
func EndedRefusal(status string, also []string, action string) string {
	if !kernel.Final(status) || slices.Contains(also, action) || slices.Contains(endedCardActions, action) {
		return ""
	}
	if _, known := ActionByName(action); !known {
		return fmt.Sprintf("ended %s, so `%s` changes nothing: an ended card does no more work, and a new card carries the work on", status, action)
	}
	return fmt.Sprintf("ended %s, so its ask allows no `%s`: an ended card does no more work, and a new card carries the work on", status, action)
}

// EndedAlso are the further actions a case of kind and flag takes on an
// ended card: a plan's wait on its failed card the card's retry, or the plan's
// replan for a stage that no card lands, and a done plan's flag about the tests
// of its promises (DonePlanFlags) the plan's replan; none for every other case.
func EndedAlso(kind casekinds.CaseKind, planner bool, flag string) []string {
	switch {
	case kind == casekinds.CaseDependencyFailed && planner:
		return []string{ActRetry, ActReplan}
	case kind == casekinds.CaseMonitorFlag && slices.Contains(DonePlanFlags, flag):
		return []string{ActReplan}
	}
	return nil
}

// keepRoll refuses Keep the change off a roll-revert case, and where the change
// cannot stay.
func keepRoll(f CaseFacts, r Resolution) string {
	if f.NoKeep {
		return "the return of the old version began, so the change cannot stay. `" + ActMergeRevert + "` finishes the return"
	}
	return rollRevertOnly(ActKeepRoll)(f, r)
}

// rollRevertOnly is the refusal of action name off a roll-revert case,
// whose own it is.
func rollRevertOnly(name string) func(CaseFacts, Resolution) string {
	return func(f CaseFacts, _ Resolution) string {
		if f.Kind != casekinds.CaseRollRevert {
			return "`" + name + "` decides the revert of a roll that did not hold, and this ask is no such revert"
		}
		return ""
	}
}
