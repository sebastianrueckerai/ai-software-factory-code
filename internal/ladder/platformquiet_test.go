package ladder_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// A new death rewrites the open card's face and its ask in one write, with
// no second ask; the card closes itself only once the platform has been quiet
// a day while three sessions started, and a chat's card is never touched.
func TestThePlatformCardKeepsOneAskAndClosesAfterAQuietDay(t *testing.T) {
	w := newWorld(t)
	w.repo()
	ctx := t.Context()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the work", "work")
	w.task("t-hit", "running", func(c *kernel.Task) { c.IssueNumber = issue.Number })
	now := time.Now().UTC().Truncate(time.Second)
	var clock time.Duration
	card := &factoryd.PlatformCard{Store: w.pg, Forgejo: w.f, Repo: kernel.Repo{Owner: "sf", Name: codeProject}, Kube: w.kube,
		Timeline: &factoryd.Timeline{Objects: w.obj, Events: w.pg, Store: w.pg}, Now: func() time.Time { return now.Add(clock) }}
	for n := 1; n <= 3; n++ {
		err := w.pg.PutPodDeath(ctx, kube.PodDeath{Kind: "session", TaskID: "t-hit", SessionID: fmt.Sprintf("s%d", n),
			Record: kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleNodeOOM, At: now.Add(-time.Duration(4-n) * time.Hour)}})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := card.Check(ctx); err != nil {
		t.Fatal(err)
	}
	cards, err := w.pg.PlatformCards(ctx)
	if err != nil || len(cards) != 1 {
		t.Fatalf("PlatformCards = %+v, %v; want the one card", cards, err)
	}
	filed := cards[0]
	chat := kernel.Task{ID: "t-chat", Kind: "human", Status: "waiting-human", Track: "direct", Source: "chat", Repository: demoRepo, IssueNumber: 900, Objective: "chat's words"}
	if _, created, err := w.pg.CreateHumanCard(ctx, chat, factoryd.HumanAsk{Q: factoryd.HumanQuestion{Ask: "Which?"}, By: "sebastian", Asker: "agent", Via: factoryd.ViaChat}); err != nil || !created {
		t.Fatalf("the chat's card = %v, %v", created, err)
	}

	if err := w.pg.FacePlatformCard(ctx, filed.ID, "the second face", "what the second face says", nil); err != nil {
		t.Fatal(err)
	}
	var asks int
	var info string
	if err := w.queryRow(`SELECT count(*), COALESCE(max(detail->>'info'), '') FROM events WHERE task_id = $1 AND kind = $2`, filed.ID, factoryd.EventQuestionAsked).Scan(&asks, &info); err != nil {
		t.Fatal(err)
	}
	got, _, _ := w.pg.Task(ctx, filed.ID)
	if got.Objective != "the second face" || info != "what the second face says" || asks != 1 {
		t.Fatalf("after the new face the card stands under %q, its %d asks say %q; want the new face on both and no second ask", got.Objective, asks, info)
	}
	if err := w.pg.FacePlatformCard(ctx, "t-chat", "a face", "what it says", nil); err == nil {
		t.Fatal("the chat's card took a platform face")
	}
	if c, _, _ := w.pg.Task(ctx, "t-chat"); c.Objective != "chat's words" {
		t.Fatalf("the chat's card stands under %q, want it untouched", c.Objective)
	}

	clock = 25 * time.Hour
	for n := 0; n < 2; n++ {
		w.record("t-hit", factoryd.EventSessionStarted, factoryd.FactoryDecider, factoryd.ViaFactoryd, nil)
	}
	if err := card.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := w.pg.Task(ctx, filed.ID); c.Status == "done" {
		t.Fatal("the card closed with two sessions started since the last death")
	}
	w.record("t-hit", factoryd.EventSessionStarted, factoryd.FactoryDecider, factoryd.ViaFactoryd, nil)
	if err := card.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := w.pg.Task(ctx, filed.ID); c.Status != "done" || w.fj.Issue(demoRepo, filed.IssueNumber).State != "closed" {
		t.Fatalf("the quiet card = %s, issue %s; want it done with its issue closed", c.Status, w.fj.Issue(demoRepo, filed.IssueNumber).State)
	}
}
