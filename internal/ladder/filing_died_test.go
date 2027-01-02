package ladder_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// The audit card of a plan, whose filing died between its issue and its row,
// is filed on that issue when the plan's end runs again.
func TestAnAuditThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	w := auditWorld(t, true)
	revive := factorydtest.DieBeforeRow(t, w.pg, w.fj)
	_ = w.r.Finish(t.Context(), planRoot, "failed", "the plan failed")
	factorydtest.WantStranded(t, w.pg, w.fj, demoRepo, kernel.SourceArchitect)
	revive()
	w.finish(planRoot, "failed")
	w.finish(planRoot, "failed")
	factorydtest.WantOneFiling(t, w.pg, w.fj, demoRepo, kernel.SourceArchitect, 1)
}

// The architect's plan, whose filing died between its issue and its row when a
// human picked the change, is filed on that issue by the next pick.
func TestAnArchitectsPlanThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	w := architectWorld(t)
	w.decisions()
	task := w.architectCard("t-change")
	w.gw.replies = []gwReply{decide(proposal())}
	c := w.awaitCase(w.tripArchitect(task).CaseID, cases.CaseAtHuman)
	pick := factoryd.ActInput{TaskID: task.ID, CaseID: c.ID, By: "sebastian", Via: kernel.ViaButton, Rung: 3, Res: cases.Resolution{Action: "option_2"}}
	before := len(factorydtest.StrandedIssues(w.fj, demoRepo))
	revive := factorydtest.DieBeforeRow(t, w.pg, w.fj)
	if _, err := w.r.Act(t.Context(), pick); err == nil {
		t.Fatal("the pick ended well, want it dead in its filing")
	}
	if got := len(factorydtest.StrandedIssues(w.fj, demoRepo)) - before; got != 1 {
		t.Fatalf("the dead filing left %d issues, want its one", got)
	}
	revive()
	w.act(pick)
	factorydtest.WantOneFiling(t, w.pg, w.fj, demoRepo, kernel.SourceArchitect, 1)
}

// The platform card, whose filing died between its issue and its row, is filed
// on that issue by the next check, and its lost card_created row is written by
// a later one.
func TestAPlatformCardWhoseFilingDiedIsFiledOnce(t *testing.T) {
	w := newWorld(t)
	w.repo()
	now := time.Now()
	card := &factoryd.PlatformCard{Store: w.pg, Forgejo: w.f, Repo: kernel.Repo{Owner: "sf", Name: codeProject}, Kube: w.kube, Now: func() time.Time { return now },
		Timeline: &factoryd.Timeline{Objects: w.obj, Store: w.pg, Events: w.pg}}
	repo := card.Repo.String()
	w.fj.Grant(repo, w.fj.BotUser, "write")
	for i, runner := range []string{"r-1", "r-2", "r-3"} {
		if err := w.pg.PutPodDeath(t.Context(), kube.PodDeath{Kind: "ci", Runner: runner, Record: kube.DeathRecord{Class: kube.DeathPlatform, Rule: kube.RuleNodeOOM, Node: "sf-1", At: now.Add(-time.Duration(i+1) * time.Minute)}}); err != nil {
			t.Fatal(err)
		}
	}
	revive := factorydtest.DieBeforeRow(t, w.pg, w.fj)
	if err := card.Check(t.Context()); err == nil {
		t.Fatal("the check ended well, want it dead in its filing")
	}
	factorydtest.WantStranded(t, w.pg, w.fj, repo, kernel.SourcePlatformDeaths)
	revive()
	for range 2 {
		if err := card.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		factorydtest.WantOneFiling(t, w.pg, w.fj, repo, kernel.SourcePlatformDeaths, 1)
		w.exec(`DELETE FROM events WHERE kind = $1`, kernel.EventCardCreated)
	}
}
