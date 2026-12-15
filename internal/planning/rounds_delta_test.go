package planning_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// roundsDeltaKey is the key of the card the round for t-plan's revision
// and due files: a hash of the plan, its revision and the dues.
func roundsDeltaKey(t *testing.T, revision int) string {
	t.Helper()
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%d", "t-plan", revision)
	fmt.Fprintf(h, "\n%s", "redirect_302 grant 9")
	return "delta-" + hex.EncodeToString(h.Sum(nil))[:8]
}

// A delta card joins the last round on top of its twelve cards: the
// round's cap does not count it, and it waits for the card of its round
// it names, never for the merged card of round 1 it also names.
func TestDeltaPassFilesTheDueRound(t *testing.T) {
	g := roundsNewGateway([]string{roundsDeltaFeature("redirects", "stats")}, nil, 0)
	w := roundsDeltaWorld(t, g)
	w.runner.DeltaPass(context.Background())
	fix, filed := w.roundsDeltaCard()
	tl, _ := w.objects.Get(context.Background(), "sessions/t-plan/timeline.jsonl")
	if !filed || !strings.Contains(string(tl), `"step":"delta_card"`) || strings.Contains(string(tl), `"step":"delta_refused"`) {
		t.Fatalf("the delta card filed %v; the plan's timeline:\n%s", filed, tl)
	}
	if fix.PlanKey != roundsDeltaKey(t, 2) {
		t.Fatalf("the delta card's key %q, want %q", fix.PlanKey, roundsDeltaKey(t, 2))
	}
	stats := w.cardsByKey()["stats"]
	deps, err := w.pg.Dependencies(context.Background(), fix.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) != 1 || deps[0].TaskID != stats.ID {
		t.Fatalf("task_deps of the delta card %v, want the stats card alone", deps)
	}
	if w.roundsCatchesOfKind(factoryd.CatchDeltaFiled) != 1 || g.chatsN() != 1 {
		t.Fatalf("%d filed marks, %d calls; want one each", w.roundsCatchesOfKind(factoryd.CatchDeltaFiled), g.chatsN())
	}
}

// A model that breaks the plan rules on every attempt ends the grant
// after three answers, naming the last rule broken.
func TestDeltaPassRefusesAfterThreeBrokenAnswers(t *testing.T) {
	broken := strings.Replace(roundsDeltaFeature("stats"), `"depends_on": ["stats"]`, `"depends_on": ["nowhere"]`, 1)
	g := roundsNewGateway([]string{broken}, nil, 0)
	w := roundsDeltaWorld(t, g)
	w.runner.DeltaPass(context.Background())
	if _, filed := w.roundsDeltaCard(); filed {
		t.Fatal("the broken answer filed")
	}
	if g.chatsN() != 3 {
		t.Fatalf("model calls = %d, want 3", g.chatsN())
	}
	tl, _ := w.objects.Get(context.Background(), "sessions/t-plan/timeline.jsonl")
	if !strings.Contains(string(tl), `"step":"delta_refused"`) || !strings.Contains(string(tl), "which is no card of the plan") {
		t.Fatalf("the plan's timeline:\n%s", tl)
	}
	if w.roundsCatchesOfKind(factoryd.CatchDeltaRefused) != 1 {
		t.Fatalf("%d refused marks, want one", w.roundsCatchesOfKind(factoryd.CatchDeltaRefused))
	}
}

// A round that runs twice for the same due, as after a restart between
// the filing and its mark, files one card: the key is the due's, not the
// answer's.
func TestDeltaRoundFilesOneCardForADueRunTwice(t *testing.T) {
	g := roundsNewGateway([]string{roundsDeltaFeature("stats"), roundsDeltaFeature("stats")}, nil, 0)
	w := roundsDeltaWorld(t, g)
	w.roundsSet("t-plan", "done")
	w.runner.DeltaPass(context.Background())
	// the restart between the filing and its mark shows as the mark's loss
	if _, err := w.pg.DB().Exec(`DELETE FROM plan_catches WHERE kind = 'delta_filed'`); err != nil {
		t.Fatal(err)
	}
	w.runner.DeltaPass(context.Background())
	n := 0
	for k := range w.cardsByKey() {
		if strings.HasPrefix(k, "delta-") {
			n++
		}
	}
	if n != 1 || g.chatsN() != 2 {
		t.Fatalf("%d delta cards after the due ran twice with %d calls, want one card", n, g.chatsN())
	}
}
