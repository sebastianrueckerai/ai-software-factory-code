package carddigest_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
)

// A card's steps read as UTC clock times under a line for each UTC day, so
// an agent quotes a step's time to a human without a sum of its own.
func TestTheDigestPrintsEachStepAtItsUTCClockTime(t *testing.T) {
	cet := time.FixedZone("CET", 3600)
	d := carddigest.CardDigest{Head: carddigest.DigestHead{Issue: 13, Status: "running", Gate: "session"},
		Steps: []carddigest.DigestStep{
			{N: 1, At: time.Date(2026, 12, 22, 19, 26, 0, 0, cet), Kind: "filed", Actor: "planner", Outcome: "direct card", Count: 1},
			{N: 2, At: time.Date(2026, 12, 22, 19, 10, 30, 0, time.UTC), Kind: "session", Actor: "2 big", Outcome: "running", Count: 1},
			{N: 3, At: time.Date(2026, 12, 23, 0, 5, 0, 0, time.UTC), Kind: "merged", Outcome: "main", Count: 1},
		}}
	want := "#13 · budget 0.00 spent 0.00 holds 0.00 EUR · running, session\n" +
		"2026-12-22 UTC\n" +
		"   1 18:26  filed by planner       → direct card\n" +
		"   2 19:10  session 2 big          → running\n" +
		"2026-12-23 UTC\n" +
		"   3 00:05  merged                 → main\n" +
		"flags: none\n"
	if got := d.Render(); got != want {
		t.Errorf("Render =\n%s\nwant\n%s", got, want)
	}
	if got := carddigest.ClockText(time.Date(2026, 12, 22, 21, 17, 59, 0, cet)); got != "20:17" {
		t.Errorf("ClockText = %q, want 20:17", got)
	}
}
