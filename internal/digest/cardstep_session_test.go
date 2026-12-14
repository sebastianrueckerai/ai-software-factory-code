package digest_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestACardStepReturnsASessionsLinesAndItsTranscriptRead(t *testing.T) {
	g := skeleton(t)
	want := "#1410 step 2 of 8 at " + g.stepStamp(41) + "\n" +
		"   2 +0:41   session 1 small        → pushed a1b2c3d, 0.41 EUR, 23 calls\n" +
		"session s-1-41, 3 timeline lines:\n" +
		" +0:41   line 1  session_start: attempt 1, model factory/small\n" +
		" +0:55   line 2  session_end: attempt 1, model factory/small, outcome pushed, started " + g.at(41).Format("2006-01-02T15:04:05Z07:00") + ", summary done\n" +
		" +0:55   line 3  pushed: branch factory/t1410, commit a1b2c3d4e5f6a7b8\n" +
		"transcript: read s-1-41 n 1\n"
	if got := g.stepStep(cardID, 2); got != want {
		t.Fatalf("CardStep =\n%s\nwant\n%s", got, want)
	}
	if third := g.stepStep(cardID, 8); !strings.HasSuffix(third, "\ntranscript: read s-5-600 n 3\n") {
		t.Fatalf("CardStep of the card's third session =\n%s\nwant its read with n 3", third)
	}
	none, err := g.r.CardStep(t.Context(), cardID, 8, "card", func(string, int) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(none, "transcript:") {
		t.Fatalf("CardStep with no read to name =\n%s\nwant no transcript line", none)
	}
}

// A prover's session holds the plan's blind proofs: its step points at no transcript.
func TestACardStepPointsAtNoTranscriptOfAProver(t *testing.T) {
	g := bareDigest(t, 20)
	g.task(kernel.Task{ID: "t-plan", Kind: "agent", Repository: "sf/app", IssueNumber: 1300, Status: "running", Track: policy.TrackPlan})
	g.card(func(c *kernel.Task) { c.Source, c.Parent, c.IssueNumber = factoryd.SourceProver, "t-plan", 0 })
	id := g.session(1, 5, 1, "reported")
	got := g.stepStep(cardID, 2)
	if !strings.Contains(got, "session "+id+", 2 timeline lines:") || strings.Contains(got, "transcript:") {
		t.Fatalf("CardStep =\n%s\nwant the session's lines and no transcript line", got)
	}
}

func TestACardStepRefusesAnUnknownStep(t *testing.T) {
	g := skeleton(t)
	for _, n := range []int{0, 9} {
		_, err := g.r.CardStep(t.Context(), cardID, n, "card", stepRead)
		if want := "#1410 has steps 1 to 8; card numbers them"; err == nil || err.Error() != want {
			t.Fatalf("CardStep(%d) error = %v, want %q", n, err, want)
		}
	}
}

// Each kind's detail is its source row in full: the card row for the filing, the timeline line
// for a gate and a check-in, the event for an answer.
func TestACardStepReturnsEachKindsSource(t *testing.T) {
	g := skeleton(t)
	for _, tc := range []struct {
		n    int
		want []string
	}{
		{1, []string{"\nfiled by planner, track direct, budget 5.00 EUR\n", "\nplan #1344 session-metrics, revision 2\n", "\ndepends on #1402 (done)\n"}},
		{3, []string{"\nfindings:\n- " + idA + " " + findingA + "\n- " + idB + " " + findingB + "\n", "\nsummary: two reads miss the repository\n", "\nverdict: concerns\n"}},
		{4, []string{"\nmoment gate, decision handover, 4 tool calls, 0.00 EUR\n", "\n- " + idA + " confirmed: " + findingA + "\n"}},
		{6, []string{"\nanswer: Grant one session\ncomment: 27002\n"}},
	} {
		stepContains(t, "CardStep", g.stepStep(cardID, tc.n), tc.want...)
	}
}

// The filing's detail ends with the card's objective, as filed.
func TestACardStepOfTheFilingEndsWithTheObjective(t *testing.T) {
	g := newDigest(t, 20, func(c *kernel.Task) { c.Objective = "Make the door open\nand close." })
	stepContains(t, "CardStep", g.stepStep(cardID, 1), ", budget 5.00 EUR\nobjective:\nMake the door open\nand close.\n")
}
