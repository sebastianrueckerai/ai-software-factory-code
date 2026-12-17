package cardfaces

import (
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// BoardTask is a task on the console's board with the reason of its live
// ask case ("" when it asks none) and the Choices its agent offered with that
// question, a card in waiting-deps the issues it waits on
// (WaitingOn: "#3, #5"), in any status the cards it depends on that are
// not done (Dependencies, as OpenDependencies reads them), and the entries ahead of it in its merge
// queue (-1 when it holds no entry). Question is the ask's five-part
// question when a template shaped it (nil on an unshaped ask); AnswersPending counts
// the trusted answers the card's workflow has not taken: a card that
// holds some cannot process another, so its answer box yields to the
// liveness warning. ChainState is the verdict of the newest run that
// carries the card's pull request ("" for none) — its commit's AND of
// runs and required contexts: a merged card reads it as its chain word
// (roadmap 297), the chain's own fact, no roll in it.
// ChainLive is deployLive read as a column: whether the card's change runs
// on the cluster — a green run covers it, it never opened a pull request,
// or it finished before the chain began recording — the fact a finished
// card's own page waits on.
// ChainRun is the forge's number of the run that carries the card's pull
// request, 0 while none does; ChainGreen is the repository's newest green
// run's number, 0 for none, and ChainGreenAt when it went green — the run
// and the moment a done card's cover clause names (C38). The numbers are
// what the forge's own pages and the board's links speak, not the API ids
// the store keeps.
type BoardTask struct {
	kernel.Task
	// Escalation, EscalatedAt, Choices, Question and QuestionComment are the
	// card's live ask case as the board shows it: the stop's words, when its
	// face was asked, the agent's choices, the ask's five parts and the
	// comment of its face. AskCase is that case's id, 0 for none, and
	// AskKind that case's kind.
	Escalation   string
	EscalatedAt  time.Time
	Choices      []string
	AskCase      int64
	AskKind      casekinds.CaseKind
	WaitingOn    string
	Dependencies []cases.DepFact
	QueueAhead   int
	// MergeBehind is the issue of the card that holds the turn of the
	// merge queue this card waits in, 0 at the front or outside a queue.
	MergeBehind int64
	// HeldFor is the issue of the open plan whose card this one waits
	// behind in gate merge-queue without a queue row, 0 for none.
	HeldFor int64
	// SlotWait is the face's "waits for its turn to start, N ahead (L running)" of a card
	// queued for a work slot, "" for any other: the resumed cards come
	// first, then the never-started ones by filing.
	SlotWait string
	Question *cases.HumanQuestion
	// AskRow is the detail of the live ask case's newest question_asked row.
	AskRow map[string]any `json:"-"`
	// QuestionComment is the issue comment of the question, 0 for none
	QuestionComment int64
	AnswersPending  int
	ChainState      string
	ChainLive       bool
	ChainRun        int64
	ChainGreen      int64
	ChainGreenAt    time.Time
	// RollID and RollIssue name the roll task that carries a merged card's
	// pull request in an opened or merged request; "" and 0 for none.
	RollID    string
	RollIssue int64
	// Helpers are the card's helper tasks that have not ended, oldest
	// first: steps of its life, which the board shows on the card.
	Helpers []BoardTask
	// HoldView is where a human's hold on the card stands; zero when none
	// holds it.
	HoldView cases.HoldView
}

const (
	// ResumedWaitReason starts the reason of a resumed card the work bound
	// holds back, "resumed: work bound N of M live, K ahead", so the
	// monitor's queued_over_bound names a resumed wait as such.
	ResumedWaitReason = "resumed: work bound "
)

// StepProviderRefused is the timeline step of a task waiting on the model
// provider after a refused session.
const StepProviderRefused = "provider_refused"
