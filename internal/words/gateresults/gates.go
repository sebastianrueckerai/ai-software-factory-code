// Package gateresults holds the gates a card passes and what each returns:
// the checks, the review, the audit, the criteria, the proofs, the check-in
// and the merge, with the words a human reads them in. It sits below the run engine (internal/factoryd) and imports no part and
// not the engine, so any package may import it.
package gateresults

import (
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/manual"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// The gates a task passes (stage 8 proposal 2.d); the task row's gate and
// the timeline's durations name them alike.
const (
	GateIntake        = manual.GateIntake
	GateSession       = manual.GateSession
	GateChecks        = manual.GateChecks
	GatePolicy        = manual.GatePolicy
	GateMigration     = manual.GateMigration
	GateReproduction  = manual.GateReproduction
	GateCriteria      = manual.GateCriteria
	GateReview        = manual.GateReview
	GateApproval      = manual.GateApproval
	GateMerge         = manual.GateMerge
	GateHuman         = manual.GateHuman
	GateCommissioning = manual.GateCommissioning
	GateScreening     = manual.GateScreening
	GateAudit         = manual.GateAudit
	GateProvider      = manual.GateProvider
	GateDependencies  = manual.GateDependencies
	GateMergeQueue    = manual.GateMergeQueue
	GateTrack         = manual.GateTrack
)

// SignalGateBound hands a long gate's bound trip to its task's workflow,
// which asks the gate supervisor.
const SignalGateBound = "gate_bound"

// GateTrip is one gate_bound alert of a machine gate's activity run: the
// run is the activity the workflow scheduled (its id), across attempts.
type GateTrip struct {
	Activity   string
	ActivityID string
	Attempt    int32
	AlertID    int64
	Started    time.Time     // the attempt's start
	Bound      time.Duration // the bound it passed, a wait's extension included
}

// GateEnd is the detail of a step that ends gate, with the gate's start
// when the task's row is in it (GateWatch put it there when the gate's
// activity was scheduled).
func GateEnd(t kernel.Task, gate string, detail map[string]any) map[string]any {
	if t.Gate == gate && t.GateSince != nil {
		detail["started"] = textutil.RFC3339(*t.GateSince)
	}
	return detail
}

// GroupOf names card t's group: a plan's card (Task.PlanCard) belongs to
// its plan's group; every other card is a group of one, named by its own
// id.
func GroupOf(t kernel.Task) string {
	if kernel.IsPlanCard(t) {
		return t.Parent
	}
	return t.ID
}

// InPlan reports whether card t is a plan or a plan's card
// (Task.PlanCard), so its replan is its plan's.
func InPlan(t kernel.Task) bool {
	return kernel.IsPlanCard(t) || t.Track == policy.TrackPlan
}

// Group is an open plan with a card merged into main.
type Group struct {
	Plan  string
	Issue int64
	// Name is the plan's name (planName), "" for a plan without one.
	Name       string
	Repository string
	// FirstMerge is when the group opened on main: its children's earliest
	// pull_request_merged event, else the earliest finish of a child with a
	// merge commit.
	FirstMerge time.Time
	// Children counts the plan's cards by status, each key once, as its
	// newest card.
	Children map[string]int
}

// Merged is how many of the group's children reached main, of total: every
// child but a closed one. A reverted child still counts as merged.
func (g Group) Merged() (merged, total int) {
	for status, n := range g.Children {
		if status != "closed" {
			total += n
		}
	}
	return g.Children["merged"] + g.Children["done"], total
}
