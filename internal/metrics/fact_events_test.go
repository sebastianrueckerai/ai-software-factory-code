package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

func factRecord(t *testing.T, s *factoryd.PGStore, e kernel.Event) int64 {
	t.Helper()
	id, err := s.Record(context.Background(), e)
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	return id
}

// A production hold is one events row, whichever retry records it first: a retry of the same
// hold keeps the first row, and the next hold is a row of its own.
func TestAHoldIsOneRowWhicheverRetryRecordsItFirst(t *testing.T) {
	s := factorydtest.Store(t, "metrics")
	hold := metrics.HoldIntervalFact{Repository: "sf/code", HeldSince: time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC),
		How: "closed", Hours: 3.5}
	if id := factRecord(t, s, hold.Event()); id == 0 {
		t.Fatal("first hold not recorded")
	}
	retry := hold
	retry.How, retry.Hours = "deploy_now", 9
	if id := factRecord(t, s, retry.Event()); id != 0 {
		t.Fatalf("retry recorded id %d, want 0", id)
	}
	later := hold
	later.HeldSince = later.HeldSince.Add(time.Hour)
	if id := factRecord(t, s, later.Event()); id == 0 {
		t.Fatal("the next hold not recorded")
	}
	events, err := s.ProjectEvents(context.Background(), "sf/code", 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("%d events, want 2", len(events))
	}
	var release kernel.Event
	for _, e := range events {
		if e.Kind == kernel.EventProductionReleased && e.Detail["held_since"] == "2026-10-28T09:00:00Z" {
			release = e
		}
	}
	if release.Detail["how"] != "closed" || release.Detail["hours"] != 3.5 {
		t.Fatalf("the first hold's row = %+v, want the earliest kept", release.Detail)
	}
}
