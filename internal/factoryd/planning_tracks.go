package factoryd

import (
	"maps"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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

// LabelNoise on a human-lane alert issue closes it as not a problem;
// LabelReal on an agent-lane one closed without a merge (a duplicate of a
// real alert) judges its alert real.
const (
	LabelNoise = "noise"
	LabelReal  = "real"
)

// StateRefused is the state label of an issue the intake made no card
// for: the heal pass leaves it be until the issue is edited or reopened.
const StateRefused = "state/refused"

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

// BootLabels are the labels factoryd creates on every project's repository
// at each reconcile (boot included), before anything files
// an issue or mirrors state onto one (Forgejo drops an unknown label name
// silently, an issue template's too): the track labels, the task states, the
// label of a routine's card, and the priority and severity labels intake
// reads (colours are #RRGGBB).
var BootLabels = map[string]string{
	"agent":                "#ededed",
	"human":                "#c2e0c6",
	"bug":                  "#cf222e",
	"improvement":          "#0e8a16",
	"routine":              "#006b75",
	LabelNoise:             "#bfbfbf",
	LabelReal:              "#d93f0b",
	StateRefused:           "#e99695",
	"state/queued":         "#ededed",
	"state/waiting-deps":   "#bfd4f2",
	"state/running":        "#1f6feb",
	"state/waiting-human":  "#d4a72c",
	"state/waiting-agent":  "#c5def5",
	"state/waiting-poster": "#fbca04",
	"state/waiting-image":  "#f9d0c4",
	"state/in-review":      "#8250df",
	"state/done":           "#2da44e",
	"state/failed":         "#cf222e",
	"state/closed":         "#6e7781",
	"priority/p0":          "#b60205",
	"priority/p1":          "#d93f0b",
	"priority/p2":          "#fbca04",
	"priority/p3":          "#c5def5",
	"severity/critical":    "#b60205",
	"severity/high":        "#d93f0b",
	"severity/medium":      "#fbca04",
	"severity/low":         "#c5def5",
}
