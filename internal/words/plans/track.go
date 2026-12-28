package plans

import (
	"fmt"
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// UnboundSources are the sources of the agent cards the work bound leaves
// out: a roll and a factory pull request's card verify a pull request and
// start no session pod, which the bound protects, while CI has its own
// bound; a screening reads an issue, a plan's prover writes its blind
// proofs and files no issue, a group revert's agent card works while the
// merge queue stands paused, and none waits for a work slot.
var UnboundSources = append([]string{kernel.SourceRoll, kernel.SourceScreening, kernel.SourceProver, kernel.SourceGroupRevert}, alerts.FactoryPRSourceList...)

// IsUnbound reports whether agent card t runs outside the work bound.
func IsUnbound(t kernel.Task) bool { return slices.Contains(UnboundSources, t.Source) }

// TrackClass is the class a card on track of project p's process starts.
func TrackClass(p kernel.Project, track string) (string, bool) {
	tr, ok := p.Tracks.Track(track)
	return tr.Class, ok && tr.Class != ""
}

// ErrNoTrack refuses a card of project p, whose process has no direct
// track: a project on agents none, or one whose process is not in force.
func ErrNoTrack(p kernel.Project) error {
	return fmt.Errorf("project %s follows no process with a direct track", p.Name)
}

// FileEntry is the entry of agent task t, which factoryd files as the bot
// (FileAgentTask), into project p's process: queued on the direct track
// with its class. A roll and a factory pull request's card follow no
// process of their own: their run verifies the pull request linked to
// them, under the work bound's exemption (FileFactoryPRTask).
func FileEntry(p kernel.Project, t kernel.Task) (kernel.Task, error) {
	if t.Source == kernel.SourcePart { // no session works on it, so it needs no class
		t.Kind, t.Status, t.Track = "agent", "queued", policy.TrackDirect
		return t, nil
	}
	class, ok := TrackClass(p, policy.TrackDirect)
	if !ok {
		return kernel.Task{}, ErrNoTrack(p)
	}
	t.Kind, t.Status, t.Track, t.RequiredCapabilities = "agent", "queued", policy.TrackDirect, []string{class}
	if !IsUnbound(t) {
		t.Process = p.Process
	}
	return t, nil
}
