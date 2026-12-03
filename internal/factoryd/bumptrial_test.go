package factoryd

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// trialWorld is a trial loop's world as a script: main's head, the plan,
// for each group the states its checks read one after the other, and for
// each group how many of its green trials find main moved past their
// base. log is what each step did.
type trialWorld struct {
	main   int
	groups BumpPlan
	states map[string][]ChecksState
	moves  map[string]int
	stop   string
	pr     int64
	group  string
	log    []string
	asked  int
}

func (w *trialWorld) close(pr int64, why string) error {
	w.log = append(w.log, fmt.Sprintf("close #%d", pr))
	return nil
}

func (w *trialWorld) plan() (BumpPlan, error) {
	w.log = append(w.log, fmt.Sprintf("plan on m%d", w.main))
	return w.groups, nil
}

func (w *trialWorld) open(group string) (BumpTrial, error) {
	w.pr++
	w.group = group
	w.log = append(w.log, fmt.Sprintf("open %s on m%d as #%d", group, w.main, w.pr))
	return BumpTrial{Move: bump.Move{Group: group, From: "1", To: "2"}, PR: w.pr, Head: fmt.Sprintf("h%d", w.pr), Base: fmt.Sprintf("m%d", w.main)}, nil
}

func (w *trialWorld) checks(head string) (ChecksResult, error) {
	st := w.states[w.group][0]
	w.states[w.group] = w.states[w.group][1:]
	w.log = append(w.log, "checks "+head+" "+string(st))
	if st == ChecksFailure {
		return ChecksResult{State: st, Failed: []FailedCheck{{Name: "test", Tail: "FAIL " + w.group}}}, nil
	}
	return ChecksResult{State: st}, nil
}

func (w *trialWorld) rerun(head string) (string, error) {
	w.log = append(w.log, "rerun "+head)
	return head + "r", nil
}

func (w *trialWorld) land(tr BumpTrial, head string) (BumpLanded, error) {
	if w.moves[w.group] > 0 {
		w.moves[w.group]--
		w.main++
		w.log = append(w.log, fmt.Sprintf("main moved to m%d", w.main))
		return BumpLanded{Moved: fmt.Sprintf("m%d", w.main)}, nil
	}
	w.main++
	w.log = append(w.log, fmt.Sprintf("merge #%d at %s, main m%d", tr.PR, head, w.main))
	return BumpLanded{Merged: true}, nil
}

func (w *trialWorld) stopped() (string, string, bool) {
	w.asked++
	if w.stop != "" && w.asked > 1 {
		return "closed", w.stop, true
	}
	return "", "", false
}

func groups(names ...string) BumpPlan {
	var p BumpPlan
	for _, n := range names {
		p.Groups = append(p.Groups, bump.Move{Group: n, From: "1", To: "2"})
	}
	return p
}

func trial(group string, pr int64) BumpTrial {
	return BumpTrial{Move: bump.Move{Group: group, From: "1", To: "2"}, PR: pr, Head: fmt.Sprintf("h%d", pr), Base: ""}
}

const (
	checkOK  = ChecksSuccess
	checkRed = ChecksFailure
)

// The trial loop over a scripted world: the bump's pull request #2400 is
// closed first, the plan is read on main m1, and each group is tried
// alone from the main the one before left. Each case's log and end are
// derived by hand from its script.
func TestTheTrialLoopTriesEachGroupAlone(t *testing.T) {
	testRed := []FailedCheck{{Name: "test", Tail: "FAIL"}}
	for name, c := range map[string]struct {
		world            trialWorld
		log              []string
		merged           []int64
		dropped, skipped []string
		final, reason    string
		bases            []string
	}{
		"every group green merges each alone": {
			world: trialWorld{main: 1, groups: groups("a", "b"), states: map[string][]ChecksState{"a": {checkOK}, "b": {checkOK}}},
			log: []string{"close #2400", "plan on m1",
				"open a on m1 as #1", "checks h1 success", "merge #1 at h1, main m2",
				"open b on m2 as #2", "checks h2 success", "merge #2 at h2, main m3"},
			merged: []int64{1, 2}, final: "done", reason: "the trial loop merged a, b",
		},
		"one red group among three is dropped, the others merge": {
			world: trialWorld{main: 1, groups: groups("a", "b", "c"), states: map[string][]ChecksState{"a": {checkOK}, "b": {checkRed, checkRed}, "c": {checkOK}}},
			log: []string{"close #2400", "plan on m1",
				"open a on m1 as #1", "checks h1 success", "merge #1 at h1, main m2",
				"open b on m2 as #2", "checks h2 failure", "rerun h2", "checks h2r failure", "close #2",
				"open c on m2 as #3", "checks h3 success", "merge #3 at h3, main m3"},
			merged: []int64{1, 3}, dropped: []string{"b"}, final: "done", reason: "the trial loop merged a, c and dropped b",
		},
		"a red check green on its re-run merges at the re-run's head": {
			world: trialWorld{main: 1, groups: groups("a"), states: map[string][]ChecksState{"a": {checkRed, checkOK}}},
			log: []string{"close #2400", "plan on m1",
				"open a on m1 as #1", "checks h1 failure", "rerun h1", "checks h1r success", "merge #1 at h1r, main m2"},
			merged: []int64{1}, final: "done", reason: "the trial loop merged a",
		},
		"every group red is dropped, and nothing merges": {
			world: trialWorld{main: 1, groups: groups("a", "b"), states: map[string][]ChecksState{"a": {checkRed, checkRed}, "b": {checkRed, checkRed}}},
			log: []string{"close #2400", "plan on m1",
				"open a on m1 as #1", "checks h1 failure", "rerun h1", "checks h1r failure", "close #1",
				"open b on m1 as #2", "checks h2 failure", "rerun h2", "checks h2r failure", "close #2"},
			dropped: []string{"a", "b"}, final: "closed", reason: "the trial loop merged no group and dropped a, b",
		},
		"main that moves under a green trial builds it again from the new main": {
			world: trialWorld{main: 1, groups: groups("a", "b"), states: map[string][]ChecksState{"a": {checkOK, checkOK}, "b": {checkOK}}, moves: map[string]int{"a": 1}},
			log: []string{"close #2400", "plan on m1",
				"open a on m1 as #1", "checks h1 success", "main moved to m2", "close #1",
				"open a on m2 as #2", "checks h2 success", "merge #2 at h2, main m3",
				"open b on m3 as #3", "checks h3 success", "merge #3 at h3, main m4"},
			merged: []int64{2, 3}, final: "done", reason: "the trial loop merged a, b",
		},
		"main that moves under each of three builds leaves the group untried": {
			world: trialWorld{main: 1, groups: groups("a"), states: map[string][]ChecksState{"a": {checkOK, checkOK, checkOK}}, moves: map[string]int{"a": 3}},
			log: []string{"close #2400", "plan on m1",
				"open a on m1 as #1", "checks h1 success", "main moved to m2", "close #1",
				"open a on m2 as #2", "checks h2 success", "main moved to m3", "close #2",
				"open a on m3 as #3", "checks h3 success", "main moved to m4", "close #3"},
			skipped: []string{"a: main moved under each of its 3 trials"}, final: "closed", reason: "the trial loop merged no group",
		},
		"a decision on the card stops the loop before the next group": {
			world: trialWorld{main: 1, groups: groups("a", "b"), states: map[string][]ChecksState{"a": {checkOK}}, stop: "issue closed without merge"},
			log: []string{"close #2400", "plan on m1",
				"open a on m1 as #1", "checks h1 success", "merge #1 at h1, main m2"},
			merged: []int64{1}, final: "closed", reason: "issue closed without merge",
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := c.world
			o := bumpLoop(&w, 2400, testRed)
			if !slices.Equal(w.log, c.log) {
				t.Errorf("log\n%s\nwant\n%s", strings.Join(w.log, "\n"), strings.Join(c.log, "\n"))
			}
			var merged []int64
			for _, tr := range o.Merged {
				merged = append(merged, tr.PR)
			}
			var dropped []string
			for _, d := range o.Dropped {
				dropped = append(dropped, d.Group)
				if want := []FailedCheck{{Name: "test", Tail: "FAIL " + d.Group}}; !reflect.DeepEqual(d.Checks, want) || d.From != "1" || d.To != "2" {
					t.Errorf("drop %+v: want the group's move and its failed check %v", d, want)
				}
			}
			if !slices.Equal(merged, c.merged) || !slices.Equal(dropped, c.dropped) || !slices.Equal(o.Skipped, c.skipped) {
				t.Errorf("merged %v, dropped %v, skipped %q; want %v, %v, %q", merged, dropped, o.Skipped, c.merged, c.dropped, c.skipped)
			}
			if final, reason := o.end(); final != c.final || reason != c.reason {
				t.Errorf("end %q %q, want %q %q", final, reason, c.final, c.reason)
			}
			if o.PR != 2400 || !reflect.DeepEqual(o.Red, testRed) {
				t.Errorf("outcome %d %v: want the bump's pull request and its red checks", o.PR, o.Red)
			}
		})
	}
}

// A group that waits for a member and did not move is no group of the
// plan (bump.Bump leaves it out of Report.Groups): the loop opens no trial
// for it and names it in the report as waiting.
func TestAGroupThatWaitsForAMemberIsNotTried(t *testing.T) {
	waiting := []string{"group go: 1.26.12 is missing from docker.io/library/golang"}
	w := trialWorld{main: 1, groups: BumpPlan{Groups: groups("buildkit").Groups, Waiting: waiting}, states: map[string][]ChecksState{"buildkit": {checkOK}}}
	o := bumpLoop(&w, 2400, nil)
	want := []string{"close #2400", "plan on m1", "open buildkit on m1 as #1", "checks h1 success", "merge #1 at h1, main m2"}
	if !slices.Equal(w.log, want) || !slices.Equal(o.Waiting, waiting) {
		t.Errorf("log %q, waiting %q: want buildkit alone tried and go named as waiting", w.log, o.Waiting)
	}
}

// A pull request the factory cannot close stops the loop: the bump's own
// before any plan, a trial's before the next group.
func TestAPullRequestThatDoesNotCloseStopsTheLoop(t *testing.T) {
	w := &closeFails{trialWorld: trialWorld{main: 1, groups: groups("a")}}
	o := bumpLoop(w, 2400, nil)
	if want := []string{"close #2400"}; !slices.Equal(w.log, want) || o.Stop != "the factory could not close pull request #2400: forgejo answered 500" {
		t.Errorf("log %q, stop %q", w.log, o.Stop)
	}
	if final, reason := o.end(); final != "failed" || reason != "the trial loop stopped: the factory could not close pull request #2400: forgejo answered 500" {
		t.Errorf("end %q %q", final, reason)
	}
}

type closeFails struct{ trialWorld }

func (w *closeFails) close(pr int64, why string) error {
	w.log = append(w.log, fmt.Sprintf("close #%d", pr))
	return fmt.Errorf("forgejo answered 500")
}

// The report names what merged, each dropped group with its failed check
// and, with tails, the log's last lines, each group not tried to the end,
// each group that waits for a member, and each version tried again after
// an earlier drop.
func TestTheTrialLoopsReport(t *testing.T) {
	o := BumpOutcome{
		PR:     2400,
		Red:    []FailedCheck{{Name: "pr / test (pull_request)"}},
		Merged: []BumpTrial{{Move: bump.Move{Group: "buildkit", From: "v0.34.2", To: "v0.35.1"}, PR: 2401}},
		Dropped: []BumpDrop{{Move: bump.Move{Group: "go", From: "1.26.10", To: "1.26.11"}, PR: 2402,
			Checks: []FailedCheck{{Name: "pr / test (pull_request)", Tail: "--- FAIL: TestX\nFAIL\n"}}}},
		Skipped: []string{"docker.io/library/debian:bookworm-slim: on main abc1234 no pin moved"},
		Waiting: []string{"group cilium: v1.20.6 is missing from quay.io/cilium/operator-generic"},
		Again: []BumpDrop{{Move: bump.Move{Group: "go", From: "1.26.10", To: "1.26.11"}, PR: 2302, At: time.Date(2026, 11, 29, 6, 40, 0, 0, time.UTC),
			Checks: []FailedCheck{{Name: "pr / test (pull_request)", OnMain: true}}}},
	}
	head := `The checks "pr / test (pull_request)" of pull request #2400, which moved every group, failed after one re-run. The factory closed it and deleted its branch. Then it tried each group alone on the current main, one after the other.

Merged, each alone:
- buildkit v0.34.2 → v0.35.1, pull request #2401

Dropped, so main keeps the old version:
- go 1.26.10 → 1.26.11, pull request #2402: the checks "pr / test (pull_request)" failed after one re-run

Not tried to the end, so main keeps the old version:
- docker.io/library/debian:bookworm-slim: on main abc1234 no pin moved

A group moves only to a version that each of its lines has. These groups wait for a line:
- group cilium: v1.20.6 is missing from quay.io/cilium/operator-generic

Tried again: an earlier trial loop dropped these versions. The factory tries the same version again only by its checks, with no session, and that costs one run of the checks:
- go 1.26.10 → 1.26.11: dropped on 2026-11-29, after the checks "pr / test (pull_request)" (it fails on main too) failed on pull request #2302`
	if got := o.Text(false); got != head {
		t.Errorf("text\n%s\nwant\n%s", got, head)
	}
	tails := head + "\n\nThe last lines of the log of check \"pr / test (pull_request)\" of go:\n\n```text\n--- FAIL: TestX\nFAIL\n```"
	if got := o.Text(true); got != tails {
		t.Errorf("text with tails\n%s\nwant\n%s", got, tails)
	}
	note := `the checks "pr / test (pull_request)" of #2400 failed after one re-run, so each group was tried alone: moved buildkit v0.34.2 → v0.35.1; ` +
		`dropped go 1.26.10 → 1.26.11 (the checks "pr / test (pull_request)" failed on #2402); ` +
		`not tried to the end: docker.io/library/debian:bookworm-slim: on main abc1234 no pin moved; ` +
		`waiting for a member: group cilium: v1.20.6 is missing from quay.io/cilium/operator-generic; ` +
		`tried again by one run of the checks, with no session: go 1.26.10 → 1.26.11`
	if got := o.note(); got != note {
		t.Errorf("note\n%s\nwant\n%s", got, note)
	}
}

// A move reads as its group and versions; a line of no group, whose key is
// its pin, reads without the version twice.
func TestAMoveReadsAsItsGroupAndVersions(t *testing.T) {
	for m, want := range map[bump.Move]string{
		{Group: "go", From: "1.26.10", To: "1.26.11"}:                                                        "go 1.26.10 → 1.26.11",
		{Group: "node v24.22.2", From: "v24.22.2", To: "v24.22.3"}:                                           "node v24.22.2 → v24.22.3",
		{Group: "docker.io/library/node:22-bookworm-slim", From: "22-bookworm-slim", To: "22-bookworm-slim"}: "docker.io/library/node 22-bookworm-slim: a new digest",
	} {
		if got := moveText(m); got != want {
			t.Errorf("moveText(%v) = %q, want %q", m, got, want)
		}
	}
}

// An earlier drop counts as tried again only for the same group at the
// same version.
func TestRetriedAreTheDropsOfTheSameVersion(t *testing.T) {
	drops := []BumpDrop{
		{Move: bump.Move{Group: "go", From: "1.26.10", To: "1.26.11"}},
		{Move: bump.Move{Group: "go", From: "1.26.9", To: "1.26.10"}},
		{Move: bump.Move{Group: "node", From: "v24.22.2", To: "v24.22.3"}},
	}
	moves := []bump.Move{{Group: "go", From: "1.26.10", To: "1.26.11"}, {Group: "node", From: "v24.22.2", To: "v24.22.4"}}
	if got := retried(moves, drops); !reflect.DeepEqual(got, drops[:1]) {
		t.Errorf("retried %v, want go at 1.26.11 alone", got)
	}
}

// Reconcile tells the card of a routine of pass bump from any other
// routine's card by the run that filed it: the bump's card is a factory
// pull request card, whose run starts no session.
func TestTheBumpsCardIsTheCardOfARunOfPassBump(t *testing.T) {
	b := newBumpRun(t, bumped)
	if _, err := b.r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: time.Now()}); err != nil {
		t.Fatal(err)
	}
	card := routineCard(t, b.store)
	run, ok, err := b.r.bumpCard(context.Background(), card)
	if err != nil || !ok || run.Routine != "weekly-bump" {
		t.Fatalf("bumpCard = %+v, %v, %v; want the weekly bump's run", run, ok, err)
	}
	other := Task{ID: "t-other", Source: SourceRoutine}
	if _, ok, err := b.r.bumpCard(context.Background(), other); err != nil || ok {
		t.Errorf("a routine card no run filed is a bump card: %v %v", ok, err)
	}
	rt, _ := b.r.cfg.Policy().Routine(codeProject, "weekly-bump")
	if rt.Pass != policy.PassBump {
		t.Fatalf("the fixture's weekly bump is pass %q", rt.Pass)
	}
}
