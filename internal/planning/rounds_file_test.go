package planning_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The second round's filing puts the merged cards of round 1 first, as
// revision 1 has them, then the planner's new cards stamped round 2.
func TestFilePartFilesARoundOnTopOfTheSettled(t *testing.T) {
	w := roundsWorld(t)
	w.roundsMergeFirstRound()
	one, _ := w.roundsStored(0)
	res := w.roundsFileSecondRound()
	if res.Revision != 2 || len(res.Findings) != 0 {
		t.Fatalf("filed %+v, want revision 2", res)
	}
	p, n := w.roundsStored(0)
	if n != 2 || p.Round != 2 || len(p.Cards) != 5 {
		t.Fatalf("revision %d round %d with %d cards, want revision 2 round 2 with 5 cards", n, p.Round, len(p.Cards))
	}
	if !reflect.DeepEqual(p.Cards[:3], one.Cards) {
		t.Fatalf("settled cards %+v, want revision 1's %+v", p.Cards[:3], one.Cards)
	}
	for i, key := range []string{"stats", "integration"} {
		if c := p.Cards[3+i]; c.Key != key || c.Round != 2 {
			t.Errorf("card %d is %s of round %d, want %s of round 2", 4+i, c.Key, c.Round, key)
		}
	}
}

// A refused filing stores nothing: the newest revision stays 1.
func (w *world) roundsWantRevision(want int) {
	w.t.Helper()
	if _, n := w.roundsStored(0); n != want {
		w.t.Fatalf("newest revision %d, want %d", n, want)
	}
}

// A settled card stays on main: a revert naming it is refused at the
// revert door, and the replan's filing names the settled card once, not
// replanFindings' kept-key line. A key named twice is the revert's own
// finding. A refused round stores nothing.
func TestFilePartRefusesASettledKeyInTakeOffMain(t *testing.T) {
	w := roundsWorld(t)
	w.roundsMergeFirstRound()
	w.roundsSet("t-plan", "running")
	w.roundsAsk(map[string]any{"origin": kernel.ReplanPerson, "by": "ana", "revision": 1, "round": 2, "off_main": true})
	res, err := w.roundsFile(roundsStepRevert, answers.RevertAnswer{Cards: []answers.Revert{{Key: "links-api", Reason: "its work breaks the redirects"}}})
	if err != nil || len(res.Findings) != 0 {
		t.Fatalf("the revert: %+v, %v", res, err)
	}
	res, err = w.roundsFile(roundsStepReplan, w.roundsReplanAnswer(roundsStatsCard(), roundsIntegration()))
	want := []string{"plan: `take_off_main` names card links-api, settled in round 1: it stays on main as it is. A human's off-main replan can take it off main"}
	if err != nil || res.Revision != 0 || !slices.Equal(res.Findings, want) {
		t.Fatalf("take_off_main links-api: filed %+v, %v; want the findings %q", res, err, want)
	}
	for _, f := range res.Findings {
		if strings.Contains(f, "which this revision keeps") {
			t.Fatalf("finding %q asks to leave a settled key out", f)
		}
	}
	w.roundsWantRevision(1)

	// a key named twice is the revert's own finding
	w2 := roundsWorld(t)
	w2.roundsMergeFirstRound()
	w2.roundsSet("t-plan", "running")
	w2.roundsAsk(map[string]any{"origin": kernel.ReplanPerson, "by": "ana", "revision": 1, "round": 2, "off_main": true})
	res, err = w2.roundsFile(roundsStepRevert, answers.RevertAnswer{Cards: []answers.Revert{{Key: "links-api", Reason: "x"}, {Key: "links-api", Reason: "y"}}})
	again := []string{"plan: the card links-api is named twice"}
	if err != nil || !slices.Equal(res.Findings, again) {
		t.Fatalf("take_off_main twice: filed %+v, %v; want the revert's finding %q", res, err, again)
	}
}

// A settled card stays on main: a revert naming it is refused at the
// revert door, and the replan's filing names the settled card once, not
// replanFindings' kept-key line. A key named twice is the revert's own
// finding. A refused round stores nothing.
