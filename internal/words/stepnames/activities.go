// Package stepnames names the steps of a card's run as Temporal knows them:
// the activities, the signals and the gates that verify a head. A name is
// stored in a run's history, so its value never changes. It imports
// nothing of the module, and any package may import it.
package stepnames

// Activity names, registered by Runner.RegisterActivities.
const (
	ActivityEnsureIssue                 = "EnsureIssue"
	ActivitySetState                    = "SetState"
	ActivitySetGate                     = "SetGate"
	ActivityRunSession                  = "RunSession"
	ActivityAwaitRoom                   = "AwaitRoom"
	ActivityRunningTime                 = "RunningTime"
	ActivityOpenPullRequest             = "OpenPullRequest"
	ActivityWaitChecks                  = "WaitChecks"
	ActivityHeadChecks                  = "HeadChecks"
	ActivityPullRequestMerged           = "PullRequestMerged"
	ActivityRecordStep                  = "RecordStep"
	ActivityRecordNotRun                = "RecordNotRun"
	ActivityFinish                      = "Finish"
	ActivityReconcile                   = "Reconcile"
	ActivityRecordUsage                 = "RecordUsage"
	ActivityReadUsage                   = "ReadUsage"
	ActivitySuccessor                   = "Successor"
	ActivityGatePolicy                  = "GatePolicy"
	ActivityGateMigration               = "GateMigration"
	ActivityGateReproduction            = "GateReproduction"
	ActivityGateCriteria                = "GateCriteria"
	ActivityHoldoutSettlement           = "SettleHoldouts"
	ActivityModelReview                 = "ModelReview"
	ActivityRequestApproval             = "RequestApproval"
	ActivityMerge                       = "Merge"
	ActivityReportMergeFailure          = "ReportMergeFailure"
	ActivityReportMergeRetriesExhausted = "ReportMergeRetriesExhausted"
	ActivityUnjudged                    = "Unjudged"
	ActivityHoldMerge                   = "HoldMerge"
	ActivitySuperviseGate               = "SuperviseGate"
	ActivityDropTrip                    = "DropTrip"
	ActivityAutoMergeNote               = "AutoMergeNote"
	ActivityRequestInfo                 = "RequestInfo"
	ActivityCloseNotReproduced          = "CloseNotReproduced"
	ActivityScreen                      = "Screen"
	ActivityJudgeScreening              = "JudgeScreening"
	ActivityScreenAnswer                = "ScreenAnswer"
	ActivitySizeCard                    = "SizeCard"
	ActivityDecideTrack                 = "DecideTrack"
	ActivityThinIssue                   = "ThinIssue"
	ActivityRunReport                   = "RunReport"
	ActivityRollCommit                  = "RollCommit"
	ActivityRerunChecks                 = "RerunChecks"
	ActivityGateAudit                   = "GateAudit"
	ActivityGateCompanion               = "GateCompanion"
	ActivityTaskConfig                  = "TaskConfig"
	ActivityBranchHead                  = "BranchHead"
	ActivityChangeSet                   = "ChangeSet"
	ActivityAwaitRollout                = "AwaitRollout"
	ActivityProviderWait                = "ProviderWait"
	ActivityAlertPreCheck               = "AlertPreCheck"
	ActivityFunding                     = "Funding"
	ActivitySessionAnswered             = "SessionAnswered"
	ActivityCapResume                   = "CapResume"
	ActivityLimitResume                 = "LimitResume"
	ActivityParkForTool                 = "ParkForTool"
	ActivityImageArrived                = "ImageArrived"
	ActivityLeaveImagePark              = "LeaveImagePark"
	ActivityBecomePlan                  = "BecomePlan"
	ActivityReplanChild                 = "ReplanChild"
	ActivitySupersedeApproval           = "SupersedeApproval"
	ActivityReplanStopped               = "ReplanStopped"
	ActivityProofsAtMain                = "ProofsAtMain"
	ActivityEndCase                     = "EndCase"
	ActivityCaseState                   = "CaseState"
	ActivityRecordGrant                 = "RecordGrant"
	ActivityAuditDraw                   = "AuditDraw"
	ActivityAgentDraw                   = "AgentDraw"
	ActivityWatchRoll                   = "WatchRoll"
	ActivityRevertRoll                  = "RevertRoll"
	ActivityOpenTrip                    = "OpenTrip"
)

// Activity names of the merge queue.
const (
	ActivityEnterQueue       = "EnterQueue"
	ActivitySyncWithMain     = "SyncWithMain"
	ActivityLeaveQueue       = "LeaveQueue"
	ActivityWithdrawApproval = "WithdrawApproval"
)

const (
	// ActivityAdmitResume is the one admission of a session start by a card
	// back from a wait.
	ActivityAdmitResume = "AdmitResume"
)
