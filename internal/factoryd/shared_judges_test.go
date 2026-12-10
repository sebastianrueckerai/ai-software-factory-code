package factoryd

import (
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// judgesAtAutonomous is the escalation block under which the rungs judge at
// autonomous and above alone.
var judgesAtAutonomous = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
