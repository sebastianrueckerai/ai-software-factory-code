package metrics_test

import (
	"context"
	"testing"

	"go.temporal.io/sdk/activity"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

func TestOpenActivitiesTrackARunningActivityAndDropItWhenItEnds(t *testing.T) {
	m, reader := meter(t)
	o, err := metrics.NewOpenActivities(m)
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
