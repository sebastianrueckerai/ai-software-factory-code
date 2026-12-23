// Package casekinds names the kinds of case a card can stop on, the facts a
// kind's ask reads, and who answers at each rung. It imports nothing of
// the module, and any package may import it.
package casekinds

// CaseKind names the problem a case is about.
type CaseKind string

const (
	CaseSessionCap       CaseKind = "session_cap"
	CaseAgentTimeCap     CaseKind = "agent_time_cap"
	CaseBudgetFloor      CaseKind = "budget_floor"
	CaseDayCap           CaseKind = "day_cap"
	CaseMonthCap         CaseKind = "month_cap"
	CaseFactoryMonthCap  CaseKind = "factory_month_cap"
	CaseProjectCap       CaseKind = "project_cap"
	CaseCheckinHuman     CaseKind = "checkin_human"
	CaseCheckinShare     CaseKind = "checkin_share"
	CaseCheckinFailed    CaseKind = "checkin_failed"
	CaseGateStop         CaseKind = "gate_stop"
	CaseFindingsRepeated CaseKind = "findings_repeated"
	CaseDependencyClosed CaseKind = "dependency_closed"
	CaseDependencyFailed CaseKind = "dependency_failed"
	CaseWaitExpired      CaseKind = "wait_expired"
	CasePodNeverStarted  CaseKind = "pod_never_started"
	CaseProviderRefused  CaseKind = "provider_refused"
	CaseNoAnswer         CaseKind = "no_answer"
	CaseContentFilter    CaseKind = "content_filter"
	CaseImageWait        CaseKind = "image_wait"
	CaseScreeningSuspect CaseKind = "screening_suspect"
	CaseAgentEscalate    CaseKind = "agent_escalate"
	CaseAgentRequestInfo CaseKind = "agent_request_info"
	CasePlanQuestion     CaseKind = "plan_question"
	CasePlanConfirmation CaseKind = "plan_confirmation"
	CaseMergeApproval    CaseKind = "merge_approval"
	CaseHumanCard        CaseKind = "human_card"
	CaseOther            CaseKind = "other"
	CaseMonitorFlag      CaseKind = "monitor_flag"
	CaseJudgmentBudget   CaseKind = "judgment_budget"
	CasePolicyClass      CaseKind = "policy_class"
	CaseRedMain          CaseKind = "red_main"
	CaseRollHeld         CaseKind = "roll_held"
	CaseConfigRefused    CaseKind = "config_refused"
	CasePlanCriteria     CaseKind = "plan_criteria"
	// CasePlanHeld is a plan whose card a human closed while promises
	// were open: it holds production deploys until it closes
	CasePlanHeld CaseKind = "plan_held"
	// CaseProviderFreeze is the ask of the card a provider's limit on a
	// model class files
	CaseProviderFreeze CaseKind = "provider_freeze"
	// CasePlatformFault is a card whose sessions the platform ended
	// platformDeathsAsk times in a row
	CasePlatformFault CaseKind = "platform_fault"
	// CasePlatformDeaths is the ask of the human card filed when the
	// platform ends work on any card again and again
	CasePlatformDeaths CaseKind = "platform_deaths"
	// CaseProviderOutage is the ask of the human card filed when the model
	// provider keeps refusing the project agent's calls
	CaseProviderOutage CaseKind = "provider_outage"
	// CaseWakeReply is a wake turn's tell or ask for the human: the wake's
	// decision is its first read, and the project agent reads it once more
	// on premium
	CaseWakeReply CaseKind = "wake_reply"
	// CaseArchitecture is a structure rule that refused the card again
	// after its corrections: the architect decides it
	CaseArchitecture CaseKind = "architecture"
	// CaseRollRevert is a roll the watch after its rollout judged failed
	// whose revert did not merge: a human merges the revert or keeps the
	// roll
	CaseRollRevert CaseKind = "roll_revert"
)

// RoomKind reports whether a stop of kind k ends only by room, more
// sessions, time or money: words alone give none, so a reply waits for the
// session the room starts and the ask stands.
func RoomKind(k CaseKind) bool {
	switch k {
	case CaseSessionCap, CaseAgentTimeCap, CaseBudgetFloor, CaseDayCap, CaseMonthCap, CaseFactoryMonthCap, CaseProjectCap:
		return true
	}
	return false
}
