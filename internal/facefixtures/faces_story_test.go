package facefixtures_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/facefixtures"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// For the plan's fixed facts, three sessions spent the card's 4.00 EUR. Ten review findings
// were open before the last session and 8 are open now. The story states both counts and
// credits the session with no fix.
func TestTheStoryOf2004(t *testing.T) {
	x := fixture(t, facefixtures.GroupCase, string(factoryd.CaseBudgetFloor))
	f := x.facts
	f.BudgetEUR, f.SpentEUR, f.LeftEUR, f.Attempts, f.Checks = 4, 4, 0, 3, "green"
	var before []string
	for _, s := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		before = append(before, factoryd.FindingID("finding "+s))
	}
	f.Findings, f.ReviewFindings, f.AuditFindings = before[2:], before[2:], nil
	f.LastSession = &factoryd.LastSessionFacts{CostEUR: 2, Pushed: true, Judged: []string{"review"}, Review: before}
	face := factoryd.FaceOf(x.c, f)
	got := face.Story
	want := factoryd.Story{Planned: "This card builds “The three faults end to end: priced, asked, funded”.",
		Happened: "It spent 4.00 of 4.00 EUR in 3 sessions. Before the last session, 10 review findings were open.",
		Left:     "8 findings are open. A session's worth costs about 1.33 EUR, from its 3 sessions so far."}
	if got.Planned != want.Planned || got.Happened != want.Happened || got.Left != want.Left {
		t.Errorf("the story is\n %q\n %q\n %q\nwant\n %q\n %q\n %q", got.Planned, got.Happened, got.Left, want.Planned, want.Happened, want.Left)
	}
	// one number: the why and the room's money name the 4.00 / 3 = 1.33
	// EUR session's worth the story prices and the 0.40 EUR the gates
	// need, with 0.00 EUR left, rounded up to the cent
	if ask, why := "The card's money left does not pay its next session, and 8 review findings are open. How should it go on?", "The card has 0.00 EUR left, the review and the audit need 0.40 EUR for themselves, and the card needs 1.74 EUR more to pay its next session."; face.Ask != ask || face.Why != why {
		t.Errorf("ask %q, why %q; want %q, %q", face.Ask, face.Why, ask, why)
	}
	room := slices.IndexFunc(face.Answers, func(a factoryd.Answer) bool { return a.Action == factoryd.ActExtend })
	if room < 0 || face.Answers[room].Defaults(f)["money"] != "yes" || factoryd.RoomFor(f.CaseFacts, 1, true).EUR != 1.74 {
		t.Errorf("the room's money is not the why's 1.74 EUR: %+v", face.Answers)
	}
	// sessions cheaper than the opening: the why names the opening's 0.60
	// EUR and the gates' 0.40 EUR as one sum, and the story names no other
	// price
	f.SpentEUR = 1.2
	face = factoryd.FaceOf(x.c, f)
	if ask, why, left := "The card's money left does not pay its next session, and 8 review findings are open. How should it go on?",
		"The card has 0.00 EUR left, the review and the audit need 0.40 EUR for themselves, and the card needs 1.00 EUR more to pay its next session.",
		"8 findings are open."; face.Ask != ask || face.Why != why || face.Story.Left != left {
		t.Errorf("ask %q, why %q, left %q; want %q, %q, %q", face.Ask, face.Why, face.Story.Left, ask, why, left)
	}
}

// The card editor's edit of the newest ask stands over the composed face. The headline is
// the ask, no why line stands, and the summary, detail and offers are the edit's. The story
// keeps only texts quoted under their writer. An edit of an older ask leaves the face.
func TestAnEditStandsOverTheComposedFace(t *testing.T) {
	x := fixture(t, facefixtures.GroupCase, string(factoryd.CaseCheckinHuman))
	c := *x.fx.Case
	composed := factoryd.CaseFace(c, x.fx.Task, *x.fx.Ask)
	effects := map[string]string{}
	for i, o := range composed.Offers {
		effects[o.Value] = fmt.Sprintf("Choice %d starts a new step.", i+1)
	}
	c.Edit = &factoryd.CardEdit{Headline: "The nightly snapshots live in Postgres, which the plan rules out.",
		Summary: "The card was to keep the nightly snapshots.", Effects: effects, Detail: "Where the snapshots live is still open.", AskAt: x.fx.Ask.At}
	face := factoryd.CaseFace(c, x.fx.Task, *x.fx.Ask)
	if face.Ask != c.Edit.Headline || face.Why != "" || face.Summary != c.Edit.Summary || face.Detail != c.Edit.Detail || !face.Edited ||
		face.Money != "It spent 1.12 of 2.00 EUR in 1 session." {
		t.Errorf("ask %q, why %q, summary %q, detail %q, money %q; want the edit's levels and the money line", face.Ask, face.Why, face.Summary, face.Detail, face.Money)
	}
	if len(face.Offers) != len(composed.Offers) || len(face.Offers) == 0 {
		t.Fatalf("offers %v, want the composed %v", face.Offers, composed.Offers)
	}
	for i, o := range face.Offers {
		if want := fmt.Sprintf("Choice %d starts a new step.", i+1); o.Effect != want || o.Label != composed.Offers[i].Label {
			t.Errorf("offer %d: %q / %q, want %q / %q", i, o.Label, o.Effect, composed.Offers[i].Label, want)
		}
	}
	for _, l := range []string{face.Story.Planned, face.Story.Happened, face.Story.Left, face.Story.View, face.Story.Reason} {
		if _, _, quoted := factoryd.QuotedLine(l); l != "" && !quoted {
			t.Errorf("the edited story holds the composed line %q", l)
		}
	}
	c.Edit.AskAt = x.fx.Ask.At.Add(-time.Minute)
	if stale := factoryd.CaseFace(c, x.fx.Task, *x.fx.Ask); stale.Edited || stale.Ask != composed.Ask || stale.Why != composed.Why {
		t.Errorf("an edit of an older ask shows %q / %q, want the composed %q / %q", stale.Ask, stale.Why, composed.Ask, composed.Why)
	}
}
