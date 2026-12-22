package session_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// A cards session's brief carries the draft's index, its rows and what
// the hand-in still lacks, and no JSON of the draft: not after a session
// that stored a card and had its hand-in refused either.
func TestTheCardsSessionsBriefCarriesTheDraftsIndex(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if err := w.pg.CreateTask(ctx, kernel.Task{ID: "t-plan", Status: "running", Objective: "Link shortener\n\nBuild a link shortener.", Repository: repo, SHA: "abc123",
		IssueNumber: 5, Author: "visitor", Process: "spec", Track: policy.TrackPlan, RequiredCapabilities: []string{"planner"}, BudgetEUR: 2}); err != nil {
		t.Fatal(err)
	}
	if err := w.s3.Put(ctx, "sessions/t-plan/timeline.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct{ step, part string }{
		{"planner-spec", `{"spec":{"outcome":"A link shortener.","rules_off":[],"deploy":false},"summary":"Links first."}`},
		{"planner-criteria", `{"criteria":[{"id":"all_green","kind":"invariant","promise":"The tests stay green.","suite":"./..."}]}`},
	} {
		if res, err := w.runner.FilePart(ctx, "t-plan", f.step, json.RawMessage(f.part)); err != nil || len(res.Findings) > 0 {
			t.Fatalf("%s: %+v, %v", f.step, res, err)
		}
	}
	card := `{"key":"links-api","role":"feature","title":"Links API","why":"So a human can make short links.","summary":"It serves the links. A test makes one.",` +
		`"brief":"Build the links API.","acceptance":[{"criterion":"all_green","text":"go test ./... passes"}]}`
	if res, err := w.runner.FileAnswer(ctx, "t-plan", policy.ToolPutCard, json.RawMessage(card)); err != nil || len(res.Findings) > 0 {
		t.Fatalf("put_card: %+v, %v", res, err)
	}
	if res, err := w.runner.FilePart(ctx, "t-plan", "planner-cards", json.RawMessage(`{}`)); err != nil || len(res.Findings) == 0 {
		t.Fatalf("file_cards: %+v, %v; want the missing integration card refused", res, err)
	}
	ended := reportFinishedLine(true, "no filing") + "\n" + resultLine(true, "no filing") + "\n"
	synctest.Test(t, func(t *testing.T) {
		bubble := make(chan struct{})
		defer close(bubble)
		go w.runPod(t, bubble, "t-plan", []string{ended})
		env := w.actEnv()
		env.SetTestTimeout(24 * time.Hour)
		if _, err := env.ExecuteActivity(plans.ActivityRunPlan, "t-plan", "factory/small", int64(7), []string(nil), time.Duration(0), time.Duration(0),
			[]string(nil), []int64(nil), time.Duration(0), false); err != nil {
			t.Logf("RunPlan: %v", err)
		}
	})
	if len(w.podEnvs) != 1 {
		t.Fatalf("%d pods, want the cards session's", len(w.podEnvs))
	}
	brief := w.podEnvs[0]["FINDINGS"]
	for _, want := range []string{"The plan draft.", "Cards: 1", "links-api", "feature", "The hand-in, filed with no outline, would refuse:",
		"plan: 0 cards with role integration; the process wants exactly one"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("the brief lacks %q:\n%s", want, brief)
		}
	}
	for _, not := range []string{"```json", "kept as a draft", `"key"`} {
		if strings.Contains(brief, not) {
			t.Fatalf("the brief holds %q:\n%s", not, brief)
		}
	}
}
