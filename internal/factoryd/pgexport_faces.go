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
	return TripInput{TaskID: taskID, Reason: a.reason(), Choices: a.Choices, Asked: a.facts()}
}

func (r *Runner) PgRequestLock(id string) *sync.Mutex { return r.requestLock(id) }

func (r *Runner) PgStore() Store { return r.store }
