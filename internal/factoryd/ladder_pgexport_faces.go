package factoryd

import "sync"

// The unexported names the pg tests of the faces and of an information
// request reach.
var (
	PgOffersOf        = offersOf
	PgOffersOfAnswers = offersOfAnswers
	PgIsTerminal      = isTerminal
)

func (a AgentAsk) PgReason() string { return a.reason() }

// PgTrip is the trip of an agent's ask a on card taskID, its facts typed
// as the session hands them on.
func (a AgentAsk) PgTrip(taskID string) TripInput {
	in := a.Stop().Input()
	in.TaskID, in.Choices = taskID, a.Choices
	return in
}

func (r *ladder) PgRequestLock(id string) *sync.Mutex { return r.requestLock(id) }

func (r *ladder) PgStore() Store { return r.store }
