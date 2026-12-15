package kube_test

import (
	"context"
	"database/sql"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

var (
	dbOnce sync.Once
	testDB *sql.DB
	dbErr  error
)

// pgStore is the kube store on this package's database, migrated once,
// its cards, incidents and deaths emptied for each test.
func pgStore(t *testing.T) *kube.KubeStore {
	t.Helper()
	dbOnce.Do(func() {
		if testDB, dbErr = sql.Open("pgx", schematest.DSN(t, "kube")); dbErr == nil {
			dbErr = schema.Migrate(context.Background(), testDB)
		}
	})
	if dbErr != nil {
		t.Fatal(dbErr)
	}
	if _, err := testDB.ExecContext(context.Background(), `TRUNCATE tasks, platform_incidents, pod_deaths CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return kube.NewKubeStore(testDB)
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
	if _, err := testDB.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status, repository, track) VALUES ('t1', 5, 0, 'running', 'o/app', 'direct')`); err != nil {
		t.Fatal(err)
	}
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
