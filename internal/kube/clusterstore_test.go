package kube_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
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
	if err := s.CreateTask(context.Background(), kernel.Task{ID: id, Kind: "agent", Track: "direct", Status: "running", Repository: "o/app", BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
}

func keys(in []kube.PlatformIncident) []string {
	var k []string
	for _, p := range in {
		k = append(k, p.Key)
	}
	return k
}

// The prune drops the incidents that ended past the age but each node's
// newest boot, and the CI and gate deaths past it; every session's death
// stays, since cluster_facts answers it.
func TestThePruneKeepsEachNodesNewestBootAndTheSessionsDeaths(t *testing.T) {
	s, ctx := pgStore(t), t.Context()
	card(t, s, "t1")
	now := time.Now().UTC()
	day := 24 * time.Hour
	if _, err := s.AddPlatformIncidents(ctx, []kube.PlatformIncident{
		{Key: "old", At: now.Add(-31 * day), Kind: kube.IncidentNodeBoot, Subject: "n1"},
		{Key: "new", At: now.Add(-29 * day), Kind: kube.IncidentNodeBoot, Subject: "n1"},
		{Key: "quiet-old", At: now.Add(-40 * day), Kind: kube.IncidentNodeBoot, Subject: "n2"},
		{Key: "quiet-older", At: now.Add(-50 * day), Kind: kube.IncidentNodeBoot, Subject: "n2"},
		{Key: "quiet-restart", At: now.Add(-40 * day), Kind: kube.IncidentRestart, Subject: "n2"},
	}); err != nil {
		t.Fatal(err)
	}
	old, recent := now.Add(-31*day), now.Add(-time.Hour)
	for _, d := range []kube.PodDeath{
		{Kind: "session", TaskID: "t1", SessionID: "s-old", Record: kube.DeathRecord{Class: kube.DeathPlatform, At: old}},
		{Kind: "session", TaskID: "t1", SessionID: "s-new", Record: kube.DeathRecord{Class: kube.DeathPlatform, At: recent}},
		{Kind: "ci", Runner: "r-old", Record: kube.DeathRecord{Class: kube.DeathPlatform, At: old}},
		{Kind: "ci", Runner: "r-new", Record: kube.DeathRecord{Class: kube.DeathPlatform, At: recent}},
		{Kind: "gate", Record: kube.DeathRecord{Class: kube.DeathPlatform, At: old, PodUID: "g-old"}},
		{Kind: "gate", Record: kube.DeathRecord{Class: kube.DeathPlatform, At: recent, PodUID: "g-new"}},
	} {
		if err := s.PutPodDeath(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.PruneClusterFacts(ctx, kube.IncidentRetention); err != nil {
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
