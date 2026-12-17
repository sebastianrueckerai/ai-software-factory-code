package gateresults

// ReproResult is GateReproduction's verdict: Ran false when the task
// carries no reproduction command; Exit and Output are the command's at
// the pull request head, BaseExit its exit at the task's base; ByAgent
// when the command is the agent's (the issue carried none). InTest when
// the command is a guard-class fix's (roadmap 194): it constructs the
// pre-fix state within the test itself, and the gate ran it at the head
// with the base the head. NotReproduced is the agent's note that it fixed
// a fault it did not reproduce exactly, and why. Escalate is
// the start escalation of a reproduction whose sandbox could not start:
// no command ran, and the human's answer runs the gate again. Unfiled: an
// alert filed the card, its issue carries no command, and the session
// whose change the gate judges filed nothing with file_repro.
type ReproResult struct {
	Ran           bool
	Command       string
	Exit          int
	Output        string
	BaseExit      int    `json:",omitempty"`
	ByAgent       bool   `json:",omitempty"`
	InTest        bool   `json:",omitempty"`
	NotReproduced string `json:",omitempty"`
	Escalate      string `json:",omitempty"`
	Unfiled       bool   `json:",omitempty"`
}

func (r ReproResult) Passed() bool { return !r.Ran || r.Exit == 0 }

// Reproduced: the command failed at the base and passes at the head, the
// fix proven against the report. A command the base passes
// too proves nothing (not reproduced at base); exit -1 at the base is no
// failure of the command but of its run. An in-test reproduction is a
// guard-class fix's (roadmap 194): main already holds the fixed
// condition, so no tree shows the bug — the command constructs the
// pre-fix state within the test itself, and the gate accepts its passing
// at the head with the base the head.
func (r ReproResult) Reproduced() bool { return r.Ran && r.Exit == 0 && (r.BaseExit > 0 || r.InTest) }
