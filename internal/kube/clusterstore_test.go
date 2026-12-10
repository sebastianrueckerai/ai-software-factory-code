package kube_test

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// pgStore is a PGStore on this package's database, its cards, live
// sessions, incidents and deaths emptied.
func pgStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	s, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, "kube"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.DB().ExecContext(context.Background(), `TRUNCATE tasks, platform_incidents, pod_deaths, live_sessions CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return s
}

// card stores a running agent card of repository o/app.
func card(t *testing.T, s *factoryd.PGStore, id string) {
	t.Helper()
	if err := s.CreateTask(context.Background(), factoryd.Task{ID: id, Kind: "agent", Track: "direct", Status: "running", Repository: "o/app", BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
}

func clock(h, m int) time.Time { return time.Date(2026, 11, 20, h, m, 0, 0, time.UTC) }

func keys(in []factoryd.PlatformIncident) []string {
	var k []string
	for _, p := range in {
		k = append(k, p.Key)
	}
	return k
}

// An incident is written once per key: a second write of the key adds no
// row and answers 0.
func TestAnIncidentIsWrittenOncePerKey(t *testing.T) {
	s, ctx := pgStore(t), t.Context()
	in := []factoryd.PlatformIncident{{Key: "k1", At: clock(10, 0), Kind: factoryd.IncidentGuardKill, Subject: "pod/a"}}
	for i, want := range []int{1, 0} {
		if n, err := s.AddPlatformIncidents(ctx, in); err != nil || n != want {
			t.Fatalf("add %d: %d, %v; want %d", i, n, err, want)
		}
	}
	if got, err := s.PlatformIncidents(ctx, clock(9, 0), clock(11, 0), 0); err != nil || len(got) != 1 {
		t.Fatalf("incidents %+v, %v; want one", got, err)
	}
}

// The incidents of a window are those that overlap it, oldest first, at
// most limit of them; a pod's incidents are those naming its uid, none
// for no uid. Detail and Until come back as written, an empty Detail as
// an empty map.
func TestTheIncidentsOfAWindowAreThoseThatOverlapIt(t *testing.T) {
	s, ctx := pgStore(t), t.Context()
	until := clock(10, 4)
	if _, err := s.AddPlatformIncidents(ctx, []factoryd.PlatformIncident{
		{Key: "kill", At: clock(10, 6), Kind: factoryd.IncidentGuardKill, Subject: "pod/a", Node: "n1", Namespace: "ns", PodUID: "uid-1"},
		{Key: "restart", At: clock(10, 0), Until: &until, Kind: factoryd.IncidentRestart, Subject: "litellm", Detail: map[string]any{"cause": "guard"}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		from, to time.Time
		limit    int
		want     []string
	}{
		{clock(10, 3), clock(10, 10), 0, []string{"restart", "kill"}},
		{clock(10, 5), clock(10, 10), 0, []string{"kill"}},
		{clock(10, 3), clock(10, 10), 1, []string{"restart"}},
		{clock(10, 4), clock(10, 4), 0, []string{"restart"}},
		{clock(10, 7), clock(10, 9), 0, nil},
	} {
		got, err := s.PlatformIncidents(ctx, c.from, c.to, c.limit)
		if err != nil || !slices.Equal(keys(got), c.want) {
			t.Errorf("%s-%s limit %d: %v, %v; want %v", c.from.Format("15:04"), c.to.Format("15:04"), c.limit, keys(got), err, c.want)
		}
	}
	got, _ := s.PlatformIncidents(ctx, clock(10, 0), clock(10, 10), 0)
	if r := got[0]; r.ID == 0 || r.Detail["cause"] != "guard" || r.Until == nil || !r.Until.Equal(until) {
		t.Errorf("restart row %+v", r)
	}
	if k := got[1]; k.Until != nil || k.Detail == nil || len(k.Detail) != 0 || k.Node != "n1" || k.Namespace != "ns" || k.PodUID != "uid-1" || k.Kind != factoryd.IncidentGuardKill {
		t.Errorf("kill row %+v, want its fields and an empty Detail", k)
	}
	pod, err := s.PodIncidents(ctx, "uid-1")
	if err != nil || !slices.Equal(keys(pod), []string{"kill"}) {
		t.Errorf("pod incidents %v, %v", keys(pod), err)
	}
	if none, err := s.PodIncidents(ctx, ""); err != nil || none != nil {
		t.Errorf("incidents of no pod: %v, %v", none, err)
	}
}

// A restart first seen while its container waits has no end: a later
// write that has it running sets the end, and an end once written stays.
func TestARestartGetsItsEndOnALaterPassAndKeepsIt(t *testing.T) {
	s, ctx := pgStore(t), t.Context()
	restart := factoryd.PlatformIncident{Key: "restart/p/forgejo/x", At: clock(14, 2), Kind: factoryd.IncidentRestart, Subject: factoryd.ServiceForgejo, PodUID: "p"}
	ended, later := restart, restart
	end, after := clock(14, 4), clock(14, 9)
	ended.Until, later.Until = &end, &after
	for i, c := range []struct {
		p    factoryd.PlatformIncident
		want int
	}{{restart, 1}, {ended, 1}, {later, 0}, {restart, 0}} {
		if n, err := s.AddPlatformIncidents(ctx, []factoryd.PlatformIncident{c.p}); err != nil || n != c.want {
			t.Fatalf("write %d: %d, %v; want %d", i, n, err, c.want)
		}
	}
	got, err := s.PlatformIncidents(ctx, clock(14, 3), clock(14, 3), 0)
	if err != nil || len(got) != 1 || got[0].Until == nil || !got[0].Until.Equal(end) {
		t.Fatalf("incidents at 14:03 %+v, %v; want the restart to 14:04", got, err)
	}
}

// An incident whose detail cannot be written as JSON fails the write.
func TestAnIncidentWhoseDetailIsNoJSONIsRefused(t *testing.T) {
	s := pgStore(t)
	n, err := s.AddPlatformIncidents(t.Context(), []factoryd.PlatformIncident{
		{Key: "ok", At: clock(10, 0), Kind: factoryd.IncidentRestart},
		{Key: "bad", At: clock(10, 0), Kind: factoryd.IncidentRestart, Detail: map[string]any{"f": func() {}}},
	})
	if err == nil || n != 1 {
		t.Fatalf("added %d, %v; want the first and the error", n, err)
	}
}

// A death is kept under its key: a session's by card and session, a CI
// runner's by runner, a gate pod's by its uid. A second put replaces it,
// and a death lacking its key's parts is refused.
func TestAPodsDeathIsKeptUnderItsKey(t *testing.T) {
	s, ctx := pgStore(t), t.Context()
	card(t, s, "t1")
	rec := factoryd.DeathRecord{Class: factoryd.DeathPlatform, Rule: factoryd.RuleGuardKill, At: clock(10, 0), Started: clock(9, 30), Node: "n1", PodUID: "u1",
		ExitCode: 137, Reason: "Error", Container: "agent", Condition: "DisruptionTarget", Resource: "memory", Limit: "2Gi", KillSource: "guard",
		LastCommand: "go test ./...", Decided: true, Restarts: []factoryd.ServiceRestart{{Service: factoryd.ServiceLiteLLM, From: clock(9, 59), Until: clock(10, 0), Cause: "guard"}},
		Events: []factoryd.PodEvent{{Reason: "Killing", Type: "Normal", At: clock(10, 0), Count: 2}}, Lines: []string{"the platform ended this session"}}
	if err := s.PutPodDeath(ctx, factoryd.PodDeath{Kind: "session", TaskID: "t1", SessionID: "s1", Record: rec}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.SessionDeath(ctx, "t1", "s1"); err != nil || !ok || !reflect.DeepEqual(got, rec) {
		t.Fatalf("session death %+v, %v, %v; want %+v", got, ok, err, rec)
	}
	if _, ok, err := s.SessionDeath(ctx, "t1", "s2"); err != nil || ok {
		t.Fatalf("another session: %v, %v", ok, err)
	}
	ci := rec
	ci.Rule = factoryd.RuleNodeOOM
	if err := s.PutPodDeath(ctx, factoryd.PodDeath{Kind: "ci", Runner: "runner-7", Record: ci}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := s.CIDeath(ctx, "runner-7"); err != nil || !ok || got.Rule != factoryd.RuleNodeOOM {
		t.Fatalf("ci death %+v, %v, %v", got, ok, err)
	}
	if _, ok, err := s.CIDeath(ctx, "runner-8"); err != nil || ok {
		t.Fatalf("another runner: %v, %v", ok, err)
	}
	rec.Class, rec.Rule = factoryd.DeathOwnLimit, factoryd.RuleMemoryLimit
	if err := s.PutPodDeath(ctx, factoryd.PodDeath{Kind: "session", TaskID: "t1", SessionID: "s1", Record: rec}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.SessionDeath(ctx, "t1", "s1"); got.Rule != factoryd.RuleMemoryLimit || got.Class != factoryd.DeathOwnLimit {
		t.Fatalf("second put left %+v; want it replaced", got)
	}
	for _, d := range []factoryd.PodDeath{
		{Kind: "session", TaskID: "t1"},
		{Kind: "ci"},
		{Kind: "gate", Record: factoryd.DeathRecord{Class: factoryd.DeathPlatform}},
		{Kind: "other", Runner: "x"},
	} {
		if err := s.PutPodDeath(ctx, d); err == nil {
			t.Errorf("%+v was stored", d)
		} else if _, kerr := d.Key(); kerr == nil || err.Error() != kerr.Error() {
			t.Errorf("%+v: %v, want the key's refusal", d, err)
		}
	}
	if k, err := (factoryd.PodDeath{Kind: "gate", Record: factoryd.DeathRecord{PodUID: "u9"}}).Key(); err != nil || k != "gate/u9" {
		t.Errorf("a gate death's key %q, %v", k, err)
	}
}

// The platform's deaths since a time are those of class platform, newest
// first, and among equal times in the byte order of their keys.
func TestThePlatformsDeathsAreNewestFirstThenByKey(t *testing.T) {
	s, ctx := pgStore(t), t.Context()
	card(t, s, "t1")
	rec := func(class factoryd.DeathClass, at time.Time, uid string) factoryd.DeathRecord {
		return factoryd.DeathRecord{Class: class, At: at, PodUID: uid}
	}
	for _, d := range []factoryd.PodDeath{
		{Kind: "session", TaskID: "t1", SessionID: "s1", Record: rec(factoryd.DeathPlatform, clock(10, 0), "u1")},
		{Kind: "session", TaskID: "t1", SessionID: "s2", Record: rec(factoryd.DeathOwnLimit, clock(10, 30), "u2")},
		{Kind: "session", TaskID: "t1", SessionID: "s3", Record: rec(factoryd.DeathPlatform, clock(8, 0), "u3")},
		{Kind: "gate", Record: rec(factoryd.DeathPlatform, clock(12, 0), "u5")},
		{Kind: "ci", Runner: "b", Record: rec(factoryd.DeathPlatform, clock(11, 0), "")},
		{Kind: "ci", Runner: "a", Record: rec(factoryd.DeathPlatform, clock(11, 0), "")},
		{Kind: "ci", Runner: "ab", Record: rec(factoryd.DeathPlatform, clock(11, 0), "")},
		{Kind: "ci", Runner: "a-c", Record: rec(factoryd.DeathPlatform, clock(11, 0), "")},
	} {
		if err := s.PutPodDeath(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.PlatformDeaths(ctx, clock(9, 0))
	var order []string
	for _, d := range got {
		order = append(order, d.Kind+"/"+d.TaskID+d.SessionID+d.Runner+d.Record.PodUID)
	}
	if want := []string{"gate/u5", "ci/a", "ci/a-c", "ci/ab", "ci/b", "session/t1s1u1"}; err != nil || !slices.Equal(order, want) {
		t.Fatalf("deaths %v, %v; want %v", order, err, want)
	}
}

// The prune drops the incidents that ended past the age but each node's
// newest boot, and the CI and gate deaths past it; every session's death
// stays, since cluster_facts answers it.
func TestThePruneKeepsEachNodesNewestBootAndTheSessionsDeaths(t *testing.T) {
	s, ctx := pgStore(t), t.Context()
	card(t, s, "t1")
	now := time.Now().UTC()
	day := 24 * time.Hour
	if _, err := s.AddPlatformIncidents(ctx, []factoryd.PlatformIncident{
		{Key: "old", At: now.Add(-31 * day), Kind: factoryd.IncidentNodeBoot, Subject: "n1"},
		{Key: "new", At: now.Add(-29 * day), Kind: factoryd.IncidentNodeBoot, Subject: "n1"},
		{Key: "quiet-old", At: now.Add(-40 * day), Kind: factoryd.IncidentNodeBoot, Subject: "n2"},
		{Key: "quiet-older", At: now.Add(-50 * day), Kind: factoryd.IncidentNodeBoot, Subject: "n2"},
		{Key: "quiet-restart", At: now.Add(-40 * day), Kind: factoryd.IncidentRestart, Subject: "n2"},
	}); err != nil {
		t.Fatal(err)
	}
	old, recent := now.Add(-31*day), now.Add(-time.Hour)
	for _, d := range []factoryd.PodDeath{
		{Kind: "session", TaskID: "t1", SessionID: "s-old", Record: factoryd.DeathRecord{Class: factoryd.DeathPlatform, At: old}},
		{Kind: "session", TaskID: "t1", SessionID: "s-new", Record: factoryd.DeathRecord{Class: factoryd.DeathPlatform, At: recent}},
		{Kind: "ci", Runner: "r-old", Record: factoryd.DeathRecord{Class: factoryd.DeathPlatform, At: old}},
		{Kind: "ci", Runner: "r-new", Record: factoryd.DeathRecord{Class: factoryd.DeathPlatform, At: recent}},
		{Kind: "gate", Record: factoryd.DeathRecord{Class: factoryd.DeathPlatform, At: old, PodUID: "g-old"}},
		{Kind: "gate", Record: factoryd.DeathRecord{Class: factoryd.DeathPlatform, At: recent, PodUID: "g-new"}},
	} {
		if err := s.PutPodDeath(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PruneClusterFacts(ctx, factoryd.IncidentRetention); err != nil {
		t.Fatal(err)
	}
	in, err := s.PlatformIncidents(ctx, now.Add(-60*day), now, 0)
	if k := keys(in); err != nil || !slices.Equal(k, []string{"quiet-old", "new"}) {
		t.Errorf("incidents after the prune %v, %v; want each node's newest boot", k, err)
	}
	deaths, err := s.PlatformDeaths(ctx, old.Add(-time.Hour))
	var left []string
	for _, d := range deaths {
		left = append(left, d.Kind+"/"+d.SessionID+d.Runner+d.Record.PodUID)
	}
	slices.Sort(left)
	if want := []string{"ci/r-new", "gate/g-new", "session/s-new", "session/s-old"}; err != nil || !slices.Equal(left, want) {
		t.Errorf("deaths after the prune %v, %v; want %v", left, err, want)
	}
}

// A store whose database is gone answers each read and write with an
// error, never an empty answer.
func TestAClosedStoreAnswersAnError(t *testing.T) {
	s := pgStore(t)
	s.Close()
	ctx := t.Context()
	if _, err := s.PlatformDeaths(ctx, clock(9, 0)); err == nil {
		t.Error("PlatformDeaths on a closed store: no error")
	}
	if _, err := s.PlatformIncidents(ctx, clock(9, 0), clock(10, 0), 0); err == nil {
		t.Error("PlatformIncidents on a closed store: no error")
	}
	if _, _, err := s.SessionDeath(ctx, "t1", "s1"); err == nil {
		t.Error("SessionDeath on a closed store: no error")
	}
	if err := s.PruneClusterFacts(ctx, factoryd.IncidentRetention); err == nil {
		t.Error("PruneClusterFacts on a closed store: no error")
	}
}
