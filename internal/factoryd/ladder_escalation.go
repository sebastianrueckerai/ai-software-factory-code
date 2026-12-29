package factoryd

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/writingguide"
)

// EscalationStore is what the escalation endpoint reads and records.
type EscalationStore interface {
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	InsertIntakeEvent(ctx context.Context, e kernel.IntakeEvent) (int64, error)
}

// SessionEscalator hands an escalation to a task's running session; nil
// means the session took it.
type SessionEscalator interface {
	EscalateSession(ctx context.Context, taskID string, ask cases.AgentAsk) error
	// AdmitAsk passes an escalation's or an information request's
	// question through the filing door as an ask, and a request for
	// information's needs as its why line: a *brief.Refusal goes back to
	// the agent. unchecked names the fields whose rules the last try still
	// broke and that pass as written.
	AdmitAsk(ctx context.Context, t kernel.Task, ask cases.AgentAsk) (unchecked []string, err error)
}

// IntakeAgentEscalation is the intake event of an agent's escalate,
// IntakeAgentInfoRequest of its request_info, IntakeAgentToolRequest of its
// request_tool, IntakeAgentCut of its request_cut, IntakeAgentClose of its
// request_close, IntakeAgentRevert of its revert_card: recorded, never signalled (the session's supervision acts on them).
const (
	IntakeAgentEscalation  = "agent_escalation"
	IntakeAgentInfoRequest = "agent_info_request"
	IntakeAgentToolRequest = "agent_tool_request"
	IntakeAgentCut         = "agent_cut"
	IntakeAgentClose       = "agent_close"
	IntakeAgentRevert      = "agent_revert"
	// IntakeRevertByHand: a revert_card stopped at a conflict, so the card's
	// reverts go on its branch by hand from here on.
	IntakeRevertByHand = "revert_by_hand"
)

// IntakePosterComment is a comment on the issue by its author when they
// cannot write the repository: signalled as information for an
// information request, never an escalation's answer.
const IntakePosterComment = "poster_comment"

// RecordCloseAnswer records by's close answer on card id, with note, before
// the close it makes (IntakeCloseAnswer), and answers the row's id, which
// a close that fails deletes.
func RecordCloseAnswer(ctx context.Context, store interface {
	InsertIntakeEvent(context.Context, kernel.IntakeEvent) (int64, error)
}, id, by, note string) (int64, error) {
	return store.InsertIntakeEvent(ctx, kernel.IntakeEvent{TaskID: id, Kind: cases.IntakeCloseAnswer, Author: by, Body: answerReason(by, note)})
}

// answerReason is why a close answer by actor ended a card: "closed by"
// who answered, and the first sentence of note. A note that names its
// closer already, a plan's close words (PlanCloseWords), stands as it is.
func answerReason(actor, note string) string {
	note = cases.LeadSentence(note)
	switch {
	case strings.HasPrefix(note, "closed by "):
		return note
	case note == "":
		return "closed by " + cases.DeciderWords(actor)
	}
	return "closed by " + cases.DeciderWords(actor) + ": " + note
}

// MaxChoices bounds the answers an agent may offer; writingguide.MaxChoice
// bounds the characters of one.
const MaxChoices = 5

// offeredChoices are the agent's choices as a card offers them, each
// trimmed: 2 to 5, none empty or over 60 characters. Any other list is
// logged and dropped, never refused: the question stands without it.
func offeredChoices(taskID string, choices []string) []string {
	if len(choices) == 0 {
		return nil
	}
	out := make([]string, len(choices))
	for i, c := range choices {
		out[i] = strings.TrimSpace(c)
	}
	if len(out) < 2 || len(out) > MaxChoices || slices.ContainsFunc(out, func(c string) bool { return c == "" || utf8.RuneCountInString(c) > writingguide.MaxChoice }) {
		log.Printf("task %s: the agent's %d choices are dropped, the card offers 2 to %d of 1 to %d characters: %s",
			taskID, len(choices), MaxChoices, writingguide.MaxChoice, textutil.Truncate(fmt.Sprintf("%q", choices), 400))
		return nil
	}
	return out
}

// deciderLead is DeciderWords at the start of a sentence: a decider's
// words capitalised, a human's login as it is.
func deciderLead(actor string) string {
	if who := cases.DeciderWords(actor); who != actor {
		return textutil.Capitalize(who)
	}
	return actor
}
