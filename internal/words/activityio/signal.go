package activityio

import (
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// TaskSignal is a signal's payload: who acted, what they wrote, and on
// which pull request (0 for an issue event). The workflow counts a pull
// request signal only for the pull request it opened itself.
type TaskSignal struct {
	Author  string
	Body    string
	PR      int64
	Comment int64     // the issue comment's id, for human_comment
	At      time.Time // when the comment or review was made; zero for a signal from before dates
	// Revision and Index are the plan question plan_answered answers.
	Revision int
	Index    int
	// Image and Refusal are image_ready's: the image the card waited on,
	// and why it does not run on it ("" when it does).
	Image   string `json:",omitempty"`
	Refusal string `json:",omitempty"`
	// Case is case_resolved's.
	Case *CaseSignal `json:",omitempty"`
}

// CaseSignal is case_resolved's payload: the case, its resolution, who
// resolved it on which rung, and the issue comment that carries the
// answer (0 when none), so the webhook's copy of that comment is not a
// second answer. Again is the case whose question this case asks again
// (its fact asks_again), 0 for none: a run that waits on Again takes this
// case as its own (versionAskedAgainCase).
type CaseSignal struct {
	CaseID  int64
	Rung    int
	By      string
	Res     cases.Resolution
	Comment int64
	Again   int64 `json:",omitempty"`
}
