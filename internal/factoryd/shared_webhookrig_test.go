package factoryd

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The tracks of the maintenance process: it builds every card directly.
var maintenanceTracks = policy.Tracks{Direct: policy.Track{Class: policy.ClassCoder}}
