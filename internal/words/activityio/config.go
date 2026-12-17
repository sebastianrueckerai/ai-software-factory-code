package activityio

import (
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// WorkflowConfig is captured into each workflow's history when it starts, so
// a config change on a later deploy never changes a running workflow's
// replay.
type WorkflowConfig struct {
	Models      ModelLadder
	MaxSessions int
	// WallClockCap bounds the agent's working time across all sessions of
	// a task; waiting on checks or on a reviewer does not count.
	WallClockCap time.Duration
	// StrongerAfter is how many returns from the same stage keep the
	// model; the next takes the stronger rung (limits.stronger_after).
	StrongerAfter int
	// PolicyVersion is the configuration version the task started under,
	// whose tree its stages read.
	PolicyVersion int64
	// Stages are the stages the task runs, Task's.
	Stages []policy.Stage
	// Task is TaskConfig's answer; zero before it.
	Task TaskConfig
}

// TaskConfig is what the task's process in its pinned version makes of it:
// the track it runs on, the class and the session mode that choose its
// program, the stages, the merge queue, the dependency wait and the plan
// track's shape.
type TaskConfig struct {
	Process      string
	Track        string
	Class        string
	Session      string
	Stages       []policy.Stage
	Queue        string
	Dependencies *policy.Dependencies
	PlanShape    *policy.PlanShape
	// AgentTime and CheckIn are policy.Document.TimeOf's answer for the
	// task's class, process and project; zero for a run from before this
	// resolution existed, which keeps WorkflowConfig.WallClockCap and the
	// session's own policy limits.
	AgentTime time.Duration
	CheckIn   time.Duration
	// PlanSessionTime is the agent time of each planner session, the plan
	// track's (policy.PlanTrack.SessionTime).
	PlanSessionTime time.Duration
	// ChecksBound is the checks wait's bound for the task's repository
	// (policy.Tree.ChecksBound), which its timeout follows; zero for a run
	// from before versionChecksWait.
	ChecksBound time.Duration
	// ClassModels are the aliases the task's class may call, the version
	// the call pinned; a provider-limit hold reads them at pin 0, the
	// version in force, to learn whether the class's model moved
	// (LimitResume). A run from before the provider-freeze change decodes
	// none, which names no model as moved.
	ClassModels []string `json:",omitempty"`
	// SupervisorTimeout is the pinned limits.supervisor_timeout, which the
	// checks wait's timeout leaves the gate supervisor after its trip.
	SupervisorTimeout time.Duration
	// Stronger: the project's file sets model: stronger and this is a
	// coding card (Session code); the card's first session runs on
	// WorkflowConfig.Models.Stronger instead of Models.Start. A run from
	// before this field existed decodes it false. The planner and report
	// sessions keep their own rung.
	Stronger bool
	// StrongerAfter overrides WorkflowConfig's for the task when above 0:
	// 1 for a medium or large card (roadmap 222, item 5)
	StrongerAfter int
	// NoAudit: the task's project does not switch the audit on,
	// so the audit stage is skipped at its turn and starts nothing
	// beside the checks.
	NoAudit bool
	// Sessions overrides WorkflowConfig.MaxSessions for the task when
	// above 0: groupRevertSessions for a group revert's agent card. A run
	// from before it decodes 0.
	Sessions int
}

// ModelLadder is the one place the model aliases live: every
// task starts on Start; a stronger retry (red checks, a repetition trip)
// climbs to Stronger.
type ModelLadder struct {
	Start    string
	Stronger string
}

// Aliases are the ladder's models as the gateway sees them: without the
// opencode provider prefix ("factory/small" is "small").
func (l ModelLadder) Aliases() []string {
	return []string{policy.AliasOf(l.Start), policy.AliasOf(l.Stronger)}
}
