package console

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
)

// watch_card, unwatch_card and set_timer (the timers concept): the
// thread itself holds its subscriptions, so its watches and timers wake
// the thread that set them, and a card's end takes its watches and bound
// timers with it. The timer is one-shot: the woken turn sets a new one
// when the thing it watches still needs it, which is the rearm.

// watchNamed is the tool's card, named as every tool names it.
func (t *turn) watchNamed(in toolInput) (kernel.Task, string, error) {
	task, err := t.card(in)
	if err != nil {
		return task, "", err
	}
	return task, fmt.Sprintf("#%d %s %q", task.IssueNumber, task.ID, brief.CardTitle(task)), nil
}

// liveNamed is watchNamed for a card that has not ended: an ended card
// moves no more, and its end took the thread's watches and timers of it. A
// done plan that is not closed moves again with its next stage, its next
// replan or its close, so it is live.
func (t *turn) liveNamed(in toolInput) (kernel.Task, string, error) {
	task, name, err := t.watchNamed(in)
	if err == nil && task.Track == policy.TrackPlan && task.Status == "done" {
		_, closed, err := t.c.cfg.Tasks.PlanClosed(t.r.Context(), task.ID)
		if err != nil {
			return task, "", refuse(http.StatusInternalServerError, "cannot read whether the plan is closed")
		}
		if !closed {
			return task, name, nil
		}
	}
	if err == nil && kernel.Final(task.Status) {
		err = refuse(http.StatusConflict, fmt.Sprintf("Card #%d %s, so it moves no more and wakes no thread. Read it with `card`, or name a card that has not ended.",
			task.IssueNumber, cardfaces.StatusMeaning(task.Status)))
	}
	return task, name, err
}

// watchCard is the watch_card tool: the thread subscribes to the card's
// end (watchWakes).
func (t *turn) watchCard(in toolInput) (string, error) {
	task, name, err := t.liveNamed(in)
	if err != nil {
		return "", err
	}
	if err := t.c.cfg.Chat.AddChatWatch(t.r.Context(), t.p.Repository, t.owner, t.conv, task.ID); err != nil {
		var taken *messenger.WatchTakenError
		if errors.As(err, &taken) {
			return name + " is already watched by " + taken.Login + "'s thread: its end wakes that thread, which you can read.", nil
		}
		if errors.Is(err, messenger.ErrChatWakeCap) {
			return "", refuse(http.StatusConflict, err.Error())
		}
		return "", refuse(http.StatusInternalServerError, "cannot watch the card")
	}
	return "Watching " + name + ": its end wakes this thread. A stop that needs your judgment wakes you as a case, and a stop on a human reaches the human by its own ask.", nil
}

// unwatchCard is the unwatch_card tool: the thread's subscription ends.
func (t *turn) unwatchCard(in toolInput) (string, error) {
	task, name, err := t.watchNamed(in)
	if err != nil {
		return "", err
	}
	ok, err := t.c.cfg.Chat.RemoveChatWatch(t.r.Context(), t.p.Repository, t.owner, task.ID)
	if err != nil {
		return "", refuse(http.StatusInternalServerError, "cannot end the watch")
	}
	if !ok {
		return "", refuse(http.StatusNotFound, "This thread watches no card "+task.ID+".")
	}
	return "Watch ended on " + name + ".", nil
}

// timerNoteMax is the most characters a timer's note holds.
const timerNoteMax = 200

// setTimer is the set_timer tool: one timer, its note the wake's first
// line, waiting for what waits_for names. A timer that names a card in
// task_id, one that has not ended, ends with it, and replaces this
// thread's timer on the card. A timer that waits for the human needs an
// open ask in this thread, this reply's or an earlier one's (askStands).
// It fires at its time once the thread holds no open ask. With the ask
// still open at its time it ends with no wake, and a human's row that
// starts a turn of the thread takes it before (DropHumanTimers).
func (t *turn) setTimer(in toolInput) (string, error) {
	if in.Minutes < 1 || in.Minutes > 1440 {
		return "", refuse(http.StatusBadRequest, "The timer is 1 to 1440 minutes from now.")
	}
	if n := len([]rune(in.Note)); n < 1 || n > timerNoteMax {
		cut := ""
		if n > timerNoteMax {
			cut = fmt.Sprintf(": cut %d, as %q runs past it", n-timerNoteMax, string([]rune(in.Note)[timerNoteMax:]))
		}
		return "", refuse(http.StatusBadRequest, fmt.Sprintf("The note is %d characters; a note holds 1 to %d%s.", n, timerNoteMax, cut))
	}
	if !slices.Contains(messenger.TimerWaits, in.WaitsFor) {
		return "", refuse(http.StatusBadRequest, "`waits_for` is time or human. A timer that names a card in `task_id` ends with the card.")
	}
	taskID, bound := "", ""
	if in.TaskID != "" {
		task, name, err := t.liveNamed(in)
		if err != nil {
			return "", err
		}
		taskID, bound = task.ID, " It ends with "+name+"."
	}
	if in.WaitsFor == messenger.WaitsHuman {
		open, err := t.askStands()
		if err != nil {
			return "", err
		}
		if !open {
			return "", refuse(http.StatusConflict, "A timer that waits for the human needs an open ask in this thread, and this thread holds none. Ask with `ask`, then set the timer in the same reply.")
		}
	}
	due := time.Now().Add(time.Duration(in.Minutes) * time.Minute)
	replaced, err := t.c.cfg.Chat.AddChatTimer(t.r.Context(), t.p.Repository, t.owner, t.conv, due, in.Note, taskID, in.WaitsFor)
	if err != nil {
		if errors.Is(err, messenger.ErrChatWakeCap) {
			return "", refuse(http.StatusConflict, err.Error())
		}
		return "", refuse(http.StatusInternalServerError, "cannot set the timer")
	}
	if replaced != "" {
		bound += " It replaced this thread's timer on the card, whose note was: " + strings.TrimSuffix(replaced, ".") + "."
	}
	if in.WaitsFor == messenger.WaitsHuman {
		return fmt.Sprintf("Timer set, %d minutes from now, waiting for the human: %s "+
			"It fires at its time once this thread's ask has closed, not before. "+
			"A human's answer that starts a turn of this thread ends the timer, because that turn is its wake. "+
			"If the ask is still open at its time, the timer ends with no wake: the ask reached the human, and the human's answer starts the next turn.%s",
			in.Minutes, strings.TrimSuffix(in.Note, ".")+".", bound), nil
	}
	return fmt.Sprintf("Timer set, %d minutes from now: %s%s", in.Minutes, strings.TrimSuffix(in.Note, ".")+".", bound), nil
}

// askStands says this thread holds an open ask: the ask of this reply,
// or a stored one no later row closed (factoryd.AskOpen).
func (t *turn) askStands() (bool, error) {
	if t.ask != nil {
		return true, nil
	}
	open, err := t.c.cfg.Chat.OpenChatAsks(t.r.Context(), t.p.Repository, t.owner)
	if err != nil {
		log.Printf("console: the open asks of %s on %s: %v", t.owner, t.p.Repository, err)
		return false, refuse(http.StatusInternalServerError, "The open asks of this thread could not be read, so no timer is set. Try again.")
	}
	return slices.ContainsFunc(open, func(m messenger.ChatMessage) bool { return m.Conversation == t.conv }), nil
}
