package factoryd

import (
	"context"
	"testing"
)

// A budget floor on a card whose sessions left no work on its branch says
// the work is lost on its face, read from the case's stored facts, in the
// same words as the ask the human was sent.
func TestCaseFaceAndAskAgreeOnLostWork(t *testing.T) {
	g := newFactsRig(t)
	ctx := context.Background()
	card := g.store.tasks["t1"]
	card.SpentEUR, card.HeldEUR, card.IssueNumber = 4.4, 0, 0
	g.store.tasks["t1"] = card
	g.r.timeline = &Timeline{Objects: &fakeObjectStore{}, Events: g.store, Store: g.store}
	f, err := g.r.tripFacts(ctx, card, "", "")
	if err != nil {
		t.Fatal(err)
	}
	floor, err := g.r.Funding(ctx, "t1", "factory/small")
	if err != nil || !floor.Budget() {
		t.Fatalf("SessionFunded = (%q, %v), want the money ask", floor.Why, err)
	}
	stop := floor.Stop()
	in := stop.Input()
	in.TaskID = "t1"
	c, _, err := g.r.tripCase(ctx, card, f, in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.AskHuman(ctx, card, c, stop.Reason, "", "next", nil, nil); err != nil {
		t.Fatal(err)
	}
	var asked Story
	var askedWhy string
	for _, e := range g.store.events {
		if e.Kind == EventQuestionAsked {
			asked, _ = e.Detail["story"].(Story)
			askedWhy, _ = e.Detail["why"].(string)
		}
	}
	const lost = "The last session's work was not pushed and is lost. The next session starts again from main."
	face := CaseFace(c, card, CaseAsk{})
	if asked.Left != lost || face.Story != asked || askedWhy == "" || face.Why != askedWhy {
		t.Errorf("the face's story %+v and why %q, the ask's story %+v and why %q; want both to say the work is lost", face.Story, face.Why, asked, askedWhy)
	}
}
