package factoryd

import (
	"cmp"
	"slices"
	"testing"
	"time"
)

func clusterStore(t *testing.T) *PGStore {
	t.Helper()
	s := chatStore(t)
	if _, err := s.db.ExecContext(t.Context(), `TRUNCATE platform_incidents, pod_deaths, live_sessions CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return s
}

func clk(h, m int) time.Time { return time.Date(2026, 11, 20, h, m, 0, 0, time.UTC) }

func timePtr(t time.Time) *time.Time { return &t }

func fullRecord(when time.Time) DeathRecord {
	return DeathRecord{
		Class: DeathPlatform, Rule: RuleGuardKill, At: when, Node: "n1", PodUID: "uid-1", ExitCode: 137,
		Reason: "Error", Container: "agent", Condition: "MemoryPressure", Resource: "memory", Limit: "2Gi",
		KillSource: "guard", LastCommand: "go test ./...",
		Restarts: []ServiceRestart{{Service: ServiceLiteLLM, From: when.Add(-time.Minute), Until: when, Cause: "guard"}},
		Events:   []PodEvent{{Reason: "Killing", Type: "Normal", At: when, Count: 2}},
		Lines:    []string{"a", "b"},
	}
}

func TestLiveSessionKeepsItsPod(t *testing.T) {
	s, ctx := clusterStore(t), t.Context()
	task, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, clk(9, 0))
	if err != nil {
		t.Fatal(err)
	}
	l := LiveSession{TaskID: task.ID, SessionID: "s1", Namespace: "ns", Pod: "p", MessageToken: "tok", StartedAt: clk(10, 0), Deadline: clk(11, 0), Owner: "a", PodUID: "uid-1", Node: "n1", BootID: "boot-1"}
	if err := s.PutLiveSession(ctx, l); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.LiveSession(ctx, task.ID)
	if err != nil || !ok || got.PodUID != "uid-1" || got.Node != "n1" || got.BootID != "boot-1" {
		t.Fatalf("live session %+v, %v, %v", got, ok, err)
	}
}

// The pod's place, the moment it ran and the deadline that moment set are
// written for the owner holding the row alone; a raise after moves the
// deadline and leaves the rest as it was.
func TestLiveSessionPodForItsOwner(t *testing.T) {
	s, ctx := clusterStore(t), t.Context()
	task, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, clk(9, 0))
	if err != nil {
		t.Fatal(err)
	}
	l := LiveSession{TaskID: task.ID, SessionID: "s1", Namespace: "ns", Pod: "p", MessageToken: "tok", StartedAt: clk(10, 0), Deadline: clk(11, 0), Owner: "a"}
	if err := s.PutLiveSession(ctx, l); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.LiveSession(ctx, task.ID); got.RunningAt != nil {
		t.Fatalf("the row at the pod's creation runs at %v, want nil", got.RunningAt)
	}
	if err := s.SetLiveSessionPod(ctx, task.ID, "b", "uid-b", "n-b", "boot-b", clk(10, 4), clk(10, 34)); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.LiveSession(ctx, task.ID); got.PodUID != "" || got.Node != "" || got.BootID != "" || got.RunningAt != nil || !got.Deadline.Equal(clk(11, 0)) {
		t.Fatalf("after another owner's write: %+v, want no place, no run, the creation's deadline", got)
	}
	if err := s.SetLiveSessionPod(ctx, task.ID, "a", "uid-1", "n1", "boot-1", clk(10, 8), clk(10, 38)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLiveSessionDeadline(ctx, task.ID, "a", clk(11, 8), 30*time.Minute, 7); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.LiveSession(ctx, task.ID)
	if err != nil || !ok || got.PodUID != "uid-1" || got.Node != "n1" || got.BootID != "boot-1" || got.RunningAt == nil || !got.RunningAt.Equal(clk(10, 8)) ||
		!got.Deadline.Equal(clk(11, 8)) || got.Owner != "a" {
		t.Fatalf("live session %+v, %v, %v; want the place and the run at 10:08 beside the raised deadline", got, ok, err)
	}
}

// The stop factoryd sent is written for the owner holding the row alone,
// reads back, and a new session's row holds none.
func TestLiveSessionStoppingForItsOwner(t *testing.T) {
	s, ctx := clusterStore(t), t.Context()
	task, err := s.EnsureChatTask(ctx, "linkshort", "linkshort/linkshort", 5, clk(9, 0))
	if err != nil {
		t.Fatal(err)
	}
	l := LiveSession{TaskID: task.ID, SessionID: "s1", Namespace: "ns", Pod: "p", MessageToken: "tok", StartedAt: clk(10, 0), Deadline: clk(11, 0), Owner: "a"}
	if err := s.PutLiveSession(ctx, l); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLiveSessionStopping(ctx, task.ID, "b", clk(10, 30)); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.LiveSession(ctx, task.ID); got.StoppingAt != nil {
		t.Fatalf("after another owner's stop: %v, want none", got.StoppingAt)
	}
	if err := s.SetLiveSessionStopping(ctx, task.ID, "a", clk(10, 30)); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.LiveSession(ctx, task.ID); err != nil || !ok || got.StoppingAt == nil || !got.StoppingAt.Equal(clk(10, 30)) {
		t.Fatalf("live session %+v, %v, %v; want the stop at 10:30", got, ok, err)
	}
	l.SessionID = "s2"
	if err := s.PutLiveSession(ctx, l); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.LiveSession(ctx, task.ID); got.StoppingAt != nil {
		t.Fatalf("the next session's row stops at %v, want none", got.StoppingAt)
	}
}

// The fake and Postgres agree: equal times come back in key order, and a
// nil Detail reads back as an empty map.
func TestClusterStoreFakeMatchesPostgres(t *testing.T) {
	run := func(t *testing.T, cs ClusterStore) {
		ctx := t.Context()
		when := clk(10, 0)
		for _, d := range []PodDeath{
			{Kind: "gate", Record: DeathRecord{Class: DeathPlatform, At: when, PodUID: "x"}},
			{Kind: "ci", Runner: "b", Record: DeathRecord{Class: DeathPlatform, At: when}},
			{Kind: "ci", Runner: "a", Record: DeathRecord{Class: DeathPlatform, At: when}},
			{Kind: "ci", Runner: "ab", Record: DeathRecord{Class: DeathPlatform, At: when}},
			{Kind: "ci", Runner: "a-c", Record: DeathRecord{Class: DeathPlatform, At: when}},
		} {
			if err := cs.PutPodDeath(ctx, d); err != nil {
				t.Fatal(err)
			}
		}
		got, err := cs.PlatformDeaths(ctx, clk(9, 0))
		var order []string
		for _, d := range got {
			order = append(order, cmp.Or(d.Runner, d.Kind))
		}
		if want := []string{"a", "a-c", "ab", "b", "gate"}; err != nil || !slices.Equal(order, want) {
			t.Fatalf("deaths %v, %v; want byte order of the keys %v", order, err, want)
		}
		bootAt := time.Now().UTC().Truncate(time.Second)
		if _, err := cs.AddPlatformIncidents(ctx, []PlatformIncident{{Key: "k", At: bootAt, Kind: IncidentNodeBoot, Subject: "n1"}}); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-31 * 24 * time.Hour)
		if _, err := cs.AddPlatformIncidents(ctx, []PlatformIncident{
			{Key: "b1", At: old, Kind: IncidentNodeBoot, Subject: "n9"},
			{Key: "b2", At: old.Add(time.Hour), Kind: IncidentNodeBoot, Subject: "n9"},
			{Key: "r", At: old, Kind: IncidentRestart, Subject: "n9"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := cs.PruneClusterFacts(ctx, IncidentRetention); err != nil {
			t.Fatal(err)
		}
		left, err := cs.PlatformIncidents(ctx, old.Add(-time.Hour), old.Add(2*time.Hour), 0)
		if err != nil || len(left) != 1 || left[0].Key != "b2" {
			t.Fatalf("after prune %+v, %v; want only the newest boot b2", left, err)
		}
		inc, err := cs.PlatformIncidents(ctx, bootAt, bootAt, 0)
		if err != nil || len(inc) != 1 || inc[0].Detail == nil || len(inc[0].Detail) != 0 {
			t.Fatalf("incidents %+v, %v; want an empty, non-nil Detail", inc, err)
		}
	}
	t.Run("fake", func(t *testing.T) { run(t, newFakeClusterStore()) })
	t.Run("postgres", func(t *testing.T) { run(t, clusterStore(t)) })
}

// The prune drops the CI and gate deaths past the retention, which only the
// checks gate and the human's card read, and keeps every session's death,
// which cluster_facts answers, and the newer ones.
func TestPruneKeepsTheSessionsDeaths(t *testing.T) {
	run := func(t *testing.T, cs ClusterStore, task string) {
		ctx := t.Context()
		old, recent := time.Now().Add(-31*24*time.Hour), time.Now().Add(-time.Hour)
		rec := func(at time.Time, uid string) DeathRecord {
			return DeathRecord{Class: DeathPlatform, At: at, PodUID: uid}
		}
		for _, d := range []PodDeath{
			{Kind: "session", TaskID: task, SessionID: "s-old", Record: rec(old, "")},
			{Kind: "session", TaskID: task, SessionID: "s-new", Record: rec(recent, "")},
			{Kind: "ci", Runner: "r-old", Record: rec(old, "")},
			{Kind: "ci", Runner: "r-new", Record: rec(recent, "")},
			{Kind: "gate", Record: rec(old, "g-old")},
			{Kind: "gate", Record: rec(recent, "g-new")},
		} {
			if err := cs.PutPodDeath(ctx, d); err != nil {
				t.Fatal(err)
			}
		}
		if err := cs.PruneClusterFacts(ctx, IncidentRetention); err != nil {
			t.Fatal(err)
		}
		got, err := cs.PlatformDeaths(ctx, old.Add(-time.Hour))
		var left []string
		for _, d := range got {
			left = append(left, d.Kind+"/"+d.SessionID+d.Runner+d.Record.PodUID)
		}
		slices.Sort(left)
		if want := []string{"ci/r-new", "gate/g-new", "session/s-new", "session/s-old"}; err != nil || !slices.Equal(left, want) {
			t.Fatalf("deaths after the prune %v, %v; want %v", left, err, want)
		}
	}
	t.Run("fake", func(t *testing.T) { run(t, newFakeClusterStore(), "t1") })
	t.Run("postgres", func(t *testing.T) {
		s := clusterStore(t)
		task, err := s.EnsureChatTask(t.Context(), "linkshort", "linkshort/linkshort", 5, clk(9, 0))
		if err != nil {
			t.Fatal(err)
		}
		run(t, s, task.ID)
	})
}

// A restart first seen while its container waits has no end: a later pass
// that sees it running writes its end, and an end once written stays.
func TestARestartGetsItsEndOnALaterPass(t *testing.T) {
	run := func(t *testing.T, cs ClusterStore) {
		ctx := t.Context()
		restart := PlatformIncident{Key: "restart/p/forgejo/x", At: clk(14, 2), Kind: IncidentRestart, Subject: ServiceForgejo, PodUID: "p"}
		ended, later := restart, restart
		ended.Until, later.Until = timePtr(clk(14, 4)), timePtr(clk(14, 9))
		for _, p := range []PlatformIncident{restart, ended, later, restart} {
			if _, err := cs.AddPlatformIncidents(ctx, []PlatformIncident{p}); err != nil {
				t.Fatal(err)
			}
		}
		got, err := cs.PlatformIncidents(ctx, clk(14, 3), clk(14, 3), 0)
		if err != nil || len(got) != 1 || got[0].Until == nil || !got[0].Until.Equal(clk(14, 4)) {
			t.Fatalf("incidents at 14:03 %+v, %v; want the restart to 14:04", got, err)
		}
	}
	t.Run("fake", func(t *testing.T) { run(t, newFakeClusterStore()) })
	t.Run("postgres", func(t *testing.T) { run(t, clusterStore(t)) })
}
