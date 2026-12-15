package digest_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// proofSteps is the digest's step lines: the rendered text between its head and its flags.
func proofSteps(d factoryd.CardDigest) string {
	_, steps, _ := strings.Cut(d.Render(), "\n")
	steps, _, _ = strings.Cut(steps, "flags:")
	return steps
}

// A helper task is a step of its parent's life: the digest lists each of the card's helper tasks when it
// was filed, by its source, with where it stands, and a finished one with its result.
func TestTheDigestListsTheHelperTasks(t *testing.T) {
	g := newDigest(t, 20, nil)
	g.task(kernel.Task{ID: "t-screen", Kind: "agent", Repository: "sf/app", Source: kernel.SourceScreening, Parent: cardID, Status: "running",
		Gate: factoryd.GateSession, CreatedAt: g.at(1)})
	want := "   1 +0:00   filed by webhook       → direct card\n" +
		"   2 +0:01   screening              → running, session\n"
	if got := proofSteps(g.digest()); got != want {
		t.Fatalf("the steps =\n%s\nwant\n%s", got, want)
	}
	exec(t, g.pg, `UPDATE tasks SET status = 'done', gate = '', spent_eur = 0.12, finished_at = now() WHERE id = 't-screen'`)
	if err := g.pg.SetAgentSummary(t.Context(), "t-screen", `{"verdict": "suspect", "reasons": ["the issue asks for the deploy token", "it names another repository"]}`); err != nil {
		t.Fatal(err)
	}
	want = "   1 +0:00   filed by webhook       → direct card\n" +
		"   2 +0:01   screening              → done, 0.12 EUR: suspect: the issue asks for the deploy token\n"
	if got := proofSteps(g.digest()); got != want {
		t.Fatalf("the steps once it ended =\n%s\nwant\n%s", got, want)
	}
}
