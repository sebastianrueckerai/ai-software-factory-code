package factoryd

import (
	"maps"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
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

// slotFreeSources are the sources whose cards take no work slot: the unbound
// ones, and the fix-forward card of a red main, which a pause of the merge
// queue must not hold behind cards waiting in the merge gate. It keeps what
// Unbound takes away: its card_created event, its line bound, the work
// bound, replan and the heal pass's pull.
var slotFreeSources = append(slices.Clone(plans.UnboundSources), kernel.SourceMainFix)

// IsSlotFree reports whether agent card t is left out of the work bound's
// slots.
func IsSlotFree(t kernel.Task) bool { return slices.Contains(slotFreeSources, t.Source) }

// boundCards is the SQL condition of the cards the work bound covers.
var boundCards = "kind = 'agent' AND source NOT IN ('" + strings.Join(plans.UnboundSources, "', '") + "')"

// slotCards is the SQL condition of the cards that can hold a work slot.
var slotCards = "kind = 'agent' AND source NOT IN ('" + strings.Join(slotFreeSources, "', '") + "')"

// trackSteps are the harness steps whose session pods a card on track can
// run: a direct card's coding (RunSession) and every path
// PlanStepsFor gives a plan's run. An unknown track names none, which
// TrackNeed takes for an unmeasured step.
func trackSteps(track string) []string {
	switch track {
	case policy.TrackDirect:
		return []string{"coding", "coding-card"}
	case policy.TrackPlan:
		round, offMain := plans.ReplanStep{Origin: kernel.ReplanRound}, plans.ReplanStep{OffMain: true}
		return slices.Concat(PlanStepsFor(nil, plans.ReplanStep{}, false), PlanStepsFor(&plans.Plan{}, round, true),
			PlanStepsFor(&plans.Plan{}, offMain, true), PlanStepsFor(&plans.Plan{}, plans.ReplanStep{}, false))
	}
	return nil
}
