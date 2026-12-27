package cases

import (
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// CaseKindRow is what the ladder does with a case of one kind.
type CaseKindRow struct {
	Kind casekinds.CaseKind
	// Words say the kind as a human reads it.
	Words string
	// Rung0 names the rows of rung0 tried on the kind.
	Rung0 []string
	// NoRung1 is why rung 1 never judges the kind, "" when it may.
	NoRung1 string
	// Rung2 is what rung 2 does with the kind, and Rung2Why why it does no
	// more than analyse it, or nothing.
	Rung2, Rung2Why string
	// Choices says its question's choices answer it.
	Choices bool
	// Exception is why a case of the kind passes the door with no step of
	// rung 1 or rung 2, "" for none.
	Exception string
	// Retires is the fact that says the kind's reason is gone and what ends
	// its case on it with no human. Decision, for a kind no fact can end, is
	// why only an answer ends it. Every kind states one of the two.
	Retires, Decision string
	// Question says the kind is the agent's own question, whose answer runs
	// in a session: where no session can run, each is its cap's case first.
	Question bool
	// Extend says an extend answers the kind: the caps, the money stop, the
	// gate stop and repeated findings, whose questions offer more room as an
	// owner exit.
	Extend bool
	// ReplyAlone says an answer row that names no action never ends a case
	// of the kind, for a reply alone starts no attempt.
	ReplyAlone bool
	// SpendCap says the kind is a stop at a spending limit of the factory or
	// the project, which no money for the card lifts.
	SpendCap bool
	// FileCard says the cause of the kind may lie outside the card: the work
	// is filed as a card of its own.
	FileCard bool
	// Dependency says a dependency edge answers the kind.
	Dependency bool
	// CardMoney says the answer to the kind pays from the card's own budget.
	CardMoney bool
	// OwnAnswer says an answer on the card does not end the kind: its own
	// decision, answer or withdrawal does.
	OwnAnswer bool
	// Served says the answer to the kind's stop buys no session
	// (Stop.served).
	Served bool
	// Outside says the cause of the kind lies outside the card: the provider,
	// the platform or a cap of the factory or the project. An update card
	// that ends on it is tried again, where any other stop drops its move.
	Outside bool
	// Head says the kind is keyed on the card's head.
	Head bool
}

// KindTable is the kind table, in the order the kinds are declared: for
// every case kind, its words, its rows at rung 0, why rung 1 does not judge
// it, what rung 2 does with it, whether its question's choices answer it,
// and why it passes the door with no rung's step.
var KindTable = []CaseKindRow{
	{Kind: casekinds.CaseSessionCap, Extend: true, ReplyAlone: true, CardMoney: true, Served: true, Head: true, Words: "session cap", Rung0: headRows, Rung2: rung2Decides, Retires: headRetires, Decision: roomIsSpend},
	{Kind: casekinds.CaseAgentTimeCap, Extend: true, ReplyAlone: true, CardMoney: true, Served: true, Head: true, Words: "agent time cap", Rung0: headRows, Rung2: rung2Decides, Retires: headRetires, Decision: roomIsSpend},
	{Kind: casekinds.CaseBudgetFloor, Extend: true, ReplyAlone: true, CardMoney: true, Served: true, Head: true, Words: "budget floor", Rung0: headRows, Rung2: rung2Decides, Retires: headRetires, Decision: roomIsSpend},
	{Kind: casekinds.CaseDayCap, Outside: true, ReplyAlone: true, SpendCap: true, Words: "day cap", Rung0: []string{"cap_wait"}, NoRung1: dayCapLift, Rung2: Rung2Analyses, Rung2Why: dayCapLift, Retires: capRetires},
	{Kind: casekinds.CaseMonthCap, Outside: true, ReplyAlone: true, SpendCap: true, Words: "month cap", Rung0: []string{"cap_wait"}, NoRung1: monthCapLift, Rung2: Rung2Analyses, Rung2Why: monthCapLift, Retires: capRetires},
	{Kind: casekinds.CaseFactoryMonthCap, ReplyAlone: true, Words: "factory's month cap", NoRung1: noRungRunsCap, Rung2: Rung2Nothing, Rung2Why: noRungRunsCap,
		Choices: true, Exception: noRungRunsCap, Retires: "the month turned, a commit raised the cap or a human reset its count: the month alarm's pass closes the card"},
	{Kind: casekinds.CaseProjectCap, Outside: true, ReplyAlone: true, SpendCap: true, Words: "project cap", Rung0: []string{"cap_wait"}, NoRung1: projectCapLift, Rung2: Rung2Analyses, Rung2Why: projectCapLift, Retires: capRetires},
	{Kind: casekinds.CaseCheckinHuman, Words: "check-in with a human", Rung0: []string{"rerun_outside", "wait_on_ask"}, NoRung1: CheckinJudged, Rung2: rung2Decides,
		Decision: "the check-in found a matter that is a human's to judge"},
	{Kind: casekinds.CaseCheckinShare, Extend: true, CardMoney: true, Head: true, Words: "check-in spend", Rung0: headRows, Rung2: rung2Decides, Retires: headRetires, Decision: roomIsSpend},
	{Kind: casekinds.CaseCheckinFailed, CardMoney: true, Head: true, Words: "failed check-in", Rung0: headRows, Rung2: rung2Decides, Retires: headRetires,
		Decision: "the check-in did not judge the work, so how the card goes on is a judgment"},
	{Kind: casekinds.CaseGateStop, Extend: true, Head: true, Words: "gate stop", Rung0: append(slices.Clone(headRows), "wait_checks"), Rung2: rung2Decides,
		Retires:  "a checks wait's checks are green, or a runner took the jobs none had taken: rung 0 runs the wait again (wait_checks); " + headRetires,
		Decision: "a step that ran past its bound for another reason needs a judgment of what it did"},
	{Kind: casekinds.CaseFindingsRepeated, Extend: true, FileCard: true, Words: "repeated findings", Rung2: rung2Decides,
		Decision: "the review and the sessions disagree on the same findings, and the head moves only by an answer"},
	{Kind: casekinds.CaseDependencyClosed, FileCard: true, Dependency: true, Words: "closed dependency", NoRung1: aboutTheBoard, Rung2: rung2Decides,
		Decision: "a closed card stays closed, so whether the card starts without it is a choice"},
	{Kind: casekinds.CaseDependencyFailed, FileCard: true, Dependency: true, Words: "failed dependency", Rung0: []string{"retry_dependency", "impasse"}, NoRung1: aboutTheBoard, Rung2: rung2Decides,
		Retires: "the failed dependency is filed again, by rung 0 or outside the case, or its work goes to the plan's planner: rung 0 puts the card back in its wait (retry_dependency, impasse)"},
	{Kind: casekinds.CaseWaitExpired, Words: "expired wait", Rung2: rung2Decides, Decision: "no stop opens this kind any more: only a case from before carries it"},
	{Kind: casekinds.CasePodNeverStarted, Outside: true, Served: true, Words: "pod that never started", Rung0: []string{"sessions_run"}, Rung2: rung2Decides, Retires: sessionsRetire},
	{Kind: casekinds.CaseProviderRefused, Outside: true, Served: true, Words: "provider refusal", Rung0: []string{"provider_answers"}, Rung2: rung2Decides, Retires: providerRetires},
	{Kind: casekinds.CaseNoAnswer, Outside: true, Words: "missing answer", Rung0: []string{"provider_answers"}, Rung2: rung2Decides, Retires: providerRetires},
	{Kind: casekinds.CaseContentFilter, Words: "content filter stop", Rung2: rung2Decides,
		Decision: "the provider refused the card's own text, which stays as it is until an answer changes the work"},
	{Kind: casekinds.CaseImageWait, Outside: true, Words: "image wait", Rung2: rung2Decides, Retires: "the image arrived: the run's own wait ends on its signal and ends the case"},
	{Kind: casekinds.CaseScreeningSuspect, Words: "screening suspect", Rung2: rung2Decides, Decision: "whether the screened text is an attack is a judgment"},
	{Kind: casekinds.CaseAgentEscalate, Question: true, FileCard: true, Words: "agent's escalation", Rung0: []string{"wait_on_ask"}, Rung2: rung2Decides, Decision: "the agent asked a question that only an answer settles"},
	{Kind: casekinds.CaseAgentRequestInfo, Question: true, FileCard: true, Words: "agent's request for information", NoRung1: authorAnswers, Rung2: Rung2Nothing, Rung2Why: authorAnswers,
		Exception: authorAnswers, Decision: authorAnswers},
	{Kind: casekinds.CasePlanQuestion, OwnAnswer: true, Words: "plan question", NoRung1: "the plan guard refuses every plan answer of rung 1", Rung2: rung2Decides,
		Retires: "a newer revision of the plan replaced the question: the heal pass ends the case", Decision: "the planner asked a question that only an answer settles"},
	{Kind: casekinds.CasePlanConfirmation, OwnAnswer: true, Words: "plan confirmation", NoRung1: "the plan guard refuses every plan answer of rung 1", Rung2: rung2Decides,
		Retires:  "the same plan was confirmed before, or a newer revision replaced it: the plan's own check and the heal pass end the case",
		Decision: "whether the plan is the wanted one is a choice"},
	{Kind: casekinds.CaseMergeApproval, OwnAnswer: true, Words: "merge approval", NoRung1: "a merge is the merge gate's question, not one card's session's, which rung 1 reads",
		Rung2: rung2Decides, Retires: "the head moved, or the pull request merged or closed: the webhook and the heal pass end the request and its case",
		Decision: "whether the head merges is the approval itself"},
	{Kind: casekinds.CaseHumanCard, Words: "human card", NoRung1: choicesAnswer, Rung2: rung2Decides, Choices: true,
		Retires:  "the card's own pass closes it once what it was filed for is gone: an alert cleared, main is green, a later roll merged, its pull request merged or closed",
		Decision: "a card that asks for a choice or for work only a human can do ends by its answer"},
	{Kind: casekinds.CaseOther, Words: "open problem", Rung0: []string{"wait_on_proofs"}, Rung2: rung2Decides,
		Retires:  "the criteria gate's wait for its plan's proofs ends once the plan owes none its prover may still store: rung 0 holds the case until then and runs the gate again (wait_on_proofs)",
		Decision: "a stop no kind names has no fact the factory could read as its end"},
	{Kind: casekinds.CaseMonitorFlag, OwnAnswer: true, Words: "monitor flag", Rung0: []string{"close_ended", "expire_step"}, Rung2: rung2Decides,
		Retires: "the flag no longer holds on its key: the monitor withdraws the case; rung 0 closes an ended card's open issue and ends an overdue step (close_ended, expire_step)"},
	{Kind: casekinds.CaseJudgmentBudget, Words: "judgment budget", NoRung1: noRungRunsBudget, Rung2: Rung2Nothing, Rung2Why: noRungRunsBudget,
		Choices: true, Exception: noRungRunsBudget, Retires: "the chat's budget was raised or the month turned: the budget card's pass closes the card"},
	{Kind: casekinds.CasePolicyClass, Words: "policy class", Rung0: []string{"route_approval"}, NoRung1: CheckinJudged,
		Rung2: Rung2Analyses, Rung2Why: "the merge gate marks the policy class human",
		Retires:  "every check on the head is green: rung 0 sends it to the approval (route_approval)",
		Decision: "the policy keeps a human on a change of this class"},
	{Kind: casekinds.CaseRedMain, Words: "red main", NoRung1: choicesAnswer, Rung2: rung2Decides, Choices: true,
		Retires: "the newest run on main is green: the roller's poll closes the card and the merge queue goes on"},
	{Kind: casekinds.CaseRollHeld, Words: "held roll", NoRung1: choicesAnswer, Rung2: rung2Decides, Choices: true,
		Retires: "no open plan holds production any more: the release keeper's pass closes the card and runs the promote again"},
	{Kind: casekinds.CaseConfigRefused, Words: "refused configuration", NoRung1: choicesAnswer, Rung2: rung2Decides, Choices: true,
		Retires: "a later configuration commit loaded: the policy loader closes the card"},
	{Kind: casekinds.CasePlanCriteria, OwnAnswer: true, Words: "plan's criteria", Rung0: []string{"rerun_criteria_gate"},
		NoRung1: "a plan's criteria are the criteria gate's question, not one card's session's, which rung 1 reads", Rung2: rung2Decides,
		Retires: "every criterion is met or waived, or the plan's card closed: the criteria pass ends the request and its case"},
	{Kind: casekinds.CasePlanHeld, OwnAnswer: true, Words: "held plan", NoRung1: humanClosedPlan, Rung2: Rung2Nothing, Rung2Why: humanClosedPlan, Exception: humanClosedPlan,
		Decision: humanClosedPlan},
	{Kind: casekinds.CaseProviderFreeze, Words: "provider freeze", NoRung1: limitHoldsRungs, Rung2: Rung2Nothing, Rung2Why: limitHoldsRungs,
		Choices: true, Exception: limitHoldsRungs, Retires: "the class answers again: the freeze card's pass closes the card and wakes the frozen cards"},
	{Kind: casekinds.CasePlatformFault, Outside: true, Served: true, Words: "sessions the platform ended", Rung0: []string{"sessions_run"}, NoRung1: platformNoRung1, Rung2: rung2Decides, Retires: sessionsRetire},
	{Kind: casekinds.CasePlatformDeaths, Words: "platform deaths", NoRung1: nodesNeedAdmin, Rung2: Rung2Nothing, Rung2Why: nodesNeedAdmin,
		Choices: true, Exception: nodesNeedAdmin, Retires: "no death in a day and sessions started since: the platform card's pass closes the card"},
	{Kind: casekinds.CaseProviderOutage, Words: "provider outage", NoRung1: outageHoldsRungs, Rung2: Rung2Nothing, Rung2Why: outageHoldsRungs,
		Choices: true, Exception: outageHoldsRungs, Retires: "a call on big answers again: the outage card's pass closes the card and gives the waiting asks to the factory agent"},
	{Kind: casekinds.CaseWakeReply, Words: "wake reply", NoRung1: wakeReplyReader, Rung2: rung2Decides, Exception: wakeReplyReader,
		Decision: "the reader's own outcome ends it: handled, ask, tell or nothing"},
	{Kind: casekinds.CaseArchitecture, Words: "broken structure rule", Rung0: []string{"wait_on_switch"}, NoRung1: architectJudges, Rung2: Rung2Nothing, Rung2Why: architectJudges,
		Decision: "whether a structure rule holds or the architecture changes is the architect's or a human's decision"},
	{Kind: casekinds.CaseRollRevert, Words: "roll's revert", NoRung1: rollRevertHuman, Rung2: Rung2Nothing, Rung2Why: rollRevertHuman, Exception: rollRevertHuman,
		Decision: rollRevertHuman},
}

// KindRow is kind k's row of the kind table, the zero row for a kind it
// does not hold.
func KindRow(k casekinds.CaseKind) CaseKindRow {
	if i := slices.IndexFunc(KindTable, func(r CaseKindRow) bool { return r.Kind == k }); i >= 0 {
		return KindTable[i]
	}
	return CaseKindRow{}
}

// ChoiceKind reports whether a case of kind k is answered with a value of
// its question's choices: the kind table's choice column.
func ChoiceKind(k casekinds.CaseKind) bool { return KindRow(k).Choices }

// What rung 2 does with a case kind: decides it where the action table
// lets it, analyses it for the human, who alone decides, or nothing.
const (
	rung2Decides  = "decides"
	Rung2Analyses = "analyses"
	Rung2Nothing  = "nothing"
)

// The reasons the kind table gives.
const (
	CheckinJudged    = "the check-in judged the stop: its hand to the human is rung 1's step"
	aboutTheBoard    = "it is about the board, not one card's session, which rung 1 reads"
	choicesAnswer    = "its question's choices answer it, and rung 1 answers with the action table's actions"
	noRungRunsBudget = "the judgment budget that pays the rungs is spent, so no rung can run"
	noRungRunsCap    = "the factory's month cap refuses the agent's own model calls, so no rung can run"
	authorAnswers    = "the card asks its issue's author, and only the author's answer ends the card's wait"
	humanClosedPlan  = "a human closed the plan's card, and only a human says whether its open promises are dropped"
	limitHoldsRungs  = "the provider's limit holds a model class, the rungs' own calls among its waiters, so no rung is sure to run"
	platformNoRung1  = "the check-in cannot judge the platform"
	nodesNeedAdmin   = "a fix of the nodes needs their admin key, which no agent holds"
	outageHoldsRungs = "the model provider refuses the factory agent's own calls, so no rung can run"
	architectJudges  = "the architect judges it in place of the check-in, and a human decides what the architect does not"
	dayCapLift       = "only a human lifts the day cap: a reset of its count in the status panel or a raise by a commit"
	monthCapLift     = "only a human lifts the month cap: a reset of its count in the status panel or a raise by a commit"
	projectCapLift   = "only a human lifts the project's month cap: a reset of its count in the status panel or a raise by a commit"
	rollRevertHuman  = "the factory's own revert of the roll did not merge, so whether main keeps the images the watch judged bad is a human's decision"
)

// What retires the kinds that share a row of rung 0, and why a stop on a
// card's room is a decision.
const (
	headRetires     = "the head is green and its review approved it, or a red head's checks have not run again yet: rung 0 sends it to the approval or runs the checks again (route_approval, rerun_checks)"
	capRetires      = "the cap no longer binds a session, by a reset, a raise or its period's turn: the run's own wait or rung 0 resumes the card (cap_wait)"
	providerRetires = "a call on the card's model answered since the stop: rung 0 resumes the card (provider_answers)"
	sessionsRetire  = "a session of any card started since the stop and the platform ended none since: rung 0 resumes the card (sessions_run)"
	wakeReplyReader = "a wake's reply is no card's session: the wake decided it goes to the human, and the project agent reads it once more on premium"
	roomIsSpend     = "the card used what it was given, and more room is a spend that a rung or a human grants"
)

// headRows are rung 0's rows for a stop at the card's head.
var headRows = []string{"route_approval", "rerun_checks"}
