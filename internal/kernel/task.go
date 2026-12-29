package kernel

import (
	"cmp"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/manual"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Task is a factory task row. factoryd owns these rows; the gateway reads
// budget/spend and refuses model spend unless status is running.
type Task struct {
	ID                   string
	Priority             int
	RequiredCapabilities []string
	RiskClass            string
	BudgetEUR            float64
	SpentEUR             float64 // the settled ledger sum
	HeldEUR              float64 // the holds of the calls in flight
	CeilingEUR           float64 // the most this card may be funded to, 0 for the policy's
	Status               string
	Objective            string
	// Moments are the instants Objective names, beside their UTC words
	// (Moment): a screen shows them in the reader's zone.
	Moments    Moments
	Repository string
	// Base is the branch the card starts from, where the work of the cards it
	// depends on lands (BaseBranch); "" reads as main.
	Base string
	// Integration marks the card that merges its stage's branch, its Base, into
	// main: the last card of the stage.
	Integration bool
	SHA         string
	// Kind is "agent" (an agent run, the default) or "human" (Stage 7's
	// person's card: no agent run).
	Kind string
	// IssueNumber is the Forgejo issue mirroring this task's state; 0 means
	// none is linked yet.
	IssueNumber int64
	// Source is how the task arrived, one of CardSources.
	Source string
	// PRNumber is the pull request the task's workflow opened; 0 = none yet.
	PRNumber int64
	// CarryPR is the pull request whose head a carry card's clone supplies
	// as branch pull/<n> (its issue's `carry_pr` field): the sandbox
	// holds no git credential, so the head must be in the clone before the
	// agent runs; 0 = the card carries none.
	CarryPR int64
	// RoadmapItem is the docs/roadmap.md item a pulled card builds (its
	// issue's `roadmap_item` field): no second card of the repository
	// cites it, whatever its status. 0 = the card builds none.
	RoadmapItem int
	Usage       TaskUsage
	// ReproCommand is the task's reproduction (the issue's fenced block
	// labelled repro, or the API's repro_command): GateReproduction runs it
	// against the pull request head and it must pass. Empty = none.
	ReproCommand string
	// ReproBase is a signal card's pinned reproduction base (roadmap 194):
	// the commit that was live when its alert fired, recorded at filing
	// from the deployed build's roll. GateReproduction runs the base
	// against that tree even though main has moved on; "" for every other
	// card, whose base is SHA.
	ReproBase string
	// AgentRepro is the running or last session's file_repro filing, its
	// last call standing: the command of a card an alert filed, or the
	// fault the agent fixed without reproducing it. A new session starts
	// without one (InsertSession). GateReproduction reads it.
	AgentRepro answers.ReproAnswer
	// CreatedAt is when the work was asked for: the issue's created_at, or
	// the API call (zero at CreateTask: now).
	CreatedAt  time.Time
	FinishedAt *time.Time
	// AdmittedAt is when the card took one of its project's
	// work_in_progress slots; nil while it has not started. A queued card
	// with it set holds its slot while its workflow starts, or while a
	// run that died before running restarts.
	AdmittedAt *time.Time
	// QueueReason is why admit last refused the queued card a work slot:
	// admissionWait's reason, or "work bound N of M" when the count
	// refused it. QueueSince is the first refusal with a reason of that
	// kind, the count's at any numbers. "" and nil before any refusal and
	// once the card is admitted.
	// QueueFactory says that the card waits for the factory itself, a node's room
	// the pause of a part's move or a red main, and for no agent, slot or human.
	QueueReason  string
	QueueFactory bool
	QueueSince   *time.Time
	// ResumedAt is when a card back from a wait began to wait for a
	// session slot under the work bound: queued (SetResumeWait), or at the
	// end of a case its run waited on; nil for every other card, and once
	// the card runs. Such a card holds no slot.
	ResumedAt *time.Time
	// Gate is the gate the task is in (Gate* constants) since GateSince;
	// none once it finished, and never for the human lane.
	Gate      string
	GateSince *time.Time
	// Author is who filed the task's issue and AuthorWriter whether they
	// could write the repository then: the brief and the
	// model review weigh an outside account's report as untrusted input.
	Author       string
	AuthorWriter bool
	// AgentSummary is the agent's last message of its latest pushed
	// session, its recommendation, or a report task's report.
	AgentSummary string
	// Parent is the task whose issue a report task reads and comments
	// on; "" for every other task.
	Parent string
	// ModelAlias is the alias of the task's last session's model, ""
	// before its first.
	ModelAlias string
	// RevertedAt is when the daily revert pass found the task's merged
	// work undone (RevertPass); nil while it holds.
	RevertedAt *time.Time
	// Track is how an agent card's work runs, set by whoever filed it
	// (roadmap 225): policy.TrackDirect or policy.TrackPlan; "" for a
	// human or chat task. Process is the process it follows, "" for a
	// card that runs its project's (a roll, a factory pull request) and a
	// human or chat task.
	Track, Process string
	// PlanKey is a plan's card's key in the plan (source plan).
	PlanKey string
	// PlanName is a plan's short name, the naming pass's answer once the
	// plan is filed; "" until then.
	PlanName string
	// PlanRevision is the plan revision the card's first session ran
	// against (roadmap 291); 0 while the card has not started.
	PlanRevision int
	// Rung is the model rung the card starts on (RungCheap, RungFrontier,
	// "" for the ladder's start), from its filing.
	Rung string
	// TrackOpen: the card's filer named no track. It is filed direct, and
	// the track step decides its track before its first session.
	TrackOpen bool
	// ShipsRuling is the design ruling a build card cites in its issue's
	// card block's `ships` ("C20", a design decision's C-entry of the project's
	// document repository) and ShipsClauses the clauses of the ruling's
	// screen after the card ships, 1-based in the entry's order: the
	// review gate unions the clause lists of every card citing the ruling
	// and fails a card whose screen-after clause is left to no card.
	ShipsRuling  string
	ShipsClauses []int
	// Why is the card's why line, one sentence on why it exists, and
	// Summary what it builds, changes and checks: with the title, the
	// opening paragraph of Objective, they are the brief that brief.Check
	// passes. BriefUnchecked marks a brief filed after its writer's last
	// refused try (brief.Admit), which the board shows. ChatFiled says the
	// project agent wrote the card in a human's chat, which the human
	// authors: its brief is checked as the agent's work (brief.JobOf).
	Why, Summary   string
	BriefUnchecked bool
	ChatFiled      bool
	// ToolImage is the sandbox image a tool card adds its tool to, which
	// the next ask for that image joins (OpenToolCard); "" on other cards.
	ToolImage string
	// Accent is the card's colour label (one of Accents), "" when none.
	// It never changes a state rendering and never enters a brief.
	Accent string
	// GitHubPR is the card's pull request on GitHub, from an export of
	// mode pull_requests, 0 for none; GitHubPRState is open, merged,
	// closed or "failed: <why>", "" before the export took the card.
	GitHubPR                   int64
	GitHubPRURL, GitHubPRState string
	// AlertFingerprint is the SigNoz alert that filed an alert card's
	// task (alert-precheck, roadmap 181 item 3.12); "" for every other
	// task. The pre-check reads its firing state by it.
	AlertFingerprint string
	// MergeCommit is the commit the merge queue's merge made on the base
	// (roadmap 147), "" until the card merged; the first write stands.
	MergeCommit string
	// Image is the project image the card runs on, its plan card's; "" for
	// the project's default. ImageDigest is the image, ref@sha256:..., its
	// latest sandbox ran on and ImageEgress the registries that sandbox
	// reached; "" and none before its first.
	Image, ImageDigest string
	ImageEgress        []string
	// ClosingFinal and ClosingReason are the end the card's run decided,
	// stored with its move to closing (CloseTask); "" before any.
	ClosingFinal, ClosingReason string
	// Hold is a human's hold on the card, nil when it has none.
	Hold *CardHold
}

// ClosedNoChange opens the ClosingReason of a card the check-in closed,
// because it needs no change.
const ClosedNoChange = "the check-in found nothing to change: "

// Accents are the accent colours a human may put on a card, in the order
// the console offers them. Their hues are fixed and never a status's hue
// at that status's chroma (see console.css); an accent outside this list
// is refused.
var Accents = []string{"red", "orange", "amber", "green", "teal", "blue", "violet", "pink"}

// IsAccent reports whether name is one of Accents. The console's
// set-accent action is its sole caller and refuses a colour outside the
// fixed list before it writes the row; the list never changes at runtime.
func IsAccent(name string) bool { return slices.Contains(Accents, name) }

// EnforcedSpent is the spend the caps and the floor count: the settled
// sum and the holds. Every figure a human or an agent decides on reads it.
func (t Task) EnforcedSpent() float64 { return t.SpentEUR + t.HeldEUR }

// Left is the budget the caps and the floor leave the card.
func (t Task) Left() float64 { return policy.Left(t.BudgetEUR, t.SpentEUR, t.HeldEUR) }

// Final reports whether status ends a task: done, failed or closed —
// merged does not end one, a merged card can still close. Every pass
// that weighs a status (the runner, the gates, the sweeps, the console)
// asks it; it is the FinalStatuses list and nothing else.
func Final(status string) bool { return slices.Contains(manual.FinalStatuses, status) }

// TaskUsage is what a task has used of its caps and what a human granted
// on top; the workflow keeps it on the row so a new run continues the
// count (the caps hold across attempts, so across runs).
type TaskUsage struct {
	AgentTime     time.Duration // the agent's working time, summed over the sessions
	Attempts      int
	ExtraTime     time.Duration // granted by human answers near the cap
	ExtraAttempts int           // one per human answer
	// PosterAttempts are the ExtraAttempts the issue author's answers bought
	PosterAttempts int
	// LastUncounted: the last session got no model answer and took no
	// attempt, so an answer after it buys agent time alone
	LastUncounted bool
	// RetryTime is what a plan card's one automatic planner session got
	// when its agent time ran short; non-zero once
	// granted
	RetryTime time.Duration
	// RaisedSessions are the sessions the console's Extend added, beside
	// the ExtraAttempts the workflow's own grants count: the console alone
	// writes them, the workflow reads them at each cap check (readRaise).
	RaisedSessions int
	// RaisedTime is the agent time an extend added, written and read as
	// RaisedSessions is.
	RaisedTime time.Duration
	// ProofLines are the lines of the plan's opened proofs the card's clone
	// gets, new files of its pull request. RunSession sets them
	// (SetTaskProofLines). The workflow's snapshot leaves them.
	ProofLines int
}

// SessionsAdded is every session added to the policy's cap: the grants
// the workflow's answers bought and the raises the console's Extend made.
func (u TaskUsage) SessionsAdded() int { return u.ExtraAttempts + u.RaisedSessions }

// TimeAdded is every agent time added to the policy's cap: the answers'
// grants, the planner's retry and the extends.
func (u TaskUsage) TimeAdded() time.Duration { return u.ExtraTime + u.RetryTime + u.RaisedTime }

// CardHold is a human's hold on a card: it gets no work slot until a
// human releases it, or until its release card, any card of its
// repository, ends done or merged. A release card that ends failed or
// closed releases nothing, and the board warns of it. The release card
// follows its work into a retry or a successor, as a dependency edge does
// (takeOverEdges).
type CardHold struct {
	Reason  string
	Release string // the release card's task id, "" for none
	By      string
	At      time.Time
}

// BaseBranch is the branch card t starts from.
func (t Task) BaseBranch() string { return cmp.Or(t.Base, MainBranch) }

// MergesInto is the branch card t's pull request merges into.
func (t Task) MergesInto() string {
	if t.Integration {
		return MainBranch
	}
	return t.BaseBranch()
}

// LandsStage tells that card t is the integration card of a stage that works on
// its own branch: its merge brings that branch to main.
func (t Task) LandsStage() bool { return t.Integration && t.OffMain() }

// OffMain tells that card t works on its stage's branch: its merge brings
// nothing to main until the stage merges, which makes main its base.
func (t Task) OffMain() bool { return t.BaseBranch() != MainBranch }

// Lands tells whether card t's work is in branch base: done, or merged into
// main or into base itself.
func (t Task) Lands(base string) bool {
	return t.Status == "done" || t.Status == "merged" && (!t.OffMain() || t.BaseBranch() == base)
}

// Held reports whether t's hold holds it: one stands and the card has not
// ended.
func (t Task) Held() bool {
	return t.Hold != nil && !Final(t.Status)
}
