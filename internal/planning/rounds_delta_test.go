package planning_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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

// A card that breaks a plan rule goes back to the model with the rule it
// broke, and the corrected answer files. The second call's input labels
// the refused answer and the rule.
func TestDeltaPassCorrectsABrokenRule(t *testing.T) {
	broken := strings.Replace(roundsDeltaFeature("stats"), `"depends_on": ["stats"]`, `"depends_on": ["nowhere"]`, 1)
	g := roundsNewGateway([]string{broken, roundsDeltaFeature("stats")}, nil, 0)
	w := roundsDeltaWorld(t, g)
	w.runner.DeltaPass(context.Background())
	if _, filed := w.roundsDeltaCard(); !filed {
		t.Fatal("the corrected answer did not file")
	}
	if g.chatsN() != 2 {
		t.Fatalf("model calls = %d, want 2", g.chatsN())
	}
	second := g.lastInput()
	if !strings.Contains(second, "which is no card of the plan") || !strings.Contains(second, `"depends_on":["nowhere"]`) {
		t.Fatalf("the second call's input lacks the broken rule or the answer that broke it:\n%s", second)
	}
	if want := `"refused":{"what":"your earlier answers of this round, each refused for the plan rule in its why","answers":[{"answer":{"card":`; !strings.Contains(second, want) {
		t.Fatalf("the second call's input does not label its refused answers %q:\n%s", want, second)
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

// A delta round whose answers the model cuts at their limit on every
// rung of the answer ladder ends refused once, the refusal naming the
// cut, with no attempt after it.
func TestDeltaPassRefusesARoundOfCutAnswers(t *testing.T) {
	g := roundsNewGateway([]string{`{"`}, []string{"length", "length", "length"}, 0)
	w := roundsDeltaWorld(t, g)
	w.runner.DeltaPass(context.Background())
	if n := w.roundsCatchesOfKind(factoryd.CatchDeltaRefused); n != 1 {
		t.Fatalf("%d refused marks, want exactly 1", n)
	}
	if g.chatsN() != 3 {
		t.Fatalf("model calls = %d, want the ladder's 3", g.chatsN())
	}
	tl, _ := w.objects.Get(context.Background(), "sessions/t-plan/timeline.jsonl")
	if !strings.Contains(string(tl), `"step":"delta_refused"`) || !strings.Contains(string(tl), "cut at the output limit") {
		t.Fatalf("the plan's timeline:\n%s", tl)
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

// The criteria pass makes no model call: with a delta round due beside
// another plan whose criteria are all met, it ends at once and closes the
// other plan.
func TestCriteriaPassMakesNoModelCall(t *testing.T) {
	g := roundsNewGateway([]string{roundsDeltaFeature("stats")}, nil, time.Minute)
	w := roundsDeltaWorld(t, g)
	w.roundsOtherPlan(t, true)
	start := time.Now()
	w.runner.CriteriaPass(context.Background())
	tl, _ := w.objects.Get(context.Background(), "sessions/t-z/timeline.jsonl")
	if g.chatsN() != 0 || time.Since(start) > 30*time.Second || !strings.Contains(string(tl), `"event":"`+factoryd.EventPlanClosed+`"`) {
		t.Fatalf("%d model calls, took %s; t-z's timeline:\n%s", g.chatsN(), time.Since(start), tl)
	}
}

// The delta pass goes round robin: a plan whose round fails does not hold
// the rest back, and the next pass goes on with the plan it skipped.
func TestDeltaPassGoesRoundRobin(t *testing.T) {
	g := roundsNewGateway([]string{roundsDeltaFeature("stats")}, nil, 0)
	for i := range g.statuses {
		_ = i
	}
	g.statuses = []int{500}
	w := roundsDeltaWorld(t, g)
	w.roundsOtherPlan(t, false)
	pass := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		w.runner.DeltaPass(ctx)
	}
	pass()
	if n := g.chatsN(); n != 2 {
		t.Fatalf("after the first pass %d calls, want 2, the round's call and its one retry: the second round did not fit", n)
	}
	pass()
	if n := g.chatsN(); n != 4 {
		t.Fatalf("after the second pass %d calls, want 4: the pass must go on with t-z", n)
	}
	if got := g.lastInput(); !strings.Contains(got, `"c1"`) {
		t.Fatalf("the second pass's last call is not about t-z:\n%s", got)
	}
}

// roundsGateRun records the criteria gate's run on the plan: outcome
// started, with reason, on the mark mark ("now": the gate's mark on the
// plan as it stands).
func (w *world) roundsGateRun(t *testing.T, reason, mark string) {
	t.Helper()
	if mark == "now" {
		// the mark a run on the plan as it stands records: the revision and
		// the cards' id, status and finish time, sorted
		rev, _, err := w.pg.PlanRevision(context.Background(), "t-plan", 0)
		if err != nil {
			t.Fatal(err)
		}
		cards, err := w.pg.PlanCards(context.Background(), "t-plan")
		if err != nil {
			t.Fatal(err)
		}
		marks := make([]string, len(cards))
		for i, c := range cards {
			marks[i] = c.ID + ":" + c.Status
			if c.FinishedAt != nil {
				marks[i] += "@" + c.FinishedAt.UTC().Format(time.RFC3339Nano)
			}
		}
		slices.Sort(marks)
		mark = fmt.Sprintf("rev %d %s", rev.Revision, strings.Join(marks, " "))
	}
	if _, err := w.pg.Record(context.Background(), kernel.Event{Repository: repo, TaskID: "t-plan", Kind: factoryd.EventCriteriaGateRun,
		Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd,
		Detail: map[string]any{"task": w.cardsByKey()["integration"].ID, "outcome": "started", "reason": reason, "cards": mark}}); err != nil {
		t.Fatal(err)
	}
}

// roundsDeltaInput is the criteria the delta round's first call handed
// the planner, as id, state, reason and evidence.
func (g *roundsGateway) roundsDeltaInput(t *testing.T) []map[string]any {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	msgs, _ := g.chats[0]["messages"].([]any)
	last, _ := msgs[len(msgs)-1].(map[string]any)
	input, _ := last["content"].(string)
	var in struct {
		Criteria []struct {
			ID, State, Reason, Evidence string
		} `json:"criteria"`
	}
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		t.Fatalf("the round's input: %v", err)
	}
	var out []map[string]any
	for _, c := range in.Criteria {
		out = append(out, map[string]any{"id": c.ID, "state": c.State, "reason": c.Reason, "evidence": c.Evidence})
	}
	return out
}

// The delta round reads the criteria as the plan's close does. Once the
// integration card's merge is no record of the head its gate judged, its
// rows settle nothing, so those criteria are open and never judged.
func TestDeltaPassReadsTheCriteriaAsTheCloseDoes(t *testing.T) {
	g := roundsNewGateway([]string{roundsDeltaFeature("stats")}, nil, 0)
	w := roundsDeltaWorld(t, g)
	integration := w.cardsByKey()["integration"]
	if _, err := w.pg.DB().Exec(`DELETE FROM events WHERE task_id = $1 AND kind = 'pull_request_merged'`, integration.ID); err != nil {
		t.Fatal(err)
	}
	w.roundsSet("t-plan", "done")
	w.runner.DeltaPass(context.Background())
	var got []string
	for _, c := range g.roundsDeltaInput(t) {
		got = append(got, c["id"].(string)+" "+c["state"].(string))
	}
	want := []string{"links_crud never_judged", "redirect_302 never_judged", "all_green never_judged"}
	if !slices.Equal(got, want) {
		t.Fatalf("criteria %q, want %q", got, want)
	}
}
