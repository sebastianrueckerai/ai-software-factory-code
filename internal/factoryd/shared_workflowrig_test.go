package factoryd

import (
	"cmp"
	"github.com/stretchr/testify/mock"
	enumspb "go.temporal.io/api/enums/v1"
	client "go.temporal.io/sdk/client"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"
	"google.golang.org/protobuf/reflect/protoreflect"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	commonpb "go.temporal.io/api/common/v1"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
)

// activityParams maps each activity RegisterActivities registers to the
// types of its arguments, the parameters after the context.
func activityParams() map[string][]reflect.Type {
	reg := activityRegistry{}
	(assemble(&runnerBase{})).RegisterActivities(reg)
	params := map[string][]reflect.Type{}
	for name, fn := range reg {
		for i := 1; i < fn.NumIn(); i++ {
			params[name] = append(params[name], fn.In(i))
		}
	}
	return params
}

// agentAt is a face of an agent's escalation at comment, asking question:
// its case keeps the question typed.
func agentAt(comment int64, question string) AskAnchor {
	return AskAnchor{Comment: comment, Question: question, Body: AgentAsks + question}
}

// aliasPrices is a Pricer answering each alias's own price.
type aliasPrices map[string]policy.Price

// askTaskConfig is the harness's default TaskConfig with the check-in
// bought on.
func askTaskConfig() *TaskConfig {
	return &TaskConfig{Process: "maintenance", Track: policy.TrackDirect, Class: policy.ClassCoder, Session: policy.SessionCode,
		Stages: testStages(), Queue: policy.QueueNone, CheckIn: time.Minute}
}

// askedPrices records the aliases asked.
type askedPrices struct {
	price   policy.Price
	aliases []string
}

// before says a comes before b in order, both there.
func before(order []string, a, b string) bool {
	i, j := slices.Index(order, a), slices.Index(order, b)
	return i >= 0 && j >= 0 && i < j
}

// capHarness starts at 2026-10-14 20:43 UTC, card #784's session, and
// answers RunSession with results in order, each session taking took.
func capHarness(t *testing.T, took time.Duration, results ...SessionResult) (*workflowHarness, *capRun) {
	h, run := newWorkflowHarness(t), &capRun{}
	h.env.SetStartTime(oct(14, 20, 43))
	h.env.OnActivity(ActivityRunSession, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, in SessionInput) (SessionResult, error) {
			h.sessions, run.began = append(h.sessions, in), append(run.began, h.env.Now())
			return results[min(len(h.sessions), len(results))-1], nil
		}).After(took)
	run.onChecks(h)
	return h, run
}

// capRun is what a capHarness saw: when each session's result came
// (began); when CapResume checked before an ask (asks), in a wait before
// the period's turn (checks) and at it (turns), with each check's input
// (inputs). A check finds the cap no longer binding from funded on (zero:
// never), saying why with the moments said, or as verdict says when set;
// each takes takes.
type capRun struct {
	began, asks, checks, turns []time.Time
	inputs                     []CapCheck
	funded                     time.Time
	why                        string
	said                       Moments
	verdict                    func(now time.Time) CapResumed
	takes                      time.Duration
}

// captureLog redirects the standard logger into a buffer for one test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

// caseResolved is Act's case_resolved of case id by sebastian with res,
// carried by comment.
func caseResolved(id int64, res Resolution, comment int64) TaskSignal {
	return TaskSignal{Author: "sebastian", Comment: comment, Case: &CaseSignal{CaseID: id, Rung: 3, By: "sebastian", Res: res, Comment: comment}}
}

// chainRunner is a runner over card task in project repo, whose chain
// mode is mode: the card's two tokens live beside another card's, its
// session on.
func chainRunner(t *testing.T, task Task, mode string) (*Runner, *forgejoHub, *fakeStore, *fakeObjectStore) {
	t.Helper()
	objects := &fakeObjectStore{}
	r, hub, store := newTestRunner(t, task, newFakeKube(), objects)
	v := r.cfg.Policy()
	v.Projects["repo"] = policy.ProjectConfig{Repository: "sf/repo", Chain: policy.ChainConfig{Mode: mode}}
	r.cfg.Policy = func() policy.Version { return v }
	hub.tokens = []TokenRef{{ID: 1, Name: TokenName(task.ID)}, {ID: 2, Name: BaseTokenName(task.ID)}, {ID: 3, Name: TokenName("t-other")}}
	store.liveSessions = map[string]LiveSession{task.ID: {TaskID: task.ID, SessionID: "s1"}}
	return r, hub, store, objects
}

// checkinPushed is a session whose check-in handed over and whose
// conversation then pushed commit.
func checkinPushed(session, commit string, ck *CheckInOutcome) SessionResult {
	r := pushed(session, commit)
	r.CheckIn = ck
	return r
}

// checkinStopped is a session the check-in stopped before any conversation
// ran: outcome is what its decision maps to.
func checkinStopped(session string, outcome SessionOutcome, ck *CheckInOutcome) SessionResult {
	return SessionResult{SessionID: session, Outcome: outcome, Reason: ck.Reason, CheckIn: ck}
}

// deadSessions answers RunSession one minute in, in order, recording each
// input: the delay lets a signal land while a session runs, so the next
// round's top drains it before the next input is built.
func deadSessions(h *workflowHarness, results ...SessionResult) {
	h.env.OnActivity(ActivityRunSession, mock.Anything, mock.Anything).After(time.Minute).Return(
		func(ctx context.Context, in SessionInput) (SessionResult, error) {
			h.sessions = append(h.sessions, in)
			return results[min(len(h.sessions), len(results))-1], nil
		})
}

// fixtureVersion is the policy package's fixture tree (stage11-design.md
// section 0) as version 7.
func fixtureVersion(t *testing.T) policy.Version {
	t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	return policy.Version{ID: 7, Commit: "c7", Tree: tree}
}

// gateHarness scripts the gates: steps records every gate, review,
// approval and merge call in order. The criteria gate's and the merge's
// step is recorded as the call starts, so a call stopped while it takes
// its time reads where it began; a test that sets its own activity
// started listener records neither.
type gateHarness struct {
	*workflowHarness
	steps        []string
	approvals    []ApprovalInput
	merges       []string   // "pr commit approver"
	checkedHeads []string   // Merge's checkedHead per call
	mergeMet     [][]string // Merge's met conditions per call
	notRun       []string   // RecordNotRun's rows as "kind commit round reason"
	gate         PolicyGate
	gateSeq      []PolicyGate // in order, the last repeating; empty: gate
	policyErrs   []error      // GatePolicy's error per call, in order; nil or short = none
	policyCalls  int
	repro        []ReproResult       // in order, the last repeating
	criteria     []CriteriaResult    // in order, the last repeating; empty: no finding
	settlements  []HoldoutSettlement // in order, the last repeating; empty: settled
	review       Review
	reviews      []Review          // in order, the last repeating; empty: review
	earlier      [][]Review        // the earlier reviews each ModelReview call was given
	rounds       []int             // the round each ModelReview call was given
	reviewGates  []GateResults     // the gates each ModelReview call was given
	companions   [][]CompanionGate // in order, the last repeating; empty: no companion pinned
	mu           sync.Mutex        // what the mocks record: the review and the audit run beside other activities, and a cancelled call still finishes in the test env
	audits       []AuditResult     // in order, the last repeating; empty: clear
	auditErr     error
	auditGates   []GateResults   // the gates each GateAudit call was given
	auditRounds  []int           // the stages' round each GateAudit call was given
	screened     int             // Screen calls
	judged       []string        // JudgeScreening verdicts
	merge        []MergeResult   // in order, the last repeating
	mergeErrs    []error         // Merge's error per call, in order; nil or short = none
	rollout      []RolloutResult // in order, the last repeating; empty: confirmed, nothing live
	reported     []string        // ReportMergeFailure reasons
	exhausted    int             // ReportMergeRetriesExhausted calls
	// policyDelay is how long GatePolicy takes; reviewErr fails ModelReview
	policyDelay   time.Duration
	reviewErr     error
	reviewDelay   time.Duration
	auditDelay    time.Duration
	mergeDelay    time.Duration
	reproDelay    time.Duration
	criteriaDelay time.Duration
	policyCommits []string
	policyPins    []int64
	started       time.Time
	requested     []time.Time // when each approval was requested, on the workflow's clock
}

// isCheck says in is a check of task t1 on model at cap decision, before
// an ask about the refusal at refusedAt (zero: in a wait).
func isCheck(in CapCheck, model, decision string, refusedAt time.Time) bool {
	return in.TaskID == "t1" && in.Model == model && in.Decision == decision && !in.Turned && in.RefusedAt.Equal(refusedAt)
}

// limitRefused is a session the provider refused with a named reset
// (until) and words, as the gateway's parse reaches the workflow.
func limitRefused(until time.Time, words string) SessionResult {
	reason := "provider limit for class big: reset " + until.Format(time.RFC3339) + ": " + words
	return SessionResult{Outcome: OutcomeProviderRefused, SessionID: "s1", Status: 429, Reason: reason, Until: until, Words: words,
		Findings: []string{"previous session ended without a pushed commit: " + reason}}
}

// mergedAt is Forgejo's pull request number, merged at commit.
func mergedAt(number int64, commit string) string {
	return fmt.Sprintf(`{"number":%d,"state":"closed","merged":true,"merge_commit_sha":%q}`, number, commit)
}

// missingTool is a session the agent ended with request_tool.
func missingTool(session, tool, need string) SessionResult {
	return SessionResult{Outcome: OutcomeMissingTool, SessionID: session, Summary: "check-in: escalate after agent_tool_request: the agent asked for a tool",
		Reason: AgentAsks + "a sandbox with " + tool + "\nWhy: " + need, Tool: tool, Need: need}
}

// newGateHarness registers the gate mocks after setup adjusted the
// defaults: a normal class, no reproduction, an approving review, a
// merge that goes through.
func newGateHarness(t *testing.T, setup ...func(*gateHarness)) *gateHarness {
	return newGateHarnessWith(t, TaskWorkflow{Config: func() WorkflowConfig { return testWorkflowConfig }}, setup...)
}

// newGateHarnessWith is newGateHarness running wf.
func newGateHarnessWith(t *testing.T, wf TaskWorkflow, setup ...func(*gateHarness)) *gateHarness {
	g := &gateHarness{workflowHarness: newWorkflowHarness(t, wf),
		gate:   PolicyGate{Class: "normal", Outcome: policy.OutcomeRequiresApproval, PolicyVersion: 7, Changed: 2},
		repro:  []ReproResult{{}},
		review: Review{Verdict: "approve", Summary: "does what the brief asks"},
		merge:  []MergeResult{{Merged: true}},
	}
	for _, f := range setup {
		f(g)
	}
	g.started = g.env.Now()
	g.env.OnActivity(ActivityGatePolicy, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything).After(g.policyDelay).Return(
		func(ctx context.Context, taskID string, pr int64, commit string, pin int64) (PolicyGate, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.policyPins = append(g.policyPins, pin)
			g.policyCommits = append(g.policyCommits, commit)
			g.steps = append(g.steps, "policy")
			g.policyCalls++
			if g.policyCalls <= len(g.policyErrs) && g.policyErrs[g.policyCalls-1] != nil {
				return PolicyGate{}, g.policyErrs[g.policyCalls-1]
			}
			if len(g.gateSeq) > 0 {
				return g.gateSeq[min(g.policyCalls, len(g.gateSeq))-1], nil
			}
			return g.gate, nil
		})
	g.env.OnActivity(ActivityGateMigration, mock.Anything, "t1", mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID string, pr int64, migrations []string) error {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.steps = append(g.steps, "migration "+strings.Join(migrations, ","))
			return nil
		})
	n := 0
	g.env.OnActivity(ActivityGateReproduction, mock.Anything, "t1", mock.Anything, mock.Anything).After(g.reproDelay).Return(
		func(ctx context.Context, taskID string, pr int64, commit string) (ReproResult, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			n++
			g.steps = append(g.steps, "repro "+commit)
			return g.repro[min(n, len(g.repro))-1], nil
		})
	k := 0
	g.env.OnActivity(ActivityGateCriteria, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything).After(g.criteriaDelay).Return(
		func(ctx context.Context, taskID string, pr int64, commit, checked string) (CriteriaResult, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			k++
			if len(g.criteria) == 0 {
				return CriteriaResult{}, nil
			}
			return g.criteria[min(k, len(g.criteria))-1], nil
		})
	s := 0
	g.env.OnActivity(ActivityHoldoutSettlement, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID string, pin, pr int64, commit string, reds []HoldoutGateResult) (HoldoutSettlement, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			s++
			g.steps = append(g.steps, "settle "+commit)
			if len(g.settlements) == 0 {
				return HoldoutSettlement{Settled: true}, nil
			}
			return g.settlements[min(s, len(g.settlements))-1], nil
		})
	g.env.OnActivity(ActivityModelReview, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).After(g.reviewDelay).Return(
		func(ctx context.Context, taskID string, pr PullRequest, commit string, gates GateResults, earlier []Review, round int) (Review, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.steps = append(g.steps, "review "+commit)
			g.earlier, g.rounds = append(g.earlier, earlier), append(g.rounds, round)
			g.reviewGates = append(g.reviewGates, gates)
			if len(g.reviews) > 0 {
				return g.reviews[min(len(g.earlier), len(g.reviews))-1], g.reviewErr
			}
			return g.review, g.reviewErr
		})
	ci := 0
	g.env.OnActivity(ActivityGateCompanion, mock.Anything, "t1").Return(
		func(ctx context.Context, taskID string) ([]CompanionGate, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			ci++
			if len(g.companions) == 0 {
				return nil, nil
			}
			return g.companions[min(ci, len(g.companions))-1], nil
		})
	a := 0
	g.env.OnActivity(ActivityGateAudit, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything).After(g.auditDelay).Return(
		func(ctx context.Context, taskID string, pr PullRequest, commit string, gates GateResults, round int) (AuditResult, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			a++
			g.steps = append(g.steps, "audit "+commit)
			g.auditRounds = append(g.auditRounds, round)
			g.auditGates = append(g.auditGates, gates)
			if len(g.audits) == 0 {
				return AuditResult{Verdict: AuditClear}, g.auditErr
			}
			return g.audits[min(a, len(g.audits))-1], g.auditErr
		})
	g.env.OnActivity(ActivityJudgeScreening, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID, verdict string) error {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.judged = append(g.judged, verdict)
			return nil
		})
	g.env.OnActivity(ActivityRecordNotRun, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID, kind string, pr int64, commit string, round int, reason string) error {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.notRun = append(g.notRun, fmt.Sprintf("%s %s %d %s", kind, commit, round, reason))
			return nil
		})
	g.env.OnActivity(ActivityRequestApproval, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, in ApprovalInput) error {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.requested = append(g.requested, g.env.Now())
			g.steps = append(g.steps, "approval "+in.Commit)
			g.approvals = append(g.approvals, in)
			return nil
		})
	m := 0
	g.env.OnActivity(ActivityMerge, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).After(g.mergeDelay).Return(
		func(ctx context.Context, taskID string, pr int64, commit, approver, checkedHead string, met []string) (MergeResult, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.checkedHeads = append(g.checkedHeads, checkedHead)
			g.mergeMet = append(g.mergeMet, met)
			m++
			if m <= len(g.mergeErrs) && g.mergeErrs[m-1] != nil {
				g.merges = append(g.merges, fmt.Sprintf("%d %s %s error", pr, commit, approver))
				return MergeResult{}, g.mergeErrs[m-1]
			}
			g.merges = append(g.merges, fmt.Sprintf("%d %s %s", pr, commit, approver))
			return g.merge[min(m, len(g.merge))-1], nil
		})
	g.env.SetOnActivityStartedListener(func(info *activity.Info, _ context.Context, args converter.EncodedValues) {
		g.mu.Lock()
		defer g.mu.Unlock()
		switch info.ActivityType.Name {
		case ActivityGateCriteria:
			var taskID, commit string
			var pr int64
			if err := args.Get(&taskID, &pr, &commit); err != nil {
				panic(err)
			}
			g.steps = append(g.steps, "criteria "+commit)
		case ActivityMerge:
			g.steps = append(g.steps, "merge")
		}
	})
	g.env.OnActivity(ActivityReportMergeRetriesExhausted, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID string, pr int64, commit, approver string) error {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.exhausted++
			return nil
		})
	g.env.OnActivity(ActivityReportMergeFailure, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID string, pr int64, commit, approver, reason string) error {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.reported = append(g.reported, reason)
			return nil
		})
	return g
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
		ActivityRecordUsage: func(ctx context.Context, taskID string, u TaskUsage) error {
			h.rowUsage = u
			return nil
		},
		ActivityReadUsage: func(ctx context.Context, taskID string) (TaskUsage, error) { return h.rowUsage, nil },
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
		ActivityEndCase:         func(ctx context.Context, caseID int64, reason string, said Moments) error { return nil },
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
		func(ctx context.Context, taskID string, u TaskUsage) error {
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
		func(ctx context.Context, caseID int64, reason string, said Moments) error {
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

// newestInputs keeps in newest, for each activity hist schedules, the
// input recorded last.
func newestInputs(newest map[string]recordedInput, file string, hist *historypb.History) {
	for _, e := range hist.GetEvents() {
		a := e.GetActivityTaskScheduledEventAttributes()
		if a == nil {
			continue
		}
		name := a.GetActivityType().GetName()
		if at := e.GetEventTime().AsTime(); at.After(newest[name].at) {
			newest[name] = recordedInput{file, e.GetEventId(), at, a.GetInput().GetPayloads()}
		}
	}
}

// noneCompleted is the heal pass's run check where no run completed.
func noneCompleted(context.Context, string) (bool, error) { return false, nil }

// novFirst is 2026-11-01 00:00 UTC, the turn of October's month.
var novFirst = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// oct is 2026-10-day at h:m UTC.
func oct(day, h, m int) time.Time { return time.Date(2026, 10, day, h, m, 0, 0, time.UTC) }

// oct31 is 2026-10-31 at h:m:s UTC, the night of cards #1352 and #1353.
func oct31(h, m, s int) time.Time { return time.Date(2026, 10, 31, h, m, s, 0, time.UTC) }

// opened is the criteria gate's finding for a blind proof that ran red.
const opened = "criterion size_bound: its blind proof ran red at c1. It is open now."

// platformDeath is a session the node's memory guard killed at 14:02 UTC,
// as sessionResult ends it.
func platformDeath(session string) SessionResult {
	return SessionResult{Outcome: OutcomePlatformKilled, SessionID: session, Summary: "pod exited without a result",
		Findings: []string{"previous session ended without a pushed commit: pod exited without a result"},
		Death: &DeathRecord{Class: DeathPlatform, Rule: RuleGuardKill, Node: "sf-2", At: time.Date(2026, 11, 21, 14, 2, 0, 0, time.UTC),
			Lines: []string{guardLine}}}
}

// podPendingWhy is why a session's pod never started: the scheduler found
// no node with the ephemeral-storage the pod requests.
func podPendingWhy(session string) string {
	return "pod worker-" + session + " still pending after 10m0s: Unschedulable: 0/3 nodes are available: 3 Insufficient ephemeral-storage."
}

// podWaitHarness answers RunSession with waits sessions whose pods never
// started, 10 minutes each, then with then after 5 minutes.
func podWaitHarness(t *testing.T, waits int, then SessionResult) *workflowHarness {
	h := newWorkflowHarness(t)
	h.env.OnActivity(ActivityRunSession, mock.Anything, mock.Anything).After(10 * time.Minute).Return(
		func(ctx context.Context, in SessionInput) (SessionResult, error) {
			h.sessions = append(h.sessions, in)
			return notStartedSession(fmt.Sprintf("s%d", len(h.sessions))), nil
		}).Times(waits)
	h.env.OnActivity(ActivityRunSession, mock.Anything, mock.Anything).After(5 * time.Minute).Return(
		func(ctx context.Context, in SessionInput) (SessionResult, error) {
			h.sessions = append(h.sessions, in)
			return then, nil
		})
	return h
}

// prForgejo plays the pull request, status and issue endpoints the
// workflow activities use.
// jobStepsReply is Forgejo's answer to GET /actions/jobs/{id}: the job's
// latest attempt and its steps.
type jobStepsReply struct {
	Attempt int64        `json:"attempt"`
	Steps   []ActionStep `json:"steps,omitempty"`
}

// providerBackoffs records the backoff of each of h's provider waits.
func providerBackoffs(h *workflowHarness) *[]int {
	backoffs := &[]int{}
	h.env.OnActivity(ActivityProviderWait, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, w ProviderWait) error {
			*backoffs = append(*backoffs, int(w.Backoff.Seconds()))
			return nil
		})
	return backoffs
}

// providerHarness answers RunSession with results in order and records
// when each session and each provider wait began.
func providerHarness(t *testing.T, results ...SessionResult) (h *workflowHarness, began *[]time.Time, waits *[]recordedStep) {
	h, began, waits = newWorkflowHarness(t), &[]time.Time{}, &[]recordedStep{}
	h.env.OnActivity(ActivityRunSession, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, in SessionInput) (SessionResult, error) {
			h.sessions, *began = append(h.sessions, in), append(*began, h.env.Now())
			return results[min(len(h.sessions), len(results))-1], nil
		})
	h.env.OnActivity(ActivityProviderWait, mock.Anything, "t1", mock.Anything).Return(
		func(ctx context.Context, taskID string, w ProviderWait) error {
			*waits = append(*waits, recordedStep{StepProviderRefused, map[string]any{"status": w.Status, "reason": w.Reason, "backoff_s": int(w.Backoff.Seconds())}, h.env.Now()})
			return nil
		})
	return h, began, waits
}

// queueEntry is one row of fakeStore's merge queues.
type queueEntry struct {
	project, task string
	at            time.Time
}

// reconciled is the Reconcile answer hist recorded, as JSON fields.
func reconciled(t *testing.T, hist *historypb.History) map[string]any {
	t.Helper()
	var reconcile int64
	for _, e := range hist.Events {
		if a := e.GetActivityTaskScheduledEventAttributes(); a.GetActivityType().GetName() == ActivityReconcile {
			reconcile = e.EventId
		}
		if c := e.GetActivityTaskCompletedEventAttributes(); c != nil && c.ScheduledEventId == reconcile {
			var st map[string]any
			if err := json.Unmarshal(c.GetResult().GetPayloads()[0].GetData(), &st); err != nil {
				t.Fatal(err)
			}
			return st
		}
	}
	t.Fatal("the recording holds no Reconcile answer")
	return nil
}

// recordedInput is the input a history's ActivityTaskScheduled event
// recorded.
type recordedInput struct {
	file     string
	event    int64
	at       time.Time
	payloads []*commonpb.Payload
}

// recordedStep is a RecordStep call and when on the workflow's clock.
type recordedStep struct {
	step   string
	detail map[string]any
	at     time.Time
}

// replayHistory replays the history in file f against TaskWorkflow. A
// recording from before the blind proofs' deploy carries no drained
// marker, which the run now reads; the inserted marker only passes that
// gate so the rest of the history replays. The doctored history is no real
// recording: its replay pins today's code against the old paths these runs
// took, DefaultVersion branches no live run takes.
func replayHistory(t *testing.T, f string) {
	t.Helper()
	hist := loadHistory(t, f)
	if err := withDrainedMarker(hist); err != nil {
		t.Fatalf("%s: %v", f, err)
	}
	if err := replayEvents(hist); err != nil {
		t.Fatalf("%s: %v", f, err)
	}
}

// retype is an activity whose parameters the commit, made at, changed.
type retype struct {
	activity, commit string
	at               time.Time
}

// retyped lists each activity whose parameters a commit changed on
// purpose, so that an input recorded before it does not decode. Such a
// commit rolls only while no task runs the activity, and the activity's
// decode waits for a history recorded after it. Once a task has run the
// activity after the roll, add its history and remove the entry, read
// with a one-off pod of the admin-tools image infra pins:
//
//	kubectl -n platform run temporal-cli --rm -i --quiet --restart=Never --image=<the admin-tools pin> --env TEMPORAL_ADDRESS=temporal-frontend:7233 -- temporal workflow show --workflow-id task-<task> --output json > internal/factoryd/testdata/history-<task>-<what>.json
var retyped []retype

// sameTimes says a and b hold the same instants.
func sameTimes(a, b []time.Time) bool { return slices.EqualFunc(a, b, time.Time.Equal) }

// scheduledActivities lists the activities hist scheduled and the
// encoded input of each.
func scheduledActivities(hist *historypb.History) (calls, inputs []string) {
	for _, e := range hist.Events {
		if a := e.GetActivityTaskScheduledEventAttributes(); a != nil {
			calls, inputs = append(calls, a.GetActivityType().GetName()), append(inputs, payloadsText(a.GetInput()))
		}
	}
	return calls, inputs
}

// spentStop is a check-in's spend stop that names neither the call cap nor the
// time cap: its card asks, and a human's answer verifies an open head.
const spentStop = "the card's spend is above the policy's bound"

// stagesWorkflow is TaskWorkflow on testStages edited by edit, with a
// session cap of sessions.
func stagesWorkflow(sessions int, edit func(w *policy.Process)) TaskWorkflow {
	cfg := testWorkflowConfig
	cfg.MaxSessions = sessions
	w := policy.Process{Stages: testStages()}
	if edit != nil {
		edit(&w)
	}
	cfg.Stages = w.Stages
	return TaskWorkflow{Config: func() WorkflowConfig { return cfg }}
}

// stubPrices is a Pricer answering one price for every alias.
type stubPrices struct {
	price policy.Price
	err   error
}

// taskEnds are the states and reasons of task id's task_ended events, in order.
func taskEnds(t *testing.T, objects *fakeObjectStore, id string) []string {
	t.Helper()
	b, _ := objects.Get(context.Background(), "sessions/"+id+"/timeline.jsonl")
	var out []string
	for line := range strings.Lines(string(b)) {
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) == nil && e["event"] == EventTaskEnded {
			out = append(out, e["state"].(string)+": "+e["reason"].(string))
		}
	}
	return out
}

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

// timelineLines are the timeline records of task id.
func timelineLines(t *testing.T, r *Runner, id string) []map[string]any {
	t.Helper()
	b, err := r.timeline.Objects.Get(context.Background(), "sessions/"+id+"/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

// undecodableInputs names each newest input the worker would fail to
// decode on a retry: payload i into argument i through the SDK's data
// converter, extra payloads ignored as the SDK ignores them. An activity
// in retypes is skipped while its newest input is older than the retype.
func undecodableInputs(newest map[string]recordedInput, params map[string][]reflect.Type, retypes []retype) []string {
	dc := converter.GetDefaultDataConverter()
	var bad []string
	for name, in := range newest {
		if slices.ContainsFunc(retypes, func(r retype) bool { return r.activity == name && in.at.Before(r.at) }) {
			continue
		}
		args, ok := params[name]
		if !ok {
			bad = append(bad, fmt.Sprintf("%s event %d: no activity %s is registered", in.file, in.event, name))
			continue
		}
		for i, p := range in.payloads[:min(len(in.payloads), len(args))] {
			if err := dc.FromPayload(p, reflect.New(args[i]).Interface()); err != nil {
				bad = append(bad, fmt.Sprintf("%s event %d: %s argument %d does not decode into %s: %v", in.file, in.event, name, i+1, args[i], err))
			}
		}
	}
	slices.Sort(bad)
	return bad
}

// withDrainedMarker adds the version markers of the drained changes
// typed-ask and blind-proofs, in the order the workflow reads them.
func withDrainedMarker(hist *historypb.History) error {
	for _, id := range []string{"typed-ask", "blind-proofs"} {
		if err := withMarker(hist, id); err != nil {
			return err
		}
	}
	return nil
}

// withMarker adds the version 1 marker of change id and its search
// attribute upsert at the end of the first workflow task's leading markers
// and upserts, and shifts every later event id, reference and command id by
// the two events.
func withMarker(hist *historypb.History, id string) error {
	ev := hist.Events
	first := slices.IndexFunc(ev, func(e *historypb.HistoryEvent) bool {
		return e.EventType == enumspb.EVENT_TYPE_WORKFLOW_TASK_COMPLETED
	})
	if first < 0 {
		return errors.New("no completed workflow task")
	}
	at := first + 1
	var versions []string
	for ; at < len(ev) && (ev[at].GetMarkerRecordedEventAttributes() != nil || ev[at].GetUpsertWorkflowSearchAttributesEventAttributes() != nil); at++ {
		if f := ev[at].GetUpsertWorkflowSearchAttributesEventAttributes().GetSearchAttributes().GetIndexedFields()["TemporalChangeVersion"]; f != nil {
			if err := json.Unmarshal(f.Data, &versions); err != nil {
				return err
			}
		}
		if m := ev[at].GetMarkerRecordedEventAttributes(); m != nil && m.MarkerName == "Version" {
			if p := m.Details["change-id"].GetPayloads(); len(p) == 1 && string(p[0].GetData()) == strconv.Quote(id) {
				return nil
			}
		}
	}
	jsonPayload := func(data string, extra map[string][]byte) *commonpb.Payloads {
		md := map[string][]byte{"encoding": []byte("json/plain")}
		for k, v := range extra {
			md[k] = v
		}
		return &commonpb.Payloads{Payloads: []*commonpb.Payload{{Metadata: md, Data: []byte(data)}}}
	}
	versionList, _ := json.Marshal(append(versions, id+"-1"))
	stamp, completed := ev[at-1].EventTime, ev[first].EventId
	marker := &historypb.HistoryEvent{EventTime: stamp, EventType: enumspb.EVENT_TYPE_MARKER_RECORDED,
		Attributes: &historypb.HistoryEvent_MarkerRecordedEventAttributes{MarkerRecordedEventAttributes: &historypb.MarkerRecordedEventAttributes{
			MarkerName:                   "Version",
			Details:                      map[string]*commonpb.Payloads{"change-id": jsonPayload(strconv.Quote(id), nil), "version": jsonPayload(`1`, nil)},
			WorkflowTaskCompletedEventId: completed,
		}}}
	upsert := &historypb.HistoryEvent{EventTime: stamp, EventType: enumspb.EVENT_TYPE_UPSERT_WORKFLOW_SEARCH_ATTRIBUTES,
		Attributes: &historypb.HistoryEvent_UpsertWorkflowSearchAttributesEventAttributes{UpsertWorkflowSearchAttributesEventAttributes: &historypb.UpsertWorkflowSearchAttributesEventAttributes{
			WorkflowTaskCompletedEventId: completed,
			SearchAttributes: &commonpb.SearchAttributes{IndexedFields: map[string]*commonpb.Payload{
				"TemporalChangeVersion": jsonPayload(string(versionList), map[string][]byte{"type": []byte("KeywordList")}).Payloads[0],
			}},
		}}}
	for _, e := range ev[at:] {
		shiftIDs(e.ProtoReflect(), int64(at))
	}
	marker.EventId, upsert.EventId = int64(at+1), int64(at+2)
	hist.Events = slices.Concat(ev[:at], []*historypb.HistoryEvent{marker, upsert}, ev[at:])
	return nil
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
	usage       []TaskUsage
	windows     []time.Duration // the start-to-close of each session's activity, where a test records it
	rowUsage    TaskUsage       // what ReadUsage reads back: the last recorded usage
	logs        *lockedBuffer   // the workflow's log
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
	tripUsage []TaskUsage
	rungZero  func(n int, in TripInput) *Resolution
	// rungOne: the trip is held by rung 1, which faces the human later: no comment comes back
	rungOne bool
	// tripCases are the cases the trips that ask open in order, as the
	// store keeps one live case per stop; none: 700+n
	tripCases []int64
	ended     []string
	// endedSaid are the moments each EndCase call carried
	endedSaid []Moments
	// caseState answers CaseState, the store's face of a case, when set: none
	// by default; stateReads are its calls' cases
	caseState  func(caseID int64) CaseState
	stateReads []int64
}

// workflowsRunning is the sweep's Temporal read with only ids running.
func workflowsRunning(ids ...string) func(context.Context, string) (bool, error) {
	return func(_ context.Context, id string) (bool, error) { return slices.Contains(ids, id), nil }
}

const refusedMonthNote = "model review refused by the gateway (refused_month_cap): month headroom 0.00 EUR"

func clearAnswer(string) (ScreenResult, error) { return ScreenResult{Verdict: ScreenClear}, nil }

func execActivity(t *testing.T, r *Runner, name string, args ...any) (converter.EncodedValue, error) {
	t.Helper()
	var suite testsuite.WorkflowTestSuite
	suite.SetLogger(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	env := suite.NewTestActivityEnvironment()
	env.SetWorkerOptions(worker.Options{Interceptors: []interceptor.WorkerInterceptor{&TerminalForgejoErrors{},
		&GateWatch{Store: r.store, Bound: func(context.Context, string, int64, int) time.Duration { return time.Hour }}}})
	r.RegisterActivities(env)
	return env.ExecuteActivity(name, args...)
}

func loadHistory(t *testing.T, f string) *historypb.History {
	t.Helper()
	data, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	hist, err := client.HistoryFromJSON(bytes.NewReader(data), client.HistoryJSONOptions{})
	if err != nil {
		t.Fatalf("%s: %v", f, err)
	}
	return hist
}

func models(sessions []SessionInput) []string {
	var out []string
	for _, s := range sessions {
		out = append(out, strings.TrimPrefix(s.Model, "factory/"))
	}
	return out
}

func newActivityRunner(t *testing.T, task Task, fj *prForgejo) (*Runner, *fakeStore, *fakeObjectStore) {
	t.Helper()
	runner, _, _, store := soloRig(t, task)
	runner.forgejo = &Forgejo{BaseURL: fj.srv(t).URL, BotUser: "factory-agent", BotPassword: "bot-pw", Seeded: testSeeded}
	runner.completion.Forgejo = runner.forgejo
	return runner, store, runner.objects.(*fakeObjectStore)
}

func newCompletion(store Store, fjURL, llURL string) *Completion {
	return &Completion{
		Store:   store,
		Forgejo: &Forgejo{BaseURL: fjURL, BotUser: "factory-bot", BotPassword: "bot-pw"},
		LiteLLM: &LiteLLMAdmin{BaseURL: llURL, MasterKey: "mk"},
	}
}

func newStaleRig(t *testing.T, ages map[string]time.Duration) *staleRig {
	t.Helper()
	store := newFakeStore()
	for id, age := range ages {
		status := map[string]string{"t-run": "running", "t-wait": "waiting-poster", "t-fresh": "running",
			"t-deps": "waiting-deps", "t-chat": "running", "t-queued": "queued"}[id]
		if status == "" {
			t.Fatalf("unknown stale rig card %s", id)
		}
		store.CreateTask(context.Background(), Task{ID: id, Status: status, Kind: map[string]string{"t-chat": KindChat}[id],
			Repository: "sf/code", IssueNumber: 42, CreatedAt: time.Now().Add(-age), Track: "direct"})
	}
	return &staleRig{store: store, wf: &fakeWorkflows{}, objects: &fakeObjectStore{}}
}

func parkedCard(id, status string) Task {
	return Task{ID: id, Repository: "demo/app", Kind: "agent", Track: "direct", Status: status}
}

func pushed(session, commit string) SessionResult {
	return SessionResult{Outcome: OutcomePushed, SessionID: session, Commit: commit, Summary: "pushed branch factory/t1 at " + commit}
}

func replayEvents(hist *historypb.History) error {
	replayer := worker.NewWorkflowReplayer()
	replayer.RegisterWorkflowWithOptions(TaskWorkflow{Config: func() WorkflowConfig { return testWorkflowConfig }}.Run, workflow.RegisterOptions{Name: "TaskWorkflow"})
	return replayer.ReplayWorkflowHistory(tlog.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), hist)
}

func statusBody(state string, statuses ...[4]string) string {
	list := []map[string]string{}
	for _, s := range statuses {
		list = append(list, map[string]string{"status": s[0], "context": s[1], "target_url": s[2], "description": s[3]})
	}
	b, _ := json.Marshal(map[string]any{"state": state, "statuses": list})
	return string(b)
}

func surgeRunner(store *fakeStore, tree policy.Tree) *Runner {
	cfg := testRunnerConfig()
	cfg.Policy = func() policy.Version { return policy.Version{Tree: tree} }
	cfg.Workflows = &recordingWorkflows{}
	t0 := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	n := 0
	return assemble(&runnerBase{store: store, cfg: cfg, now: func() time.Time { n++; return t0.Add(time.Duration(n) * time.Second) }})
}

func withKind(t Task, k string) Task { t.Kind = k; return t }

func withPR(t Task, n int64) Task { t.PRNumber = n; return t }

func withSource(t Task, s string) Task { t.Source = s; return t }

func withStatus(t Task, s string) Task {
	t.Status = s
	if s == "merged" && t.FinishedAt == nil {
		t.FinishedAt = justNow()
	}
	return t
}

type activityRegistry map[string]reflect.Type

type prForgejo struct {
	mu            sync.Mutex
	forgejo       map[string]string   // commit → its top-level .forgejo tree id ("" = none); unlisted commits share "f0"
	github        map[string]string   // commit → its top-level .github tree id; unlisted commits have none
	upper         map[string]string   // commit → its top-level .FORGEJO tree id; unlisted commits have none
	parents       map[string][]string // commit → its parents, first first; unlisted commits answer base
	committers    map[string]string   // commit → its committer email; unlisted commits are a session's own push
	closed        []int64             // PATCH /pulls/{n} closes
	closeFail     int                 // PATCH /pulls/{n} answers 500 this many times first
	branches      []string            // GET /branches lists these names
	branchGone    bool                // GET /branches/{b} answers 404 (Forgejo 15: DELETE then 500s)
	refuse        bool                // PATCH /pulls/{n} and DELETE /branches/{b} answer 403
	deleted       []string            // "owner/repo branch" of every DELETE /branches/{b}
	pulls         map[int64]string    // GET /pulls/{n} bodies
	issueOff      bool                // GET /issues/{n} reports closed; a PATCH /issues/{n} closes it, or opens it with state open
	openReads     int                 // GET /issues/{n} reports open this many times first, whatever issueOff
	issueStates   map[int64]string    // set, each issue's own state in place of issueOff, open when unlisted
	issuesClosed  []int64             // PATCH /issues/{n} closes
	issueStuck    bool                // PATCH /issues/{n} closing it answers 500
	pullsDown     bool                // GET /pulls/{n} answers 500
	reopened      []int64             // PATCH /issues/{n} with state open
	deps          map[int64][]int64   // issue → the issues it depends on (/issues/{n}/dependencies)
	depsDown      bool                // /issues/{n}/dependencies answers 500
	closer        string              // the close on GET /issues/{n}/timeline; "" = sebastian
	noCloser      bool                // GET /issues/{n}/timeline lists no close
	open          []map[string]any    // open pull requests
	byHead        map[string]string   // GET /pulls/main/{owner}/{repo}:{branch} bodies beyond f.open
	statuses      []string            // combined-status bodies, served in order, the last repeating
	statusesBySHA map[string][]string // sha -> combined-status bodies, served in order, the last repeating; wins over statuses
	polls         int
	pollsBySHA    map[string]int     // per-sha poll cursor of statusesBySHA
	tasks         string             // actions/tasks page 1 body (testdata file); later pages empty
	tasksAuth     string             // the token actions/tasks expects; "" = registrar-tok
	created       []map[string]any   // POST /pulls bodies
	comments      []string           // issue comment bodies
	labels        map[int64][]string // issue → labels
	labelFail     int                // PUT /issues/{n}/labels fails this many times first
	labelStatus   int                // the failure's status; 500 when zero
	head          string             // GET /branches/{b}'s commit, which main holds (compare); a POST /contents moves it to head+"e"
	mainHead      string             // GET /branches/main's commit; unlisted branches answer head
	contents      []map[string]any   // POST /contents bodies
	contentAuths  []string           // POST /contents' Authorization, in order
	calls         []string
	statusPosts   []string // "sha body" of every POST /statuses/{sha}

	runs       []ActionRun             // GET /actions/runs?run_number=n lists the one whose index is n
	runsBody   string                  // GET /actions/runs answers 500 with this body when set
	jobLists   [][]ActionJob           // GET /actions/runs/{id}/jobs, served in order, the last repeating
	jobGets    int                     // the jobs cursor
	runJobs    map[int64][]ActionJob   // run id -> GET /actions/runs/{id}/jobs, over jobLists
	jobSteps   map[int64]jobStepsReply // job id -> GET /actions/jobs/{id}; unlisted: 404
	jobLogs    map[string]string       // "job/attempt" -> GET /actions/jobs/{id}/logs, its suffix when a Range asks one
	stepLogs   map[string]string       // "job/attempt/step" -> GET /actions/jobs/{id}/logs?step=, like jobLogs
	rerunCode  int                     // POST /actions/jobs/{id}/rerun answers this status; 200 when zero
	rerunBody  string                  // the rerun's answer body
	wholeLogs  bool                    // the log is read whole, with no Range
	logStall   map[string]string       // "job/attempt" -> the lines its log answers before it stalls
	logStatus  map[string]int          // "job/attempt" -> the status its log answers instead of the log
	logGets    []string                // "job/attempt" of every job log read
	reruns     []int64                 // POST /actions/jobs/{id}/rerun, by job id
	sessionLog string                  // the session-cookie job log (login, job page, /logs) JobLog reads
	raw        map[string]string       // "owner/repo@ref:path" → the file there; others answer 404
}

type recordingBackend struct {
	mu            sync.Mutex
	forgejoCalls  []string
	litellmCalls  []string
	forgejoStatus int
	litellmStatus int
	forgejoTokens string // GET /users/<bot>/tokens body
}

var (
	dayRefusal = CapRefusal{Refusal: policy.Refusal{Decision: policy.RefusedDayCap, Reason: "free headroom -23.44 EUR (task 2.00, day -23.44, month 54.55)"},
		At: oct(14, 20, 43)}
	dayCapped = SessionResult{Outcome: OutcomeDayCap, SessionID: "s1", Capped: &dayRefusal,
		Findings: []string{"previous session ended without a pushed commit: the model call failed: refused_day_cap"}}
	dayQuestion = "the day cap is reached: the card resumes on its own once a session fits under the cap" +
		", at the latest when the UTC day turns at 2026-10-15T00:00:00Z. Reset the day's count in the console's status panel, or raise the day cap in policy.yaml, to resume it sooner, or close the card."
	dayReason = dayQuestion + "\nthe gateway refused this task's spend (refused_day_cap): free headroom -23.44 EUR (task 2.00, day -23.44, month 54.55)"

	// monthRefusal is card #1352's: the gateway's own hold under policy
	// version 971 refused its first call at 23:22:52
	monthRefusal = CapRefusal{Refusal: policy.Refusal{Decision: policy.RefusedMonthCap, Reason: "free headroom 0.000001 EUR (task 2.000000, day 12.000000, month 0.000001)"},
		At: oct31(23, 22, 52)}
	// monthCapped is the session as RunSession returns it: an escalation
	// with the cap's reason and the refusal
	monthCapped = SessionResult{Outcome: OutcomeEscalate, SessionID: "s1", Reason: capRefused(monthRefusal.Refusal), Kind: CaseMonthCap, Capped: &monthRefusal,
		Findings: []string{"previous session ended without a pushed commit: the model call failed: refused_month_cap"}}
	monthQuestion = "the month cap is reached: the card resumes on its own once a session fits under the cap" +
		", at the latest when the UTC month turns at 2026-11-01T00:00:00Z. Reset the month's count in the console's status panel, or raise the month cap in policy.yaml, to resume it sooner, or close the card."
	monthReason = monthQuestion + "\nthe gateway refused this task's spend (refused_month_cap): free headroom 0.000001 EUR (task 2.000000, day 12.000000, month 0.000001)"
)

var mergedCard = Task{ID: "t1", Status: "running", Kind: "agent", Objective: "Add a make check target", Repository: "sf/repo",
	PRNumber: 7, Source: "api", Track: "direct"}

var prTask = Task{ID: "t1", Status: "running", Objective: "Add a make check target\n\nand wire it into CI", Repository: "sf/repo",
	SHA: "base", IssueNumber: 4, Source: "api", Track: "direct"}

var refusedSession = SessionResult{Outcome: OutcomeProviderRefused, SessionID: "s0", Status: 429, Reason: "DashscopeException: budget exhausted (status 429)",
	Findings: []string{"previous session ended without a pushed commit: DashscopeException: budget exhausted (status 429)"}}

var testWorkflowConfig = WorkflowConfig{
	Models:        ModelLadder{Start: "factory/small", Stronger: "factory/big"},
	MaxSessions:   3,
	WallClockCap:  20 * time.Minute,
	PolicyVersion: 7,
	StrongerAfter: 1,
	Stages:        testStages(),
}

func (p aliasPrices) Price(_ context.Context, alias string) (policy.Price, error) {
	if price, ok := p[alias]; ok {
		return price, nil
	}
	return policy.Price{}, fmt.Errorf("LiteLLM has no model %q", alias)
}

func (p *askedPrices) Price(_ context.Context, alias string) (policy.Price, error) {
	p.aliases = append(p.aliases, alias)
	return p.price, nil
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

// staleRig is one sweep's world: its cards, the workflows it signals and
// the timelines it reads.
type staleRig struct {
	store   *fakeStore
	wf      *fakeWorkflows
	objects *fakeObjectStore
}

func (s *fakeStore) EnterQueue(ctx context.Context, project, taskID string) (QueueSpot, error) {
	i := slices.IndexFunc(s.queue, func(e queueEntry) bool { return e.task == taskID })
	spot := QueueSpot{New: i < 0}
	if i < 0 {
		s.queue = append(s.queue, queueEntry{project, taskID, time.Now()})
		i = len(s.queue) - 1
	}
	e := s.queue[i]
	spot.EnteredAt = e.at
	for _, o := range s.queue[:i] {
		if o.project == e.project {
			spot.Ahead++
		}
	}
	return spot, nil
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

// onScreen answers Screen with res.
func (g *gateHarness) onScreen(res ScreenResult) {
	g.env.OnActivity(ActivityScreen, mock.Anything, "t1").Return(
		func(ctx context.Context, taskID string) (ScreenResult, error) {
			g.screened++
			return res, nil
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

// face puts a face of ask case caseID of card taskID into the fake as the
// events writer leaves it: the case (at the human, its reason the stop's
// words), a face step carrying comment, and the question_asked row that
// names the case.
func (s *fakeStore) face(taskID string, caseID int64, kind CaseKind, comment int64, body string, at time.Time, choices ...string) {
	i := slices.IndexFunc(s.cases, func(c Case) bool { return c.ID == caseID })
	if i < 0 {
		facts := map[string]any{"reason": body, "face": body}
		if len(choices) > 0 {
			facts["choices"] = choices
		}
		s.cases = append(s.cases, Case{ID: caseID, TaskID: taskID, Kind: kind, Status: CaseAtHuman, OpenedAt: at, Problem: EscalationQuestion(body), Facts: facts})
		i = len(s.cases) - 1
	}
	s.events = append(s.events, Event{TaskID: taskID, Kind: EventQuestionAsked, At: at,
		Detail: map[string]any{"case_id": caseID, "comment": comment, "question": EscalationQuestion(body)}})
	if err := s.faced(caseID, s.events[len(s.events)-1]); err != nil {
		panic(err)
	}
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

func (p stubPrices) Price(context.Context, string) (policy.Price, error) { return p.price, p.err }

func (f *prForgejo) srv(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(firstPage(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		p := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/api/v1/repos/sf/repo"),
			"/api/v1/repos/factory-agent/repo"), "/api/v1/repos/demo-app/demo-app"), "/api/v1/repos/factory-agent/demo-app"), "/api/v1/repos/factory-projects/repo"), "/api/v1/repos/sf/code"),
			"/api/v1/repos/factory-agent/linkshort")
		switch {
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/raw/"):
			repo, file, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/repos/"), "/raw/")
			body, ok := f.raw[repo+"@"+r.URL.Query().Get("ref")+":"+file]
			if !ok {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, body)
		case r.Method == "GET" && r.URL.Path == "/api/v1/users/factory-agent/tokens":
			io.WriteString(w, `[]`)
		case r.Method == "GET" && strings.HasPrefix(p, "/git/trees/"):
			sha, ok := f.forgejo[strings.TrimPrefix(p, "/git/trees/")]
			if !ok {
				sha = "f0"
			}
			tree := []map[string]string{{"path": "Makefile", "sha": "m"}}
			if sha != "" {
				tree = append(tree, map[string]string{"path": ".forgejo", "sha": sha})
			}
			if sha, ok := f.github[strings.TrimPrefix(p, "/git/trees/")]; ok {
				tree = append(tree, map[string]string{"path": ".github", "sha": sha})
			}
			if sha, ok := f.upper[strings.TrimPrefix(p, "/git/trees/")]; ok {
				tree = append(tree, map[string]string{"path": ".FORGEJO", "sha": sha})
			}
			json.NewEncoder(w).Encode(map[string]any{"truncated": false, "total_count": len(tree), "tree": tree})
		case r.Method == "GET" && strings.HasPrefix(p, "/git/commits/"):
			sha := strings.TrimPrefix(p, "/git/commits/")
			var parents []string
			if listed, ok := f.parents[sha]; ok {
				parents = listed
			} else if sha != "base" {
				parents = []string{"base"}
			}
			list := []map[string]string{}
			for _, parent := range parents {
				list = append(list, map[string]string{"sha": parent})
			}
			json.NewEncoder(w).Encode(map[string]any{"parents": list, "files": []map[string]string{{"filename": "main.go"}},
				"commit": map[string]any{"committer": map[string]string{"email": cmp.Or(f.committers[sha], "factory-agent@factory.local")}}})
		case r.Method == "GET" && strings.HasPrefix(p, "/pulls/main/"):
			head := strings.TrimPrefix(p, "/pulls/main/")
			if body, ok := f.byHead[head]; ok {
				io.WriteString(w, body)
				return
			}
			for _, pr := range f.open {
				h := pr["head"].(map[string]any)
				if h["repo"].(map[string]any)["full_name"].(string)+":"+h["ref"].(string) == head {
					json.NewEncoder(w).Encode(pr)
					return
				}
			}
			http.NotFound(w, r)
		case r.Method == "GET" && strings.HasSuffix(p, "/files"):
			var n int64
			fmt.Sscanf(p, "/pulls/%d/files", &n)
			io.WriteString(w, `[{"filename":"k8s/factoryd.yaml"}]`)
		case r.Method == "GET" && strings.HasSuffix(p, ".diff"):
			io.WriteString(w, "diff --git a/k8s/factoryd.yaml b/k8s/factoryd.yaml\n--- a/k8s/factoryd.yaml\n+++ b/k8s/factoryd.yaml\n@@ -1 +1 @@\n-a\n+b\n")
		case r.Method == "GET" && strings.HasPrefix(p, "/pulls/"):
			if f.pullsDown {
				http.Error(w, "forgejo down", http.StatusInternalServerError)
				return
			}
			var n int64
			fmt.Sscanf(p, "/pulls/%d", &n)
			if body, ok := f.pulls[n]; ok {
				io.WriteString(w, body)
			} else {
				http.NotFound(w, r)
			}
		case strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/dependencies"):
			if f.depsDown {
				http.Error(w, "forgejo down", http.StatusInternalServerError)
				return
			}
			var n int64
			fmt.Sscanf(p, "/issues/%d/dependencies", &n)
			if r.Method == "GET" {
				list := []map[string]int64{}
				for _, d := range f.deps[n] {
					list = append(list, map[string]int64{"number": d})
				}
				json.NewEncoder(w).Encode(list)
				return
			}
			var body struct{ Index int64 }
			json.NewDecoder(r.Body).Decode(&body)
			if f.deps == nil {
				f.deps = map[int64][]int64{}
			}
			f.deps[n] = slices.DeleteFunc(f.deps[n], func(d int64) bool { return d == body.Index })
			if r.Method == "POST" {
				f.deps[n] = append(f.deps[n], body.Index)
				w.WriteHeader(http.StatusCreated)
			}
			io.WriteString(w, `{}`)
		case r.Method == "GET" && strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/timeline") && f.noCloser:
			io.WriteString(w, `[]`)
		case r.Method == "GET" && strings.HasPrefix(p, "/issues/") && strings.HasSuffix(p, "/timeline"):
			fmt.Fprintf(w, `[{"type":"close","user":{"login":%q}}]`, cmp.Or(f.closer, "sebastian"))
		case r.Method == "GET" && strings.HasPrefix(p, "/issues/") && !strings.HasSuffix(p, "/labels") && !strings.HasSuffix(p, "/comments"):
			state := "open"
			if f.issueOff && f.openReads == 0 {
				state = "closed"
			}
			f.openReads = max(f.openReads-1, 0)
			if f.issueStates != nil {
				var n int64
				fmt.Sscanf(p, "/issues/%d", &n)
				state = cmp.Or(f.issueStates[n], "open")
			}
			fmt.Fprintf(w, `{"state":%q}`, state)
		case r.Method == "PATCH" && strings.HasPrefix(p, "/issues/"):
			var n int64
			fmt.Sscanf(p, "/issues/%d", &n)
			var body struct{ State string }
			json.NewDecoder(r.Body).Decode(&body)
			if body.State == "open" {
				f.reopened, f.issueOff = append(f.reopened, n), false
			} else if f.issueStuck {
				http.Error(w, "forgejo down", http.StatusInternalServerError)
				return
			} else {
				f.issuesClosed, f.issueOff = append(f.issuesClosed, n), true
			}
			if f.issueStates != nil {
				f.issueStates[n] = body.State
			}
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{}`)
		case r.Method == "PATCH" && strings.HasPrefix(p, "/pulls/"):
			if f.refuse {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if f.closeFail > 0 {
				f.closeFail--
				http.Error(w, "forgejo down", http.StatusInternalServerError)
				return
			}
			var n int64
			fmt.Sscanf(p, "/pulls/%d", &n)
			f.closed = append(f.closed, n)
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{}`)
		case r.Method == "GET" && p == "/pulls":
			json.NewEncoder(w).Encode(f.open)
		case r.Method == "GET" && p == "/branches":
			list := []map[string]string{}
			for _, name := range f.branches {
				list = append(list, map[string]string{"name": name})
			}
			json.NewEncoder(w).Encode(list)
		case r.Method == "GET" && strings.HasPrefix(p, "/branches/"):
			if f.branchGone {
				http.NotFound(w, r)
				return
			}
			head := f.head
			if p == "/branches/main" && f.mainHead != "" {
				head = f.mainHead
			}
			json.NewEncoder(w).Encode(map[string]any{"commit": map[string]string{"id": head}})
		case r.Method == "GET" && strings.HasPrefix(p, "/compare/main..."):
			// main holds every commit of the fork
			io.WriteString(w, `{"total_commits":0,"commits":[]}`)
		case r.Method == "GET" && p == "/commits":
			io.WriteString(w, `[]`)
		case r.Method == "POST" && p == "/contents":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			f.contents, f.contentAuths = append(f.contents, body), append(f.contentAuths, r.Header.Get("Authorization"))
			f.head += "e"
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(map[string]any{"commit": map[string]string{"sha": f.head}})
		case r.Method == "DELETE" && strings.HasPrefix(p, "/branches/"):
			if f.refuse {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if f.branchGone {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			f.deleted = append(f.deleted, strings.Replace(strings.TrimPrefix(r.URL.Path, "/api/v1/repos/"), "/branches/", " ", 1))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "POST" && strings.HasPrefix(p, "/statuses/"):
			body, _ := io.ReadAll(r.Body)
			f.statusPosts = append(f.statusPosts, strings.TrimPrefix(p, "/statuses/")+" "+string(body))
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("{}"))
		case r.Method == "POST" && p == "/pulls":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			f.created = append(f.created, body)
			headOwner, headRef, _ := strings.Cut(body["head"].(string), ":")
			pr := map[string]any{"number": 12, "html_url": "https://git.example/sf/repo/pulls/12",
				"head": map[string]any{"ref": headRef, "repo": map[string]any{"full_name": headOwner + "/repo"}}}
			f.open = append(f.open, pr)
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(pr)
		case r.Method == "GET" && p == "/actions/tasks":
			if r.Header.Get("Authorization") != "token "+cmp.Or(f.tasksAuth, "registrar-tok") {
				t.Errorf("actions/tasks auth %q", r.Header.Get("Authorization"))
			}
			body := `{"workflow_runs":[],"total_count":0}`
			if r.URL.Query().Get("page") == "1" && f.tasks != "" {
				b, err := os.ReadFile("testdata/" + f.tasks)
				if err != nil {
					t.Error(err)
				}
				body = string(b)
			}
			io.WriteString(w, body)
		case r.Method == "GET" && p == "/actions/runs" && f.runsBody != "":
			http.Error(w, f.runsBody, http.StatusInternalServerError)
		case r.Method == "GET" && p == "/actions/runs":
			list := []ActionRun{}
			for _, run := range f.runs {
				if strconv.FormatInt(run.Index, 10) == r.URL.Query().Get("run_number") {
					list = append(list, run)
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"workflow_runs": list})
		case r.Method == "GET" && strings.HasPrefix(p, "/actions/runs/") && strings.HasSuffix(p, "/jobs"):
			id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(p, "/actions/runs/"), "/jobs"), 10, 64)
			if jobs, ok := f.runJobs[id]; ok {
				json.NewEncoder(w).Encode(jobs)
				return
			}
			json.NewEncoder(w).Encode(f.jobLists[min(f.jobGets, len(f.jobLists)-1)])
			f.jobGets++
		case r.Method == "GET" && strings.HasPrefix(p, "/actions/jobs/") && !strings.Contains(strings.TrimPrefix(p, "/actions/jobs/"), "/"):
			id, _ := strconv.ParseInt(strings.TrimPrefix(p, "/actions/jobs/"), 10, 64)
			steps, ok := f.jobSteps[id]
			if !ok {
				http.NotFound(w, r)
				return
			}
			json.NewEncoder(w).Encode(steps)
		case r.Method == "GET" && strings.HasPrefix(p, "/actions/jobs/") && strings.HasSuffix(p, "/logs") && r.URL.Query().Has("step"):
			key := strings.TrimSuffix(strings.TrimPrefix(p, "/actions/jobs/"), "/logs") + "/" + r.URL.Query().Get("attempt") + "/" + r.URL.Query().Get("step")
			f.logGets = append(f.logGets, key)
			body := f.stepLogs[key]
			if n, err := strconv.Atoi(strings.TrimPrefix(r.Header.Get("Range"), "bytes=-")); err == nil && n < len(body) {
				body = body[len(body)-n:]
			}
			io.WriteString(w, body)
		case r.Method == "GET" && strings.HasPrefix(p, "/actions/jobs/") && strings.HasSuffix(p, "/logs"):
			if r.Header.Get("Range") == "" && !f.wholeLogs {
				t.Error("job log read without a Range")
			}
			key := strings.TrimSuffix(strings.TrimPrefix(p, "/actions/jobs/"), "/logs") + "/" + r.URL.Query().Get("attempt")
			f.logGets = append(f.logGets, key)
			if lead, ok := f.logStall[key]; ok {
				io.WriteString(w, lead)
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				return
			}
			if code := f.logStatus[key]; code != 0 {
				w.WriteHeader(code)
				return
			}
			body := f.jobLogs[key]
			if n, err := strconv.Atoi(strings.TrimPrefix(r.Header.Get("Range"), "bytes=-")); err == nil && n < len(body) {
				body = body[len(body)-n:]
			}
			io.WriteString(w, body)
		case r.Method == "POST" && strings.HasPrefix(p, "/actions/jobs/") && strings.HasSuffix(p, "/rerun"):
			id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(p, "/actions/jobs/"), "/rerun"), 10, 64)
			f.reruns = append(f.reruns, id)
			if f.rerunCode != 0 {
				http.Error(w, f.rerunBody, f.rerunCode)
				return
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == "POST" && p == "/user/login" && f.sessionLog != "":
			http.Redirect(w, r, "/", http.StatusSeeOther)
		case r.Method == "GET" && r.URL.Path == "/" && f.sessionLog != "":
		case r.Method == "GET" && f.sessionLog != "" && strings.HasPrefix(r.URL.Path, "/sf/repo/actions/runs/"):
			if strings.HasSuffix(r.URL.Path, "/logs") {
				io.WriteString(w, f.sessionLog)
			}
		case r.Method == "POST" && p == "/user/login",
			r.Method == "GET" && strings.Contains(p, "/actions/runs/"):
			// No session/log route modeled here: JobLog fails cleanly on the
			// 404, so a failed status's finding carries no tail through this
			// fake (checksResult's own tests cover the tail itself).
			http.NotFound(w, r)
		case r.Method == "GET" && strings.HasPrefix(p, "/commits/"):
			sha := strings.TrimSuffix(strings.TrimPrefix(p, "/commits/"), "/status")
			if listed, ok := f.statusesBySHA[sha]; ok {
				if f.pollsBySHA == nil {
					f.pollsBySHA = map[string]int{}
				}
				body := listed[min(f.pollsBySHA[sha], len(listed)-1)]
				f.pollsBySHA[sha]++
				io.WriteString(w, body)
				return
			}
			body := f.statuses[min(f.polls, len(f.statuses)-1)]
			f.polls++
			io.WriteString(w, body)
		case r.Method == "GET" && strings.HasSuffix(p, "/comments"):
			out := []map[string]string{}
			for _, c := range f.comments {
				out = append(out, map[string]string{"body": c})
			}
			json.NewEncoder(w).Encode(out)
		case r.Method == "POST" && strings.HasSuffix(p, "/comments"):
			var body struct{ Body string }
			json.NewDecoder(r.Body).Decode(&body)
			f.comments = append(f.comments, body.Body)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"id":%d}`, 700+len(f.comments))
		case r.Method == "GET" && strings.HasSuffix(p, "/labels"):
			var n int64
			fmt.Sscanf(p, "/issues/%d/labels", &n)
			out := []map[string]string{}
			for _, l := range f.labels[n] {
				out = append(out, map[string]string{"name": l})
			}
			json.NewEncoder(w).Encode(out)
		case r.Method == "PUT" && strings.HasSuffix(p, "/labels"):
			if f.labelFail > 0 {
				f.labelFail--
				http.Error(w, "forgejo down", cmp.Or(f.labelStatus, http.StatusInternalServerError))
				return
			}
			var n int64
			fmt.Sscanf(p, "/issues/%d/labels", &n)
			var body struct{ Labels []string }
			json.NewDecoder(r.Body).Decode(&body)
			if f.labels == nil {
				f.labels = map[int64][]string{}
			}
			f.labels[n] = body.Labels
			io.WriteString(w, `[]`)
		default:
			t.Errorf("unexpected forgejo call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotImplemented)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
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

// onChecks answers h's CapResume checks by the run's script and records
// them; a turn's check ends the wait.
// onChecks answers h's CapResume checks by the run's script and records
// them; a turn's check ends the wait.
func (run *capRun) onChecks(h *workflowHarness) {
	verdict := func(now time.Time) CapResumed {
		if run.verdict != nil {
			return run.verdict(now)
		}
		if run.funded.IsZero() || now.Before(run.funded) {
			return CapResumed{}
		}
		return CapResumed{Resume: true, Why: run.why, Moments: run.said}
	}
	h.env.OnActivity(ActivityCapResume, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, in CapCheck) (CapResumed, error) {
			now := h.env.Now()
			run.inputs = append(run.inputs, in)
			switch {
			case in.Turned:
				run.turns = append(run.turns, now)
				return CapResumed{Resume: true}, nil
			case !in.RefusedAt.IsZero():
				run.asks = append(run.asks, now)
			default:
				run.checks = append(run.checks, now)
			}
			return verdict(now), nil
		}).AfterFn(func() time.Duration { return run.takes })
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

func (r *recordingBackend) srv(t *testing.T) (forgejo, litellm string) {
	t.Helper()
	fj := httptest.NewServer(firstPage(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.forgejoCalls = append(r.forgejoCalls, req.Method+" "+req.URL.Path)
		status := r.forgejoStatus
		tokens := r.forgejoTokens
		r.mu.Unlock()
		if tokens == "" {
			tokens = `[{"id":77,"name":"task-t1"},{"id":78,"name":"other"},{"id":79,"name":"task-t1-base"}]`
		}
		if req.Method == "GET" {
			io.WriteString(w, tokens)
			return
		}
		w.WriteHeader(status)
	}))
	ll := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.litellmCalls = append(r.litellmCalls, req.Method+" "+req.URL.Path)
		status := r.litellmStatus
		r.mu.Unlock()
		if req.URL.Path == "/key/list" {
			io.WriteString(w, `{"keys":[{"token":"h-t1","blocked":null,"metadata":{"task_id":"t1"}}],"total_count":1,"current_page":1,"total_pages":1}`)
			return
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(fj.Close)
	t.Cleanup(ll.Close)
	return fj.URL, ll.URL
}

func (r activityRegistry) RegisterActivityWithOptions(fn any, o activity.RegisterOptions) {
	r[o.Name] = reflect.TypeOf(fn)
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// guardLine is the class line of a session the node's memory guard killed.
const guardLine = "Your previous session did not fail on its own. The node's memory guard killed its pod on sf-2 at 14:02 UTC. " +
	"Work it did not push is lost. That session does not count against the card."

// notStartedSession is a session whose pod never left Pending, as
// sessionResult ends it.
func notStartedSession(session string) SessionResult {
	why := podPendingWhy(session)
	return SessionResult{Outcome: OutcomeNotStarted, SessionID: session, Summary: why,
		Findings: []string{"previous session ended without a pushed commit: " + why}}
}

// shiftIDs adds two to every event id, event reference and numeric command
// id in m that lies after event number after.
func shiftIDs(m protoreflect.Message, after int64) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		name := string(fd.Name())
		switch {
		case fd.Kind() == protoreflect.Int64Kind && !fd.IsList() && (name == "event_id" || strings.HasSuffix(name, "_event_id")):
			if v.Int() > after {
				m.Set(fd, protoreflect.ValueOfInt64(v.Int()+2))
			}
		case fd.Kind() == protoreflect.StringKind && !fd.IsList() && (name == "activity_id" || name == "timer_id"):
			if n, err := strconv.ParseInt(v.String(), 10, 64); err == nil && n > after {
				m.Set(fd, protoreflect.ValueOfString(strconv.FormatInt(n+2, 10)))
			}
		case fd.Kind() == protoreflect.MessageKind && !fd.IsList() && !fd.IsMap():
			shiftIDs(v.Message(), after)
		}
		return true
	})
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

func (s *fakeStore) LeaveQueue(ctx context.Context, taskID string) (string, bool, error) {
	i := slices.IndexFunc(s.queue, func(e queueEntry) bool { return e.task == taskID })
	if i < 0 {
		return "", false, nil
	}
	project := s.queue[i].project
	s.queue = slices.Delete(s.queue, i, i+1)
	return project, true, nil
}

func (s *fakeStore) MergeQueuePlaces(ctx context.Context) (map[string]QueuePlace, error) {
	out := map[string]QueuePlace{}
	heads := map[string]string{}
	ahead := map[string]int{}
	for _, e := range s.queue {
		p, paused := s.pauses[e.project]
		isPause := paused && (e.task == p.FixTask || e.task == p.RevertTask)
		head, ok := heads[e.project]
		if !ok {
			head = e.task
			if paused {
				head = cmp.Or(p.FixTask, p.RevertTask)
				queued := func(id string) bool {
					return id != "" && slices.ContainsFunc(s.queue, func(q queueEntry) bool { return q.task == id })
				}
				if !queued(p.FixTask) && queued(p.RevertTask) {
					head = p.RevertTask
				}
			}
			heads[e.project] = head
			if paused {
				ahead[e.project] = 1
			}
		}
		n := ahead[e.project]
		if isPause {
			n = 0
		} else {
			ahead[e.project]++
		}
		out[e.task] = QueuePlace{Ahead: n, HeadTask: head, HeadIssue: s.tasks[head].IssueNumber}
	}
	return out, nil
}

func (s *fakeStore) QueueHead(ctx context.Context, project string) (string, bool, error) {
	for _, e := range s.queue {
		if e.project == project {
			return e.task, true, nil
		}
	}
	return "", false, nil
}

func (s *fakeStore) WaitingQueueHeads(ctx context.Context) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, e := range s.queue {
		if !seen[e.project] && s.tasks[e.task].Gate == GateMergeQueue {
			out = append(out, e.task)
		}
		seen[e.project] = true
	}
	return out, nil
}
