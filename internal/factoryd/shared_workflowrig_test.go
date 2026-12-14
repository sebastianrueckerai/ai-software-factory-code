package factoryd

import (
	"log"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/mock"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"

	"bytes"
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

// captureLog redirects the standard logger into a buffer for one test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

// newWorkflowHarness runs wf, TaskWorkflow on testWorkflowConfig when
// none is given.
func newWorkflowHarness(t *testing.T, wf ...TaskWorkflow) *workflowHarness {
	w := TaskWorkflow{Config: func() WorkflowConfig { return testWorkflowConfig }}
	if len(wf) > 0 {
		w = wf[0]
	}
	var suite testsuite.WorkflowTestSuite
	logs := &lockedBuffer{}
	suite.SetLogger(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(logs, nil))))
	h := &workflowHarness{env: suite.NewTestWorkflowEnvironment(), logs: logs}
	// a starved runner (CI runs the whole suite at once) can leave the
	// workflow goroutine unscheduled past the SDK's 1s wall-clock yield
	// limit and fail a green test as a false deadlock; a real deadlock
	// still trips, only later
	h.env.SetWorkerOptions(worker.Options{DeadlockDetectionTimeout: time.Minute})
	// every run starts at the same morning: a run that took the wall clock
	// crossed the UTC day's turn in its first hours after 18:00 UTC, and a
	// test of a day's cap then read the cap lifted. A test that needs
	// another start sets its own.
	h.env.SetStartTime(oct(14, 9, 0))
	h.env.RegisterWorkflowWithOptions(w.Run, workflow.RegisterOptions{Name: "TaskWorkflow"})
	for name, fn := range map[string]any{
		ActivityEnsureIssue:     func(ctx context.Context, taskID string) error { return nil },
		ActivitySetState:        func(ctx context.Context, taskID, state string) error { return nil },
		ActivitySetGate:         func(ctx context.Context, taskID, gate string, since time.Time) error { return nil },
		ActivityRunSession:      func(ctx context.Context, in SessionInput) (SessionResult, error) { return SessionResult{}, nil },
		ActivityAwaitRoom:       func(ctx context.Context, taskID string) error { return nil },
		ActivityOpenPullRequest: func(ctx context.Context, taskID, sha string) (PullRequest, error) { return PullRequest{}, nil },
		ActivityWaitChecks: func(ctx context.Context, taskID, sha string, follow bool) (ChecksResult, error) {
			return ChecksResult{}, nil
		},
		ActivityHeadChecks: func(ctx context.Context, taskID, sha string) (ChecksResult, error) {
			return ChecksResult{State: ChecksSuccess}, nil
		},
		ActivityPullRequestMerged: func(ctx context.Context, taskID string, number int64) (bool, error) { return false, nil },
		ActivityRecordStep:        func(ctx context.Context, taskID, step string, detail map[string]any) error { return nil },
		ActivityUnjudged:          func(ctx context.Context, taskID string) (Unjudged, error) { return Unjudged{}, nil },
		ActivityHoldMerge: func(ctx context.Context, taskID string, pr int64, commit, approver string) error {
			return nil
		},
		ActivityFinish:    func(ctx context.Context, taskID, final, reason string) error { return nil },
		ActivityReconcile: func(ctx context.Context, taskID string) (RunState, error) { return RunState{}, nil },
		ActivityRecordUsage: func(ctx context.Context, taskID string, u kernel.TaskUsage) error {
			h.rowUsage = u
			return nil
		},
		ActivityReadUsage: func(ctx context.Context, taskID string) (kernel.TaskUsage, error) { return h.rowUsage, nil },
		ActivitySuccessor: func(ctx context.Context, in SuccessorInput) (string, error) {
			h.successions = append(h.successions, in)
			return "#41", nil
		},
		ActivityGatePolicy: func(ctx context.Context, taskID string, pr int64, commit string, pin int64) (PolicyGate, error) {
			return PolicyGate{}, nil
		},
		ActivityGateMigration: func(ctx context.Context, taskID string, pr int64, migrations []string) error { return nil },
		ActivityGateReproduction: func(ctx context.Context, taskID string, pr int64, commit string) (ReproResult, error) {
			return ReproResult{}, nil
		},
		ActivityGateCriteria: func(ctx context.Context, taskID string, pr int64, commit, checked string) (CriteriaResult, error) {
			return CriteriaResult{}, nil
		},
		ActivityHoldoutSettlement: func(ctx context.Context, taskID string, pin, pr int64, commit string, reds []HoldoutGateResult) (HoldoutSettlement, error) {
			return HoldoutSettlement{Settled: true}, nil
		},
		ActivityModelReview: func(ctx context.Context, taskID string, pr PullRequest, commit string, g GateResults, earlier []Review, round int) (Review, error) {
			return Review{}, nil
		},
		ActivityGateCompanion: func(ctx context.Context, taskID string) ([]CompanionGate, error) {
			return nil, nil
		},
		ActivityScreen:         func(ctx context.Context, taskID string) (ScreenResult, error) { return ScreenResult{}, nil },
		ActivityJudgeScreening: func(ctx context.Context, taskID, verdict string) error { return nil },
		ActivityScreenAnswer: func(ctx context.Context, taskID, text, question string, pin, comment int64) (ScreenResult, error) {
			return ScreenResult{}, nil
		},
		ActivitySizeCard: func(ctx context.Context, taskID string, info []string) (sizedRun, error) { return sizedRun{}, nil },
		ActivityDecideTrack: func(ctx context.Context, taskID string, info []string) (TrackResult, error) {
			return TrackResult{}, nil
		},
		ActivityThinIssue: func(ctx context.Context, taskID string) (string, error) { return "", nil },
		ActivityExplore: func(ctx context.Context, taskID, model string, pin int64, remaining time.Duration) (bool, error) {
			return false, nil
		},
		ActivityRunReport: func(ctx context.Context, taskID, model string, pin int64, answers []string, roomWaited bool) (ReportResult, error) {
			return ReportResult{}, nil
		},
		ActivityRequestApproval: func(ctx context.Context, taskID string, in ApprovalInput) error { return nil },
		ActivityMerge: func(ctx context.Context, taskID string, pr int64, commit, approver, checkedHead string, met []string) (MergeResult, error) {
			return MergeResult{}, nil
		},
		ActivityReportMergeFailure:          func(ctx context.Context, taskID string, pr int64, commit, approver, reason string) error { return nil },
		ActivityReportMergeRetriesExhausted: func(ctx context.Context, taskID string, pr int64, commit, approver string) error { return nil },
		ActivitySuperviseGate: func(ctx context.Context, taskID string, in GateSupervision) (GateDecision, error) {
			return GateDecision{}, nil
		},
		ActivityDropTrip: func(ctx context.Context, taskID string, trip GateTrip) error { return nil },
		ActivityWithdrawQuestion: func(ctx context.Context, taskID, reason string, comment int64, why string, caseID int64) (int64, error) {
			return 0, nil
		},
		ActivityAutoMergeNote: func(ctx context.Context, taskID string, pr int64, commit string, g GateResults, rv Review) error {
			return nil
		},
		ActivityRequestInfo:        func(ctx context.Context, taskID, reason string) (int64, error) { return 0, nil },
		ActivityCloseNotReproduced: func(ctx context.Context, taskID string) error { return nil },
		ActivityRollCommit:         func(ctx context.Context, taskID string) (string, error) { return "", nil },
		ActivityRerunChecks:        func(ctx context.Context, taskID, sha string) (string, error) { return "", nil },
		ActivityBumpRed:            func(ctx context.Context, taskID string, failed []FailedCheck) error { return nil },
		ActivityGateAudit: func(ctx context.Context, taskID string, pr PullRequest, commit string, g GateResults, round int) (AuditResult, error) {
			return AuditResult{}, nil
		},
		ActivityTaskConfig: func(ctx context.Context, taskID string, pin int64) (TaskConfig, error) { return TaskConfig{}, nil },
		ActivityBranchHead: func(ctx context.Context, taskID string) (string, error) { return "", nil },
		ActivityChangeSet: func(ctx context.Context, taskID, head string) (string, error) {
			if h.changeSet != nil {
				return h.changeSet(head)
			}
			return "the change set of " + head, nil
		},
		ActivityDependencies: func(ctx context.Context, taskID string) (DepState, error) { return DepState{}, nil },
		ActivityEnterQueue:   func(ctx context.Context, taskID string) (int, error) { return 0, nil },
		ActivityAdmitResume: func(ctx context.Context, taskID string, since time.Time) (ResumeSlot, error) {
			return ResumeSlot{Granted: true}, nil
		},
		ActivitySyncWithMain: func(ctx context.Context, taskID string, pr int64, from string) (SyncResult, error) {
			return SyncResult{}, nil
		},
		ActivityLeaveQueue: func(ctx context.Context, taskID, why string) error { return nil },
		ActivityRecordNotRun: func(ctx context.Context, taskID, kind string, pr int64, commit string, round int, reason string) error {
			return nil
		},
		ActivityWithdrawApproval: func(ctx context.Context, taskID string) error { return nil },
		ActivityRunPlan: func(ctx context.Context, taskID, model string, pin int64, findings []string, room, added time.Duration, info []string, comments []int64, remaining time.Duration, roomWaited bool) (PlanResult, error) {
			return PlanResult{}, nil
		},
		// a session ran from its activity's schedule to its end; a test of
		// the running clock sets the time its sessions recorded
		ActivityRunningTime: func(ctx context.Context, taskID string, since time.Time) (time.Duration, error) {
			return h.env.Now().Sub(since), nil
		},
		ActivityRequestPlan: func(ctx context.Context, taskID string, revision int, pin int64) (PlanRef, error) {
			return PlanRef{}, nil
		},
		ActivityOpenPlanQuestions: func(ctx context.Context, taskID string, revision int) (int, error) { return 0, nil },
		ActivityAwaitRollout: func(ctx context.Context, taskID string, pr int64, bound time.Duration) (RolloutResult, error) {
			return RolloutResult{}, nil
		},
		ActivityWatchRoll: func(ctx context.Context, taskID string, from time.Time, window time.Duration) (RollWatched, error) {
			return RollWatched{}, nil
		},
		ActivityRevertRoll: func(ctx context.Context, taskID string, pr int64, why string) (RollReverted, error) {
			return RollReverted{PR: 77}, nil
		},
		ActivityProviderWait:    func(ctx context.Context, taskID string, w ProviderWait) error { return nil },
		ActivityAlertPreCheck:   func(ctx context.Context, taskID string) (bool, error) { return true, nil },
		ActivityFunding:         func(ctx context.Context, taskID, model string) (Funding, error) { return Funding{}, nil },
		ActivitySessionAnswered: func(ctx context.Context, in SessionAnswerInput) (bool, error) { return true, nil },
		ActivityCapResume:       func(ctx context.Context, in CapCheck) (CapResumed, error) { return CapResumed{Resume: in.Turned}, nil },
		ActivityLimitResume:     func(ctx context.Context, taskID, model string) (bool, error) { return false, nil },
		ActivityEndCase:         func(ctx context.Context, caseID int64, reason string, said kernel.Moments) error { return nil },
		ActivityCaseState:       func(ctx context.Context, caseID int64) (CaseState, error) { return CaseState{}, nil },
		ActivityRecordGrant:     func(ctx context.Context, taskID, by string, d policy.Draw, key string) error { return nil },
		ActivityAuditDraw:       func(ctx context.Context, taskID string, d policy.Draw, key string) error { return nil },
		ActivityAgentDraw:       func(ctx context.Context, taskID, by string, d policy.Draw, key string) error { return nil },
		ActivityOpenTrip:        func(ctx context.Context, in TripInput) (TripOutcome, error) { return TripOutcome{}, nil },
		ActivityParkForTool:     func(ctx context.Context, taskID, tool, need string) (ToolPark, error) { return ToolPark{}, nil },
		ActivityImageArrived:    func(ctx context.Context, taskID, image, tool string) (string, error) { return "", nil },
		ActivityLeaveImagePark:  func(ctx context.Context, taskID, toolTask string) error { return nil },
		ActivityBecomePlan: func(ctx context.Context, taskID string, sw PlanSwitch) (PlanSwitchResult, error) {
			return PlanSwitchResult{}, nil
		},
		ActivityReplanChild: func(ctx context.Context, childID, work string) (ReplanChildResult, error) {
			return ReplanChildResult{}, nil
		},
		ActivityReplanStopped:     func(ctx context.Context, planID string) (ReplanWait, error) { return ReplanWait{Stopped: true}, nil },
		ActivitySupersedeApproval: func(ctx context.Context, taskID, reason string) error { return nil },
		ActivityProofsAtMain:      func(ctx context.Context, taskID string) (ProofsAtMain, error) { return ProofsAtMain{}, nil },
	} {
		h.env.RegisterActivityWithOptions(fn, activity.RegisterOptions{Name: name})
	}
	h.env.OnActivity(ActivityEnsureIssue, mock.Anything, "t1").Return(func(context.Context, string) error { return h.ensureIssue })
	// the real TaskConfig's answer for a task of process maintenance: a
	// report task (h.state.Report, a parent's) runs the analyzer
	h.env.OnActivity(ActivityTaskConfig, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, pin int64) (TaskConfig, error) {
			h.configPins = append(h.configPins, pin)
			if h.taskConfig != nil {
				return *h.taskConfig, nil
			}
			tc := TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder, Session: policy.SessionCode,
				Stages: w.Config().Stages, Queue: policy.QueueNone}
			if h.state.Report {
				tc.Class, tc.Session = policy.ClassAnalyzer, policy.SessionReport
			}
			return tc, nil
		})
	h.env.OnActivity(ActivityBranchHead, mock.Anything, "t1").Return(
		func(ctx context.Context, taskID string) (string, error) {
			h.branchReads++
			if len(h.branchHeads) > 0 {
				return h.branchHeads[min(h.branchReads, len(h.branchHeads))-1], nil
			}
			return h.branchHead, nil
		})
	h.env.OnActivity(ActivityReconcile, mock.Anything, "t1").AfterFn(func() time.Duration { return h.reconcileAfter }).Return(
		func(ctx context.Context, taskID string) (RunState, error) { return h.state, nil })
	h.env.OnActivity(ActivitySetState, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID, state string) error {
			h.states = append(h.states, state)
			if h.setState != nil {
				return h.setState(ctx, state)
			}
			return nil
		})
	h.env.OnActivity(ActivityRecordStep, mock.Anything, "t1", mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID, step string, detail map[string]any) error {
			h.recorded = append(h.recorded, recordedStep{step, detail, h.env.Now()})
			return nil
		})
	h.env.OnActivity(ActivityRecordUsage, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, u kernel.TaskUsage) error {
			h.usage, h.rowUsage = append(h.usage, u), u
			return nil
		})
	h.env.OnActivity(ActivityOpenTrip, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, in TripInput) (TripOutcome, error) {
			if in.Kind == "" && in.Again == "" {
				return TripOutcome{}, temporal.NewNonRetryableApplicationError("the stop "+in.Reason+" names no case kind", "", nil)
			}
			h.trips, h.tripUsage = append(h.trips, in), append(h.tripUsage, h.rowUsage)
			n := len(h.trips)
			if h.rungZero != nil {
				if res := h.rungZero(n, in); res != nil {
					return TripOutcome{CaseID: int64(700 + n), Resolution: res}, nil
				}
			}
			h.escalated = append(h.escalated, in.Reason)
			h.escalatedAt = append(h.escalatedAt, h.env.Now())
			h.choices = append(h.choices, in.Choices)
			comment := int64(600 + len(h.escalated))
			if k := len(h.escalated); k <= len(h.escalationIDs) {
				comment = h.escalationIDs[k-1]
			}
			id := int64(700 + n)
			if k := len(h.escalated); k <= len(h.tripCases) {
				id = h.tripCases[k-1]
			}
			if h.rungOne {
				return TripOutcome{CaseID: id, Rung: 1}, h.escalateErr
			}
			return TripOutcome{CaseID: id, Comment: comment, Rung: 3}, h.escalateErr
		}).AfterFn(func() time.Duration { return h.escalateAfter })
	h.env.OnActivity(ActivityCaseState, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, caseID int64) (CaseState, error) {
			h.stateReads = append(h.stateReads, caseID)
			if h.caseState != nil {
				return h.caseState(caseID), nil
			}
			return CaseState{}, nil
		})
	h.env.OnActivity(ActivityEndCase, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, caseID int64, reason string, said kernel.Moments) error {
			h.ended = append(h.ended, fmt.Sprintf("%d %s", caseID, reason))
			h.endedSaid = append(h.endedSaid, said)
			return nil
		})
	h.env.OnActivity(ActivityRequestInfo, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID, reason string) (int64, error) {
			h.infoAsked = append(h.infoAsked, reason)
			return int64(650 + len(h.infoAsked)), nil
		})
	h.env.OnActivity(ActivityCloseNotReproduced, mock.Anything, "t1").Return(
		func(ctx context.Context, taskID string) error {
			h.closedAt = append(h.closedAt, h.env.Now())
			return nil
		})
	h.env.OnActivity(ActivityAutoMergeNote, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID string, pr int64, commit string, g GateResults, rv Review) error {
			h.autoNotes = append(h.autoNotes, fmt.Sprintf("%d %s", pr, commit))
			return nil
		})
	h.env.OnActivity(ActivityFinish, mock.Anything, "t1", mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID, final, reason string) error {
			h.finals = append(h.finals, [2]string{final, reason})
			h.finishAt = h.env.Now()
			if h.finish != nil {
				return h.finish(ctx, taskID, final, reason)
			}
			return nil
		})
	return h
}

// oct is 2026-10-day at h:m UTC.
func oct(day, h, m int) time.Time { return time.Date(2026, 10, day, h, m, 0, 0, time.UTC) }

// recordedStep is a RecordStep call and when on the workflow's clock.
type recordedStep struct {
	step   string
	detail map[string]any
	at     time.Time
}

// spentStop is a check-in's spend stop that names neither the call cap nor the
// time cap: its card asks, and a human's answer verifies an open head.
const spentStop = "the card's spend is above the policy's bound"

// testStages is the Stage 9 workflow: screening on
// for outside accounts, every other stage on; the local gates (policy,
// migration, reproduction) come before the checks, whose wait the review
// runs beside (roadmap 222, item b).
func testStages() []policy.Stage {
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

// timedSession is a RunSession answer that takes its agent time.
type timedSession struct {
	took time.Duration
	res  SessionResult
}

// workflowHarness drives TaskWorkflow with every activity stubbed: the
// defaults are a clean first session, a PR, green checks; tests override
// the step they are about.
type workflowHarness struct {
	env         *testsuite.TestWorkflowEnvironment
	ensureIssue error    // what the issue step answers
	wipHeads    []string // the heads OpenPullRequest refuses as interim pushes (onVerify)
	sessions    []SessionInput
	finals      [][2]string
	states      []string
	// setState, when set, is SetState's answer: a test that runs the real
	// activity on a store's row
	setState    func(ctx context.Context, state string) error
	state       RunState      // what Reconcile reports; zero = a fresh task
	checksDelay time.Duration // how long WaitChecks takes on the workflow's clock
	finishAt    time.Time
	escalated   []string // Escalate's and OpenTrip's reasons, in order
	escalatedAt []time.Time
	choices     [][]string       // Escalate choices, in order
	successions []SuccessorInput // Successor filings, in order
	usage       []kernel.TaskUsage
	windows     []time.Duration  // the start-to-close of each session's activity, where a test records it
	rowUsage    kernel.TaskUsage // what ReadUsage reads back: the last recorded usage
	logs        *lockedBuffer    // the workflow's log
	recorded    []recordedStep
	infoAsked   []string    // RequestInfo reasons, in order
	closedAt    []time.Time // CloseNotReproduced calls
	autoNotes   []string    // AutoMergeNote calls: "pr commit"
	escalateErr error       // Escalate's error, nil = none
	// escalationIDs are Escalate's comment ids in order; none: 601, 602, ...
	escalationIDs []int64
	// taskConfig answers TaskConfig when set; configPins are its calls' pins
	taskConfig *TaskConfig
	configPins []int64
	// reconcileAfter is how long Reconcile takes on the workflow's clock
	reconcileAfter time.Duration
	// escalateAfter is how long Escalate takes on the workflow's clock
	escalateAfter time.Duration
	// changeSet answers ChangeSet; nil: each head changes something of its
	// own
	changeSet func(head string) (string, error)
	// branchHead answers BranchHead, or branchHeads in order, the last
	// repeating; branchReads counts its calls
	branchHead  string
	branchHeads []string
	branchReads int
	// headChecks are the heads HeadChecks (the approval stage's read) ran on
	headChecks []string
	// finish is a real Finish behind the stub; nil: none
	finish func(ctx context.Context, taskID, final, reason string) error
	// parked are ParkForTool's asks as "tool|need", arrived ImageArrived's
	// calls as "image|tool" and arrivedAt their times, left
	// LeaveImagePark's tool cards (onPark), leaveErr its error
	parked    []string
	arrived   []string
	arrivedAt []time.Time
	left      []string
	leaveErr  error // LeaveImagePark's error, nil = none
	// trips are OpenTrip's inputs in order and tripUsage the usage the row
	// held at each. rungZero, when set, is the resolution rung 0 takes on
	// the nth trip (from 1), nil to ask. A trip that asks opens case 700+n
	// with Escalate's comment. ended are EndCase's calls as "case reason"
	trips     []TripInput
	tripUsage []kernel.TaskUsage
	rungZero  func(n int, in TripInput) *Resolution
	// rungOne: the trip is held by rung 1, which faces the human later: no comment comes back
	rungOne bool
	// tripCases are the cases the trips that ask open in order, as the
	// store keeps one live case per stop; none: 700+n
	tripCases []int64
	ended     []string
	// endedSaid are the moments each EndCase call carried
	endedSaid []kernel.Moments
	// caseState answers CaseState, the store's face of a case, when set: none
	// by default; stateReads are its calls' cases
	caseState  func(caseID int64) CaseState
	stateReads []int64
}

var testWorkflowConfig = WorkflowConfig{
	Models:        ModelLadder{Start: "factory/small", Stronger: "factory/big"},
	MaxSessions:   3,
	WallClockCap:  20 * time.Minute,
	PolicyVersion: 7,
	StrongerAfter: 1,
	Stages:        testStages(),
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

// onChecks answers WaitChecks in order with results, behind a PR #9 that
// every OpenPullRequest reuses.
func (h *workflowHarness) onChecks(results ...ChecksResult) {
	h.env.OnActivity(ActivityOpenPullRequest, mock.Anything, "t1", mock.Anything).Return(PullRequest{Number: 9, URL: "https://git.example/sf/r/pulls/9"}, nil)
	n := 0
	h.env.OnActivity(ActivityWaitChecks, mock.Anything, "t1", mock.Anything, mock.Anything).After(h.checksDelay).Return(
		func(ctx context.Context, taskID, sha string, follow bool) (ChecksResult, error) {
			n++
			return results[min(n, len(results))-1], nil
		})
}

func (h *workflowHarness) signalAfter(d time.Duration, name string, sig TaskSignal) {
	h.env.RegisterDelayedCallback(func() { h.env.SignalWorkflow(name, sig) }, d)
}

func (h *workflowHarness) run(t *testing.T) string {
	t.Helper()
	h.env.ExecuteWorkflow("TaskWorkflow", "t1")
	if !h.env.IsWorkflowCompleted() {
		t.Fatal("workflow did not complete")
	}
	if err := h.env.GetWorkflowError(); err != nil {
		t.Fatalf("workflow error: %v", err)
	}
	var final string
	if err := h.env.GetWorkflowResult(&final); err != nil {
		t.Fatal(err)
	}
	if len(h.finals) != 1 || h.finals[0][0] != final {
		t.Fatalf("Finish calls = %v, want exactly one for %q", h.finals, final)
	}
	return final
}

// onTimedSessions answers RunSession attempts in order, each after its
// time, recording each input; the last repeats.
func (h *workflowHarness) onTimedSessions(sessions ...timedSession) {
	for i, s := range sessions {
		call := h.env.OnActivity(ActivityRunSession, mock.Anything, mock.Anything).After(s.took).Return(
			func(ctx context.Context, in SessionInput) (SessionResult, error) {
				h.sessions = append(h.sessions, in)
				return s.res, nil
			})
		if i < len(sessions)-1 {
			call.Once()
		}
	}
}

// onPark answers ParkForTool in order with parks, recording each ask as
// "tool|need", ImageArrived with the activity's line, recording each call
// as "image|tool" and its time, and LeaveImagePark, recording its tool
// card.
func (h *workflowHarness) onPark(parks ...ToolPark) {
	h.env.OnActivity(ActivityLeaveImagePark, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID, toolTask string) error {
			h.left = append(h.left, toolTask)
			return h.leaveErr
		})
	h.env.OnActivity(ActivityParkForTool, mock.Anything, "t1", mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID, tool, need string) (ToolPark, error) {
			h.parked = append(h.parked, tool+"|"+need)
			return parks[min(len(h.parked), len(parks))-1], nil
		})
	h.env.OnActivity(ActivityImageArrived, mock.Anything, "t1", mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID, image, tool string) (string, error) {
			h.arrived = append(h.arrived, image+"|"+tool)
			h.arrivedAt = append(h.arrivedAt, h.env.Now())
			if tool == "" {
				return "", nil
			}
			return "The tool " + tool + " arrived: this session runs on image " + image + " (" + tool + ").", nil
		})
}

// onSessions answers RunSession attempts in order with results, recording
// each input.
func (h *workflowHarness) onSessions(results ...SessionResult) {
	h.env.OnActivity(ActivityRunSession, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, in SessionInput) (SessionResult, error) {
			h.sessions = append(h.sessions, in)
			return results[min(len(h.sessions), len(results))-1], nil
		})
}

// onVerify records into steps, in order, each OpenPullRequest as "pr
// <commit> after <n> cards" (PR #9), each RequestApproval as "approval
// <commit>" and each RunSession as "session <attempt> after <n> cards"
// (answered by results in order, none registered for nil); WaitChecks answers checks in order, the
// last repeating, green when none are given.
func (h *workflowHarness) onVerify(steps *[]string, results []SessionResult, checks ...ChecksResult) {
	if len(checks) == 0 {
		checks = []ChecksResult{{State: ChecksSuccess}}
	}
	h.env.OnActivity(ActivityOpenPullRequest, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID, sha string) (PullRequest, error) {
			*steps = append(*steps, fmt.Sprintf("pr %s after %d cards", sha, len(h.escalated)))
			if slices.Contains(h.wipHeads, sha) {
				return PullRequest{}, temporal.NewNonRetryableApplicationError("commit "+sha+" is an interim push's work in progress", errWipHead, nil)
			}
			return PullRequest{Number: 9, URL: "https://git.example/sf/r/pulls/9"}, nil
		})
	h.env.OnActivity(ActivityRequestApproval, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, in ApprovalInput) error {
			*steps = append(*steps, "approval "+in.Commit)
			return nil
		})
	n := 0
	h.env.OnActivity(ActivityWaitChecks, mock.Anything, "t1", mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID, sha string, follow bool) (ChecksResult, error) {
			n++
			return checks[min(n, len(checks))-1], nil
		})
	if results == nil {
		return
	}
	h.env.OnActivity(ActivityRunSession, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, in SessionInput) (SessionResult, error) {
			h.sessions = append(h.sessions, in)
			*steps = append(*steps, fmt.Sprintf("session %d after %d cards", in.Attempt, len(h.escalated)))
			return results[min(len(h.sessions), len(results))-1], nil
		})
}

// onReviews answers ModelReview with concerns on the heads in concerns and
// an approval on any other.
func (h *workflowHarness) onReviews(concerns ...string) {
	h.env.OnActivity(ActivityModelReview, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID string, pr PullRequest, commit string, g GateResults, earlier []Review, round int) (Review, error) {
			if slices.Contains(concerns, commit) {
				return Review{Verdict: "concerns", Summary: "one fault", Findings: []string{"rename the flag"}}, nil
			}
			return Review{}, nil
		})
}

// mergedAfterChecks answers the checks green, merges pull request 9 after
// the given time and runs the workflow to its end, which must be done.
func (h *workflowHarness) mergedAfterChecks(t *testing.T, after time.Duration) {
	t.Helper()
	h.onChecks(ChecksResult{State: ChecksSuccess})
	h.signalAfter(after, SignalPRMerged, TaskSignal{Author: "sebastian", PR: 9})
	if final := h.run(t); final != "done" {
		t.Fatalf("final = %q, finals %v; want done", final, h.finals)
	}
}

// onAnswers scripts ScreenAnswer with verdict and RunSession with
// sessions in order; calls lists both, "screen <text> pin <n>" and
// "session <attempt>", in the order they ran.
func (h *workflowHarness) onAnswers(verdict func(text string) (ScreenResult, error), sessions ...SessionResult) *[]string {
	var calls []string
	h.env.OnActivity(ActivityScreenAnswer, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID, text, question string, pin, comment int64) (ScreenResult, error) {
			calls = append(calls, fmt.Sprintf("screen %s pin %d", text, pin))
			return verdict(text)
		})
	h.env.OnActivity(ActivityRunSession, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, in SessionInput) (SessionResult, error) {
			h.sessions = append(h.sessions, in)
			calls = append(calls, fmt.Sprintf("session %d", in.Attempt))
			return sessions[min(len(h.sessions), len(sessions))-1], nil
		})
	return &calls
}

// onHeadChecks answers HeadChecks, the approval stage's read of the staged
// head, in order with results, the last repeating, and records the heads
// it read.
func (h *workflowHarness) onHeadChecks(results ...ChecksResult) {
	n := 0
	h.env.OnActivity(ActivityHeadChecks, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID, sha string) (ChecksResult, error) {
			h.headChecks = append(h.headChecks, sha)
			n++
			return results[min(n, len(results))-1], nil
		})
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// onReplanChild answers ReplanChild with res and records the work of each
// call.
func (h *workflowHarness) onReplanChild(res ReplanChildResult) *[]string {
	var works []string
	h.env.OnActivity(ActivityReplanChild, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, childID, work string) (ReplanChildResult, error) {
			works = append(works, work)
			return res, nil
		})
	return &works
}

// onProofsAtMain answers ProofsAtMain with res and err, recording the
// task of each call.
func (h *workflowHarness) onProofsAtMain(res ProofsAtMain, err error) *[]string {
	calls := &[]string{}
	h.env.OnActivity(ActivityProofsAtMain, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID string) (ProofsAtMain, error) {
			*calls = append(*calls, taskID)
			return res, err
		})
	return calls
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// activityOrder records the activities the run starts, in order, a
// RecordStep with its step.
func (h *workflowHarness) activityOrder() *[]string {
	var order []string
	h.env.SetOnActivityStartedListener(func(info *activity.Info, _ context.Context, args converter.EncodedValues) {
		name := info.ActivityType.Name
		if name == ActivityRecordStep {
			var id, step string
			if err := args.Get(&id, &step); err == nil {
				name += " " + step
			}
		}
		order = append(order, name)
	})
	h.env.SetOnActivityCanceledListener(func(info *activity.Info) {
		order = append(order, "cancel "+info.ActivityType.Name)
	})
	return &order
}
