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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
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
	tripInputs   []cases.TripInput
	rollouts     int
	reverts      []string
	rollCuts     int
	fundingCalls int

	// stub answers a test sets
	sessionResults    []factoryd.SessionResult // RunSession's answers, the last repeating
	funding           []factoryd.Funding       // Funding's answers, the last repeating
	rolloutResults    []cases.RolloutResult    // AwaitRollout's answers, the last repeating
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
		stepnames.ActivityEnsureIssue: func(context.Context, string) error { return nil },
		stepnames.ActivitySetState: func(_ context.Context, _, state string) error {
			h.states = append(h.states, state)
			return nil
		},
		stepnames.ActivitySetGate: func(context.Context, string, string, time.Time) error { return nil },
		stepnames.ActivityRunSession: func(_ context.Context, in factoryd.SessionInput) (factoryd.SessionResult, error) {
			h.sessions = append(h.sessions, in)
			if len(h.sessionResults) == 0 {
				return factoryd.SessionResult{Outcome: factoryd.OutcomePushed, SessionID: "s1", Commit: "c1"}, nil
			}
			return h.sessionResults[min(len(h.sessions), len(h.sessionResults))-1], nil
		},
		stepnames.ActivityAwaitRoom: func(context.Context, string) error { h.rooms++; return nil },
		stepnames.ActivityOpenPullRequest: func(_ context.Context, _, sha string) (gateresults.PullRequest, error) {
			h.prsOpened = append(h.prsOpened, sha)
			return gateresults.PullRequest{Number: 9, URL: "https://git.example/sf/r/pulls/9"}, nil
		},
		stepnames.ActivityWaitChecks: func(_ context.Context, _, sha string, _ bool) (factoryd.ChecksResult, error) {
			h.checksRead = append(h.checksRead, sha)
			if len(h.checksResults) == 0 {
				return factoryd.ChecksResult{State: factoryd.ChecksSuccess}, nil
			}
			return h.checksResults[min(len(h.checksRead), len(h.checksResults))-1], nil
		},
		stepnames.ActivityHeadChecks: func(context.Context, string, string) (factoryd.ChecksResult, error) {
			return factoryd.ChecksResult{State: factoryd.ChecksSuccess}, nil
		},
		stepnames.ActivityPullRequestMerged: func(context.Context, string, int64) (bool, error) { return false, nil },
		stepnames.ActivityRecordStep: func(_ context.Context, _, step string, _ map[string]any) error {
			h.recorded = append(h.recorded, step)
			return nil
		},
		stepnames.ActivityUnjudged:  func(context.Context, string) (gateresults.Unjudged, error) { return gateresults.Unjudged{}, nil },
		stepnames.ActivityHoldMerge: func(context.Context, string, int64, string, string) error { return nil },
		stepnames.ActivityFinish: func(_ context.Context, _, final, reason string) error {
			h.finals = append(h.finals, [2]string{final, reason})
			return nil
		},
		stepnames.ActivityReconcile: func(context.Context, string) (factoryd.RunState, error) { return h.state, nil },
		stepnames.ActivityRecordUsage: func(_ context.Context, _ string, u kernel.TaskUsage) error {
			h.usageRow = u
			return nil
		},
		stepnames.ActivityReadUsage: func(context.Context, string) (kernel.TaskUsage, error) { return h.usageRow, nil },
		stepnames.ActivitySuccessor: func(_ context.Context, in factoryd.SuccessorInput) (string, error) {
			h.successors = append(h.successors, in)
			return "#41", nil
		},
		stepnames.ActivityGatePolicy: func(context.Context, string, int64, string, int64) (gateresults.PolicyGate, error) {
			h.policies = append(h.policies, "policy")
			if h.policyErr != nil {
				if err := h.policyErr(); err != nil {
					return gateresults.PolicyGate{}, err
				}
			}
			return gateresults.PolicyGate{}, nil
		},
		stepnames.ActivityGateMigration: func(context.Context, string, int64, []string) error { return nil },
		stepnames.ActivityGateReproduction: func(context.Context, string, int64, string) (gateresults.ReproResult, error) {
			return gateresults.ReproResult{}, nil
		},
		stepnames.ActivityGateCriteria: func(context.Context, string, int64, string, string) (gateresults.CriteriaResult, error) {
			return gateresults.CriteriaResult{}, nil
		},
		stepnames.ActivityHoldoutSettlement: func(context.Context, string, int64, int64, string, []gateresults.HoldoutGateResult) (gateresults.HoldoutSettlement, error) {
			return gateresults.HoldoutSettlement{Settled: true}, nil
		},
		stepnames.ActivityModelReview: func(context.Context, string, gateresults.PullRequest, string, gateresults.GateResults, []gateresults.Review, int) (gateresults.Review, error) {
			return gateresults.Review{}, nil
		},
		stepnames.ActivityGateCompanion: func(context.Context, string) ([]gateresults.CompanionGate, error) { return nil, nil },
		stepnames.ActivityScreen: func(context.Context, string) (factoryd.ScreenResult, error) {
			h.screened++
			if len(h.screenResults) == 0 {
				return factoryd.ScreenResult{}, nil
			}
			return h.screenResults[min(h.screened, len(h.screenResults))-1], nil
		},
		stepnames.ActivityJudgeScreening: func(_ context.Context, _, verdict string) error {
			h.judged = append(h.judged, verdict)
			return nil
		},
		stepnames.ActivityScreenAnswer: func(context.Context, string, string, string, int64, int64) (factoryd.ScreenResult, error) {
			return factoryd.ScreenResult{}, nil
		},
		stepnames.ActivitySizeCard:    func(context.Context, string, []string) (map[string]any, error) { return map[string]any{}, nil },
		stepnames.ActivityDecideTrack: func(context.Context, string, []string) (map[string]any, error) { return map[string]any{}, nil },
		stepnames.ActivityThinIssue:   func(context.Context, string) (string, error) { return "", nil },
		plans.ActivityExplore:         func(context.Context, string, string, int64, time.Duration) (bool, error) { return false, nil },
		stepnames.ActivityRunReport: func(context.Context, string, string, int64, []string, bool) (factoryd.ReportResult, error) {
			return factoryd.ReportResult{}, nil
		},
		stepnames.ActivityRequestApproval: func(context.Context, string, gateresults.ApprovalInput) error { return nil },
		stepnames.ActivityMerge: func(_ context.Context, _ string, pr int64, commit, approver, _ string, _ []string) (gateresults.MergeResult, error) {
			h.merges = append(h.merges, fmt.Sprintf("%d %s %s", pr, commit, approver))
			return gateresults.MergeResult{Merged: true}, nil
		},
		stepnames.ActivityReportMergeFailure:          func(context.Context, string, int64, string, string, string) error { return nil },
		stepnames.ActivityReportMergeRetriesExhausted: func(context.Context, string, int64, string, string) error { return nil },
		stepnames.ActivitySuperviseGate: func(context.Context, string, gateresults.GateSupervision) (gateresults.GateDecision, error) {
			return gateresults.GateDecision{}, nil
		},
		stepnames.ActivityDropTrip:           func(context.Context, string, gateresults.GateTrip) error { return nil },
		gateresults.ActivityWithdrawQuestion: func(context.Context, string, string, int64, string, int64) (int64, error) { return 0, nil },
		stepnames.ActivityAutoMergeNote: func(context.Context, string, int64, string, gateresults.GateResults, gateresults.Review) error {
			return nil
		},
		stepnames.ActivityRequestInfo:        func(context.Context, string, string) (int64, error) { return 651, nil },
		stepnames.ActivityCloseNotReproduced: func(context.Context, string) error { return nil },
		stepnames.ActivityRollCommit:         func(context.Context, string) (string, error) { h.rollCuts++; return "c1", nil },
		stepnames.ActivityRerunChecks: func(context.Context, string, string) (string, error) {
			h.reruns++
			return fmt.Sprintf("c%d", h.reruns+1), nil
		},
		factoryd.ActivityBumpRed: func(context.Context, string, []factoryd.FailedCheck) error { return nil },
		stepnames.ActivityGateAudit: func(context.Context, gateresults.PullRequest, string, gateresults.GateResults, int) (gateresults.AuditResult, error) {
			return gateresults.AuditResult{}, nil
		},
		stepnames.ActivityTaskConfig: func(context.Context, string, int64) (factoryd.TaskConfig, error) {
			if h.taskCfg != nil {
				return *h.taskCfg, nil
			}
			return factoryd.TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder, Session: policy.SessionCode,
				Stages: rigStages(), Queue: policy.QueueNone, SupervisorTimeout: 30 * time.Minute}, nil
		},
		stepnames.ActivityBranchHead: func(context.Context, string) (string, error) { return h.branchHead, nil },
		stepnames.ActivityChangeSet: func(_ context.Context, _, head string) (string, error) {
			return "the change set of " + head, nil
		},
		plans.ActivityDependencies:   func(context.Context, string) (plans.DepState, error) { return plans.DepState{}, nil },
		stepnames.ActivityEnterQueue: func(context.Context, string) (int, error) { h.enterQueue++; return 0, nil },
		stepnames.ActivityAdmitResume: func(_ context.Context, _ string, since time.Time) (factoryd.ResumeSlot, error) {
			h.admitSince = append(h.admitSince, since)
			if len(h.admitResults) == 0 {
				return factoryd.ResumeSlot{Granted: true}, nil
			}
			return h.admitResults[min(len(h.admitSince), len(h.admitResults))-1], nil
		},
		// main holds where it was: the turn is clean
		stepnames.ActivitySyncWithMain: func(_ context.Context, _ string, _ int64, from string) (factoryd.SyncResult, error) {
			return factoryd.SyncResult{To: from}, nil
		},
		stepnames.ActivityLeaveQueue: func(_ context.Context, _, why string) error {
			h.leaves = append(h.leaves, why)
			return nil
		},
		stepnames.ActivityRecordNotRun:     func(context.Context, string, string, int64, string, int, string) error { return nil },
		stepnames.ActivityWithdrawApproval: func(context.Context, string) error { return nil },
		plans.ActivityRunPlan: func(context.Context, string, string, int64, []string, time.Duration, time.Duration, []string, []int64, time.Duration, bool) (plans.PlanResult, error) {
			return plans.PlanResult{}, nil
		},
		stepnames.ActivityRunningTime: func(_ context.Context, _ string, since time.Time) (time.Duration, error) {
			return h.env.Now().Sub(since), nil
		},
		plans.ActivityRequestPlan:       func(context.Context, string, int, int64) (plans.PlanRef, error) { return plans.PlanRef{}, nil },
		plans.ActivityOpenPlanQuestions: func(context.Context, string, int) (int, error) { return 0, nil },
		stepnames.ActivityAwaitRollout: func(context.Context, string, int64, time.Duration) (cases.RolloutResult, error) {
			h.rollouts++
			if len(h.rolloutResults) == 0 {
				return cases.RolloutResult{Confirmed: true, Live: []string{"factoryd"}}, nil
			}
			return h.rolloutResults[min(h.rollouts, len(h.rolloutResults))-1], nil
		},
		cases.ActivityWatchRoll: func(context.Context, string, time.Time, time.Duration) (cases.RollWatched, error) {
			return cases.RollWatched{}, nil
		},
		cases.ActivityRevertRoll: func(_ context.Context, _ string, _ int64, why string) (cases.RollReverted, error) {
			h.reverts = append(h.reverts, why)
			return cases.RollReverted{PR: 77}, nil
		},
		stepnames.ActivityProviderWait:  func(context.Context, string, plans.ProviderWait) error { return nil },
		stepnames.ActivityAlertPreCheck: func(context.Context, string) (bool, error) { return true, nil },
		stepnames.ActivityFunding: func(context.Context, string, string) (factoryd.Funding, error) {
			h.fundingCalls++
			if len(h.funding) == 0 {
				return factoryd.Funding{}, nil
			}
			return h.funding[min(h.fundingCalls, len(h.funding))-1], nil
		},
		stepnames.ActivitySessionAnswered: func(context.Context, factoryd.SessionAnswerInput) (bool, error) {
			return !h.sessionUnanswered, nil
		},
		stepnames.ActivityCapResume: func(_ context.Context, in factoryd.CapCheck) (factoryd.CapResumed, error) {
			return factoryd.CapResumed{Resume: in.Turned}, nil
		},
		stepnames.ActivityLimitResume: func(context.Context, string, string) (bool, error) { return false, nil },
		cases.ActivityEndCase:         func(context.Context, int64, string, kernel.Moments) error { return nil },
		cases.ActivityCaseState:       func(context.Context, int64) (cases.CaseState, error) { return cases.CaseState{}, nil },
		cases.ActivityRecordGrant:     func(context.Context, string, string, policy.Draw, string) error { return nil },
		cases.ActivityAuditDraw:       func(context.Context, string, policy.Draw, string) error { return nil },
		cases.ActivityAgentDraw:       func(context.Context, string, string, policy.Draw, string) error { return nil },
		cases.ActivityOpenTrip: func(_ context.Context, in cases.TripInput) (cases.TripOutcome, error) {
			h.tripInputs = append(h.tripInputs, in)
			if in.Kind == "" && in.Again == "" {
				return cases.TripOutcome{}, fmt.Errorf("the stop %s names no case kind", in.Reason)
			}
			n := len(h.tripInputs)
			h.asks = append(h.asks, in.Reason)
			return cases.TripOutcome{CaseID: int64(700 + n), Comment: int64(600 + n), Rung: 3}, nil
		},
		stepnames.ActivityParkForTool: func(_ context.Context, taskID, tool, need string) (factoryd.ToolPark, error) {
			return factoryd.ToolPark{Park: factoryd.ImagePark{Task: taskID, Tool: tool, Need: need}}, nil
		},
		stepnames.ActivityImageArrived: func(_ context.Context, _, image, tool string) (string, error) {
			return "the image " + image + " is ready for " + tool, nil
		},
		stepnames.ActivityLeaveImagePark: func(context.Context, string, string) error { return nil },
		stepnames.ActivityBecomePlan: func(context.Context, string, plans.PlanSwitch) (plans.PlanSwitchResult, error) {
			return plans.PlanSwitchResult{}, nil
		},
		stepnames.ActivityReplanChild: func(context.Context, string, string) (plans.ReplanChildResult, error) {
			return plans.ReplanChildResult{}, nil
		},
		stepnames.ActivityReplanStopped: func(context.Context, string) (plans.ReplanWait, error) {
			return plans.ReplanWait{Stopped: true}, nil
		},
		stepnames.ActivitySupersedeApproval: func(context.Context, string, string) error { return nil },
		stepnames.ActivityProofsAtMain: func(context.Context, string) (gateresults.ProofsAtMain, error) {
			return gateresults.ProofsAtMain{}, nil
		},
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
		h.env.SignalWorkflow(stepnames.SignalCaseResolved, factoryd.TaskSignal{
			Author: "sebastian", At: h.env.Now(),
			Case: &factoryd.CaseSignal{CaseID: caseID, Rung: 3, By: "sebastian",
				Res: cases.Resolution{Action: cases.ActContinue}},
		})
	}, d)
}

// pushed is a session that pushed commit.
func pushed(session, commit string) factoryd.SessionResult {
	return factoryd.SessionResult{Outcome: factoryd.OutcomePushed, SessionID: session, Commit: commit,
		Summary: "pushed branch factory/t1 at " + commit}
}
