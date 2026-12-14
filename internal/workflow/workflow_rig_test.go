package workflow_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The rig drives TaskWorkflow with every activity stubbed. The defaults are
// one session that pushes c1, pull request 9, green checks, and the merge
// of 9; a test overrides the step it is about and reads what the stubs
// recorded.

// rigConfig is the workflow's captured config.
func rigConfig() factoryd.WorkflowConfig {
	return factoryd.WorkflowConfig{
		Models:        factoryd.ModelLadder{Start: "factory/small", Stronger: "factory/big"},
		MaxSessions:   3,
		WallClockCap:  20 * time.Minute,
		PolicyVersion: 7,
		StrongerAfter: 1,
	}
}

// rigStages is the stage list the rig's TaskConfig answers: every stage on,
// screening for outside accounts.
func rigStages() []policy.Stage {
	return []policy.Stage{
		{Name: "screening", OnFindings: "human", Enabled: true, When: "outsider"},
		{Name: "policy", OnFindings: "fail", Enabled: true},
		{Name: "migration", OnFindings: "human", Enabled: true},
		{Name: "reproduction", OnFindings: "agent", Enabled: true},
		{Name: "checks", OnFindings: "agent", Enabled: true},
		{Name: "review", OnFindings: "agent", Enabled: true},
		{Name: "approval", OnFindings: "human", Enabled: true},
		{Name: "merge", OnFindings: "human", Enabled: true},
	}
}

// rig is a TaskWorkflow over stubbed activities.
type rig struct {
	t      *testing.T
	env    *testsuite.TestWorkflowEnvironment
	taskID string

	// cfg and taskCfg are what Config and the TaskConfig stub answer.
	cfg     factoryd.WorkflowConfig
	taskCfg *factoryd.TaskConfig

	// state is Reconcile's answer; usageRow what ReadUsage reads back.
	state    factoryd.RunState
	usageRow kernel.TaskUsage

	// what the stubs recorded, in order
	sessions      []factoryd.SessionInput
	sessionAt     []time.Time
	states        []string
	gatesSet      []string
	rooms         int
	prsOpened     []string
	checksRead    []string
	follows       []bool
	headChecks    []string
	recorded      []string
	finals        [][2]string
	finishedAt    time.Time
	successors    []factoryd.SuccessorInput
	reruns        []string
	askedBy       []string
	merges        []string
	mergeFails    []string
	syncs         []string
	enterQueue    int
	leaves        []string
	parked        []string
	arrived       []string
	left          []string
	providerHolds []factoryd.ProviderWait
	admitSince    []time.Time
	reports       []string
	plans         []string
	screened      int
	judged        []string
	answered      []string
	reviews       []string
	reviewAt      []time.Time
	audits        []string
	criterias     []string
	repros        []string
	policies      []string
	asks          []string
	asksAt        []time.Time
	asksChoices   [][]string
	tripInputs    []factoryd.TripInput
	caseIDs       []int64
	ended         []string
	dropTrips     []factoryd.GateTrip
	autoNotes     []string
	deps          func(now time.Time) factoryd.DepState // Dependencies' answer, empty by default
	supervised    []factoryd.GateSupervision
	infoAsked     []string
	closed        int
	usageRows     []kernel.TaskUsage
	rollouts      int
	watches       int
	reverts       []string
	rollCuts      int
	proofsAtMain  []string
	explored      []string
	alertChecks   int
	fundingCalls  int
	fundingSeen   []factoryd.Funding

	// stub answers a test sets
	sessionResults    []factoryd.SessionResult // RunSession's answers, the last repeating
	sessionErr        error
	funding           []factoryd.Funding       // Funding's answers, the last repeating
	mergeResults      []factoryd.MergeResult   // Merge's answers, the last repeating
	rolloutResults    []factoryd.RolloutResult // AwaitRollout's answers, the last repeating
	rollCommits       []string                 // RollCommit's cuts, the last repeating
	admitResults      []factoryd.ResumeSlot    // AdmitResume's answers, the last repeating
	parkResults       []factoryd.ToolPark      // ParkForTool's answers, the last repeating
	holdChecks        <-chan struct{}          // when set, WaitChecks blocks until it closes
	reviewResults     []factoryd.Review        // ModelReview's answers, the last repeating
	screenResults     []factoryd.ScreenResult  // Screen's answers, the last repeating
	answerScreens     []factoryd.ScreenResult  // ScreenAnswer's answers, the last repeating
	policyErr         func() error             // GatePolicy's error, asked once per call
	capResume         *factoryd.CapResumed     // CapResume's answer
	sessionUnanswered bool                     // SessionAnswered's read, false (answered) by default
	checksResults     []factoryd.ChecksResult  // WaitChecks's answers, the last repeating
	supervisorAnswer  *factoryd.GateDecision
	rungZero          func(n int, in factoryd.TripInput) *factoryd.Resolution
	rungOne           bool
	branchHead        string
	foldWake          bool // a roll_folded signal answers MergeCommit's read
	changeSet         func(head string) (string, error)
}

// newRig builds the rig; change edits its stubs before the run.
func newRig(t *testing.T, change func(*rig)) *rig {
	t.Helper()
	h := &rig{t: t, taskID: "t1", cfg: rigConfig()}
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(os.Stderr, nil))))
	h.env = suite.NewTestWorkflowEnvironment()
	// a starved runner can leave the workflow goroutine unscheduled past the
	// SDK's wall-clock yield limit and fail a green test as a false deadlock
	h.env.SetWorkerOptions(worker.Options{DeadlockDetectionTimeout: time.Minute})
	h.env.SetStartTime(time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC))
	h.env.RegisterWorkflowWithOptions(factoryd.TaskWorkflow{Config: func() factoryd.WorkflowConfig { return h.cfg }}.Run,
		workflow.RegisterOptions{Name: "TaskWorkflow"})
	if change != nil {
		change(h)
	}
	for name, fn := range h.stubs() {
		h.env.RegisterActivityWithOptions(fn, activity.RegisterOptions{Name: name})
	}
	return h
}

// stubs is every activity the run commands, under its registered name. The
// workflow addresses them by name, so a test can override one and the run
// still reads it.
func (h *rig) stubs() map[string]any {
	return map[string]any{
		factoryd.ActivityEnsureIssue: func(context.Context, string) error { return nil },
		factoryd.ActivitySetState: func(_ context.Context, _, state string) error {
			h.states = append(h.states, state)
			return nil
		},
		factoryd.ActivitySetGate: func(_ context.Context, _, gate string, _ time.Time) error {
			h.gatesSet = append(h.gatesSet, gate)
			return nil
		},
		factoryd.ActivityRunSession: func(_ context.Context, in factoryd.SessionInput) (factoryd.SessionResult, error) {
			h.sessions = append(h.sessions, in)
			h.sessionAt = append(h.sessionAt, h.env.Now())
			if h.sessionErr != nil {
				return factoryd.SessionResult{}, h.sessionErr
			}
			if len(h.sessionResults) == 0 {
				return factoryd.SessionResult{Outcome: factoryd.OutcomePushed, SessionID: "s1", Commit: "c1"}, nil
			}
			return h.sessionResults[min(len(h.sessions), len(h.sessionResults))-1], nil
		},
		factoryd.ActivityAwaitRoom: func(context.Context, string) error { h.rooms++; return nil },
		factoryd.ActivityOpenPullRequest: func(_ context.Context, _, sha string) (factoryd.PullRequest, error) {
			h.prsOpened = append(h.prsOpened, sha)
			return factoryd.PullRequest{Number: 9, URL: "https://git.example/sf/r/pulls/9"}, nil
		},
		factoryd.ActivityWaitChecks: func(_ context.Context, _, sha string, follow bool) (factoryd.ChecksResult, error) {
			h.checksRead = append(h.checksRead, sha)
			h.follows = append(h.follows, follow)
			if h.holdChecks != nil {
				<-h.holdChecks
			}
			if len(h.checksResults) == 0 {
				return factoryd.ChecksResult{State: factoryd.ChecksSuccess}, nil
			}
			return h.checksResults[min(len(h.checksRead), len(h.checksResults))-1], nil
		},
		factoryd.ActivityHeadChecks: func(_ context.Context, _, sha string) (factoryd.ChecksResult, error) {
			h.headChecks = append(h.headChecks, sha)
			return factoryd.ChecksResult{State: factoryd.ChecksSuccess}, nil
		},
		factoryd.ActivityPullRequestMerged: func(_ context.Context, _ string, number int64) (bool, error) {
			return false, nil
		},
		factoryd.ActivityRecordStep: func(_ context.Context, _, step string, _ map[string]any) error {
			h.recorded = append(h.recorded, step)
			return nil
		},
		factoryd.ActivityUnjudged:  func(context.Context, string) (factoryd.Unjudged, error) { return factoryd.Unjudged{}, nil },
		factoryd.ActivityHoldMerge: func(context.Context, string, int64, string, string) error { return nil },
		factoryd.ActivityFinish: func(_ context.Context, _, final, reason string) error {
			h.finals = append(h.finals, [2]string{final, reason})
			h.finishedAt = h.env.Now()
			return nil
		},
		factoryd.ActivityReconcile: func(context.Context, string) (factoryd.RunState, error) { return h.state, nil },
		factoryd.ActivityRecordUsage: func(_ context.Context, _ string, u kernel.TaskUsage) error {
			h.usageRow, h.usageRows = u, append(h.usageRows, u)
			return nil
		},
		factoryd.ActivityReadUsage: func(context.Context, string) (kernel.TaskUsage, error) { return h.usageRow, nil },
		factoryd.ActivitySuccessor: func(_ context.Context, in factoryd.SuccessorInput) (string, error) {
			h.successors = append(h.successors, in)
			return "#41", nil
		},
		factoryd.ActivityGatePolicy: func(_ context.Context, _ string, _ int64, _ string, _ int64) (factoryd.PolicyGate, error) {
			h.policies = append(h.policies, "policy")
			if h.policyErr != nil {
				if err := h.policyErr(); err != nil {
					return factoryd.PolicyGate{}, err
				}
			}
			return factoryd.PolicyGate{}, nil
		},
		factoryd.ActivityGateMigration: func(context.Context, string, int64, []string) error { return nil },
		factoryd.ActivityGateReproduction: func(_ context.Context, _ string, _ int64, _ string) (factoryd.ReproResult, error) {
			h.repros = append(h.repros, "repro")
			return factoryd.ReproResult{}, nil
		},
		factoryd.ActivityGateCriteria: func(_ context.Context, _ string, _ int64, _, _ string) (factoryd.CriteriaResult, error) {
			h.criterias = append(h.criterias, "criteria")
			return factoryd.CriteriaResult{}, nil
		},
		factoryd.ActivityHoldoutSettlement: func(context.Context, string, int64, int64, string, []factoryd.HoldoutGateResult) (factoryd.HoldoutSettlement, error) {
			return factoryd.HoldoutSettlement{Settled: true}, nil
		},
		factoryd.ActivityModelReview: func(_ context.Context, _ string, _ factoryd.PullRequest, _ string, _ factoryd.GateResults, _ []factoryd.Review, _ int) (factoryd.Review, error) {
			h.reviews = append(h.reviews, "review")
			h.reviewAt = append(h.reviewAt, h.env.Now())
			if len(h.reviewResults) == 0 {
				return factoryd.Review{}, nil
			}
			return h.reviewResults[min(len(h.reviews), len(h.reviewResults))-1], nil
		},
		factoryd.ActivityGateCompanion: func(context.Context, string) ([]factoryd.CompanionGate, error) { return nil, nil },
		factoryd.ActivityScreen: func(_ context.Context, _ string) (factoryd.ScreenResult, error) {
			h.screened++
			if len(h.screenResults) == 0 {
				return factoryd.ScreenResult{}, nil
			}
			return h.screenResults[min(h.screened, len(h.screenResults))-1], nil
		},
		factoryd.ActivityJudgeScreening: func(_ context.Context, _, verdict string) error {
			h.judged = append(h.judged, verdict)
			return nil
		},
		factoryd.ActivityScreenAnswer: func(_ context.Context, _, text, _ string, _, _ int64) (factoryd.ScreenResult, error) {
			h.answered = append(h.answered, text)
			if len(h.answerScreens) == 0 {
				return factoryd.ScreenResult{}, nil
			}
			return h.answerScreens[min(len(h.answered), len(h.answerScreens))-1], nil
		},
		factoryd.ActivitySizeCard:    func(context.Context, string, []string) (map[string]any, error) { return map[string]any{}, nil },
		factoryd.ActivityDecideTrack: func(context.Context, string, []string) (map[string]any, error) { return map[string]any{}, nil },
		factoryd.ActivityThinIssue:   func(context.Context, string) (string, error) { return "", nil },
		factoryd.ActivityExplore: func(_ context.Context, _, model string, _ int64, _ time.Duration) (bool, error) {
			h.explored = append(h.explored, model)
			return false, nil
		},
		factoryd.ActivityRunReport: func(_ context.Context, _, model string, _ int64, _ []string, _ bool) (factoryd.ReportResult, error) {
			h.reports = append(h.reports, model)
			return factoryd.ReportResult{}, nil
		},
		factoryd.ActivityRequestApproval: func(_ context.Context, _ string, in factoryd.ApprovalInput) error {
			h.askedBy = append(h.askedBy, fmt.Sprintf("%d %s human=%v", in.PR.Number, in.Commit, len(in.WhyHuman) > 0))
			return nil
		},
		factoryd.ActivityMerge: func(_ context.Context, _ string, pr int64, commit, approver, _ string, _ []string) (factoryd.MergeResult, error) {
			h.merges = append(h.merges, fmt.Sprintf("%d %s %s", pr, commit, approver))
			if len(h.mergeResults) == 0 {
				return factoryd.MergeResult{Merged: true}, nil
			}
			return h.mergeResults[min(len(h.merges), len(h.mergeResults))-1], nil
		},
		factoryd.ActivityReportMergeFailure: func(_ context.Context, _, _ int64, _, _, reason string) error {
			h.mergeFails = append(h.mergeFails, reason)
			return nil
		},
		factoryd.ActivityReportMergeRetriesExhausted: func(context.Context, string, int64, string, string) error { return nil },
		factoryd.ActivitySuperviseGate: func(_ context.Context, _ string, in factoryd.GateSupervision) (factoryd.GateDecision, error) {
			h.supervised = append(h.supervised, in)
			if h.supervisorAnswer != nil {
				return *h.supervisorAnswer, nil
			}
			return factoryd.GateDecision{}, nil
		},
		factoryd.ActivityDropTrip: func(_ context.Context, _ string, trip factoryd.GateTrip) error {
			h.dropTrips = append(h.dropTrips, trip)
			return nil
		},
		factoryd.ActivityWithdrawQuestion: func(context.Context, string, string, int64, string, int64) (int64, error) { return 0, nil },
		factoryd.ActivityAutoMergeNote: func(_ context.Context, _, pr int64, commit string, _ factoryd.GateResults, _ factoryd.Review) error {
			h.autoNotes = append(h.autoNotes, fmt.Sprintf("%d %s", pr, commit))
			return nil
		},
		factoryd.ActivityRequestInfo: func(_ context.Context, _, reason string) (int64, error) {
			h.infoAsked = append(h.infoAsked, reason)
			return 651, nil
		},
		factoryd.ActivityCloseNotReproduced: func(context.Context, string) error { h.closed++; return nil },
		factoryd.ActivityRollCommit: func(_ context.Context, _ string) (string, error) {
			h.rollCuts++
			if len(h.rollCommits) > 0 {
				return h.rollCommits[min(h.rollCuts, len(h.rollCommits))-1], nil
			}
			return "c1", nil
		},
		factoryd.ActivityRerunChecks: func(_ context.Context, _, sha string) (string, error) {
			h.reruns = append(h.reruns, sha)
			return fmt.Sprintf("c%d", len(h.reruns)+1), nil
		},
		factoryd.ActivityBumpRed: func(context.Context, string, []factoryd.FailedCheck) error { return nil },
		factoryd.ActivityGateAudit: func(_ context.Context, _ factoryd.PullRequest, _ string, _ factoryd.GateResults, _ int) (factoryd.AuditResult, error) {
			h.audits = append(h.audits, "audit")
			return factoryd.AuditResult{}, nil
		},
		factoryd.ActivityTaskConfig: func(_ context.Context, _ string, _ int64) (factoryd.TaskConfig, error) {
			if h.taskCfg != nil {
				return *h.taskCfg, nil
			}
			return factoryd.TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder, Session: policy.SessionCode,
				Stages: rigStages(), Queue: policy.QueueNone, SupervisorTimeout: 30 * time.Minute}, nil
		},
		factoryd.ActivityBranchHead: func(context.Context, string) (string, error) { return h.branchHead, nil },
		factoryd.ActivityChangeSet: func(_ context.Context, _, head string) (string, error) {
			if h.changeSet != nil {
				return h.changeSet(head)
			}
			return "the change set of " + head, nil
		},
		factoryd.ActivityDependencies: func(context.Context, string) (factoryd.DepState, error) {
			if h.deps != nil {
				return h.deps(h.env.Now()), nil
			}
			return factoryd.DepState{}, nil
		},
		factoryd.ActivityEnterQueue: func(_ context.Context, _ string) (int, error) { h.enterQueue++; return 0, nil },
		factoryd.ActivityAdmitResume: func(_ context.Context, _ string, since time.Time) (factoryd.ResumeSlot, error) {
			h.admitSince = append(h.admitSince, since)
			if len(h.admitResults) == 0 {
				return factoryd.ResumeSlot{Granted: true}, nil
			}
			return h.admitResults[min(len(h.admitSince), len(h.admitResults))-1], nil
		},
		factoryd.ActivitySyncWithMain: func(_ context.Context, _ string, pr int64, from string) (factoryd.SyncResult, error) {
			h.syncs = append(h.syncs, fmt.Sprintf("%d %s", pr, from))
			// main holds where it was: the turn is clean
			return factoryd.SyncResult{To: from}, nil
		},
		factoryd.ActivityLeaveQueue: func(_ context.Context, _, why string) error {
			h.leaves = append(h.leaves, why)
			return nil
		},
		factoryd.ActivityRecordNotRun:     func(context.Context, string, string, int64, string, int, string) error { return nil },
		factoryd.ActivityWithdrawApproval: func(_ context.Context, _ string) error { return nil },
		factoryd.ActivityRunPlan: func(_ context.Context, _ string, model string, _ int64, _ []string, _, _ time.Duration, _ []string, _ []int64, _ time.Duration, _ bool) (factoryd.PlanResult, error) {
			h.plans = append(h.plans, model)
			return factoryd.PlanResult{}, nil
		},
		factoryd.ActivityRunningTime: func(_ context.Context, _ string, since time.Time) (time.Duration, error) {
			return h.env.Now().Sub(since), nil
		},
		factoryd.ActivityRequestPlan:       func(context.Context, string, int, int64) (factoryd.PlanRef, error) { return factoryd.PlanRef{}, nil },
		factoryd.ActivityOpenPlanQuestions: func(context.Context, string, int) (int, error) { return 0, nil },
		factoryd.ActivityAwaitRollout: func(_ context.Context, _ string, _ int64, _ time.Duration) (factoryd.RolloutResult, error) {
			h.rollouts++
			if len(h.rolloutResults) == 0 {
				return factoryd.RolloutResult{Confirmed: true, Live: []string{"factoryd"}}, nil
			}
			return h.rolloutResults[min(h.rollouts, len(h.rolloutResults))-1], nil
		},
		factoryd.ActivityWatchRoll: func(_ context.Context, _ string, _ time.Time, _ time.Duration) (factoryd.RollWatched, error) {
			h.watches++
			return factoryd.RollWatched{}, nil
		},
		factoryd.ActivityRevertRoll: func(_ context.Context, _ string, _ int64, why string) (factoryd.RollReverted, error) {
			h.reverts = append(h.reverts, why)
			return factoryd.RollReverted{PR: 77}, nil
		},
		factoryd.ActivityProviderWait: func(_ context.Context, _ string, w factoryd.ProviderWait) error {
			h.providerHolds = append(h.providerHolds, w)
			return nil
		},
		factoryd.ActivityAlertPreCheck: func(context.Context, string) (bool, error) {
			h.alertChecks++
			return true, nil
		},
		factoryd.ActivityFunding: func(_ context.Context, _, model string) (factoryd.Funding, error) {
			h.fundingCalls++
			f := factoryd.Funding{}
			if len(h.funding) > 0 {
				f = h.funding[min(h.fundingCalls, len(h.funding))-1]
			}
			h.fundingSeen = append(h.fundingSeen, f)
			return f, nil
		},
		factoryd.ActivitySessionAnswered: func(context.Context, factoryd.SessionAnswerInput) (bool, error) {
			return !h.sessionUnanswered, nil
		},
		factoryd.ActivityCapResume: func(_ context.Context, in factoryd.CapCheck) (factoryd.CapResumed, error) {
			if h.capResume != nil {
				return *h.capResume, nil
			}
			return factoryd.CapResumed{Resume: in.Turned}, nil
		},
		factoryd.ActivityLimitResume: func(context.Context, string, string) (bool, error) { return false, nil },
		factoryd.ActivityEndCase: func(_ context.Context, caseID int64, reason string, _ kernel.Moments) error {
			h.ended = append(h.ended, fmt.Sprintf("%d %s", caseID, reason))
			return nil
		},
		factoryd.ActivityCaseState:   func(context.Context, int64) (factoryd.CaseState, error) { return factoryd.CaseState{}, nil },
		factoryd.ActivityRecordGrant: func(context.Context, string, string, policy.Draw, string) error { return nil },
		factoryd.ActivityAuditDraw:   func(context.Context, string, policy.Draw, string) error { return nil },
		factoryd.ActivityAgentDraw:   func(context.Context, string, string, policy.Draw, string) error { return nil },
		factoryd.ActivityOpenTrip: func(_ context.Context, in factoryd.TripInput) (factoryd.TripOutcome, error) {
			h.tripInputs = append(h.tripInputs, in)
			if in.Kind == "" && in.Again == "" {
				return factoryd.TripOutcome{}, fmt.Errorf("the stop %s names no case kind", in.Reason)
			}
			n := len(h.tripInputs)
			if h.rungZero != nil {
				if res := h.rungZero(n, in); res != nil {
					h.caseIDs = append(h.caseIDs, int64(700+n))
					return factoryd.TripOutcome{CaseID: int64(700 + n), Resolution: res}, nil
				}
			}
			h.caseIDs = append(h.caseIDs, int64(700+n))
			if h.rungOne {
				return factoryd.TripOutcome{CaseID: int64(700 + n), Rung: 1}, nil
			}
			h.asks = append(h.asks, in.Reason)
			h.asksAt = append(h.asksAt, h.env.Now())
			h.asksChoices = append(h.asksChoices, in.Choices)
			return factoryd.TripOutcome{CaseID: int64(700 + n), Comment: int64(600 + n), Rung: 3}, nil
		},
		factoryd.ActivityParkForTool: func(_ context.Context, _, tool, need string) (factoryd.ToolPark, error) {
			h.parked = append(h.parked, fmt.Sprintf("%s %s", tool, need))
			if len(h.parkResults) > 0 {
				return h.parkResults[min(len(h.parked), len(h.parkResults))-1], nil
			}
			return factoryd.ToolPark{Park: factoryd.ImagePark{Task: h.taskID, Tool: tool, Need: need}}, nil
		},
		factoryd.ActivityImageArrived: func(_ context.Context, _, image, tool string) (string, error) {
			h.arrived = append(h.arrived, fmt.Sprintf("%s %s", image, tool))
			return "the image " + image + " is ready for " + tool, nil
		},
		factoryd.ActivityLeaveImagePark: func(_ context.Context, _, toolTask string) error {
			h.left = append(h.left, toolTask)
			return nil
		},
		factoryd.ActivityBecomePlan: func(_ context.Context, _ string, _ factoryd.PlanSwitch) (factoryd.PlanSwitchResult, error) {
			return factoryd.PlanSwitchResult{}, nil
		},
		factoryd.ActivityReplanChild: func(_ context.Context, _, _ string) (factoryd.ReplanChildResult, error) {
			return factoryd.ReplanChildResult{}, nil
		},
		factoryd.ActivityReplanStopped: func(context.Context, string) (factoryd.ReplanWait, error) {
			return factoryd.ReplanWait{Stopped: true}, nil
		},
		factoryd.ActivitySupersedeApproval: func(_ context.Context, _, _ string) error { return nil },
		factoryd.ActivityProofsAtMain: func(_ context.Context, taskID string) (factoryd.ProofsAtMain, error) {
			h.proofsAtMain = append(h.proofsAtMain, taskID)
			return factoryd.ProofsAtMain{}, nil
		},
	}
}

// signalAfter delivers a signal at d on the workflow's clock.
func (h *rig) signalAfter(d time.Duration, name string, sig factoryd.TaskSignal) {
	h.env.RegisterDelayedCallback(func() { h.env.SignalWorkflow(name, sig) }, d)
}

func (h *rig) run() string {
	h.t.Helper()
	h.env.ExecuteWorkflow("TaskWorkflow", h.taskID)
	if !h.env.IsWorkflowCompleted() {
		h.t.Fatal("workflow did not complete")
	}
	if err := h.env.GetWorkflowError(); err != nil {
		h.t.Fatalf("workflow error: %v", err)
	}
	var final string
	if err := h.env.GetWorkflowResult(&final); err != nil {
		h.t.Fatal(err)
	}
	if len(h.finals) != 1 || h.finals[0][0] != final {
		h.t.Fatalf("Finish calls = %v, want exactly one for %q", h.finals, final)
	}
	return final
}

// runLoose runs the workflow and returns its final state, tolerating a run
// the mock's own run timeout ends: a card parked at an ask nobody answers
// is the state the test asserts on, through what the stubs recorded.
func (h *rig) runLoose() string {
	h.env.ExecuteWorkflow("TaskWorkflow", h.taskID)
	var final string
	_ = h.env.GetWorkflowResult(&final)
	return final
}

// now is the workflow's clock.
func (h *rig) now() time.Time { return h.env.Now() }

// answerCaseAfter resolves case id at d on the workflow's clock with a
// continue, as a human's answer to the ask does.
func (h *rig) answerCaseAfter(d time.Duration, caseID int64) {
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(factoryd.SignalCaseResolved, factoryd.TaskSignal{
			Author: "sebastian", At: h.env.Now(),
			Case: &factoryd.CaseSignal{CaseID: caseID, Rung: 3, By: "sebastian",
				Res: factoryd.Resolution{Action: factoryd.ActContinue}},
		})
	}, d)
}

// pushed is a session that pushed commit.
func pushed(session, commit string) factoryd.SessionResult {
	return factoryd.SessionResult{Outcome: factoryd.OutcomePushed, SessionID: session, Commit: commit,
		Summary: "pushed branch factory/t1 at " + commit}
}

// stopped is a session the check-in stopped before any conversation ran.
func stopped(session string, outcome factoryd.SessionOutcome, ck *factoryd.CheckInOutcome) factoryd.SessionResult {
	return factoryd.SessionResult{SessionID: session, Outcome: outcome, Reason: ck.Reason, CheckIn: ck}
}
