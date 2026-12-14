package ladder_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func storedOfferValues(t *testing.T, ask map[string]any) []string {
	t.Helper()
	b, err := json.Marshal(ask["offers"])
	if err != nil {
		t.Fatal(err)
	}
	var offers []factoryd.AskOffer
	if err := json.Unmarshal(b, &offers); err != nil {
		t.Fatalf("stored offers %s: %v", b, err)
	}
	var out []string
	for _, o := range offers {
		if o.Effect == "" {
			t.Errorf("offer %q stores no effect line", o.Value)
		}
		out = append(out, o.Value)
	}
	return out
}

// A case that reaches the human stores the offers its face shows beside its
// ask; a press the table does not offer is refused and stores the face anew,
// so the card never offers what Act would refuse.
func TestACaseAtTheHumanStoresItsOffersAndARefusalRefreshesThem(t *testing.T) {
	w := newWorldFor(t, func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Autonomy = policy.AutonomyManual
		p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
		tree.Projects[demoProject] = p
	})
	w.repo()
	ctx := t.Context()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the card stopped", "work")
	w.task("t-off", "waiting-agent", func(c *kernel.Task) { c.IssueNumber = issue.Number })
	out := w.rung2Up("t-off", w.trip(factoryd.TripInput{TaskID: "t-off", Reason: "the review stopped the card", Kind: factoryd.CaseGateStop}))
	c := w.caseByID(out.CaseID)
	ask := w.faceOf(c)
	stored := storedOfferValues(t, ask)
	if len(stored) == 0 {
		t.Fatalf("the face stores no offers: %+v", ask)
	}
	if err := w.pg.SetCaseFace(ctx, c.ID, map[string]any{"offers": []factoryd.AskOffer{}}); err != nil {
		t.Fatal(err)
	}
	if got := storedOfferValues(t, w.faceOf(c)); len(got) != 0 {
		t.Fatalf("offers after clearing = %v, want none", got)
	}
	_, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-off", CaseID: c.ID, By: "sebastian", Via: factoryd.ViaConsole, Rung: 3,
		Res: factoryd.Resolution{Action: factoryd.ActRetry, Args: map[string]any{"task_id": "t-nobody"}}})
	var refused factoryd.ErrActRefused
	if !errors.As(err, &refused) {
		t.Fatalf("a press the table does not offer = %v, want a refusal", err)
	}
	if got := storedOfferValues(t, w.faceOf(c)); !slices.Equal(got, stored) {
		t.Fatalf("offers after the refusal = %v, want %v stored anew", got, stored)
	}
}
