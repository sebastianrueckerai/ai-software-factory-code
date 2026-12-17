package activityio

import "time"

// ImagePark is a card parked on a sandbox image (image_parks): the image
// it waits for, the tool and need it asked for ("" for a session start
// whose image had no pin in force), its tool card and that card's issue
// ("" and 0 for none), why no image comes ("" while one may), when it
// parked and when it was woken (nil while it waits).
type ImagePark struct {
	Task, Project, Target string
	Tool, Need            string
	ToolTask              string
	ToolIssue             int64
	Refused               string
	RefusedKind           ParkRefusalKind `json:",omitempty"`
	CreatedAt             time.Time
	WokenAt               *time.Time `json:",omitempty"`
}

// A ParkRefusalKind is why the imager woke a park without its image; ""
// on a park that no wake refused, or that the release before the kind
// woke.
type ParkRefusalKind string

// ToolPark is ParkForTool's answer: the park; Ask, a question for a human,
// where the ask repeats one the factory refused or one whose image
// arrived; Note, the next session's line, where the park refuses the ask
// (parkRefusal).
type ToolPark struct {
	Park      ImagePark
	Ask, Note string
}

// ToolRefused is the next session's line on park p's refusal.
func ToolRefused(tool, refusal string) string {
	return "The tool " + tool + " did not arrive: " + refusal + ". This session runs on the image the card ran on before."
}
