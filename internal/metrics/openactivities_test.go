package metrics_test

import (
	"context"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestOpenActivitiesTrackARunningActivityAndDropItWhenItEnds(t *testing.T) {
	m, reader := meter(t)
	o, err := factoryd.NewOpenActivities(m)
	if err != nil {
		t.Fatal(err)
	}
	var during map[string]float64
	env := activityEnv(o)
	env.RegisterActivityWithOptions(func(ctx context.Context) error {
		during = values(t, reader, "factory.activity.open_age")
		return nil
	}, activity.RegisterOptions{Name: "Probe"})
	if _, err := env.ExecuteActivity("Probe"); err != nil {
		t.Fatal(err)
	}
	if _, ok := during["activity=Probe"]; !ok || len(during) != 1 {
		t.Fatalf("open ages while running %v", during)
	}
	if got := values(t, reader, "factory.activity.open_age"); len(got) != 0 {
		t.Fatalf("open ages after it ended %v", got)
	}
}

// Per activity name the gauge reports the oldest open run, and the series ends with its last run.
func TestOpenActivitiesReportTheOldestRunPerActivityName(t *testing.T) {
	m, reader := meter(t)
	o, err := factoryd.NewOpenActivities(m)
	if err != nil {
		t.Fatal(err)
	}
	firstIn, releaseFirst, firstDone := heldActivity(o, "RunSession")
	awaitClosed(t, firstIn)
	time.Sleep(300 * time.Millisecond)
	secondIn, releaseSecond, secondDone := heldActivity(o, "RunSession")
	awaitClosed(t, secondIn)
	checksIn, releaseChecks, checksDone := heldActivity(o, "WaitChecks")
	awaitClosed(t, checksIn)

	both := values(t, reader, "factory.activity.open_age")
	if len(both) != 2 {
		t.Fatalf("open ages %v, want RunSession and WaitChecks", both)
	}
	oldest, checks := both["activity=RunSession"], both["activity=WaitChecks"]
	if oldest < 0.3 {
		t.Fatalf("RunSession age %v, want the older run's, at least 0.3", oldest)
	}
	if checks >= oldest {
		t.Fatalf("WaitChecks age %v, want younger than RunSession's %v", checks, oldest)
	}

	releaseFirst()
	awaitDone(t, firstDone)
	after := values(t, reader, "factory.activity.open_age")
	if age, ok := after["activity=RunSession"]; !ok || age >= oldest || len(after) != 2 {
		t.Fatalf("open ages after the oldest ended %v, want RunSession now the younger run's, below %v", after, oldest)
	}

	releaseSecond()
	releaseChecks()
	awaitDone(t, secondDone)
	awaitDone(t, checksDone)
	if got := values(t, reader, "factory.activity.open_age"); len(got) != 0 {
		t.Fatalf("open ages with nothing running %v", got)
	}
}
