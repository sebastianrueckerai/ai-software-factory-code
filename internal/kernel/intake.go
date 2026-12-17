package kernel

import (
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// IntakeEvent is a Forgejo comment, review or decision (issue closed, pull
// request merged or closed) recorded against a task's issue or pull
// request; the ones that steer or end the task are also signalled to the
// task's workflow.
type IntakeEvent struct {
	ID        int64
	TaskID    string
	Kind      string // issue_comment, pull_request_comment, issue_closed, pull_request_merged, pull_request_closed, or the review's X-Forgejo-Event-Type
	Author    string
	Body      string
	CreatedAt time.Time
	// DeliveryID is the webhook delivery that produced it, or the mark of
	// the information request whose anchor it is (requestMark): a
	// redelivery or a retry inserts no second row.
	DeliveryID string
	// CommentID is Forgejo's id of the comment (0 for a review; for a
	// decision, the number of the issue or pull request it ended): the
	// heal pass re-reads comments and states, and each is recorded once
	// whether the webhook or the re-read saw it first.
	CommentID int64
	// Trusted: the author could steer the task when the event was recorded.
	Trusted bool
	// Signalled: the task's workflow received it; a trusted event not yet
	// signalled (factoryd was down or erroring at delivery) is signalled by
	// the heal pass.
	Signalled bool
	// Asked are the typed facts of an agent's request for information,
	// whose anchor the event is; nil for every other event.
	Asked *casekinds.AskFacts
}
