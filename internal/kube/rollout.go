package kube

import "time"

// Rollout is one object's newest rollout as its status tells it: Flux
// applied a change to it at Applied, and it settled at Settled, zero while
// it still runs.
type Rollout struct {
	Kind, Namespace, Name string
	// Scope is the one namespace whose alerts the rollout holds, a project
	// environment's; "" holds every namespace's, as the platform's does.
	Scope            string
	Applied, Settled time.Time
	// Message is Flux's message on the Ready condition.
	Message string
	// Ready says a HelmRelease's Ready condition reads True for its
	// generation.
	Ready bool
	// Deployments are the Deployments a Kustomization applied, as
	// namespace/name.
	Deployments []string
}

func (r Rollout) Object() string { return r.Kind + " " + r.Namespace + "/" + r.Name }
