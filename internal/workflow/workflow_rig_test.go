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
	t   *testing.T
	env *testsuite.TestWorkflowEnvironment

	// cfg and taskCfg are what Config and the TaskConfig stub answer.
	cfg     factoryd.WorkflowConfig
	taskCfg *factoryd.TaskConfig

	// state is Reconcile's answer; usageRow what ReadUsage reads back.
	state    factoryd.RunState
	usageRow kernel.TaskUsage

	// what the stubs recorded, in order
	sessions     []factoryd.SessionInput
	states       []string
	rooms        int
	prsOpened    []string
	checksRead   []string
	recorded     []string
	finals       [][2]string
	successors   []factoryd.SuccessorInput
	reruns       int
	merges       []string
	enterQueue   int
	leaves       []string
	admitSince   []time.Time
	screened     int
	judged       []string
	policies     []string
	asks         []string
	tripInputs   []factoryd.TripInput
	rollouts     int
	reverts      []string
	rollCuts     int
	fundingCalls int

	// stub answers a test sets
	sessionResults    []factoryd.SessionResult // RunSession's answers, the last repeating
	funding           []factoryd.Funding       // Funding's answers, the last repeating
	rolloutResults    []factoryd.RolloutResult // AwaitRollout's answers, the last repeating
	admitResults      []factoryd.ResumeSlot    // AdmitResume's answers, the last repeating
	screenResults     []factoryd.ScreenResult  // Screen's answers, the last repeating
	policyErr         func() error             // GatePolicy's error, asked once per call
	sessionUnanswered bool                     // SessionAnswered's read, false (answered) by default
	checksResults     []factoryd.ChecksResult  // WaitChecks's answers, the last repeating
	branchHead        string
}

// newRig builds the rig; change edits its stubs before the run.
func newRig(t *testing.T, change func(*rig)) *rig {
	t.Helper()
	h := &rig{t: t, cfg: rigConfig()}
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
		factoryd.ActivitySetGate: func(context.Context, string, string, time.Time) error { return nil },
		factoryd.ActivityRunSession: func(_ context.Context, in factoryd.SessionInput) (factoryd.SessionResult, error) {
			h.sessions = append(h.sessions, in)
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
		factoryd.ActivityWaitChecks: func(_ context.Context, _, sha string, _ bool) (factoryd.ChecksResult, error) {
			h.checksRead = append(h.checksRead, sha)
			if len(h.checksResults) == 0 {
				return factoryd.ChecksResult{State: factoryd.ChecksSuccess}, nil
			}
			return h.checksResults[min(len(h.checksRead), len(h.checksResults))-1], nil
		},
		factoryd.ActivityHeadChecks: func(context.Context, string, string) (factoryd.ChecksResult, error) {
			return factoryd.ChecksResult{State: factoryd.ChecksSuccess}, nil
		},
		factoryd.ActivityPullRequestMerged: func(context.Context, string, int64) (bool, error) { return false, nil },
		factoryd.ActivityRecordStep: func(_ context.Context, _, step string, _ map[string]any) error {
			h.recorded = append(h.recorded, step)
			return nil
		},
		factoryd.ActivityUnjudged:  func(context.Context, string) (factoryd.Unjudged, error) { return factoryd.Unjudged{}, nil },
		factoryd.ActivityHoldMerge: func(context.Context, string, int64, string, string) error { return nil },
		factoryd.ActivityFinish: func(_ context.Context, _, final, reason string) error {
			h.finals = append(h.finals, [2]string{final, reason})
			return nil
		},
		factoryd.ActivityReconcile: func(context.Context, string) (factoryd.RunState, error) { return h.state, nil },
		factoryd.ActivityRecordUsage: func(_ context.Context, _ string, u kernel.TaskUsage) error {
			h.usageRow = u
			return nil
		},
		factoryd.ActivityReadUsage: func(context.Context, string) (kernel.TaskUsage, error) { return h.usageRow, nil },
		factoryd.ActivitySuccessor: func(_ context.Context, in factoryd.SuccessorInput) (string, error) {
			h.successors = append(h.successors, in)
			return "#41", nil
		},
		factoryd.ActivityGatePolicy: func(context.Context, string, int64, string, int64) (factoryd.PolicyGate, error) {
			h.policies = append(h.policies, "policy")
			if h.policyErr != nil {
				if err := h.policyErr(); err != nil {
					return factoryd.PolicyGate{}, err
				}
			}
			return factoryd.PolicyGate{}, nil
		},
		factoryd.ActivityGateMigration: func(context.Context, string, int64, []string) error { return nil },
		factoryd.ActivityGateReproduction: func(context.Context, string, int64, string) (factoryd.ReproResult, error) {
			return factoryd.ReproResult{}, nil
		},
		factoryd.ActivityGateCriteria: func(context.Context, string, int64, string, string) (factoryd.CriteriaResult, error) {
			return factoryd.CriteriaResult{}, nil
		},
		factoryd.ActivityHoldoutSettlement: func(context.Context, string, int64, int64, string, []factoryd.HoldoutGateResult) (factoryd.HoldoutSettlement, error) {
			return factoryd.HoldoutSettlement{Settled: true}, nil
		},
		factoryd.ActivityModelReview: func(context.Context, string, factoryd.PullRequest, string, factoryd.GateResults, []factoryd.Review, int) (factoryd.Review, error) {
			return factoryd.Review{}, nil
		},
		factoryd.ActivityGateCompanion: func(context.Context, string) ([]factoryd.CompanionGate, error) { return nil, nil },
		factoryd.ActivityScreen: func(context.Context, string) (factoryd.ScreenResult, error) {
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
		factoryd.ActivityScreenAnswer: func(context.Context, string, string, string, int64, int64) (factoryd.ScreenResult, error) {
			return factoryd.ScreenResult{}, nil
		},
		factoryd.ActivitySizeCard:    func(context.Context, string, []string) (map[string]any, error) { return map[string]any{}, nil },
		factoryd.ActivityDecideTrack: func(context.Context, string, []string) (map[string]any, error) { return map[string]any{}, nil },
		factoryd.ActivityThinIssue:   func(context.Context, string) (string, error) { return "", nil },
		factoryd.ActivityExplore:     func(context.Context, string, string, int64, time.Duration) (bool, error) { return false, nil },
		factoryd.ActivityRunReport: func(context.Context, string, string, int64, []string, bool) (factoryd.ReportResult, error) {
			return factoryd.ReportResult{}, nil
		},
		factoryd.ActivityRequestApproval: func(context.Context, string, factoryd.ApprovalInput) error { return nil },
		factoryd.ActivityMerge: func(_ context.Context, _ string, pr int64, commit, approver, _ string, _ []string) (factoryd.MergeResult, error) {
			h.merges = append(h.merges, fmt.Sprintf("%d %s %s", pr, commit, approver))
			return factoryd.MergeResult{Merged: true}, nil
		},
		factoryd.ActivityReportMergeFailure:          func(context.Context, string, int64, string, string, string) error { return nil },
		factoryd.ActivityReportMergeRetriesExhausted: func(context.Context, string, int64, string, string) error { return nil },
		factoryd.ActivitySuperviseGate: func(context.Context, string, factoryd.GateSupervision) (factoryd.GateDecision, error) {
			return factoryd.GateDecision{}, nil
		},
		factoryd.ActivityDropTrip:           func(context.Context, string, factoryd.GateTrip) error { return nil },
		factoryd.ActivityWithdrawQuestion:   func(context.Context, string, string, int64, string, int64) (int64, error) { return 0, nil },
		factoryd.ActivityAutoMergeNote:      func(context.Context, string, int64, string, factoryd.GateResults, factoryd.Review) error { return nil },
		factoryd.ActivityRequestInfo:        func(context.Context, string, string) (int64, error) { return 651, nil },
		factoryd.ActivityCloseNotReproduced: func(context.Context, string) error { return nil },
		factoryd.ActivityRollCommit:         func(context.Context, string) (string, error) { h.rollCuts++; return "c1", nil },
		factoryd.ActivityRerunChecks: func(context.Context, string, string) (string, error) {
			h.reruns++
			return fmt.Sprintf("c%d", h.reruns+1), nil
		},
		factoryd.ActivityBumpRed: func(context.Context, string, []factoryd.FailedCheck) error { return nil },
		factoryd.ActivityGateAudit: func(context.Context, factoryd.PullRequest, string, factoryd.GateResults, int) (factoryd.AuditResult, error) {
			return factoryd.AuditResult{}, nil
		},
		factoryd.ActivityTaskConfig: func(context.Context, string, int64) (factoryd.TaskConfig, error) {
			if h.taskCfg != nil {
				return *h.taskCfg, nil
			}
			return factoryd.TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder, Session: policy.SessionCode,
				Stages: rigStages(), Queue: policy.QueueNone, SupervisorTimeout: 30 * time.Minute}, nil
		},
		factoryd.ActivityBranchHead: func(context.Context, string) (string, error) { return h.branchHead, nil },
		factoryd.ActivityChangeSet: func(_ context.Context, _, head string) (string, error) {
			return "the change set of " + head, nil
		},
		factoryd.ActivityDependencies: func(context.Context, string) (factoryd.DepState, error) { return factoryd.DepState{}, nil },
		factoryd.ActivityEnterQueue:   func(context.Context, string) (int, error) { h.enterQueue++; return 0, nil },
		factoryd.ActivityAdmitResume: func(_ context.Context, _ string, since time.Time) (factoryd.ResumeSlot, error) {
			h.admitSince = append(h.admitSince, since)
			if len(h.admitResults) == 0 {
				return factoryd.ResumeSlot{Granted: true}, nil
			}
			return h.admitResults[min(len(h.admitSince), len(h.admitResults))-1], nil
		},
		// main holds where it was: the turn is clean
		factoryd.ActivitySyncWithMain: func(_ context.Context, _ string, _ int64, from string) (factoryd.SyncResult, error) {
			return factoryd.SyncResult{To: from}, nil
		},
		factoryd.ActivityLeaveQueue: func(_ context.Context, _, why string) error {
			h.leaves = append(h.leaves, why)
			return nil
		},
		factoryd.ActivityRecordNotRun:     func(context.Context, string, string, int64, string, int, string) error { return nil },
		factoryd.ActivityWithdrawApproval: func(context.Context, string) error { return nil },
		factoryd.ActivityRunPlan: func(context.Context, string, string, int64, []string, time.Duration, time.Duration, []string, []int64, time.Duration, bool) (factoryd.PlanResult, error) {
			return factoryd.PlanResult{}, nil
		},
		factoryd.ActivityRunningTime: func(_ context.Context, _ string, since time.Time) (time.Duration, error) {
			return h.env.Now().Sub(since), nil
		},
		factoryd.ActivityRequestPlan:       func(context.Context, string, int, int64) (factoryd.PlanRef, error) { return factoryd.PlanRef{}, nil },
		factoryd.ActivityOpenPlanQuestions: func(context.Context, string, int) (int, error) { return 0, nil },
		factoryd.ActivityAwaitRollout: func(context.Context, string, int64, time.Duration) (factoryd.RolloutResult, error) {
			h.rollouts++
			if len(h.rolloutResults) == 0 {
				return factoryd.RolloutResult{Confirmed: true, Live: []string{"factoryd"}}, nil
			}
			return h.rolloutResults[min(h.rollouts, len(h.rolloutResults))-1], nil
		},
		factoryd.ActivityWatchRoll: func(context.Context, string, time.Time, time.Duration) (factoryd.RollWatched, error) {
			return factoryd.RollWatched{}, nil
		},
		factoryd.ActivityRevertRoll: func(_ context.Context, _ string, _ int64, why string) (factoryd.RollReverted, error) {
			h.reverts = append(h.reverts, why)
			return factoryd.RollReverted{PR: 77}, nil
		},
		factoryd.ActivityProviderWait:  func(context.Context, string, factoryd.ProviderWait) error { return nil },
		factoryd.ActivityAlertPreCheck: func(context.Context, string) (bool, error) { return true, nil },
		factoryd.ActivityFunding: func(context.Context, string, string) (factoryd.Funding, error) {
			h.fundingCalls++
			if len(h.funding) == 0 {
				return factoryd.Funding{}, nil
			}
			return h.funding[min(h.fundingCalls, len(h.funding))-1], nil
		},
		factoryd.ActivitySessionAnswered: func(context.Context, factoryd.SessionAnswerInput) (bool, error) {
			return !h.sessionUnanswered, nil
		},
		factoryd.ActivityCapResume: func(_ context.Context, in factoryd.CapCheck) (factoryd.CapResumed, error) {
			return factoryd.CapResumed{Resume: in.Turned}, nil
		},
		factoryd.ActivityLimitResume: func(context.Context, string, string) (bool, error) { return false, nil },
		factoryd.ActivityEndCase:     func(context.Context, int64, string, kernel.Moments) error { return nil },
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
			h.asks = append(h.asks, in.Reason)
			return factoryd.TripOutcome{CaseID: int64(700 + n), Comment: int64(600 + n), Rung: 3}, nil
		},
		factoryd.ActivityParkForTool: func(_ context.Context, taskID, tool, need string) (factoryd.ToolPark, error) {
			return factoryd.ToolPark{Park: factoryd.ImagePark{Task: taskID, Tool: tool, Need: need}}, nil
		},
		factoryd.ActivityImageArrived: func(_ context.Context, _, image, tool string) (string, error) {
			return "the image " + image + " is ready for " + tool, nil
		},
		factoryd.ActivityLeaveImagePark: func(context.Context, string, string) error { return nil },
		factoryd.ActivityBecomePlan: func(context.Context, string, factoryd.PlanSwitch) (factoryd.PlanSwitchResult, error) {
			return factoryd.PlanSwitchResult{}, nil
		},
		factoryd.ActivityReplanChild: func(context.Context, string, string) (factoryd.ReplanChildResult, error) {
			return factoryd.ReplanChildResult{}, nil
		},
		factoryd.ActivityReplanStopped: func(context.Context, string) (factoryd.ReplanWait, error) {
			return factoryd.ReplanWait{Stopped: true}, nil
		},
		factoryd.ActivitySupersedeApproval: func(context.Context, string, string) error { return nil },
		factoryd.ActivityProofsAtMain:      func(context.Context, string) (factoryd.ProofsAtMain, error) { return factoryd.ProofsAtMain{}, nil },
	}
}

// signalAfter delivers a signal at d on the workflow's clock.
func (h *rig) signalAfter(d time.Duration, name string, sig factoryd.TaskSignal) {
	h.env.RegisterDelayedCallback(func() { h.env.SignalWorkflow(name, sig) }, d)
}

func (h *rig) run() string {
	h.t.Helper()
	h.env.ExecuteWorkflow("TaskWorkflow", "t1")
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
	h.env.ExecuteWorkflow("TaskWorkflow", "t1")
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
