package factoryd

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The tracks of the shipped processes: maintenance builds every card
// directly, spec plans too.
var (
	maintenanceTracks = policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder}}
	specTracks        = policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder},
		Plan: &policy.Track{Class: "planner", Plan: &policy.PlanShape{MinCards: 1, MaxCards: 12, Foundation: true, Integration: true}}}
)
