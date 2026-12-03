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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
)

// trialWorld is a trial loop's world as a script: the plan, how each
// group's trial ends on the card's path (merged when the script names
// none), the groups the lookup skips, the pull requests found merged at
// their close or whose close fails, a decision on the card after the
// first group, and the clock each trial moves on. log is what each step
// did, steps the card's steps.
type trialWorld struct {
	groups    BumpPlan
	ends      map[string]trialEnd
	skips     map[string]string
	landed    map[int64]bool
	closeFail map[int64]bool
	stop      string
	clock     time.Time
	perTrial  time.Duration
	pr        int64
	log       []string
	steps     []string
	asked     int
}

func (w *trialWorld) step(s BumpStep) error {
	group := ""
	if s.Move.Group != "" {
		group = s.Move.Group + " "
	}
	w.steps = append(w.steps, fmt.Sprintf("%s %s#%d", s.Step, group, s.PR))
	return nil
}

func (w *trialWorld) close(pr int64, why string) (bool, error) {
	w.log = append(w.log, fmt.Sprintf("close #%d", pr))
	if w.closeFail[pr] {
		return false, fmt.Errorf("forgejo answered 500")
	}
	return w.landed[pr], nil
}

func (w *trialWorld) plan() (BumpPlan, error) {
	w.log = append(w.log, "plan")
	return w.groups, nil
}

func (w *trialWorld) open(group string) (BumpTrial, error) {
	m := bump.Move{Group: group, From: "1", To: "2"}
	if why, ok := w.skips[group]; ok {
		w.log = append(w.log, "open "+group+": skip")
		return BumpTrial{Move: m, Skip: why}, nil
	}
	w.pr++
	w.log = append(w.log, fmt.Sprintf("open %s as #%d", group, w.pr))
	return BumpTrial{Move: m, PR: w.pr, Head: fmt.Sprintf("h%d", w.pr)}, nil
}

func (w *trialWorld) try(tr BumpTrial) trialEnd {
	w.log = append(w.log, fmt.Sprintf("try #%d", tr.PR))
	w.clock = w.clock.Add(w.perTrial)
	if e, ok := w.ends[tr.Move.Group]; ok {
		return e
	}
	return trialEnd{merged: true}
}

func (w *trialWorld) now() time.Time { return w.clock }

func (w *trialWorld) stopped() (string, string, bool) {
	w.asked++
	if w.stop != "" && w.asked > 1 {
		return "closed", w.stop, true
	}
	return "", "", false
}

func groups(names ...string) BumpPlan {
	p := BumpPlan{Until: time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)}
	for _, n := range names {
		p.Groups = append(p.Groups, bump.Move{Group: n, From: "1", To: "2"})
	}
	return p
}

func trial(group string, pr int64) BumpTrial {
	return BumpTrial{Move: bump.Move{Group: group, From: "1", To: "2"}, PR: pr, Head: fmt.Sprintf("h%d", pr)}
}

var (
	testRed   = []FailedCheck{{Name: "test", Tail: "FAIL"}}
	mainRed   = []FailedCheck{{Name: "test", OnMain: true}}
	loopStart = time.Date(2026, 12, 6, 6, 30, 0, 0, time.UTC)
)

// The trial loop over a scripted world: it records its start, closes the
// bump's pull request #2400, reads the plan, and tries each group alone on
// the card's path, its pull requests #2401 on. Each case's log, steps and
// end are derived by hand from its script.
func TestTheTrialLoopTriesEachGroupAlone(t *testing.T) {
	for name, c := range map[string]struct {
		world         trialWorld
		log, steps    []string
		merged        []BumpTrial
		dropped       []string
		skipped       []string
		untried       []string
		final, reason string
	}{
		"each group merges alone": {
			world:  trialWorld{groups: groups("a", "b")},
			log:    []string{"close #2400", "plan", "open a as #2401", "try #2401", "open b as #2402", "try #2402"},
			steps:  []string{"begun #2400", "merged a #2401", "merged b #2402"},
			merged: []BumpTrial{trial("a", 2401), trial("b", 2402)},
			final:  "done", reason: "the trial loop merged a, b",
		},
		"a group red after its re-run is dropped and closed, and the loop goes on": {
			world: trialWorld{groups: groups("a", "b", "c"), ends: map[string]trialEnd{"b": {red: testRed}}},
			log: []string{"close #2400", "plan", "open a as #2401", "try #2401", "open b as #2402", "try #2402", "close #2402",
				"open c as #2403", "try #2403"},
			steps:   []string{"begun #2400", "merged a #2401", "dropped b #2402", "merged c #2403"},
			merged:  []BumpTrial{trial("a", 2401), trial("c", 2403)},
			dropped: []string{"b"},
			final:   "done", reason: "the trial loop merged a, c and dropped b",
		},
		"a trial whose only red checks fail on main too stops the loop, and its group is neither dropped nor remembered": {
			world:   trialWorld{groups: groups("a", "b", "c"), ends: map[string]trialEnd{"b": {red: mainRed}}},
			log:     []string{"close #2400", "plan", "open a as #2401", "try #2401", "open b as #2402", "try #2402", "close #2402"},
			steps:   []string{"begun #2400", "merged a #2401", "skipped b #2402"},
			merged:  []BumpTrial{trial("a", 2401)},
			skipped: []string{"b 1 → 2: main turned red: its red checks fail on main too, so the next bump tries it again"},
			untried: []string{"c 1 → 2: the loop stopped before it"},
			final:   "done", reason: `the trial loop merged a; then main turned red: the checks "test" of pull request #2402 fail on main too`,
		},
		"a trial that did not merge for another reason is closed and named": {
			world:   trialWorld{groups: groups("a", "b"), ends: map[string]trialEnd{"a": {why: "sebastian closed it"}}},
			log:     []string{"close #2400", "plan", "open a as #2401", "try #2401", "close #2401", "open b as #2402", "try #2402"},
			steps:   []string{"begun #2400", "skipped a #2401", "merged b #2402"},
			merged:  []BumpTrial{trial("b", 2402)},
			skipped: []string{"a 1 → 2: sebastian closed it"},
			final:   "done", reason: "the trial loop merged b",
		},
		"a group the lookup no longer moves is skipped with no pull request": {
			world:   trialWorld{groups: groups("a", "b"), skips: map[string]string{"a": "on main m2 no pin of it moved"}},
			log:     []string{"close #2400", "plan", "open a: skip", "open b as #2401", "try #2401"},
			steps:   []string{"begun #2400", "skipped a #0", "merged b #2401"},
			merged:  []BumpTrial{trial("b", 2401)},
			skipped: []string{"a 1 → 2: on main m2 no pin of it moved"},
			final:   "done", reason: "the trial loop merged b",
		},
		"a trial found merged when the loop closes it counts as merged": {
			world:  trialWorld{groups: groups("a"), ends: map[string]trialEnd{"a": {why: "the merge failed"}}, landed: map[int64]bool{2401: true}},
			log:    []string{"close #2400", "plan", "open a as #2401", "try #2401", "close #2401"},
			steps:  []string{"begun #2400", "merged a #2401"},
			merged: []BumpTrial{trial("a", 2401)},
			final:  "done", reason: "the trial loop merged a",
		},
		"a decision on the card ends the loop before the next group": {
			world:   trialWorld{groups: groups("a", "b"), stop: "issue closed without merge"},
			log:     []string{"close #2400", "plan", "open a as #2401", "try #2401"},
			steps:   []string{"begun #2400", "merged a #2401"},
			merged:  []BumpTrial{trial("a", 2401)},
			untried: []string{"b 1 → 2: the loop stopped before it"},
			final:   "done", reason: "the trial loop merged a; then the trial loop stopped: issue closed without merge",
		},
		"a decision during a trial ends the loop with its words": {
			world:   trialWorld{groups: groups("a", "b"), ends: map[string]trialEnd{"a": {final: "closed", why: "sebastian closed the card's issue"}}},
			log:     []string{"close #2400", "plan", "open a as #2401", "try #2401", "close #2401"},
			steps:   []string{"begun #2400"},
			untried: []string{"b 1 → 2: the loop stopped before it"},
			final:   "closed", reason: "sebastian closed the card's issue",
		},
		"the loop starts no trial a day after its run started": {
			world:   trialWorld{groups: groups("a", "b", "c"), clock: loopStart, perTrial: 12 * time.Hour},
			log:     []string{"close #2400", "plan", "open a as #2401", "try #2401", "open b as #2402", "try #2402"},
			steps:   []string{"begun #2400", "merged a #2401", "merged b #2402"},
			merged:  []BumpTrial{trial("a", 2401), trial("b", 2402)},
			untried: []string{"c 1 → 2: the loop starts no trial a day after its run started"},
			final:   "done", reason: "the trial loop merged a, b",
		},
		"each group dropped closes the card": {
			world:   trialWorld{groups: groups("a", "b"), ends: map[string]trialEnd{"a": {red: testRed}, "b": {red: testRed}}},
			log:     []string{"close #2400", "plan", "open a as #2401", "try #2401", "close #2401", "open b as #2402", "try #2402", "close #2402"},
			steps:   []string{"begun #2400", "dropped a #2401", "dropped b #2402"},
			dropped: []string{"a", "b"},
			final:   "closed", reason: "the trial loop merged no group and dropped a, b",
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := c.world
			w.pr = 2400
			if w.clock.IsZero() {
				w.clock = time.Date(2026, 12, 6, 7, 0, 0, 0, time.UTC)
			}
			o := bumpLoop(&w, BumpOutcome{PR: 2400, Red: testRed}, false)
			if !slices.Equal(w.log, c.log) {
				t.Errorf("log\n%q\nwant\n%q", w.log, c.log)
			}
			if !slices.Equal(w.steps, c.steps) {
				t.Errorf("steps %q, want %q", w.steps, c.steps)
			}
			if !reflect.DeepEqual(o.Merged, c.merged) {
				t.Errorf("merged %+v, want %+v", o.Merged, c.merged)
			}
			var dropped []string
			for _, d := range o.Dropped {
				dropped = append(dropped, d.Group)
				if !reflect.DeepEqual(d.Checks, testRed) {
					t.Errorf("drop %+v: want its failed check %v", d, testRed)
				}
			}
			if !slices.Equal(dropped, c.dropped) || !slices.Equal(o.Skipped, c.skipped) || !slices.Equal(o.Untried, c.untried) {
				t.Errorf("dropped %v, skipped %q, untried %q; want %v, %q, %q", dropped, o.Skipped, o.Untried, c.dropped, c.skipped, c.untried)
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

// When each check of the bump's pull request that failed after its re-run
// fails on main too, main is red, which no group caused: the loop records
// its start, closes the pull request, reads no plan and tries no group,
// and the card ends closed with main named. Nothing is remembered as
// dropped.
func TestARedMainStartsNoTrial(t *testing.T) {
	w := trialWorld{groups: groups("a"), pr: 2400}
	o := bumpLoop(&w, BumpOutcome{PR: 2400, Red: mainRed}, false)
	if want := []string{"close #2400"}; !slices.Equal(w.log, want) {
		t.Errorf("log %q, want %q", w.log, want)
	}
	if want := []string{"begun #2400"}; !slices.Equal(w.steps, want) {
		t.Errorf("steps %q, want %q", w.steps, want)
	}
	if len(o.Merged)+len(o.Dropped)+len(o.Skipped) != 0 {
		t.Errorf("outcome %+v: want no group tried", o)
	}
	want := `main is red: the checks "test" of pull request #2400 fail on main too, so no group was tried alone`
	if final, reason := o.end(); final != "closed" || reason != want {
		t.Errorf("end %q %q, want closed %q", final, reason, want)
	}
	note := `the checks "test" of #2400 failed after one re-run and fail on main too: main is red, so no group was tried alone, and the next bump tries every group again`
	if got := o.note(); got != note {
		t.Errorf("note %q, want %q", got, note)
	}
}

// A restarted run of the card goes back into the loop: it records no new
// start, closes the bump's pull request again (a closed one is no error),
// takes what the loop did before from the plan's Earlier, and tries the
// groups the plan names, which leaves out the groups the loop ended.
func TestARestartedRunResumesTheLoop(t *testing.T) {
	p := groups("b")
	p.Earlier = BumpOutcome{Merged: []BumpTrial{trial("a", 2401)}}
	w := trialWorld{groups: p, pr: 2401}
	o := bumpLoop(&w, BumpOutcome{PR: 2400, Red: testRed}, true)
	if want := []string{"close #2400", "plan", "open b as #2402", "try #2402"}; !slices.Equal(w.log, want) {
		t.Errorf("log %q, want %q", w.log, want)
	}
	if want := []string{"merged b #2402"}; !slices.Equal(w.steps, want) {
		t.Errorf("steps %q, want %q", w.steps, want)
	}
	if final, reason := o.end(); final != "done" || reason != "the trial loop merged a, b" || o.PR != 2400 {
		t.Errorf("end %q %q, pr %d: want a and b merged", final, reason, o.PR)
	}
}

// A group that waits for a member and did not move is no group of the
// plan (bump.Bump leaves it out of Report.Groups): the loop opens no trial
// for it and names it in the report as waiting.
func TestAGroupThatWaitsForAMemberIsNotTried(t *testing.T) {
	waiting := []string{"group go: 1.26.12 is missing from docker.io/library/golang"}
	p := groups("buildkit")
	p.Waiting = waiting
	w := trialWorld{groups: p, pr: 2400}
	o := bumpLoop(&w, BumpOutcome{PR: 2400, Red: testRed}, false)
	want := []string{"close #2400", "plan", "open buildkit as #2401", "try #2401"}
	if !slices.Equal(w.log, want) || !slices.Equal(o.Waiting, waiting) {
		t.Errorf("log %q, waiting %q: want buildkit alone tried and go named as waiting", w.log, o.Waiting)
	}
}

// A pull request the factory cannot close stops the loop: the bump's own
// before any plan, a trial's before the next group. The stop names the
// pull request, not Forgejo's answer.
func TestAPullRequestThatDoesNotCloseStopsTheLoop(t *testing.T) {
	w := trialWorld{groups: groups("a"), pr: 2400, closeFail: map[int64]bool{2400: true}}
	o := bumpLoop(&w, BumpOutcome{PR: 2400, Red: testRed}, false)
	if want := []string{"close #2400"}; !slices.Equal(w.log, want) || o.Stop != "the factory could not close pull request #2400" {
		t.Errorf("log %q, stop %q", w.log, o.Stop)
	}
	if final, reason := o.end(); final != "failed" || reason != "the trial loop stopped: the factory could not close pull request #2400" {
		t.Errorf("end %q %q", final, reason)
	}
	w = trialWorld{groups: groups("a", "b"), pr: 2400, ends: map[string]trialEnd{"a": {red: testRed}}, closeFail: map[int64]bool{2401: true}}
	o = bumpLoop(&w, BumpOutcome{PR: 2400, Red: testRed}, false)
	if want := []string{"close #2400", "plan", "open a as #2401", "try #2401", "close #2401"}; !slices.Equal(w.log, want) ||
		!slices.Equal(o.Untried, []string{"b 1 → 2: the loop stopped before it"}) {
		t.Errorf("log %q, untried %q", w.log, o.Untried)
	}
	if final, reason := o.end(); final != "failed" || reason != "the trial loop stopped: the factory could not close pull request #2401" {
		t.Errorf("end %q %q", final, reason)
	}
}

// The report names what merged, each dropped group with its failed check
// and, with tails, the log's last lines in a fence no line of the log
// closes, each group not tried to the end, each group not tried, each
// group that waits for a member, and each version tried again after an
// earlier drop.
func TestTheTrialLoopsReport(t *testing.T) {
	o := BumpOutcome{
		PR:     2400,
		Red:    []FailedCheck{{Name: "pr / test (pull_request)"}},
		Merged: []BumpTrial{{Move: bump.Move{Group: "buildkit", From: "v0.34.2", To: "v0.35.1"}, PR: 2401}},
		Dropped: []BumpDrop{{Move: bump.Move{Group: "go", From: "1.26.10", To: "1.26.11"}, PR: 2402,
			Checks: []FailedCheck{{Name: "pr / test (pull_request)", Tail: "--- FAIL: TestX\n```\nFAIL\n"}}}},
		Skipped: []string{"docker.io/library/debian:bookworm-slim: on main abc1234 no pin moved"},
		Untried: []string{"node v24.22.2 → v24.22.3: the loop starts no trial a day after its run started"},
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

Not tried, so the next bump tries them:
- node v24.22.2 → v24.22.3: the loop starts no trial a day after its run started

A group moves only to a version that each of its lines has. These groups wait for a line:
- group cilium: v1.20.6 is missing from quay.io/cilium/operator-generic

Tried again: an earlier trial loop dropped these versions. The factory tries the same version again only by its checks, with no session, and that costs one run of the checks:
- go 1.26.10 → 1.26.11: dropped on 2026-11-29, after the checks "pr / test (pull_request)" (it fails on main too) failed on pull request #2302`
	if got := o.Text(false); got != head {
		t.Errorf("text\n%s\nwant\n%s", got, head)
	}
	tails := head + "\n\nThe last lines of the log of check \"pr / test (pull_request)\" of go:\n\n````\n--- FAIL: TestX\n```\nFAIL\n````"
	if got := o.Text(true); got != tails {
		t.Errorf("text with tails\n%s\nwant\n%s", got, tails)
	}
	note := `the checks "pr / test (pull_request)" of #2400 failed after one re-run, so each group was tried alone: moved buildkit v0.34.2 → v0.35.1; ` +
		`dropped go 1.26.10 → 1.26.11 (the checks "pr / test (pull_request)" failed on #2402); ` +
		`not tried to the end: docker.io/library/debian:bookworm-slim: on main abc1234 no pin moved; ` +
		`not tried, so the next bump tries them: node v24.22.2 → v24.22.3: the loop starts no trial a day after its run started; ` +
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

// The bump's card is a card of source bump from its filing on: the
// factory's pull request card, which Reconcile tells from its row alone,
// with no routine run read, and whose run starts no session.
func TestTheBumpsCardHasSourceBump(t *testing.T) {
	b := newBumpRun(t, bumped)
	if _, err := b.r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: time.Now()}); err != nil {
		t.Fatal(err)
	}
	card := bumpCard(t, b.store)
	if card.Source != SourceBump || !factoryPRSources(card.Source) || !RoutineSource(card.Source) {
		t.Fatalf("card source %q: want bump, a factory pull request's and a routine's card", card.Source)
	}
	rt, _ := b.r.cfg.Policy().Routine(codeProject, "weekly-bump")
	if rt.Pass != policy.PassBump {
		t.Fatalf("the fixture's weekly bump is pass %q", rt.Pass)
	}
}

// trialRun is a bump run whose card was filed on pull request #2400, which
// the forge holds open on the card's branch, with the card's events in the
// store: the world of the trial loop's activities.
func trialRun(t *testing.T, more ...bump.Result) (*bumpRun, Task) {
	t.Helper()
	b := newBumpRun(t, bumped, more...)
	if _, err := b.r.RoutineRun(context.Background(), RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: time.Now()}); err != nil {
		t.Fatal(err)
	}
	card := bumpCard(t, b.store)
	b.forge.prs = map[int64]*forgePR{2400: {state: "open", ref: taskBranch(card)}}
	b.r.timeline = &Timeline{Objects: &fakeObjectStore{}, Events: b.store, Store: b.store}
	return b, card
}

// trialSteps are the trial loop's steps on card id, oldest first.
func trialSteps(t *testing.T, s *fakeStore, id string) []BumpStep {
	t.Helper()
	var out []BumpStep
	for _, e := range s.events {
		if e.TaskID == id && e.Kind == EventBumpStep {
			st, err := stepOf(e)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, st)
		}
	}
	return out
}

// BumpTrial opens the group's trial from the current main: the lookup of
// the group alone, its commit on the card's branch, its pull request,
// which the card's row then names with no merge commit, and the step that
// names it on the card. A second run, as after a worker that died, closes
// the pull request the first left open on the branch with a comment and
// opens the trial anew: one trial stays open.
func TestBumpTrialOpensTheGroupAloneOnTheCard(t *testing.T) {
	b, card := trialRun(t)
	ctx := context.Background()
	// the loop closed the bump's pull request, and an earlier trial merged
	b.forge.prs[2400].state, b.forge.prs[2400].closer = "closed", "factory-agent"
	b.store.tasks[card.ID] = func() Task { c := b.store.tasks[card.ID]; c.MergeCommit = "old"; return c }()
	tr, err := b.r.BumpTrial(ctx, card.ID, "node v24.22.2")
	if err != nil {
		t.Fatal(err)
	}
	want := BumpTrial{Move: bump.Move{Group: "node v24.22.2", From: "v24.22.2", To: "v24.22.3"}, PR: 2401, URL: "https://git.example/pulls/2401", Head: "b1", Base: "m1"}
	if !reflect.DeepEqual(tr, want) {
		t.Fatalf("trial %+v, want %+v", tr, want)
	}
	if row := b.store.tasks[card.ID]; row.PRNumber != 2401 || row.MergeCommit != "" {
		t.Errorf("row pr %d commit %q: want the trial's pull request and no merge commit", row.PRNumber, row.MergeCommit)
	}
	if got := b.refused[len(b.refused)-1]; got != "{}" && got != "" {
		t.Errorf("the lookup refused %q: want nothing refused", got)
	}
	steps := trialSteps(t, b.store, card.ID)
	if len(steps) != 1 || steps[0].Step != bumpStarted || steps[0].PR != 2401 ||
		steps[0].Line != "Trial started: node v24.22.2 → v24.22.3 alone, pull request #2401 from main m1." {
		t.Errorf("steps %+v: want the trial's start", steps)
	}
	if _, err := b.r.BumpTrial(ctx, card.ID, "node v24.22.2"); err != nil {
		t.Fatal(err)
	}
	var open []int64
	for n, pr := range b.forge.prs {
		if pr.state == "open" {
			open = append(open, n)
		}
	}
	slices.Sort(open)
	if !slices.Equal(open, []int64{2402}) || b.forge.prs[2401].closer != "factory-agent" ||
		!slices.Equal(b.forge.prs[2401].comments, []string{"The card's trial loop opens this trial anew from the current main. The factory closes this pull request."}) {
		t.Errorf("open %v, #2401 %+v: want #2401 closed with its comment and #2402 open", open, b.forge.prs[2401])
	}
	if row := b.store.tasks[card.ID]; row.PRNumber != 2402 {
		t.Errorf("row pr %d, want 2402", row.PRNumber)
	}
}

// A group the lookup on the current main no longer moves is skipped, with
// no pull request and no step.
func TestBumpTrialSkipsAGroupTheLookupNoLongerMoves(t *testing.T) {
	b, card := trialRun(t, bump.Result{Files: map[string]string{}})
	tr, err := b.r.BumpTrial(context.Background(), card.ID, "node v24.22.2")
	if err != nil || tr.Skip == "" || tr.PR != 0 {
		t.Fatalf("trial %+v, %v: want it skipped", tr, err)
	}
	if len(b.forge.prs) != 1 || len(trialSteps(t, b.store, card.ID)) != 0 {
		t.Errorf("prs %v, steps %v: want no pull request and no step", b.forge.prs, trialSteps(t, b.store, card.ID))
	}
}

// BumpClose closes a pull request with its comment, denies the card's
// pending approval and deletes the card's branch; a second run comments
// and closes nothing again. A pull request that merged closes nothing and
// answers true, and a branch another open pull request of the card holds
// is kept.
func TestBumpCloseIsSafeToRunTwice(t *testing.T) {
	b, card := trialRun(t)
	ctx := context.Background()
	b.store.approvals = append(b.store.approvals, ApprovalRequest{ID: 1, Kind: ApprovalMerge, TaskID: card.ID, Status: "pending"})
	for range 2 {
		merged, err := b.r.BumpClose(ctx, card.ID, 2400, "The checks failed.")
		if err != nil || merged {
			t.Fatalf("BumpClose = %v, %v", merged, err)
		}
	}
	if pr := b.forge.prs[2400]; pr.state != "closed" || !slices.Equal(pr.comments, []string{"The checks failed."}) {
		t.Errorf("#2400 %+v: want it closed with one comment", pr)
	}
	if !slices.Equal(b.forge.deleted, []string{taskBranch(card), taskBranch(card)}) {
		t.Errorf("deleted %v: want the card's branch", b.forge.deleted)
	}
	if b.store.approvals[0].Status != "denied" {
		t.Errorf("approval %+v: want it denied", b.store.approvals[0])
	}
	b.forge.prs[2401] = &forgePR{state: "closed", merged: true, commit: "mc1", ref: taskBranch(card)}
	b.forge.prs[2402] = &forgePR{state: "open", ref: taskBranch(card)}
	b.forge.deleted = nil
	if merged, err := b.r.BumpClose(ctx, card.ID, 2401, "The checks failed."); err != nil || !merged || len(b.forge.prs[2401].comments) != 0 {
		t.Errorf("BumpClose of a merged one = %v, %v, comments %v: want true and nothing written", merged, err, b.forge.prs[2401].comments)
	}
	b.forge.prs[2403] = &forgePR{state: "open", ref: "factory/other"}
	b.forge.prs[2402].state = "closed"
	b.forge.prs[2404] = &forgePR{state: "open", ref: taskBranch(card)}
	if _, err := b.r.BumpClose(ctx, card.ID, 2402, "x"); err != nil || len(b.forge.deleted) != 0 {
		t.Errorf("BumpClose = %v, deleted %v: want the branch of open #2404 kept", err, b.forge.deleted)
	}
}

// BumpStep records a step on the card once: a second run of the same step
// records nothing more.
func TestBumpStepRecordsEachStepOnce(t *testing.T) {
	b, card := trialRun(t)
	s := BumpStep{Step: bumpBegun, PR: 2400, Checks: []FailedCheck{{Name: "test"}}, Line: "The checks failed."}
	for range 2 {
		if err := b.r.BumpStep(context.Background(), card.ID, s); err != nil {
			t.Fatal(err)
		}
	}
	if got := trialSteps(t, b.store, card.ID); !reflect.DeepEqual(got, []BumpStep{s}) {
		t.Errorf("steps %+v, want the one step", got)
	}
}

// BumpPlan reads the lookup on the current main and leaves out each group
// the loop ended before: one merged, one dropped, one a human closed. A
// trial left open counts for nothing, and so does one the factory closed;
// one found merged counts as merged, and its step is recorded. Its bound
// is a day after the run started, and Earlier is what the loop did.
func TestBumpPlanResumesFromTheCardsSteps(t *testing.T) {
	two := bumped
	two.Report.Groups = []bump.Move{{Group: "a", From: "1", To: "2"}, {Group: "b", From: "1", To: "2"}, {Group: "c", From: "1", To: "2"},
		{Group: "d", From: "1", To: "2"}, {Group: "e", From: "1", To: "2"}}
	b := newBumpRun(t, bumped, two)
	ctx := context.Background()
	if _, err := b.r.RoutineRun(ctx, RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: "cron", Due: time.Now()}); err != nil {
		t.Fatal(err)
	}
	card := bumpCard(t, b.store)
	b.r.timeline = &Timeline{Objects: &fakeObjectStore{}, Events: b.store, Store: b.store}
	mv := func(g string) bump.Move { return bump.Move{Group: g, From: "1", To: "2"} }
	b.forge.prs = map[int64]*forgePR{2400: {state: "closed", closer: "factory-agent"},
		2401: {state: "closed", merged: true}, 2402: {state: "closed", closer: "factory-agent"}, 2403: {state: "closed", closer: "sebastian"},
		2404: {state: "closed", closer: "factory-agent"}, 2405: {state: "closed", merged: true, commit: "mc5"}}
	for _, s := range []BumpStep{
		{Step: bumpBegun, PR: 2400, Checks: testRed},
		{Step: bumpStarted, Move: mv("a"), PR: 2401}, {Step: bumpMerged, Move: mv("a"), PR: 2401},
		{Step: bumpStarted, Move: mv("b"), PR: 2402}, {Step: bumpDropped, Move: mv("b"), PR: 2402, Checks: testRed},
		{Step: bumpStarted, Move: mv("c"), PR: 2403},
	} {
		if err := b.r.BumpStep(ctx, card.ID, s); err != nil {
			t.Fatal(err)
		}
	}
	p, err := b.r.BumpPlan(ctx, card.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []bump.Move{mv("d"), mv("e")}; !reflect.DeepEqual(p.Groups, want) {
		t.Errorf("groups %v, want d and e: a merged, b dropped, c closed by a human", p.Groups)
	}
	if !reflect.DeepEqual(p.Earlier.Merged, []BumpTrial{{Move: mv("a"), PR: 2401}}) || len(p.Earlier.Dropped) != 1 || p.Earlier.Dropped[0].PR != 2402 ||
		!slices.Equal(p.Earlier.Skipped, []string{"c 1 → 2: sebastian closed pull request #2403"}) {
		t.Errorf("earlier %+v", p.Earlier)
	}
	run, _, _ := b.store.RoutineRunOfTask(ctx, card.ID)
	if !p.Until.Equal(run.Started.Add(24 * time.Hour)) {
		t.Errorf("until %v, want a day after the run started at %v", p.Until, run.Started)
	}
	// a trial the factory closed before a new trial of its group counts
	// for nothing, and so does one it closed with no step of its end; one
	// found merged with no step of its end counts as merged
	b.forge.prs[2406] = &forgePR{state: "closed", closer: "factory-agent"}
	for _, s := range []BumpStep{{Step: bumpStarted, Move: mv("d"), PR: 2404}, {Step: bumpStarted, Move: mv("d"), PR: 2405},
		{Step: bumpStarted, Move: mv("e"), PR: 2406}} {
		if err := b.r.BumpStep(ctx, card.ID, s); err != nil {
			t.Fatal(err)
		}
	}
	b.forge.prs[2403].closer = "sebastian"
	p, err = b.r.BumpPlan(ctx, card.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []bump.Move{mv("e")}; !reflect.DeepEqual(p.Groups, want) || len(p.Earlier.Merged) != 2 || p.Earlier.Merged[1].PR != 2405 ||
		len(p.Earlier.Skipped) != 1 {
		t.Errorf("groups %v, merged %+v, skipped %q: want d merged by #2405, e tried again and c alone skipped", p.Groups, p.Earlier.Merged, p.Earlier.Skipped)
	}
	if steps := trialSteps(t, b.store, card.ID); steps[len(steps)-1].Step != bumpMerged || steps[len(steps)-1].PR != 2405 {
		t.Errorf("last step %+v: want #2405 recorded merged", steps[len(steps)-1])
	}
}

// BumpEnd records the loop's note on the run and each dropped group in the
// routine's memory, names the last merged trial's pull request and merge
// commit on the card's row, which Finish and the chain read, and comments
// the report once on the card's issue; a second run changes nothing more.
func TestBumpEndNamesTheLastMergeOnTheCard(t *testing.T) {
	b, card := trialRun(t)
	b.forge.prs[2401] = &forgePR{state: "closed", merged: true, commit: "mc1"}
	b.forge.prs[2402] = &forgePR{state: "closed", merged: true, commit: "mc2"}
	b.forge.prs[71] = &forgePR{state: "open"}
	o := BumpOutcome{PR: 2400, Red: testRed, Merged: []BumpTrial{trial("a", 2401), trial("b", 2402)},
		Dropped: []BumpDrop{{Move: bump.Move{Group: "c", From: "1", To: "2"}, PR: 2403, Checks: testRed}}}
	for range 2 {
		if err := b.r.BumpEnd(context.Background(), card.ID, o); err != nil {
			t.Fatal(err)
		}
	}
	if row := b.store.tasks[card.ID]; row.PRNumber != 2402 || row.MergeCommit != "mc2" {
		t.Errorf("row pr %d commit %q: want the last merged trial #2402 at mc2", row.PRNumber, row.MergeCommit)
	}
	run, _, _ := b.store.RoutineRunOfTask(context.Background(), card.ID)
	drops, _ := b.store.BumpDrops(context.Background(), codeProject, "weekly-bump")
	if run.Note != o.note() || len(drops) != 1 || drops[0].PR != 2403 || drops[0].At.IsZero() {
		t.Errorf("note %q, drops %+v", run.Note, drops)
	}
	if c := b.forge.prs[71].comments; len(c) != 1 || !strings.HasPrefix(c[0], `The checks "test" of pull request #2400`) {
		t.Errorf("comments on the card's issue %q: want the report once", c)
	}
}

// The card's drawer shows each step of the trial loop as a line of the
// card's life, in the step's own words.
func TestTheDrawerShowsEachTrialStep(t *testing.T) {
	var events []Event
	for i, line := range []string{"Trial started: go 1.26.10 → 1.26.11 alone, pull request #2402.",
		`Dropped: go 1.26.10 → 1.26.11, pull request #2402: the checks "test" failed after one re-run.`} {
		events = append(events, Event{ID: int64(i + 1), Kind: EventBumpStep, Actor: FactoryDecider, At: time.Date(2026, 12, 6, 7, i, 0, 0, time.UTC),
			Detail: map[string]any{"step": bumpStarted, "line": line}})
	}
	d := CardDigest{Steps: eventSteps(redact.New(), Task{ID: "t1"}, events, nil, nil)}
	var got []string
	for _, l := range d.Life() {
		got = append(got, l.Text)
	}
	want := []string{"The trial loop: Trial started: go 1.26.10 → 1.26.11 alone, pull request #2402.",
		`The trial loop: Dropped: go 1.26.10 → 1.26.11, pull request #2402: the checks "test" failed after one re-run.`}
	if !slices.Equal(got, want) {
		t.Errorf("life\n%q\nwant\n%q", got, want)
	}
}
