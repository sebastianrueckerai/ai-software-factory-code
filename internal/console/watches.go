package console

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// watch_card, unwatch_card and set_timer (the timers concept): the
// thread itself holds its subscriptions, so its watches and timers wake
// the thread that set them, and a card's end takes its watches and bound
// timers with it. The timer is one-shot: the woken turn sets a new one
// when the thing it watches still needs it, which is the rearm.

// watchNamed is the tool's card, named as every tool names it.
func (t *turn) watchNamed(in toolInput) (factoryd.Task, string, error) {
	task, err := t.card(in)
	if err != nil {
		return task, "", err
	}
	return task, fmt.Sprintf("#%d %s %q", task.IssueNumber, task.ID, factoryd.CardTitle(task)), nil
}

// liveNamed is watchNamed for a card that has not ended: an ended card
// moves no more, and its end took the thread's watches and timers of it.
func (t *turn) liveNamed(in toolInput) (factoryd.Task, string, error) {
	task, name, err := t.watchNamed(in)
	if err == nil && factoryd.Final(task.Status) {
		err = refuse(http.StatusConflict, fmt.Sprintf("Card #%d %s, so it moves no more and wakes no thread. Read it with `card`, or name a card that has not ended.",
			task.IssueNumber, factoryd.StatusMeaning(task.Status)))
	}
	return task, name, err
}

// watchCard is the watch_card tool: the thread subscribes to the card's
// moves.
func (t *turn) watchCard(in toolInput) (string, error) {
	task, name, err := t.liveNamed(in)
	if err != nil {
		return "", err
	}
	if err := t.c.cfg.Chat.AddChatWatch(t.r.Context(), t.p.Repository, t.owner, t.conv, task.ID); err != nil {
		var taken *factoryd.WatchTakenError
		if errors.As(err, &taken) {
			return name + " is already watched by " + taken.Login + "'s thread: its moves wake that thread, which you can read.", nil
		}
		if errors.Is(err, factoryd.ErrChatWakeCap) {
			return "", refuse(http.StatusConflict, err.Error())
		}
		return "", refuse(http.StatusInternalServerError, "cannot watch the card")
	}
	return "Watching " + name + ": its moves wake this thread.", nil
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

// setTimer is the set_timer tool: one timer, its note the wake's first
// line, waiting for what waits_for names. A timer that waits for a card
// names it, one that has not ended, and ends with it. A timer that waits
// for the human needs an open ask in this thread, this reply's or an
// earlier one's (askStands). It fires at its time once the thread holds
// no open ask. With the ask still open at its time it ends with no wake,
// and a human's row that starts a turn of the thread takes it before
// (DropHumanTimers).
func (t *turn) setTimer(in toolInput) (string, error) {
	if in.Minutes < 1 || in.Minutes > 1440 {
		return "", refuse(http.StatusBadRequest, "The timer is 1 to 1440 minutes from now.")
	}
	if n := len([]rune(in.Note)); n < 1 || n > 200 {
		return "", refuse(http.StatusBadRequest, "The note is 1 to 200 characters.")
	}
	taskID := ""
	switch {
	case !slices.Contains(factoryd.TimerWaits, in.WaitsFor):
		return "", refuse(http.StatusBadRequest, "`waits_for` is card, time or human: what the timer waits for.")
	case in.WaitsFor == factoryd.WaitsCard && in.TaskID == "":
		return "", refuse(http.StatusBadRequest, "A timer that waits for a card names it in `task_id`.")
	case in.WaitsFor == factoryd.WaitsCard:
		task, _, err := t.liveNamed(in)
		if err != nil {
			return "", err
		}
		taskID = task.ID
	case in.TaskID != "":
		return "", refuse(http.StatusBadRequest, fmt.Sprintf("A timer that waits for %s names no card. To wait for the card, set `waits_for` to card. Else leave `task_id` out.", in.WaitsFor))
	case in.WaitsFor == factoryd.WaitsHuman:
		open, err := t.askStands()
		if err != nil {
			return "", err
		}
		if !open {
			return "", refuse(http.StatusConflict, "A timer that waits for the human needs an open ask in this thread, and this thread holds none. Ask with `ask`, then set the timer in the same reply.")
		}
	}
	due := time.Now().Add(time.Duration(in.Minutes) * time.Minute)
	if err := t.c.cfg.Chat.AddChatTimer(t.r.Context(), t.p.Repository, t.owner, t.conv, due, in.Note, taskID, in.WaitsFor); err != nil {
		if errors.Is(err, factoryd.ErrChatWakeCap) {
			return "", refuse(http.StatusConflict, err.Error())
		}
		return "", refuse(http.StatusInternalServerError, "cannot set the timer")
	}
	if in.WaitsFor == factoryd.WaitsHuman {
		return fmt.Sprintf("Timer set, %d minutes from now, waiting for the human: %s "+
			"It fires at its time once this thread's ask has closed, not before. "+
			"A human's answer that starts a turn of this thread ends the timer, because that turn is its wake. "+
			"If the ask is still open at its time, the timer ends with no wake: the ask reached the human, and the human's answer starts the next turn.",
			in.Minutes, strings.TrimSuffix(in.Note, ".")+"."), nil
	}
	return fmt.Sprintf("Timer set, %d minutes from now: %s", in.Minutes, in.Note), nil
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
	return slices.ContainsFunc(open, func(m factoryd.ChatMessage) bool { return m.Conversation == t.conv }), nil
}
