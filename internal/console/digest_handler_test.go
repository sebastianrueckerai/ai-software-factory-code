package console

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// The fold of a card's life answers a writer of the card's project with the card's digest in plain words,
// a line per step, then each open case under its ask, oldest first. It shows times in Europe/Berlin and refuses anyone else with 404.
func TestCardLifeFoldReadsTheDigestAndTheOpenCases(t *testing.T) {
	r := newRig(t)
	members(r)
	at := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	r.c.cfg.CardDigest = func(context.Context, string) (carddigest.CardDigest, error) {
		return carddigest.CardDigest{Steps: []carddigest.DigestStep{
			{N: 1, At: at, Kind: "filed", Actor: kernel.SourceWebhook, Outcome: "direct card", Count: 1},
			{N: 2, At: at.Add(time.Hour), Kind: "review", Outcome: "concerns, findings 4285c299662c d095c64ba7a3", Findings: []string{"4285c299662c", "d095c64ba7a3"}, Count: 1},
			{N: 3, At: at.Add(2 * time.Hour), Kind: "handover", Outcome: "Fix the vet finding first.", Count: 1},
		}}, nil
	}
	gate := r.seat(t, cases.Case{TaskID: "t-c", Kind: casekinds.CaseGateStop}, false)
	cap := r.seat(t, cases.Case{TaskID: "t-c", Kind: casekinds.CaseSessionCap}, false)
	r.seat(t, cases.Case{TaskID: "t-c", Kind: casekinds.CaseBudgetFloor}, false)
	for _, st := range []cases.CaseStep{
		{CaseID: gate.ID, Rung: 1, Actor: kernel.CheckinDecider, Outcome: cases.StepHandedUp, Found: "the review & the tests disagree"},
		{CaseID: cap.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepHandedUp},
		{CaseID: cap.ID, Rung: 3, Actor: "sebastian", Outcome: cases.StepInProgress},
	} {
		if _, err := r.pg.AppendCaseStep(t.Context(), st); err != nil {
			t.Fatal(err)
		}
	}
	ak, _ := memberLogin(t, r, "alice")
	rec := getPage(r, ak, "/tasks/t-c/digest")
	want := `<ol class="life-log"><li><time datetime="2026-11-18T10:00:00Z" data-layout="2 Jan 15:04">18 Nov 11:00</time> Filed by webhook: direct card.</li><li><time datetime="2026-11-18T11:00:00Z" data-layout="2 Jan 15:04">18 Nov 12:00</time> The model review: concerns, 2 findings.</li><li><time datetime="2026-11-18T12:00:00Z" data-layout="2 Jan 15:04">18 Nov 13:00</time> Handed over: <span class="quote">Fix the vet finding first.</span></li></ol>
<h4>The open ask: A step of the work ran past its time limit. How should the card go on?</h4><ul><li>The check-in passed it to the factory agent, and found: <span class="quote">the review &amp; the tests disagree</span></li></ul>
<h4>The open ask: The card used all 0 sessions. How should it go on?</h4><ul><li>The factory agent passed it to a human.</li><li>sebastian is weighing it.</li></ul>
<h4>The open ask: The card&#39;s money left does not pay its next session. How should it go on?</h4><p class="meta">Nobody has weighed this ask yet.</p>
`
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("the fold for alice = %d\n%s\nwant 200\n%s", rec.Code, rec.Body, want)
	}
	bk, _ := memberLogin(t, r, "bob")
	// the fold follows the board's sight: a member who cannot read the project has no card there
	if rec := getPage(r, bk, "/tasks/t-c/digest"); rec.Code != http.StatusNotFound {
		t.Fatalf("the fold for bob, who writes only demo = %d, want 404:\n%s", rec.Code, rec.Body)
	}
	// a reader of the project, who sees the board and its fold, loads it
	rk, _ := r.readerOfCode(t, "anna")
	if rec := getPage(r, rk, "/tasks/t-c/digest"); rec.Code != http.StatusOK {
		t.Fatalf("the fold for anna, who reads the project = %d, want 200:\n%s", rec.Code, rec.Body)
	}
	if rec := getPage(r, ak, "/tasks/t-none/digest"); rec.Code != http.StatusNotFound {
		t.Fatalf("the fold of no card = %d, want 404", rec.Code)
	}
}
