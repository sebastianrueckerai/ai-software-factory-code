package workflow_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func cardStatus(t *testing.T, g *workflowWorld) string {
	t.Helper()
	return mustQuery[string](t, g.pg, `SELECT status FROM tasks WHERE id = $1`, func(err any) error {
		if err == nil {
			return nil
		}
		return err.(error)
	}, cardID)
}

// The card's state moves through its allowed transitions: the row follows
// the move, a move the state forbids is refused with the row kept.
func TestSetStateMovesTheRow(t *testing.T) {
	g := newCardWorld(t, nil)
	g.runAct(factoryd.ActivitySetState, cardID, "in-review")
	if status := cardStatus(t, g); status != "in-review" {
		t.Fatalf("status = %q, want in-review", status)
	}
	env := g.actEnv()
	if _, err := env.ExecuteActivity(factoryd.ActivitySetState, cardID, "waiting-image"); err == nil {
		t.Fatal("SetState in-review to waiting-image answered nil, want a refusal")
	}
	if status := cardStatus(t, g); status != "in-review" {
		t.Fatalf("status = %q, want in-review kept", status)
	}
}

// A card whose end is stored refuses any further move: the move fails the
// activity terminally and the row keeps its end.
func TestSetStateRefusesAFinishingCard(t *testing.T) {
	g := newCardWorld(t, func(task *factoryd.Task) { task.Status = "done" })
	env := g.actEnv()
	if _, err := env.ExecuteActivity(factoryd.ActivitySetState, cardID, "in-review"); err == nil {
		t.Fatal("SetState on a finished card answered nil, want a terminal refusal")
	}
	if status := cardStatus(t, g); status != "done" {
		t.Fatalf("status = %q, want the end kept", status)
	}
}

// A card parked on the poster's fund returns to review: the move the
// state allows, the row follows it, and the issue's label goes with it.
func TestAWaitingPosterCardReturnsToReview(t *testing.T) {
	g := newCardWorld(t, nil)
	g.fj.AddIssue("sf/app", "poster", "the poster card's title", "the body", "agent", "state/waiting-poster")
	g.task(factoryd.Task{ID: "t-poster", Kind: "agent", Repository: "sf/app", Source: "webhook",
		Status: "waiting-poster", Track: policy.TrackDirect, IssueNumber: 2})
	g.runAct(factoryd.ActivitySetState, "t-poster", "in-review")
	if status := mustQuery[string](t, g.pg, `SELECT status FROM tasks WHERE id = $1`,
		func(err any) error {
			if err == nil {
				return nil
			}
			return err.(error)
		}, "t-poster"); status != "in-review" {
		t.Fatalf("status = %q, want in-review", status)
	}
	labels := g.fj.Issue("sf/app", 2).Labels
	if !slices.Contains(labels, "state/in-review") {
		t.Fatalf("labels %v, want state/in-review", labels)
	}
}
