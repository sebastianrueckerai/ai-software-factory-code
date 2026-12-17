package sessionfacts

import "time"

// DeathInput names the pod and what factoryd knows of it: its UID, node and
// the node's boot when it started, empty when unknown, and its life. live
// is a read of a pod that may still run. It and a pod factoryd stopped are
// classed by the end's evidence alone: a node that went NotReady and
// answers again ended nothing. reported is an end the worker reported
// itself, which nothing killed (DeathFacts.Reported); decided a stop this
// factoryd sent for a decision it holds (DeathFacts.Decided).
type DeathInput struct {
	Ns, Pod                                                 string    `json:"-"`
	Uid, Node, Boot                                         string    `json:"-"`
	Started, Ended                                          time.Time `json:"-"`
	StoppedByFactory, AfterRestart, Live, Reported, Decided bool      `json:"-"`
	LastCommand                                             string    `json:"-"`
}
