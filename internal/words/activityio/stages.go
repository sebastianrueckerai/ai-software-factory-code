package activityio

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// SentBack reports whether a stage_findings step of stage, whose findings
// went to to, sent the card back to a session: a gate's to the agent, not a
// session's own or its supervisor's.
func SentBack(stage, to string) bool {
	return to == "agent" && stage != "session" && !strings.HasPrefix(stage, "supervisor:")
}

// The screening verdicts.
const (
	ScreenClear   = "clear"
	ScreenSuspect = "suspect"
)

// ScreenResult is the screening stage's verdict on the issue; Report is the
// analyzer task that read it.
type ScreenResult struct {
	Verdict string
	Reasons []string
	Report  string
	// Answer is the answer as ScreenAnswer judged it, its images'
	// descriptions included
	Answer string `json:",omitempty"`
}

// ReportResult is a report session's end: the issue comment it posted.
type ReportResult struct {
	// Refused: the provider refused the session's first call (Status 0:
	// it did not).
	Refused plans.ProviderWait
	// Capped: the gateway refused a model call of the session at a cap,
	// and it left no report.
	Capped *plans.CapRefusal `json:",omitempty"`
	// NotStarted: the session's pod never left Pending, and why.
	NotStarted string `json:",omitempty"`
	// Unproved: a prover's run ended with no filing standing while its
	// plan owes proofs.
	Unproved *Unproved `json:",omitempty"`
	// Filed: a prover's filing waits for its run at main, which runs once
	// its session has ended (FiledRun).
	Filed bool `json:",omitempty"`
}

// FiledRun is the run at main of a prover's filing after its session.
// NotStarted: no test ran, and why (the runner pod did not start, or the
// platform ended it before it reported): the run counts nothing. Again:
// the plan still owes a proof no session filed, and the prover's next
// session reads the store.
type FiledRun struct {
	NotStarted string `json:",omitempty"`
	Again      bool   `json:",omitempty"`
}

// Unproved is how a prover's run ended without the proofs its plan owes:
// why, in factoryd's words, and the plan's due proofs, Owed of them in
// all and Stored of those stored, Repairing of the unstored ones tests
// that came back to the prover after its last filing. Asked are the facts of the prover's own
// escalate that ended it, Why then its question, and Choices its choices;
// nil for a run that asked nothing.
type Unproved struct {
	Why          string
	Owed, Stored int
	Repairing    int                 `json:",omitempty"`
	Asked        *casekinds.AskFacts `json:",omitempty"`
	Choices      []string            `json:",omitempty"`
}

// ScreeningAsks opens the escalation of a suspect screening verdict.
const ScreeningAsks = "The screening finds this issue suspect: "

// StepAdjudicated records an approval's overrule of one review finding
// (roadmap 192).
const StepAdjudicated = "finding_adjudicated"

// The session cap's card holds at most maxCard bytes of
// findings, the newest, each at most MaxCardLine.
const (
	maxCard     = 8000
	MaxCardLine = gateresults.MaxReviewFinding
)

// HistoryLine is a finding as the card shows it: a session's (attempt >
// 0) by its attempt, a stage's by its round.
func HistoryLine(stage string, round, attempt int, finding string) string {
	if attempt > 0 {
		return fmt.Sprintf("%s, attempt %d: %s", stage, attempt, finding)
	}
	return fmt.Sprintf("%s, round %d: %s", stage, round, finding)
}

// PackCardLines packs lines as the card's work state: each a "- " line at
// most MaxCardLine long, the newest kept when they outgrow the card.
// leftOut counts the lines dropped off the front.
func PackCardLines(lines []string) (packed string, leftOut int) {
	for i, l := range lines {
		lines[i] = "\n- " + textutil.Truncate(l, MaxCardLine)
	}
	from, size := len(lines), 0
	for from > 0 && size+len(lines[from-1]) <= maxCard {
		from--
		size += len(lines[from])
	}
	return strings.Join(lines[from:], ""), from
}

func AppendNew(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// ChecksFailed, HeadMoved and HeadBack are why a question a gate beside
// the checks asked is withdrawn: red checks, a new head of the pull
// request, or another stage's findings or a change request, sent the head
// it was asked on back to the agent.
const (
	ChecksFailed = "the checks failed"
	HeadMoved    = "the pull request's head moved"
	HeadBack     = "the head went back to the agent"
	ToPlanner    = "the card went back to the planner"
)

// SizedRun is the answer of the sizing a run from before
// versionTrackOnce replays.
type SizedRun struct {
	ToPlan *plans.PlanSwitch
	Size   string
}
