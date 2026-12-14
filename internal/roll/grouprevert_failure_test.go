package roll_test

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A group revert's agent card has a session cap of its own; any other card has the policy's.
func TestAGroupRevertCardHasASessionCapOfItsOwn(t *testing.T) {
	if got := factoryd.SessionCap(kernel.Task{Source: factoryd.SourceGroupRevert}, 5); got != 2 {
		t.Errorf("cap of a group revert's card = %d, want 2", got)
	}
	if got := factoryd.SessionCap(kernel.Task{Source: "webhook"}, 5); got != 5 {
		t.Errorf("cap of another card = %d, want the policy's 5", got)
	}
}

// A revert that cannot start ends the off-main replan that waits for it: a
// closer step names the error, and the plan is told once on its issue.
func TestARevertThatCannotStartEndsTheReplanThatWaitedForIt(t *testing.T) {
	g := newGrRig(t)
	g.history("b.go", "package a\n\nfunc B() int { return 3 }\n")
	g.step("replan", map[string]any{"origin": factoryd.ReplanPerson, "by": "sebastian", "comment": "the api is wrong", "revision": 1, "off_main": true})
	g.f.Fail("POST /factory-agent/repo.git/git-receive-pack", http.StatusInternalServerError, "the fork is gone")

	for range 2 {
		if _, err := g.revert(); err == nil {
			t.Fatal("RevertGroup answered no error")
		}
	}

	steps := g.steps("off_main_failed")
	if len(steps) == 0 || !strings.Contains(fmt.Sprint(steps[0]["error"]), "git") {
		t.Fatalf("off_main_failed steps %v, want one naming the error", steps)
	}
	var told []string
	for _, c := range g.f.Issue(grRepo, g.planIssue).Comments {
		told = append(told, c.Body)
	}
	if len(told) != 1 || !strings.HasPrefix(told[0], fmt.Sprintf("The revert of plan #%d could not start: ", g.planIssue)) || !strings.HasSuffix(told[0], " Its cards stay on main. Replan the plan again.") {
		t.Errorf("plan comments %q, want the one telling the plan the revert could not start", told)
	}
	if p, ok := g.pause(); ok {
		t.Errorf("pause = %+v, want it lifted", p)
	}
}

// A card that is no revert's ends without touching the pause that stands. A
// pause that cannot be read leaves the end to the minute pass.
func TestTheEndOfOtherCardsLeavesTheRevertsPauseAlone(t *testing.T) {
	var reads *grPauseReadFails
	e := newEndRigOn(t, func(s *factoryd.PGStore) factoryd.Store {
		reads = &grPauseReadFails{PGStore: s}
		return reads
	})
	stood, _ := e.pause()
	logs := grLogs(t)

	if err := e.r.Finish(t.Context(), "w1", "closed", "closed by sebastian"); err != nil {
		t.Fatal(err)
	}
	if p, _ := e.pause(); !reflect.DeepEqual(p, stood) || len(e.steps("group_reverted"))+len(e.steps("group_revert_ended")) != 0 {
		t.Errorf("pause %+v, want it as it stood after another card's end", p)
	}

	e.land()
	reads.fail = true
	e.finish("done", "pull request merged by factory-merge on the merge rule auto")
	reads.fail = false

	if p, _ := e.pause(); !reflect.DeepEqual(p, stood) || e.task("c1").RevertedAt != nil {
		t.Errorf("pause %+v, c1 reverted at %v; want the end left to the minute pass", p, e.task("c1").RevertedAt)
	}
	if !strings.Contains(logs.String(), "the revert's end: the pause of sf/repo: the database is gone") {
		t.Errorf("log %q, want the unreadable pause named", logs.String())
	}
}

// A plan's replan that waited for the revert stops the plan's cards that still
// run, as the replan's step names them, and goes on; a card of a newer revision
// is left.
func TestTheRevertsEndStopsThePlansCardsThatStillRun(t *testing.T) {
	e := newEndRig(t)
	for _, k := range []struct {
		id       string
		revision int
	}{{"k1", 1}, {"k2", 2}} {
		if err := e.s.CreateTask(t.Context(), kernel.Task{ID: k.id, Kind: "agent", Track: policy.TrackDirect, Source: factoryd.SourcePlan, Parent: "p", Repository: grRepo,
			Status: "queued", RiskClass: "standard", BudgetEUR: 1, Objective: "o", PlanKey: k.id, PlanRevision: k.revision}); err != nil {
			t.Fatal(err)
		}
	}
	e.land()

	e.finish("done", "pull request merged by factory-merge on the merge rule auto")

	steps := e.steps("group_reverted")
	if len(steps) != 1 || !reflect.DeepEqual(steps[0]["stops"], []any{"k1"}) {
		t.Errorf("group_reverted steps %v, want one that stops k1 and spares k2 of a newer revision", steps)
	}
}

// A replan that fails to carry out after the revert is not lost: the pause stays
// and the minute pass tries again, which carries it out.
func TestAReplanThatFailsAfterTheRevertIsCarriedOutByTheMinutePass(t *testing.T) {
	e := newEndRig(t)
	e.land()
	e.wf.reopenErr = errors.New("temporal is down")
	logs := grLogs(t)

	e.finish("done", "pull request merged by factory-merge on the merge rule auto")

	if _, ok := e.pause(); !ok || !strings.Contains(logs.String(), "the minute pass tries again") {
		t.Fatalf("pause standing %t, log %q; want the pause kept and the retry named", ok, logs.String())
	}

	e.wf.reopenErr = nil
	e.agedBy(2 * time.Minute)
	e.r.RevertPausePass(t.Context())

	if p, ok := e.pause(); ok || !reflect.DeepEqual(e.wf.reopens, []string{"p "}) {
		t.Errorf("pause %+v (%t), reopens %q; want the pause gone and the plan reopened once", p, ok, e.wf.reopens)
	}
}

// A lost revert card the pass cannot file again is logged and tried again the next minute.
func TestTheMinutePassLogsALostCardItCannotFileAgain(t *testing.T) {
	g := newGrRig(t)
	g.history("b.go", "package a\n\nfunc B() int { return 3 }\n")
	g.pauseFor("t-lost", 11*time.Minute, "c1", "c2")
	g.f.Fail("POST /factory-agent/repo.git/git-receive-pack", http.StatusInternalServerError, "the fork is gone")
	logs := grLogs(t)

	g.r.RevertPausePass(t.Context())

	if _, ok, _ := g.s.Task(t.Context(), "t-lost"); ok || !strings.Contains(logs.String(), "file plan p's revert card t-lost again") {
		t.Errorf("card filed %t, log %q; want the failure named", ok, logs.String())
	}
}
