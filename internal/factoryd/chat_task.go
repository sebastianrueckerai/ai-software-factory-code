package factoryd

import (
	"time"
)

// ChatTaskID is project name's chat task in the UTC month of at: a new
// task each month, so its budget is the month's. In the month the
// project's registration began (registered), the id also names that
// start, so a project removed and registered again within one month gets
// a chat of its own.
func ChatTaskID(name string, registered, at time.Time) string {
	at = at.UTC()
	id := "t-chat-" + name + "-"
	if registered.After(time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, time.UTC)) {
		id += registered.UTC().Format("02T150405-")
	}
	return id + at.Format("2006-01")
}

// CurrentConversationSQL is the current conversation of login $2 on
// repository $1: the thread they opened last; with none, one past their
// highest (1 before their first).
const CurrentConversationSQL = `coalesce(
	(SELECT conversation FROM chat_conversations WHERE repository = $1 AND login = $2 AND current),
	(SELECT max(conversation) + 1 FROM chat_conversations WHERE repository = $1 AND login = $2), 1)`
