package factoryd

import (
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// CaseKinds are every kind a case is opened as, in the order casekinds
// declares them.
func CaseKinds() []casekinds.CaseKind {
	return []casekinds.CaseKind{
		casekinds.CaseSessionCap, casekinds.CaseAgentTimeCap, casekinds.CaseBudgetFloor, casekinds.CaseDayCap, casekinds.CaseMonthCap, casekinds.CaseFactoryMonthCap, casekinds.CaseProjectCap,
		casekinds.CaseCheckinHuman, casekinds.CaseCheckinShare, casekinds.CaseCheckinFailed, casekinds.CaseGateStop, casekinds.CaseFindingsRepeated,
		casekinds.CaseDependencyClosed, casekinds.CaseDependencyFailed, casekinds.CaseWaitExpired, casekinds.CasePodNeverStarted, casekinds.CaseProviderRefused,
		casekinds.CaseNoAnswer, casekinds.CaseContentFilter, casekinds.CaseImageWait, casekinds.CaseScreeningSuspect, casekinds.CaseAgentEscalate,
		casekinds.CaseAgentRequestInfo, casekinds.CasePlanQuestion, casekinds.CasePlanConfirmation, casekinds.CaseMergeApproval, casekinds.CaseHumanCard,
		casekinds.CaseOther, casekinds.CaseMonitorFlag, casekinds.CaseJudgmentBudget, casekinds.CasePolicyClass, casekinds.CaseRedMain, casekinds.CaseRollHeld,
		casekinds.CaseConfigRefused, casekinds.CasePlanCriteria, casekinds.CasePlanHeld, casekinds.CaseProviderFreeze, casekinds.CasePlatformFault, casekinds.CasePlatformDeaths,
		casekinds.CaseProviderOutage, casekinds.CaseWakeReply,
	}
}

// CardSources are every source a card can have: how a human, a model or
// factoryd filed it.
func CardSources() []string {
	return []string{
		kernel.SourceWebhook, kernel.SourceAPI, kernel.SourcePlan, kernel.SourceSuccessor, kernel.SourceDelegate, kernel.SourceRoutine, kernel.SourceBump, kernel.SourceAdapt,
		kernel.SourceScreening, kernel.SourceProver, policy.SourceToolRequest,
		kernel.SourceRoll, kernel.SourceRollRefused, kernel.SourceRollFailed, kernel.SourceMainFix, kernel.SourceRerun, kernel.SourceRevert, kernel.SourceStillRed,
		kernel.SourceGroupRevert, kernel.SourceChainRepair, kernel.SourceChainStall, kernel.SourceAlert,
		kernel.SourceGitHubSync, kernel.SourceSchemaCopy, kernel.SourceTemplateUpdate, kernel.SourceFollow, kernel.SourceFollowFailed, kernel.SourceImageRemoval,
		kernel.SourceChat, kernel.SourceChatBudget, kernel.SourceMonthCap, kernel.SourceFreezeCard, kernel.SourceConfig, kernel.SourceProductionHeld, kernel.SourcePlatformDeaths, kernel.SourceProviderOutage,
		kernel.SourceAnswerRepair,
	}
}

// HumanActions are the actions of Actions a human may pick, in the
// table's order.
func HumanActions() []string {
	var out []string
	for _, a := range Actions {
		if a.Rungs[3] {
			out = append(out, a.Name)
		}
	}
	return out
}

// ApprovalKinds are every kind of approval request.
func ApprovalKinds() []string {
	return []string{kernel.ApprovalMerge, kernel.ApprovalResource, kernel.ApprovalPlan, kernel.ApprovalCriteria, kernel.ApprovalCriteriaRerun}
}

// MonitorFlags are every flag the card digest raises, each a sub-kind of
// the monitor flag case.
func MonitorFlags() []string {
	return []string{
		"prover_refused_thrice", "proof_cannot_pass", "grant_bought_nothing", "session_no_push", "checkin_cut",
		"finding_confirmed_twice", "checkin_refused", "opened_proof_red_twice", "opened_proof_changed",
		"criterion_unproven", "answer_changed_nothing", "issue_open_after_end",
		"dependency_failed", "proofs_missing", "budget_moved_no_event", "wait_over_bound",
		"queued_over_bound", "review_refused_not_run", "faced_unjudged",
	}
}

// BirthKinds are every birth kind of a chat row the factory writes or
// wrote: the events a poke answers and the wakes'. A row no event wrote has none.
func BirthKinds() []string {
	return slices.Concat(PokeKinds, []string{WakeAsk, kernel.EventCaseClimbed, WakeCard, WakeTimer, WakeRefill})
}

// PokeKinds are the events a poke may answer.
var PokeKinds = []string{kernel.EventQuestionAsked, kernel.EventQuestionWithdrawn, kernel.EventTaskEnded, kernel.EventAllChildrenDone, kernel.EventAutonomyChanged,
	kernel.EventCardFiled, kernel.EventCardRetried, kernel.EventSessionGranted, kernel.EventRoutineRan, kernel.EventChatBudgetSpent,
	kernel.EventPullRequestMerged, kernel.EventCardHoldStranded}

// The wakes' birth kinds: WakeCard a watched card's news, WakeTimer a timer
// the agent set, WakeRefill a queue whose waiting cards fell below
// refill_below. A wake for cases handed to rung 2 is born case_climbed.
// WakeAsk is the kind of the stored rows of a wake that named asks: no
// wake is born so any more, and the inbox still reads those rows.
const (
	WakeAsk    = "wake_ask"
	WakeCard   = "wake_card"
	WakeTimer  = "wake_timer"
	WakeRefill = "queue_refill"
)
