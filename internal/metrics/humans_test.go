package metrics_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

// humansFixture seeds sf/code:
//
//	h1  Sep 29 08:00 -> Oct 3 08:00 (96 h): in-review Oct 1 09:30, waiting-human Oct 1 10:00, running Oct 1 15:00
//	h2  Oct 1 08:00 -> Oct 3 08:00 (48 h): waiting-poster Oct 2 08:00, never left
//	h3  Oct 6 08:00 -> Oct 8 14:00 (54 h): in-review Oct 7 11:00, running Oct 7 12:00
//	h4  Sep 18 08:00 -> Sep 20 10:00 (50 h), previous: in-review Sep 18 12:00, waiting-human Sep 19 08:00, running Sep 19 19:00
//	h5  running, no end
func humansFixture(t *testing.T) *factoryd.PGStore {
	s := freshStore(t)
	put(t, s, card{id: "h1", repo: "sf/code", created: utc(9, 29, 8, 0), finished: utc(10, 3, 8, 0)})
	put(t, s, card{id: "h2", repo: "sf/code", created: utc(10, 1, 8, 0), finished: utc(10, 3, 8, 0)})
	put(t, s, card{id: "h3", repo: "sf/code", created: utc(10, 6, 8, 0), finished: utc(10, 8, 14, 0)})
	put(t, s, card{id: "h4", repo: "sf/code", created: utc(9, 18, 8, 0), finished: utc(9, 20, 10, 0)})
	put(t, s, card{id: "h5", repo: "sf/code", status: "running", created: utc(10, 8, 8, 0)})
	status(t, s, "sf/code", "h1", utc(10, 1, 9, 30), "in-review")
	status(t, s, "sf/code", "h1", utc(10, 1, 9, 45), "in-review") // the gate sets it again on every pass: the same review
	status(t, s, "sf/code", "h1", utc(10, 1, 10, 0), "waiting-human")
	status(t, s, "sf/code", "h1", utc(10, 1, 15, 0), "running")
	status(t, s, "sf/code", "h2", utc(10, 2, 8, 0), "waiting-poster")
	status(t, s, "sf/code", "h3", utc(10, 7, 11, 0), "in-review")
	status(t, s, "sf/code", "h3", utc(10, 7, 12, 0), "running")
	status(t, s, "sf/code", "h4", utc(9, 18, 12, 0), "in-review")
	status(t, s, "sf/code", "h4", utc(9, 19, 8, 0), "waiting-human")
	status(t, s, "sf/code", "h4", utc(9, 19, 19, 0), "running")
	return s
}

// Human blocked is the share of the done cards' lifetime spent waiting for a
// human or the poster; a wait still open at the finish runs to it.
func TestHumanBlockedIsTheShareOfLifetimeWaiting(t *testing.T) {
	r := reportOf(t, humansFixture(t), "sf/code")
	// (5 h + 24 h) / (96 + 48 + 54) h; b5 29 / 144; previous 11 / 50
	wantFigure(t, "human blocked", r.HumanBlocked, metrics.Figure{Value: 29.0 / 198, Prev: 0.22, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0.22, 0, 29.0 / 144, 0}})
}

// Review acceptance is the share of reviewed done cards whose first review
// went on to closing or waiting for a human instead of back to running.
func TestReviewAcceptanceCountsReviewsThatDidNotSendTheCardBack(t *testing.T) {
	r := reportOf(t, humansFixture(t), "sf/code")
	// h1 accepted, h3 sent back, h2 never reviewed -> 1 of 2; previous h4 1 of 1; weeks by the review's week
	wantFigure(t, "review acceptance", r.ReviewAcceptance, metrics.Figure{Value: 0.5, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1, 0, 1, 0}})
}

// Interventions are the human-sourced events of the project's cards, or of a
// task no row knows, per done card; a roll card's, another project's and the
// factory's own events count for none.
func TestInterventionsCountHumanEventsPerDoneCard(t *testing.T) {
	s := humansFixture(t)
	put(t, s, card{id: "r1", repo: "sf/code", source: "roll", created: utc(10, 3, 8, 0), finished: utc(10, 3, 9, 0)})
	for _, e := range []struct {
		task, via string
		at        [4]int
		repo      string
	}{
		{"h1", kernel.ViaButton, [4]int{10, 1, 9, 0}, "sf/code"},
		{"h1", kernel.ViaChat, [4]int{10, 2, 9, 0}, "sf/code"},
		{"h2", kernel.ViaConsole, [4]int{10, 2, 10, 0}, "sf/code"},
		{"ghost", kernel.ViaChat, [4]int{10, 4, 10, 0}, "sf/code"},
		{"h3", kernel.ViaWebhook, [4]int{10, 7, 9, 0}, "sf/code"},
		{"h4", kernel.ViaButton, [4]int{9, 19, 9, 0}, "sf/code"},
		{"r1", kernel.ViaButton, [4]int{10, 3, 8, 30}, "sf/code"},
		{"h1", kernel.ViaFactoryd, [4]int{10, 2, 11, 0}, "sf/code"},
		{"o1", kernel.ViaButton, [4]int{10, 2, 12, 0}, "sf/other"},
	} {
		event(t, s, e.repo, e.task, "comment", e.via, utc(e.at[0], e.at[1], e.at[2], e.at[3]), nil)
	}
	r := reportOf(t, s, "sf/code")
	// 5 events over the window's 3 done cards (the roll card is none); previous 1 over 1; b5 4 over 2
	wantFigure(t, "interventions", r.Interventions, metrics.Figure{Value: 5.0 / 3, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1, 0, 2, 1}})
}

// Escalations count the project's escalation alerts per week; the escalated
// share is the done cards among them.
func TestEscalationsAndTheEscalatedShare(t *testing.T) {
	s := humansFixture(t)
	put(t, s, card{id: "o1", repo: "sf/other", created: utc(10, 1, 8, 0), finished: utc(10, 2, 8, 0)})
	alertRow(t, s, "escalation", "h1", utc(10, 2, 9, 0), "")
	alertRow(t, s, "escalation", "h2", utc(10, 3, 9, 0), "")
	alertRow(t, s, "escalation", "h5", utc(10, 9, 9, 0), "")
	alertRow(t, s, "escalation", "h4", utc(9, 19, 9, 0), "")
	alertRow(t, s, "escalation", "o1", utc(10, 2, 9, 0), "")
	r := reportOf(t, s, "sf/code")
	wantFigure(t, "escalations", r.Escalations, metrics.Figure{Value: 3, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1, 0, 2, 1}})
	// h1 and h2 of the window's 3 done cards; previous h4 of 1
	wantFigure(t, "escalated share", r.EscalatedShare, metrics.Figure{Value: 2.0 / 3, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1, 0, 1, 0}})
}
