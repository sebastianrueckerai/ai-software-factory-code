package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// SessionBrief is the text a card's session gave its first model call, as
// its worker built it: Session is its number among the card's sessions,
// from 1.
type SessionBrief struct {
	Session int
	Brief   string
	At      time.Time
}

// ErrSessionBriefStored refuses a second text for a session that stored
// one: a session's worker builds its text once, so the first stays the
// record of what the session read.
type ErrSessionBriefStored struct {
	Task    string
	Session int
}

func (e ErrSessionBriefStored) Error() string {
	return fmt.Sprintf("session %d of %s stored the text it got already", e.Session, e.Task)
}

// maxSessionBriefBody bounds the body of the gateway's hand-over: a text at
// gateway.MaxModelBody, which JSON may grow sixfold.
const maxSessionBriefBody = 6*gateway.MaxModelBody + 64<<10

// SessionBriefHandler stores the text a session's worker gave its first
// model call (POST /internal/session-brief, body {"task_id", "session",
// "text"}): the gateway's hand-over of its POST /worker/session-brief, the
// session the worker pod's token names. A text past gateway.MaxModelBody
// reached no model and is refused whole.
func SessionBriefHandler(store interface {
	StoreSessionBrief(ctx context.Context, taskID, sessionID, text string) (int, error)
}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			TaskID  string `json:"task_id"`
			Session string `json:"session"`
			Text    string `json:"text"`
		}
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSessionBriefBody)).Decode(&in)
		var tooLarge *http.MaxBytesError
		switch {
		case errors.As(err, &tooLarge) || len(in.Text) > gateway.MaxModelBody:
			http.Error(w, fmt.Sprintf("the session's text is over %d bytes, the bound of a model call's body, so no model read it", gateway.MaxModelBody), http.StatusRequestEntityTooLarge)
			return
		case err != nil || in.TaskID == "" || in.Session == "" || in.Text == "":
			http.Error(w, "the body names no task_id, session or text", http.StatusBadRequest)
			return
		}
		_, err = store.StoreSessionBrief(r.Context(), in.TaskID, in.Session, in.Text)
		var stored ErrSessionBriefStored
		switch {
		case errors.Is(err, kernel.ErrNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.As(err, &stored):
			http.Error(w, err.Error(), http.StatusConflict)
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}
