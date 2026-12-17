package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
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
// request_close: recorded, never signalled (the session's supervision acts on them).
const (
	IntakeAgentEscalation  = "agent_escalation"
	IntakeAgentInfoRequest = "agent_info_request"
	IntakeAgentToolRequest = "agent_tool_request"
	IntakeAgentCut         = "agent_cut"
	IntakeAgentClose       = "agent_close"
)

// IntakeInfoRequest records an information request's comment: the issue
// author's comments newer than it answer it.
const IntakeInfoRequest = "info_request"

// IntakePosterComment is a comment on the issue by its author when they
// cannot write the repository: signalled as information for an
// information request, never an escalation's answer.
const IntakePosterComment = "poster_comment"

// IntakeUntrustedClose records a close of a task's issue by a user who
// cannot write the repository, keyed by the close's time (CommentID, in
// microseconds since the epoch): never signalled, and recorded once per
// close so the heal pass leaves it alone.
const IntakeUntrustedClose = "untrusted_close"

// IntakeHandover claims a card's hand-over to the factory (the go
// action): one per card, so of two racing hands only the first files.
const IntakeHandover = "handover"

// recordCloseAnswer records by's close answer on card id, with note, before
// the close it makes (IntakeCloseAnswer), and answers the row's id, which
// a close that fails deletes.
func recordCloseAnswer(ctx context.Context, store interface {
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

// EscalationHandler is POST /internal/escalations, the gateway's hand-over
// of an agent's escalate, request_info, request_tool or
// request_cut (behind the gateway's bearer): the task must be running and
// its session take the ask, which is then recorded as an intake event; the
// session stops as on a supervisor's escalate: work in progress pushed,
// the question on the issue, and the human's (or for request_info the
// issue author's) answer resumes it, or for request_tool the image's
// arrival. A cut does not stop the session: its check-in judges it.
func EscalationHandler(store EscalationStore, sessions SessionEscalator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			TaskID string `json:"task_id"`
			cases.AgentAsk
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			http.Error(w, "body: "+err.Error(), http.StatusBadRequest)
			return
		}
		ask := in.AgentAsk
		for _, f := range []*string{&ask.Question, &ask.Reason, &ask.Recommendation, &ask.Tried, &ask.Needs, &ask.Tool, &ask.Need, &ask.Evidence} {
			*f = strings.TrimSpace(*f)
		}
		for i := range ask.Parts {
			ask.Parts[i] = strings.TrimSpace(ask.Parts[i])
		}
		if in.TaskID == "" {
			http.Error(w, "task_id is required", http.StatusBadRequest)
			return
		}
		if err := ask.Validate(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if ask.Kind == cases.AskEscalation {
			ask.Choices = offeredChoices(in.TaskID, ask.Choices)
			switch {
			case ask.Choices == nil:
				ask.Choice = 0
			case ask.Choice < 0 || ask.Choice > len(ask.Choices):
				http.Error(w, fmt.Sprintf("choice %d names none of the %d choices", ask.Choice, len(ask.Choices)), http.StatusBadRequest)
				return
			}
		} else {
			ask.Choices = nil // no human picks: the issue's author answers on Forgejo, a tool request waits for its image, the check-in judges a cut or a close
		}
		t, ok, err := store.Task(r.Context(), in.TaskID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no task "+in.TaskID, http.StatusNotFound)
			return
		}
		if t.Status != "running" {
			http.Error(w, "task "+in.TaskID+" is "+t.Status, http.StatusConflict)
			return
		}
		if ask.Kind == cases.AskEscalation || ask.Kind == cases.AskInfo {
			var no *brief.Refusal
			unchecked, err := sessions.AdmitAsk(r.Context(), t, ask)
			if errors.As(err, &no) {
				refuseBrief(w, no)
				return
			} else if err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
			ask.Unchecked = unchecked
		}
		if err := sessions.EscalateSession(r.Context(), t.ID, ask); err != nil {
			status := http.StatusServiceUnavailable
			switch {
			case errors.Is(err, sessionfacts.ErrNoLiveSession):
				status = http.StatusConflict
			case errors.Is(err, ErrNoImageWait), errors.Is(err, ErrNoCut), errors.Is(err, ErrNoClose), errors.As(err, new(ErrImageRequest)):
				status = http.StatusUnprocessableEntity
			}
			http.Error(w, err.Error(), status)
			return
		}
		kind, body := IntakeAgentEscalation, ask.Question+"\n\nWhy: "+ask.Reason+"\n\nRecommendation: "+ask.Recommendation
		asked := cmp.Or(ask.Question, ask.Tool)
		switch ask.Kind {
		case cases.AskInfo:
			kind, body = IntakeAgentInfoRequest, ask.Question+"\n\nTried: "+ask.Tried+"\n\nNeeds: "+ask.Needs
		case cases.AskTool:
			kind, body = IntakeAgentToolRequest, ask.Tool+"\n\nNeed: "+ask.Need
		case cases.AskCut:
			kind, body = IntakeAgentCut, ask.Reason+"\n\nParts:\n- "+strings.Join(ask.Parts, "\n- ")
			asked = fmt.Sprintf("%d parts: %s", len(ask.Parts), ask.Reason)
		case cases.AskClose:
			kind, body, asked = IntakeAgentClose, ask.Reason+"\n\nEvidence: "+ask.Evidence, ask.Reason
		}
		log.Printf("task %s: the agent asked (%s): %s", t.ID, ask.Kind, textutil.Truncate(asked, 200))
		// the session already took it: a failed record is logged, not undone
		if _, err := store.InsertIntakeEvent(context.WithoutCancel(r.Context()), kernel.IntakeEvent{
			TaskID: t.ID, Kind: kind, Author: "agent", Body: body,
		}); err != nil {
			log.Printf("task %s: record the agent escalation: %v", t.ID, err)
		}
		w.WriteHeader(http.StatusAccepted)
	}
}

// deciderLead is DeciderWords at the start of a sentence: a decider's
// words capitalised, a human's login as it is.
func deciderLead(actor string) string {
	if who := cases.DeciderWords(actor); who != actor {
		return textutil.Capitalize(who)
	}
	return actor
}
