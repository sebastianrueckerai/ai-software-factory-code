package ladder_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// Three sessions the platform ended file one card for a human, with the
// platform's deaths on its face; the next death updates that card and files
// no second one.
func TestThePlatformEndingWorkFilesOneCardAndKeepsItsFace(t *testing.T) {
	w := newWorld(t)
	w.repo()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the work", "work")
	w.task("t-hit", "running", func(c *kernel.Task) { c.IssueNumber = issue.Number })
	now := time.Now().UTC().Truncate(time.Second)
	die := func(n int, ago time.Duration) {
		d := kube.PodDeath{Kind: "session", TaskID: "t-hit", SessionID: fmt.Sprintf("s%d", n),
			Record: kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleNodeOOM, At: now.Add(-ago)}}
		if err := w.pg.PutPodDeath(t.Context(), d); err != nil {
			t.Fatal(err)
		}
	}
	card := &factoryd.PlatformCard{Store: w.pg, Forgejo: w.f, Repo: kernel.Repo{Owner: "sf", Name: codeProject}, Kube: w.kube, Now: func() time.Time { return now }}
	cards := func() []kernel.Task {
		got, err := w.pg.PlatformCards(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	die(1, 3*time.Hour)
	die(2, 2*time.Hour)
	if err := card.Check(t.Context()); err != nil || len(cards()) != 0 {
		t.Fatalf("two deaths filed %d cards (err %v), want none", len(cards()), err)
	}
	die(3, time.Hour)
	if err := card.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := cards()
	if len(first) != 1 || first[0].Repository != demoRepo || first[0].Source != factoryd.SourcePlatformDeaths {
		t.Fatalf("three deaths filed %+v, want one platform card on the deaths' repository", first)
	}
	die(4, 10*time.Minute)
	if err := card.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := cards(); len(got) != 1 || got[0].ID != first[0].ID {
		t.Fatalf("a fourth death left %+v, want the one card", got)
	}
}
