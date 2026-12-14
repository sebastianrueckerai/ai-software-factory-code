package roll_test

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// grRevertBranches are the branches of the bot's fork that hold a revert.
func (g *grRig) revertBranches() []string {
	var out []string
	for _, b := range g.f.Branches(g.f.BotUser + "/repo") {
		if strings.HasPrefix(b, "factory/") {
			out = append(out, b)
		}
	}
	return out
}

// A call that finds the plan's own pause, a retry's, goes on with its revert
// card: it files the card once, and a second call files nothing more and
// answers the same.
func TestAGroupRevertResumesItsOwnPause(t *testing.T) {
	g := newGrRig(t)
	g.history("b.go", "package a\n\nfunc B() int { return 3 }\n")
	own := g.pauseFor("t-rv", time.Minute, "c2", "c1")

	var notes []string
	for i := range 2 {
		note, err := g.revert()
		if err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
		notes = append(notes, note)
	}

	card := g.task("t-rv")
	if want := fmt.Sprintf("Plan #%d's 2 merged cards come off main: the merge queue waits for the revert, card #%d.", g.planIssue, card.IssueNumber); notes[0] != want || notes[1] != want {
		t.Errorf("notes = %q, want %q twice", notes, want)
	}
	if card.Source != factoryd.SourceRevert || card.PRNumber == 0 {
		t.Errorf("card t-rv = %+v, want the plain revert's", card)
	}
	if !reflect.DeepEqual(g.wf.started, []string{"t-rv"}) || len(g.revertBranches()) != 1 {
		t.Errorf("started %q, revert branches %q; want the one card and its branch", g.wf.started, g.revertBranches())
	}
	if p, _ := g.pause(); !reflect.DeepEqual(p, own) {
		t.Errorf("pause = %+v, want it as it stood: %+v", p, own)
	}
}

// A failure before the card exists lifts the pause and files nothing.
func TestAGroupRevertThatFailsBeforeItsCardLiftsThePause(t *testing.T) {
	g := newGrRig(t)
	g.history("b.go", "package a\n\nfunc B() int { return 3 }\n")
	g.pauseFor("t-rv", time.Minute, "c2", "c1")
	g.f.Fail("POST /factory-agent/repo.git/git-receive-pack", http.StatusInternalServerError, "the fork is gone")

	if _, err := g.revert(); err == nil {
		t.Fatal("RevertGroup answered no error")
	}

	if p, ok := g.pause(); ok {
		t.Errorf("pause = %+v, want it lifted", p)
	}
	if _, ok, _ := g.s.Task(t.Context(), "t-rv"); ok || len(g.wf.started) != 0 || len(g.revertBranches()) != 0 {
		t.Errorf("card filed %t, started %q, revert branches %q; want none", ok, g.wf.started, g.revertBranches())
	}
}

// A plain revert whose card fails to file answers the error, closes the pull
// request the call opened and lifts the pause.
func TestAGroupRevertWhoseCardFailsToFileClosesItsPullRequestAndLiftsThePause(t *testing.T) {
	g := newGrRig(t)
	g.history("b.go", "package a\n\nfunc B() int { return 3 }\n")
	g.f.Fail("POST /api/v1/repos/sf/repo/issues", http.StatusInternalServerError, "forgejo down")

	_, err := g.revert()

	if err == nil || !strings.Contains(err.Error(), "forgejo down") {
		t.Fatalf("RevertGroup error = %v, want the filing's", err)
	}
	if p, ok := g.pause(); ok {
		t.Errorf("pause = %+v, want it lifted", p)
	}
	var opened []int64
	for n := int64(1); n < 20; n++ {
		if is := g.f.Issue(grRepo, n); is != nil && is.Pull != nil && strings.HasPrefix(is.Pull.Head, "factory/t-") {
			opened = append(opened, n)
			if is.State != "closed" {
				t.Errorf("pull request #%d is %s, want the one the call opened closed", n, is.State)
			}
		}
	}
	if len(opened) != 1 {
		t.Errorf("revert pull requests %v, want one opened", opened)
	}
	if got := len(g.steps("group_revert")); got != 1 {
		t.Errorf("group_revert steps = %d, want the one the call recorded", got)
	}
}

// A pull request an earlier call opened stays open: the retry reuses it, and
// its failure leaves it.
func TestAGroupRevertThatFailsToFileLeavesAPullRequestAnEarlierCallOpened(t *testing.T) {
	g := newGrRig(t)
	g.history("b.go", "package a\n\nfunc B() int { return 3 }\n")
	g.pauseFor("t-rv", time.Minute, "c1", "c2")
	g.f.Fail("POST /api/v1/repos/sf/repo/issues", http.StatusInternalServerError, "forgejo down")
	if err := g.c.EnsureFork(t.Context(), kernel.Repo{Owner: "sf", Name: "repo"}); err != nil {
		t.Fatal(err)
	}
	fork := g.f.BotUser + "/repo"
	g.f.SetBranch(fork, "factory/t-rv", g.base)
	earlier := g.f.AddPull(grRepo, fork, "factory/t-rv", "main", g.f.BotUser, "earlier")

	if _, err := g.revert(); err == nil {
		t.Fatal("RevertGroup answered no error")
	}

	if p, ok := g.pause(); ok {
		t.Errorf("pause = %+v, want it lifted", p)
	}
	if got := g.f.Issue(grRepo, earlier.Number).State; got != "open" {
		t.Errorf("the earlier pull request is %s, want it left open", got)
	}
	for _, call := range g.f.Calls("POST") {
		if strings.Contains(call, "/pulls basic") {
			t.Errorf("call %q, want the earlier pull request reused", call)
		}
	}
}

// A call that fails lifts the pause only when a read past the error finds no
// row of its card: a card that exists holds the pause, and so does a pause
// whose card no read can tell.
func TestAFailedGroupRevertLiftsThePauseOnlyWithoutItsCard(t *testing.T) {
	for name, tc := range map[string]struct {
		cardExists bool
		fail       func(n int) bool
		lifted     bool
	}{
		"the card's read fails":       {false, func(n int) bool { return n == 1 }, true},
		"the read after it fails too": {false, func(n int) bool { return n <= 2 }, false},
		"the card exists":             {true, func(n int) bool { return n == 2 }, false},
	} {
		t.Run(name, func(t *testing.T) {
			var failing *grReadFailing
			g := newGrRigOn(t, func(s *factoryd.PGStore) factoryd.Store {
				failing = &grReadFailing{PGStore: s, fail: tc.fail}
				return failing
			})
			g.history("b.go", "package a\n\nfunc B() int { return 3 }\n")
			if tc.cardExists {
				g.pauseFor("t-rv", time.Minute, "c1", "c2")
				if err := g.s.CreateTask(t.Context(), kernel.Task{ID: "t-rv", Kind: "agent", Track: policy.TrackDirect, Source: factoryd.SourceRevert, Repository: grRepo, IssueNumber: 21, Status: "queued", RiskClass: "standard", BudgetEUR: 1, Objective: "o"}); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := g.revert(); err == nil || !strings.Contains(err.Error(), "the database is gone") {
				t.Fatalf("error = %v, want the read's", err)
			}

			if p, ok := g.pause(); ok == tc.lifted || ok && p.Plan != "p" {
				t.Errorf("pause = %+v (%t), want it lifted %t", p, ok, tc.lifted)
			}
			if len(g.revertBranches()) != 0 {
				t.Errorf("revert branches %q, want none", g.revertBranches())
			}
		})
	}
}

// A call whose step cannot be recorded fails, lifts the pause and files no card.
func TestAGroupRevertFailsWhenItsStepCannotBeRecorded(t *testing.T) {
	g := newGrRig(t)
	g.history("b.go", "package a\n\nfunc B() int { return 3 }\n")
	var faults []func(http.ResponseWriter, *http.Request)
	for range 40 {
		faults = append(faults, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "the object store is down", http.StatusInternalServerError)
		})
	}
	for _, f := range faults {
		g.objs.Fail(f)
	}

	_, err := g.revert()

	if err == nil || !strings.Contains(err.Error(), "group_revert") {
		t.Fatalf("error = %v, want the step's", err)
	}
	if p, ok := g.pause(); ok {
		t.Errorf("pause = %+v, want it lifted", p)
	}
	if len(g.wf.started) != 0 || len(g.f.Calls("POST /api/v1/repos/sf/repo/pulls")) != 0 {
		t.Errorf("started %q; want no card", g.wf.started)
	}
}

// Another pause refuses with its cause and stands as it was. A pause of the same
// plan is another revert when it takes other cards off main, or when its card
// ended.
func TestAGroupRevertIsRefusedUnderAnotherPause(t *testing.T) {
	ownRefusal := "The merge queue of sf/repo is paused: plan #%d is being taken off main. Replan without taking work off main, or wait until the queue goes on."
	since := time.Date(2026, 11, 7, 11, 0, 0, 0, time.FixedZone("CET", 3600))
	for name, tc := range map[string]struct {
		pause func(g *grRig, other kernel.Task) factoryd.QueuePause
		card  string // the status of the pause's revert card; "" for none
		want  func(g *grRig, other kernel.Task) string
	}{
		"main red": {func(g *grRig, _ kernel.Task) factoryd.QueuePause {
			return factoryd.QueuePause{Project: grRepo, RunID: 58, SHA: "c1c1", Since: since, FixTask: "fix1"}
		}, "", func(*grRig, kernel.Task) string {
			return "The merge queue of sf/repo is paused: main is red since 2026-11-07T10:00:00Z. Replan without taking work off main, or wait until the queue goes on."
		}},
		"another plan": {func(g *grRig, _ kernel.Task) factoryd.QueuePause {
			return factoryd.QueuePause{Project: grRepo, Since: time.Now(), Plan: "q", Reverts: []string{"d1"}, RevertTask: "t-q"}
		}, "", func(_ *grRig, other kernel.Task) string { return fmt.Sprintf(ownRefusal, other.IssueNumber) }},
		"the plan's revert of other cards": {func(g *grRig, _ kernel.Task) factoryd.QueuePause {
			return factoryd.QueuePause{Project: grRepo, Since: time.Now(), Plan: "p", Reverts: []string{"c1"}, RevertTask: "t-rv"}
		}, "", func(g *grRig, _ kernel.Task) string { return fmt.Sprintf(ownRefusal, g.planIssue) }},
		"the plan's revert that ended": {func(g *grRig, _ kernel.Task) factoryd.QueuePause {
			return factoryd.QueuePause{Project: grRepo, Since: time.Now(), Plan: "p", Reverts: []string{"c1", "c2"}, RevertTask: "t-rv"}
		}, "done", func(g *grRig, _ kernel.Task) string { return fmt.Sprintf(ownRefusal, g.planIssue) }},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGrRig(t)
			g.history("b.go", "package a\n\nfunc B() int { return 3 }\n")
			other := kernel.Task{ID: "q", Kind: "agent", Track: policy.TrackPlan, Repository: grRepo, IssueNumber: 12, Status: "done", RiskClass: "standard", BudgetEUR: 1, Objective: "o"}
			if err := g.s.CreateTask(t.Context(), other); err != nil {
				t.Fatal(err)
			}
			if _, err := g.s.DB().Exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 'q'`); err != nil {
				t.Fatal(err)
			}
			if tc.card != "" {
				if err := g.s.CreateTask(t.Context(), kernel.Task{ID: "t-rv", Kind: "agent", Track: policy.TrackDirect, Source: factoryd.SourceRevert, Repository: grRepo, IssueNumber: 21, Status: "queued", RiskClass: "standard", BudgetEUR: 1, Objective: "o"}); err != nil {
					t.Fatal(err)
				}
				if _, err := g.s.DB().Exec(`UPDATE tasks SET status = $1, finished_at = now() WHERE id = 't-rv'`, tc.card); err != nil {
					t.Fatal(err)
				}
			}
			pause := tc.pause(g, other)
			if pause.Plan == "" {
				if ok, err := g.s.PauseQueue(t.Context(), pause); err != nil || !ok {
					t.Fatalf("PauseQueue = %t, %v", ok, err)
				}
			} else if ok, err := g.s.PauseQueueForRevert(t.Context(), pause); err != nil || !ok {
				t.Fatalf("PauseQueueForRevert = %t, %v", ok, err)
			}
			stood, _ := g.pause()

			_, err := g.revert()

			var no factoryd.ErrNoReplan
			if want := tc.want(g, other); !errors.As(err, &no) || string(no) != want {
				t.Fatalf("error = %v, want the refusal %q", err, want)
			}
			if p, _ := g.pause(); !reflect.DeepEqual(p, stood) || len(g.revertBranches()) != 0 {
				t.Errorf("pause %+v, revert branches %q; want the pause as it stood and nothing done", p, g.revertBranches())
			}
		})
	}
}

// Two calls for one project at once, a replan's filing and the minute pass's
// heal, file one card: the second waits for the first and answers from its card.
// The first is held in its clone until the second has reached Forgejo or has
// had every chance to.
func TestTwoGroupRevertsOfOneProjectFileOneCard(t *testing.T) {
	g := newGrRig(t)
	g.history("b.go", "package a\n\nfunc B() int { return 3 }\n")
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var seen atomic.Int32
	hook := func(r *http.Request) {
		seen.Add(1)
		if strings.HasSuffix(r.URL.Path, "git-upload-pack") {
			once.Do(func() {
				close(held)
				<-release
			})
		}
	}
	g.hook.Store(&hook)
	notes, errs := make([]string, 2), make([]error, 2)
	var wg sync.WaitGroup
	call := func(i int) {
		defer wg.Done()
		notes[i], errs[i] = g.revert()
	}
	wg.Add(2)
	go call(0)
	<-held
	before := seen.Load()
	go call(1)
	for i := 0; i < 20000 && seen.Load() == before; i++ {
		runtime.Gosched()
	}
	close(release)
	wg.Wait()

	pause, _ := g.pause()
	card := g.task(pause.RevertTask)
	want := fmt.Sprintf("Plan #%d's 2 merged cards come off main: the merge queue waits for the revert, card #%d.", g.planIssue, card.IssueNumber)
	for i := range 2 {
		if errs[i] != nil || notes[i] != want {
			t.Errorf("call %d = %q, %v; want %q", i+1, notes[i], errs[i], want)
		}
	}
	if len(g.revertBranches()) != 1 || len(g.wf.started) != 1 {
		t.Errorf("revert branches %q, started %q; want one of each", g.revertBranches(), g.wf.started)
	}
}
