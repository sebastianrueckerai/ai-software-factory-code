package digest_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// flagQueue stores the queue columns of card id; nil means NULL.
func flagQueue(g *digestWorld, id, reason string, since, resumed, admitted *time.Time) {
	g.t.Helper()
	exec(g.t, g.pg, `UPDATE tasks SET queue_reason = $2, queue_since = $3, resumed_at = $4, admitted_at = $5 WHERE id = $1`, id, reason, since, resumed, admitted)
}

// flagOther stores a running card of sf/app, filed at minute filed and admitted at minute admitted.
func flagOther(g *digestWorld, id string, issue int64, filed, admitted int) {
	g.t.Helper()
	g.task(kernel.Task{ID: id, Kind: "agent", Repository: "sf/app", IssueNumber: issue, Status: "running", CreatedAt: g.at(filed)})
	at := g.at(admitted)
	flagQueue(g, id, "", nil, nil, &at)
}

// flagQueued is the card queued since minute 60 for reason; change edits it before it is stored.
func flagQueued(t *testing.T, now int, change func(c *kernel.Task)) (*digestWorld, time.Time) {
	g := bareDigest(t, now)
	since := g.at(60)
	g.card(func(c *kernel.Task) {
		c.Status = "queued"
		if change != nil {
			change(c)
		}
	})
	return g, since
}

// A card queued past the bound whose later-filed neighbour started first was
// passed over. It flags its wait since the refusal and the queue with the card
// that went ahead. A project that shortens the bound flags a shorter wait.
func TestAQueuedCardPassedOverFlagsItsWaitAndTheCardAhead(t *testing.T) {
	g, since := flagQueued(t, 240, nil)
	flagQueue(g, cardID, "work bound 3 of 3", &since, nil, nil)
	flagOther(g, "t1411", 1411, 10, 120)
	d := g.digest()
	want := []factoryd.DigestFlag{{Name: "queued_over_bound", Detail: "#1411 started ahead of it"}, {Name: "wait_over_bound", Detail: "queued since +1:00"}}
	if !slices.Equal(d.Flags, want) {
		t.Fatalf("Flags = %v, want %v", d.Flags, want)
	}
	if !strings.HasSuffix(d.Render(), "\nflags: queued_over_bound(#1411 started ahead of it), wait_over_bound(queued since +1:00)\n") {
		t.Fatalf("Render =\n%s\nwant both flags on the flags line", d.Render())
	}
	if h := d.Head; h.QueueReason != "work bound 3 of 3" || h.QueueSince == nil || !h.QueueSince.Equal(since) || !h.StatusSince.Equal(g.start) {
		t.Fatalf("Head = %+v, want the reason since +1:00 and the status since the filing", h)
	}
	g.setTree(func(tr *policy.Tree) {
		tr.Projects["app"] = policy.ProjectConfig{Repository: "sf/app", Objects: policy.ObjectsFactory, Waits: &policy.Waits{Queued: time.Hour}}
	})
	if d := g.digest(); d.Waits.Queued != time.Hour || !slices.Equal(d.Flags, want) {
		t.Fatalf("Waits.Queued = %s, Flags = %v; want 1h0m0s and %v", d.Waits.Queued, d.Flags, want)
	}
}

// At 1 h 30 m of waiting, the default bound of 2 h holds no flag; a project's bound of 1 h does.
func TestAQueuedCardFlagsItsWaitOnlyOverTheProjectsBound(t *testing.T) {
	g, since := flagQueued(t, 150, nil)
	flagQueue(g, cardID, "work bound 3 of 3", &since, nil, nil)
	if got := g.digest().Flags; len(got) != 0 {
		t.Fatalf("Flags at 1 h 30 m under the default = %v, want none", got)
	}
	g.setTree(func(tr *policy.Tree) {
		tr.Projects["app"] = policy.ProjectConfig{Repository: "sf/app", Objects: policy.ObjectsFactory, Waits: &policy.Waits{Queued: time.Hour}}
	})
	want := []factoryd.DigestFlag{{Name: "wait_over_bound", Detail: "queued since +1:00"}}
	if got := g.digest().Flags; !slices.Equal(got, want) {
		t.Fatalf("Flags under a bound of 1 h = %v, want %v", got, want)
	}
}

// The queue's flag holds only when the queue passed the card over, or when it
// has no issue. A card that waits its turn behind older cards, or for its
// dependency, raises the wait's flag alone.
func TestAQueuedCardIsPassedOverOnlyWhenTheQueueSkippedIt(t *testing.T) {
	waited := factoryd.DigestFlag{Name: "wait_over_bound", Detail: "queued since +1:00"}
	for _, tt := range []struct {
		name    string
		reason  string
		resumed bool
		noIssue bool
		others  func(g *digestWorld)
		want    []factoryd.DigestFlag
	}{
		{name: "older cards take the slots", reason: "work bound 3 of 3", others: func(g *digestWorld) {
			flagOther(g, "ta", 1401, -30, 70)
			flagOther(g, "tb", 1402, -20, 130)
			flagOther(g, "tc", 1403, -10, 190)
		}, want: []factoryd.DigestFlag{waited}},
		{name: "a card filed after it starts ahead of it", reason: "work bound 3 of 3",
			others: func(g *digestWorld) { flagOther(g, "ta", 1411, 10, 120) },
			want:   []factoryd.DigestFlag{{Name: "queued_over_bound", Detail: "#1411 started ahead of it"}, waited}},
		{name: "a card filed after it started before its wait began", reason: "work bound 3 of 3",
			others: func(g *digestWorld) { flagOther(g, "tc", 1411, 10, 30) }, want: []factoryd.DigestFlag{waited}},
		{name: "an older card starts ahead of a resumed one", reason: factoryd.ResumedWaitReason + "3 of 3, 0 ahead", resumed: true,
			others: func(g *digestWorld) { flagOther(g, "ta", 1401, -30, 120) },
			want:   []factoryd.DigestFlag{{Name: "queued_over_bound", Detail: "#1401 started ahead of it"}, waited}},
		{name: "a card that waits on its dependency", reason: "waits on #7",
			others: func(g *digestWorld) { flagOther(g, "ta", 1411, 10, 120) }, want: []factoryd.DigestFlag{waited}},
		{name: "a card with no issue, which admission always passes over", reason: factoryd.QueueNoIssue, noIssue: true,
			want: []factoryd.DigestFlag{{Name: "queued_over_bound", Detail: "no issue for 3h"}, waited}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			g, since := flagQueued(t, 240, func(c *kernel.Task) {
				if tt.noIssue {
					c.IssueNumber = 0
				}
			})
			var resumed *time.Time
			if tt.resumed {
				resumed = &since
			}
			flagQueue(g, cardID, tt.reason, &since, resumed, nil)
			if tt.others != nil {
				tt.others(g)
			}
			if got := g.digest().Flags; !slices.Equal(got, tt.want) {
				t.Fatalf("Flags = %v, want %v", got, tt.want)
			}
		})
	}
}

// A running card whose newest timeline step, session 2's start at +0:20,
// is 40 m old against the 30 m bound: the run is quiet since then, later
// than its status move at +0:05.
func TestARunningCardWithNoStepForTheBoundFlagsItsQuietRun(t *testing.T) {
	g := newDigest(t, 60, nil)
	g.event(5, factoryd.EventTaskStatus, factoryd.FactoryDecider, map[string]any{"status": "running", "gate": factoryd.GateSession})
	g.session(10, 15, 1, "no_push")
	g.line(20, "session_start", map[string]any{"session": "s-2", "model": "factory/small", "attempt": 2})
	d := g.digest()
	if want := []factoryd.DigestFlag{{Name: "wait_over_bound", Detail: "run_quiet since +0:20"}}; !slices.Equal(d.Flags, want) {
		t.Fatalf("Flags = %v, want %v", d.Flags, want)
	}
	if !d.LastStepAt.Equal(g.at(20)) || !d.Head.StatusSince.Equal(g.at(5)) {
		t.Fatalf("LastStepAt = %s, StatusSince = %s; want +0:20 and +0:05", d.LastStepAt, d.Head.StatusSince)
	}
}
