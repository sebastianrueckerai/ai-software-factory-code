package factoryd

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// The labels intake reads off a new issue (roadmap 225): human files a
// person's card; agent or bug, or none of these, a card on the direct
// track; plan one on the plan track; backlog or improvement files none,
// the issue holding an interest until a writer's label commits it.
const (
	LabelHuman   = "human"
	LabelAgent   = "agent"
	LabelPlan    = "plan"
	LabelBacklog = "backlog"
)

// trackLabels are the track labels of tracks, which every project's
// repository carries beside BootLabels: plan only where there is a plan
// track.
func trackLabels(tracks policy.Tracks) map[string]string {
	out := map[string]string{LabelBacklog: "#c5def5"}
	if tracks.Plan != nil {
		out[LabelPlan] = "#5319e7"
	}
	return out
}

// ProjectIssueLabels are the labels every project's repository carries:
// BootLabels and the track labels of tracks, the project's process's.
func ProjectIssueLabels(tracks policy.Tracks) map[string]string {
	wanted := maps.Clone(BootLabels)
	maps.Copy(wanted, trackLabels(tracks))
	return wanted
}

// IssueTrack is intake's track rule, the same for every process: human
// wins; then agent or bug asks for the direct track; then plan for the
// plan track where the process has one; then backlog or improvement, and
// plan where the process has no plan track, file no card (""). An issue
// with none of these labels is a direct card whose track is open where
// the process has a plan track: its filer named none, and the track step
// decides it.
func IssueTrack(names []string, tracks policy.Tracks) (track string, open bool) {
	has := func(n string) bool { return slices.Contains(names, n) }
	switch {
	case has(LabelHuman):
		return LabelHuman, false
	case has(LabelAgent) || has("bug"):
		return policy.TrackDirect, false
	case has(LabelPlan) && tracks.Plan != nil:
		return policy.TrackPlan, false
	case has(LabelPlan) || has(LabelBacklog) || has("improvement"):
		return "", false
	}
	return policy.TrackDirect, tracks.Plan != nil
}

// unboundSources are the sources of the agent cards the work bound leaves
// out: a roll and a factory pull request's card verify a pull request and
// start no session pod, which the bound protects, while CI has its own
// bound; a screening reads an issue, a plan's prover writes its blind
// proofs and files no issue, a group revert's agent card works while the
// merge queue stands paused, and none waits for a work slot.
var unboundSources = append([]string{kernel.SourceRoll, kernel.SourceScreening, kernel.SourceProver, kernel.SourceGroupRevert}, alerts.FactoryPRSourceList...)

// IsUnbound reports whether agent card t runs outside the work bound.
func IsUnbound(t kernel.Task) bool { return slices.Contains(unboundSources, t.Source) }

// slotFreeSources are the sources whose cards take no work slot: the unbound
// ones, and the fix-forward card of a red main, which a pause of the merge
// queue must not hold behind cards waiting in the merge gate. It keeps what
// Unbound takes away: its card_created event, its line bound, the work
// bound, replan and the heal pass's pull.
var slotFreeSources = append(slices.Clone(unboundSources), kernel.SourceMainFix)

// IsSlotFree reports whether agent card t is left out of the work bound's
// slots.
func IsSlotFree(t kernel.Task) bool { return slices.Contains(slotFreeSources, t.Source) }

// boundCards is the SQL condition of the cards the work bound covers.
var boundCards = "kind = 'agent' AND source NOT IN ('" + strings.Join(unboundSources, "', '") + "')"

// slotCards is the SQL condition of the cards that can hold a work slot.
var slotCards = "kind = 'agent' AND source NOT IN ('" + strings.Join(slotFreeSources, "', '") + "')"

// trackClass is the class a card on track of project p's process starts.
func trackClass(p kernel.Project, track string) (string, bool) {
	tr, ok := p.Tracks.Track(track)
	return tr.Class, ok && tr.Class != ""
}

// errNoTrack refuses a card of project p, whose process has no direct
// track: a project on agents none, or one whose process is not in force.
func errNoTrack(p kernel.Project) error {
	return fmt.Errorf("project %s follows no process with a direct track", p.Name)
}

// fileEntry is the entry of agent task t, which factoryd files as the bot
// (FileAgentTask), into project p's process: queued on the direct track
// with its class. A roll and a factory pull request's card follow no
// process of their own: their run verifies the pull request linked to
// them, under the work bound's exemption (FileFactoryPRTask).
func fileEntry(p kernel.Project, t kernel.Task) (kernel.Task, error) {
	class, ok := trackClass(p, policy.TrackDirect)
	if !ok {
		return kernel.Task{}, errNoTrack(p)
	}
	t.Kind, t.Status, t.Track, t.RequiredCapabilities = "agent", "queued", policy.TrackDirect, []string{class}
	if !IsUnbound(t) {
		t.Process = p.Process
	}
	return t, nil
}

// trackSteps are the harness steps whose session pods a card on track can
// run: a direct card's coding (RunSession) and every path
// PlanStepsFor gives a plan's run. An unknown track names none, which
// TrackNeed takes for an unmeasured step.
func trackSteps(track string) []string {
	switch track {
	case policy.TrackDirect:
		return []string{"coding", "coding-card"}
	case policy.TrackPlan:
		round, offMain := ReplanStep{Origin: kernel.ReplanRound}, ReplanStep{OffMain: true}
		return slices.Concat(PlanStepsFor(nil, ReplanStep{}, false), PlanStepsFor(&Plan{}, round, true),
			PlanStepsFor(&Plan{}, offMain, true), PlanStepsFor(&Plan{}, ReplanStep{}, false))
	}
	return nil
}
