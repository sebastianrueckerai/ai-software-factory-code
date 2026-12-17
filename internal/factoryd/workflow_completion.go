package factoryd

import (
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// TokenName names the task's write token on the bot's fork; BaseTokenName
// its read token on the task's repository.
func TokenName(taskID string) string     { return "task-" + taskID }
func BaseTokenName(taskID string) string { return TokenName(taskID) + "-base" }

// PushTokenName names the session's write token on the fork at the ask's
// own ordinal: the first ask mints task-<id>-push-own-1, a push refused as
// a dead credential re-asks and mints task-<id>-push-own-2, and so on — a
// fresh name per ask, so a retry after a refusal always carries a live
// token even when a concurrent cleanup revoked the refused one (issue
// 1836), and reconcile still revokes every one of the card's tokens by its
// task-<id>- prefix.
func PushTokenName(taskID, owner string) string { return TokenName(taskID) + "-push-" + owner }

// isTaskToken: name is one of the card's tokens, TokenName's own or one
// that extends it past a "-".
func isTaskToken(name, taskID string) bool {
	return name == TokenName(taskID) || strings.HasPrefix(name, TokenName(taskID)+"-")
}

// closable are the statuses a card moves to closing from.
var closable = []string{"queued", "waiting-deps", "running", "in-review", "waiting-human", "waiting-poster", "waiting-image", "closing"}

// SpendSettleWindow is how long after a task finishes its spend keeps being
// settled against LiteLLM. LiteLLM writes key spend to its database in
// batches, observed 60 to 80 s after a call, so an early pass can see part
// of it; every pass inside the window raises spend again, never lowers it.
// It outlasts HoldTTL by an hour: a hold taken just before the task
// finished is swept and booked up to HoldTTL later, and the window must
// still be open on the next pass after that, or the task is never settled.
const SpendSettleWindow = policy.HoldTTL + time.Hour
