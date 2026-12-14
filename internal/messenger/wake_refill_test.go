package messenger_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// wakeRoadmap is the doc repository read the pull checks: the head of
// docs/roadmap.md, movable by a test, and how often it was read.
type wakeRoadmap struct {
	mu    sync.Mutex
	head  string
	reads int
}

func (f *wakeRoadmap) read(context.Context, string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.head, nil
}

func (f *wakeRoadmap) set(head string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.head = head
}

func (f *wakeRoadmap) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

// wakeRefillRig is one Waker over an autonomous project with the pull
// threshold below, an empty queue and the roadmap head head-1: every
// condition of the pull holds, so a case breaks exactly one.
func wakeRefillRig(t *testing.T, below int) (*wakeRig, *wakeRoadmap) {
	t.Helper()
	projects := map[string]policy.ProjectConfig{
		"wake-proj": {Repository: "sf/wake", Autonomy: policy.AutonomyAutonomous, Notify: []string{"sebastian"}, RefillBelow: below},
	}
	r := wakeNewRig(t, "wake", projects)
	roadmap := &wakeRoadmap{head: "head-1"}
	r.w.RoadmapHead = roadmap.read
	r.w.Current = func() policy.Version {
		return policy.Version{Tree: policy.Tree{Projects: projects,
			Document: policy.Document{Chat: &policy.ChatConfig{DocRepo: "sf/docs"}}}}
	}
	return r, roadmap
}

// wakeWaiting puts one waiting card on sf/wake.
func wakeWaiting(t *testing.T, s *factoryd.PGStore) {
	t.Helper()
	if err := s.InsertTask(t.Context(), kernel.Task{ID: "t-wait", Repository: "sf/wake", Kind: "agent", Track: "direct",
		Source: "webhook", Status: "queued", Objective: "b"}, ""); err != nil {
		t.Fatal(err)
	}
}

// An open intake, a queue below the threshold and a roadmap head the project
// never pulled wake one turn on the member's inbox. The wake stamps the head
// it read, so a turn that files nothing never refires on the same roadmap,
// and a changed roadmap pulls once more.
func TestABelowThresholdQueueWakesTheRoadmapPull(t *testing.T) {
	r, roadmap := wakeRefillRig(t, 2)
	wakeWaiting(t, r.s)
	r.drain(t)
	calls := r.starter.recorded()
	if len(calls) != 1 {
		t.Fatalf("%d wakes, want 1: %+v", len(calls), calls)
	}
	conv, err := r.s.EnsureInbox(t.Context(), "sf/wake", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	want := "The queue of wake-proj is below 2: read docs/roadmap.md of the project's doc repository, " +
		"file every item whose Priority is filled and whose number no card cites, then end."
	c := calls[0]
	if c.project != "wake-proj" || c.login != "sebastian" || c.conversation != conv || c.birth != factoryd.WakeRefill || c.text != want {
		t.Fatalf("the wake = %+v, want wake-proj sebastian on %d, birth %s, text\n%s", c, conv, factoryd.WakeRefill, want)
	}
	if head, ok, err := r.s.RoadmapPullStamp(t.Context(), "sf/wake"); err != nil || !ok || head != "head-1" {
		t.Fatalf("the stamp = %q, %v, %v; want head-1: the wake stamps the head it read", head, ok, err)
	}
	// the recorder runs no turn, so nothing was filed: the stamped head holds
	// the pull past every gap and cooldown
	r.advance(2 * time.Minute)
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes after the first, want the stamp to hold the pull: %+v", len(calls), calls)
	}
	roadmap.set("head-2")
	r.drain(t)
	calls = r.starter.recorded()
	if len(calls) != 2 || calls[1].birth != factoryd.WakeRefill {
		t.Fatalf("%d wakes after the head change, want a second %s: %+v", len(calls), factoryd.WakeRefill, calls)
	}
	if head, ok, err := r.s.RoadmapPullStamp(t.Context(), "sf/wake"); err != nil || !ok || head != "head-2" {
		t.Fatalf("the stamp = %q, %v, %v; want head-2", head, ok, err)
	}
}

// The pull's refusals, one pin each: a closed intake, a queue at the
// threshold and a stamped head each hold it. A project with no threshold or no
// document repository never reads the roadmap.
func TestThePullRefusesWhereOneConditionFails(t *testing.T) {
	cases := []struct {
		name      string
		prepare   func(t *testing.T) (*wakeRig, *wakeRoadmap)
		wantStamp string // the head a refused pull leaves, "" for no stamp
	}{
		{"a closed intake stops the pull alone", func(t *testing.T) (*wakeRig, *wakeRoadmap) {
			r, roadmap := wakeRefillRig(t, 1)
			if err := r.s.SetChatIntake(t.Context(), "sf/wake", true, "sebastian", time.Now()); err != nil {
				t.Fatal(err)
			}
			return r, roadmap
		}, ""},
		{"the queue at the threshold holds the pull", func(t *testing.T) (*wakeRig, *wakeRoadmap) {
			r, roadmap := wakeRefillRig(t, 1)
			wakeWaiting(t, r.s)
			return r, roadmap
		}, ""},
		{"the stamped head holds the pull", func(t *testing.T) (*wakeRig, *wakeRoadmap) {
			r, roadmap := wakeRefillRig(t, 1)
			if err := r.s.SetRoadmapPullStamp(t.Context(), "sf/wake", "head-1", time.Now()); err != nil {
				t.Fatal(err)
			}
			return r, roadmap
		}, "head-1"},
		{"no threshold never reads the roadmap", func(t *testing.T) (*wakeRig, *wakeRoadmap) {
			return wakeRefillRig(t, 0)
		}, ""},
		{"no document repository never reads the roadmap", func(t *testing.T) (*wakeRig, *wakeRoadmap) {
			r, roadmap := wakeRefillRig(t, 1)
			r.w.Current = func() policy.Version {
				return policy.Version{Tree: policy.Tree{Projects: map[string]policy.ProjectConfig{
					"wake-proj": {Repository: "sf/wake", Autonomy: policy.AutonomyAutonomous, Notify: []string{"sebastian"}, RefillBelow: 1}}}}
			}
			return r, roadmap
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, roadmap := tc.prepare(t)
			r.drain(t)
			if calls := r.starter.recorded(); len(calls) != 0 {
				t.Fatalf("%d wakes, want none: %+v", len(calls), calls)
			}
			if head, ok, err := r.s.RoadmapPullStamp(t.Context(), "sf/wake"); err != nil || ok != (tc.wantStamp != "") || head != tc.wantStamp {
				t.Fatalf("the stamp = %q, %v, %v; want %q: a refused pull moves no stamp", head, ok, err, tc.wantStamp)
			}
			if strings.Contains(tc.name, "never reads") && roadmap.readCount() != 0 {
				t.Fatalf("the roadmap was read %d times, want none", roadmap.readCount())
			}
		})
	}
}

// A pull wake that fails to start moves no stamp: a lost turn loses nothing,
// and the next pass takes the pull again.
func TestAFailedPullStartMovesNoStamp(t *testing.T) {
	r, _ := wakeRefillRig(t, 1)
	r.starter.setErr(errors.New("the chat is unfunded"))
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wake starts, want the failed one: %+v", len(calls), calls)
	}
	if _, ok, err := r.s.RoadmapPullStamp(t.Context(), "sf/wake"); err != nil || ok {
		t.Fatalf("the stamp = %v, %v; a failed start moves no stamp", ok, err)
	}
	r.starter.setErr(nil)
	r.advance(61 * time.Second)
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 2 {
		t.Fatalf("%d wake starts, want the retry: %+v", len(calls), calls)
	}
	if head, ok, err := r.s.RoadmapPullStamp(t.Context(), "sf/wake"); err != nil || !ok || head != "head-1" {
		t.Fatalf("the stamp = %q, %v, %v; want head-1 after the retry", head, ok, err)
	}
}
