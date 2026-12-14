package digest_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A card that continues another stores the old card's why line and summary, and its text opens with "Continues". This holds
// for a successor, a retry's replacement and a handed-over human card.
func TestACardThatContinuesAnotherCarriesItsBrief(t *testing.T) {
	head := "Why: " + briefAcceptedBrief.Why + "\n\nSummary: " + briefAcceptedBrief.Summary + "\n\n---\n\n"
	// old is the card the others continue, on a failed agent run or a human card waiting on a person.
	old := func(t *testing.T, kind, status string) *briefIntake {
		i := briefNewIntake(t)
		i.r = briefRunner(i.digestWorld, i.wf, &factoryd.SupervisorModel{})
		issue := i.fj.AddIssue("sf/app", i.fj.BotUser, "Tidy the docs", "Tidy the console's docs.", "agent")
		i.task(kernel.Task{ID: "t-a", Kind: kind, Status: status, Track: policy.TrackDirect, Repository: "sf/app", IssueNumber: issue.Number, Source: factoryd.SourceWebhook,
			RiskClass: "standard", Priority: 2, BudgetEUR: 2, Author: "sebastian", AuthorWriter: true, Objective: "Tidy the docs\n\nTidy the console's docs.",
			Why: briefAcceptedBrief.Why, Summary: briefAcceptedBrief.Summary, ToolImage: "video", ChatFiled: true})
		i.lineOf("t-a", i.at(0), "final", map[string]any{"state": "failed", "reason": "wall-clock cap reached"})
		return i
	}
	carried := func(t *testing.T, n kernel.Task, issueBody, continues string, chat bool) {
		t.Helper()
		_, text, _ := strings.Cut(n.Objective, "\n\n")
		if n.Why != briefAcceptedBrief.Why || n.Summary != briefAcceptedBrief.Summary || !strings.HasPrefix(text, continues) || !strings.HasPrefix(issueBody, head+continues) {
			t.Errorf("why %q, summary %q, text %q, issue %q", n.Why, n.Summary, text, issueBody)
		}
		if n.ToolImage != "video" || n.ChatFiled != chat {
			t.Errorf("tool image %q, chat filed %v; want video, %v", n.ToolImage, n.ChatFiled, chat)
		}
	}

	t.Run("a successor", func(t *testing.T) {
		i := old(t, "agent", "failed")
		if _, err := i.r.Successor(t.Context(), factoryd.SuccessorInput{TaskID: "t-a", PR: 9, Findings: "\n- one finding"}); err != nil {
			t.Fatal(err)
		}
		n, ok, err := i.pg.Task(t.Context(), factoryd.SuccessorID("t-a"))
		if err != nil || !ok {
			t.Fatalf("successor: %v, found %v", err, ok)
		}
		carried(t, n, i.fj.Issue("sf/app", n.IssueNumber).Body, "Continues #2.\n\n", false)
	})
	t.Run("a retry's replacement", func(t *testing.T) {
		i := old(t, "agent", "failed")
		n, err := i.r.RetryCard(t.Context(), "t-a", "alice")
		if err != nil {
			t.Fatal(err)
		}
		card, ok, err := i.pg.TaskByIssue(t.Context(), "sf/app", n)
		if err != nil || !ok || card.ID == "t-a" {
			t.Fatalf("replacement of issue %d: %+v, %v, %v", n, card, ok, err)
		}
		carried(t, card, i.fj.Issue("sf/app", n).Body, "Continues #2.\n\n", true)
	})
	t.Run("a hand-over", func(t *testing.T) {
		i := old(t, "human", "waiting-human")
		n, err := i.r.Go(t.Context(), "t-a", "sebastian")
		if err != nil {
			t.Fatal(err)
		}
		card, ok, err := i.pg.TaskByIssue(t.Context(), "sf/app", n)
		if err != nil || !ok || card.ID == "t-a" {
			t.Fatalf("hand-over of issue %d: %+v, %v, %v", n, card, ok, err)
		}
		carried(t, card, i.fj.Issue("sf/app", n).Body, "Continues #2.\n\n", true)
	})
}
