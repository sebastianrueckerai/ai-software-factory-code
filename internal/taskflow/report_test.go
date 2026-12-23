package taskflow_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// cutProver is a prover run whose only session was cut at its output limit
// with none of the plan's five proofs stored.
var cutProver = activityio.ReportResult{Unproved: &activityio.Unproved{
	Why:  "its last model step to end was cut at its output limit (finish reason length) after 65535 output tokens, 65535 of them reasoning; then no last message",
	Owed: 5}}

// proverRig is the rig of a plan's prover, a report task of class prover:
// RunReport answers results in order, the last repeating, and runs records
// the answers each run got.
func proverRig(t *testing.T, runs *[][]string, results ...activityio.ReportResult) *rig {
	h := newRig(t, func(h *rig) {
		h.taskCfg = &activityio.TaskConfig{Process: "spec", Track: policy.TrackDirect, Class: policy.ClassProver, Session: policy.SessionReport, SupervisorTimeout: 30 * time.Minute}
	})
	h.env.OnActivity(stepnames.ActivityRunReport, mock.Anything, "t1", mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, _, _ string, _ int64, answers []string, _ bool) (activityio.ReportResult, error) {
			*runs = append(*runs, answers)
			return results[min(len(*runs), len(results))-1], nil
		})
	return h
}

// A prover run that leaves the plan's proofs owed asks on a case of its
// own, naming the proofs not stored, what that leaves the gate and how
// the run ended, and the task waits on it.
func TestAProverRunThatLeavesTheProofsOwedAsksOnACase(t *testing.T) {
	var runs [][]string
	h := proverRig(t, &runs, cutProver)
	h.runLoose()
	if len(h.finals) != 0 {
		t.Fatalf("Finish calls = %v, want none: the task waits on its case", h.finals)
	}
	const want = "The prover's run ended with 5 of the plan's 5 proofs not stored.\n" +
		"Once the prover ends, the criteria gate holds each criterion without a stored proof unmet.\n" +
		"How the run ended: its last model step to end was cut at its output limit (finish reason length) after 65535 output tokens, 65535 of them reasoning; then no last message. Answer to run the prover again."
	if len(h.asks) != 1 || h.asks[0] != want {
		t.Fatalf("asks = %q, want one:\n%s", h.asks, want)
	}
	if k := h.tripInputs[0].Kind; k != casekinds.CaseOther {
		t.Fatalf("case kind = %q, want other", k)
	}
	if len(runs) != 1 {
		t.Fatalf("prover runs = %d, want 1", len(runs))
	}
}

// The case's continue runs the prover again with its note as the run's
// guidance, and a run that files ends the task done.
func TestAnAnswerToTheProversCaseRunsItAgain(t *testing.T) {
	var runs [][]string
	h := proverRig(t, &runs, cutProver, activityio.ReportResult{})
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(stepnames.SignalCaseResolved, activityio.TaskSignal{Author: "factory-chat", At: h.env.Now(),
			Case: &activityio.CaseSignal{CaseID: 701, Rung: 2, By: "factory-chat",
				Res: cases.Resolution{Action: cases.ActContinue, Note: "file after each two tests; keep each thought short"}}})
	}, 30*time.Minute)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q, want done", final)
	}
	if want := [][2]string{{"done", "report kept on the task, no issue comment"}}; !reflect.DeepEqual(h.finals, want) {
		t.Fatalf("Finish calls = %v, want %v", h.finals, want)
	}
	if len(runs) != 2 || len(runs[0]) != 0 || len(runs[1]) != 1 || !strings.HasSuffix(runs[1][0], ": file after each two tests; keep each thought short") {
		t.Fatalf("the runs' answers = %q, want none, then the case's note", runs)
	}
}

// The case's close ends the prover closed, its reason naming the proofs it
// leaves unstored, and runs it no more.
func TestTheCloseOfTheProversCaseEndsItWithTheProofsOwed(t *testing.T) {
	var runs [][]string
	h := proverRig(t, &runs, cutProver)
	// Act's close of a card with no issue: the issue_closed signal, then the
	// case's resolution
	h.signalAfter(30*time.Minute, stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "sebastian"})
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(stepnames.SignalCaseResolved, activityio.TaskSignal{Author: "sebastian", At: h.env.Now(),
			Case: &activityio.CaseSignal{CaseID: 701, Rung: 3, By: "sebastian", Res: cases.Resolution{Action: cases.ActClose}}})
	}, 31*time.Minute)
	if final := h.run(); final != "closed" {
		t.Fatalf("final = %q, want closed", final)
	}
	if want := [][2]string{{"closed", "issue closed without merge; the prover ended with 5 of the plan's 5 proofs not stored"}}; !reflect.DeepEqual(h.finals, want) {
		t.Fatalf("Finish calls = %v, want %v", h.finals, want)
	}
	if len(runs) != 1 {
		t.Fatalf("prover runs = %d, want 1", len(runs))
	}
}

// A run from before the prover's case, whose history holds no marker of
// it, finishes done on an Unproved run and opens no case, as it did.
func TestARunFromBeforeTheProversCaseFinishesAsItDid(t *testing.T) {
	var runs [][]string
	h := proverRig(t, &runs, cutProver)
	h.env.OnGetVersion("prover-unproved", workflow.DefaultVersion, 1).Return(workflow.DefaultVersion)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q, want done", final)
	}
	if want := [][2]string{{"done", "report kept on the task, no issue comment"}}; !reflect.DeepEqual(h.finals, want) || len(h.asks) != 0 || len(runs) != 1 {
		t.Fatalf("Finish calls = %v, asks %q, runs %d; want %v, no ask, one run", h.finals, h.asks, len(runs), want)
	}
}

// A prover whose own escalate ended its run asks as a coding agent does:
// the agent's question, its facts and its choices on an agent's
// escalation, with the plan's proofs owed.
func TestAProversEscalationAsksWithItsQuestionAndChoices(t *testing.T) {
	var runs [][]string
	asked := &casekinds.AskFacts{Question: "Hold-out label_round_trip expects a label with a double quote to round-trip; main's Parse refuses one. Which holds?",
		Why: "the board model on main refuses a double quote in any label", Recommendation: "drop the hold-out", Choice: 2}
	h := proverRig(t, &runs, activityio.ReportResult{Unproved: &activityio.Unproved{Why: "The agent asks: " + asked.Question, Owed: 15, Stored: 0,
		Asked: asked, Choices: []string{"Prove it as written", "Drop the hold-out"}}})
	h.runLoose()
	if len(h.finals) != 0 || len(h.tripInputs) != 1 {
		t.Fatalf("Finish calls = %v, trips %d, want none and one", h.finals, len(h.tripInputs))
	}
	in := h.tripInputs[0]
	const want = "The agent asks: Hold-out label_round_trip expects a label with a double quote to round-trip; main's Parse refuses one. Which holds?\n\n" +
		"The prover's run ended with 15 of the plan's 15 proofs not stored."
	if in.Reason != want || in.Kind != casekinds.CaseAgentEscalate || !reflect.DeepEqual(in.Choices, []string{"Prove it as written", "Drop the hold-out"}) ||
		in.Asked == nil || in.Asked.Question != asked.Question || in.Asked.Recommendation != asked.Recommendation || in.Asked.Choice != 2 {
		t.Fatalf("trip = %q %s %q %+v, want %q agent_escalate, the two choices and the asked facts", in.Reason, in.Kind, in.Choices, in.Asked, want)
	}
}

// A prover that asked once its filing stood asks with its question and
// the plan's proofs stored, and the case's close ends it with them stored.
func TestAProverThatAskedWithItsProofsStoredSaysSo(t *testing.T) {
	var runs [][]string
	asked := &casekinds.AskFacts{Question: "Hold-out key_log expects three log rows; main's store logs one per key. Which holds?", Choice: 2}
	h := proverRig(t, &runs, activityio.ReportResult{Unproved: &activityio.Unproved{Why: "The agent asks: " + asked.Question, Owed: 5, Stored: 5,
		Asked: asked, Choices: []string{"Prove it as written", "Drop the hold-out"}}})
	h.signalAfter(30*time.Minute, stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "sebastian"})
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(stepnames.SignalCaseResolved, activityio.TaskSignal{Author: "sebastian", At: h.env.Now(),
			Case: &activityio.CaseSignal{CaseID: 701, Rung: 3, By: "sebastian", Res: cases.Resolution{Action: cases.ActClose}}})
	}, 31*time.Minute)
	if final := h.run(); final != "closed" {
		t.Fatalf("final = %q, want closed", final)
	}
	const want = "The agent asks: Hold-out key_log expects three log rows; main's store logs one per key. Which holds?\n\nThe plan's 5 proofs are stored."
	if len(h.tripInputs) != 1 || h.tripInputs[0].Reason != want || h.tripInputs[0].Kind != casekinds.CaseAgentEscalate {
		t.Fatalf("trips %+v, want one agent_escalate reading %q", h.tripInputs, want)
	}
	if end := [][2]string{{"closed", "issue closed without merge; the prover ended with the plan's 5 proofs stored"}}; !reflect.DeepEqual(h.finals, end) {
		t.Fatalf("Finish calls = %v, want %v", h.finals, end)
	}
}

// filedRuns answers RunFiledProofs with results in order, the last
// repeating, and counts its runs.
func (h *rig) filedRuns(n *int, results ...activityio.FiledRun) {
	h.env.OnActivity(stepnames.ActivityRunFiledProofs, mock.Anything, "t1", true).Return(func(context.Context, string, bool) (activityio.FiledRun, error) {
		*n++
		return results[min(*n, len(results))-1], nil
	})
}

// A prover's filing runs at main once its session has ended: a run that
// does not fit runs the prover's next session, whose filing runs again,
// and a run that fits ends the task done.
func TestAProversFilingRunsAfterItsSessionAndAMisfitRunsTheNextSession(t *testing.T) {
	var runs [][]string
	ran := 0
	h := proverRig(t, &runs, activityio.ReportResult{Filed: true})
	h.filedRuns(&ran, activityio.FiledRun{Again: true}, activityio.FiledRun{})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q, want done", final)
	}
	if len(runs) != 2 || ran != 2 || len(h.asks) != 0 {
		t.Fatalf("sessions %d, filing runs %d, asks %q; want 2, 2, none", len(runs), ran, h.asks)
	}
	if h.rooms != 4 {
		t.Fatalf("waits for room = %d, want 4: one before each session and each filing run", h.rooms)
	}
}

// A filing run whose room was gone when it started waits for room again
// and runs, and the lost room counts no run that ran no test.
func TestAFilingRunThatLostItsRoomWaitsForRoomAgain(t *testing.T) {
	var runs [][]string
	lost := 0
	h := proverRig(t, &runs, activityio.ReportResult{Filed: true})
	h.env.OnActivity(stepnames.ActivityRunFiledProofs, mock.Anything, "t1", true).Return(func(context.Context, string, bool) (activityio.FiledRun, error) {
		if lost++; lost == 1 {
			return activityio.FiledRun{}, temporal.NewNonRetryableApplicationError("waits for a node: no node has 4Gi of memory free", sessionfacts.ErrRoomLost, nil)
		}
		return activityio.FiledRun{}, nil
	})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q, want done", final)
	}
	if lost != 2 || h.rooms != 3 || len(runs) != 1 || len(h.asks) != 0 {
		t.Fatalf("filing runs %d, waits for room %d, sessions %d, asks %q; want 2, 3, 1 and none", lost, h.rooms, len(runs), h.asks)
	}
}

// A filing run that ran no test counts toward the three in a row only
// while no run between ran: a run that found something resets the count.
func TestAFilingRunThatRanResetsTheRunsThatRanNoTest(t *testing.T) {
	var runs [][]string
	ran := 0
	const why = "the runner pod ran no test (start failed: image pull)"
	h := proverRig(t, &runs, activityio.ReportResult{Filed: true})
	h.filedRuns(&ran, activityio.FiledRun{NotStarted: why}, activityio.FiledRun{Again: true}, activityio.FiledRun{NotStarted: why}, activityio.FiledRun{NotStarted: why}, activityio.FiledRun{})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q, want done", final)
	}
	if len(h.asks) != 0 || len(runs) != 2 || ran != 5 {
		t.Fatalf("asks %q, sessions %d, filing runs %d; want none, 2 and 5", h.asks, len(runs), ran)
	}
}

// A report session whose pod never started counts toward the three in a
// row only while no session between started.
func TestAReportSessionThatStartedResetsTheSessionsThatDidNot(t *testing.T) {
	var runs [][]string
	ran := 0
	never := activityio.ReportResult{NotStarted: "the pod waited 10m0s to start and did not start"}
	h := proverRig(t, &runs, never, never, activityio.ReportResult{Filed: true}, never, activityio.ReportResult{Filed: true})
	h.filedRuns(&ran, activityio.FiledRun{Again: true}, activityio.FiledRun{})
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q, want done", final)
	}
	if len(h.asks) != 0 || len(runs) != 5 || ran != 2 {
		t.Fatalf("asks %q, sessions %d, filing runs %d; want none, 5 and 2", h.asks, len(runs), ran)
	}
}

// A filing's run that ran no test runs again at once, no session between,
// and the third in a row asks a human, whose answer runs it again.
func TestAFilingsRunThatRanNoTestRunsAgainAndAsksAtTheThird(t *testing.T) {
	var runs [][]string
	ran := 0
	const why = "the runner pod waited 10m0s to start and did not start: Unschedulable: 0/2 nodes are available: 2 Insufficient memory."
	h := proverRig(t, &runs, activityio.ReportResult{Filed: true})
	h.filedRuns(&ran, activityio.FiledRun{NotStarted: why}, activityio.FiledRun{NotStarted: why}, activityio.FiledRun{NotStarted: why}, activityio.FiledRun{})
	h.env.RegisterDelayedCallback(func() {
		h.env.SignalWorkflow(stepnames.SignalCaseResolved, activityio.TaskSignal{Author: "sebastian", At: h.env.Now(),
			Case: &activityio.CaseSignal{CaseID: 701, Rung: 3, By: "sebastian", Res: cases.Resolution{Action: cases.ActResume}}})
	}, 30*time.Minute)
	if final := h.run(); final != "done" {
		t.Fatalf("final = %q, want done", final)
	}
	const want = "The run of the prover's filed tests at main ran no test 3 times in a row. Rung 0 runs the tests again once a session of any card starts. " +
		"No agent can free a node or a registry, so a rung hands this to a human, who frees what its runner pod waits on (a node's cpu, " +
		"memory or ephemeral storage, or the registry of its image) and answers to run the tests again. The last try: " + why
	if len(h.asks) != 1 || h.asks[0] != want || h.tripInputs[0].Kind != casekinds.CasePodNeverStarted {
		t.Fatalf("asks = %q, want one:\n%s", h.asks, want)
	}
	if len(runs) != 1 || ran != 4 {
		t.Fatalf("sessions %d, filing runs %d; want 1 and 4", len(runs), ran)
	}
}

// A run from before the run after the session, whose history holds no
// marker of it, finishes done on a Filed report, as it did.
func TestARunFromBeforeTheRunAfterTheSessionFinishesAsItDid(t *testing.T) {
	var runs [][]string
	ran := 0
	h := proverRig(t, &runs, activityio.ReportResult{Filed: true})
	h.filedRuns(&ran, activityio.FiledRun{})
	h.env.OnGetVersion("prover-after-session", workflow.DefaultVersion, 1).Return(workflow.DefaultVersion)
	if final := h.run(); final != "done" || ran != 0 {
		t.Fatalf("final = %q after %d filing runs, want done and none", final, ran)
	}
}
