package policy_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestRoutineNextCron(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	r := policy.Routine{Schedule: []policy.Trigger{{Cron: "0 6 * * 1"}}}
	now := time.Date(2026, 10, 12, 5, 40, 0, 0, berlin) // a Monday
	next, ok := r.NextCron(now, berlin)
	if !ok || !next.Equal(time.Date(2026, 10, 12, 6, 0, 0, 0, berlin)) {
		t.Fatalf("got %v %v", next, ok)
	}
	// the earliest of two patterns, read in the zone given, not now's
	r = policy.Routine{Schedule: []policy.Trigger{{Cron: "0 6 * * 1"}, {Cron: "30 7 * * *"}, {Merges: 4}}}
	next, ok = r.NextCron(time.Date(2026, 10, 12, 4, 10, 0, 0, time.UTC), berlin)
	if !ok || !next.Equal(time.Date(2026, 10, 12, 7, 30, 0, 0, berlin)) {
		t.Fatalf("two patterns: got %v %v", next, ok)
	}
	// a pattern that never fires leaves the others their next time
	r = policy.Routine{Schedule: []policy.Trigger{{Cron: "0 6 * * 1"}, {Cron: "0 0 30 2 *"}}}
	next, ok = r.NextCron(now, berlin)
	if !ok || !next.Equal(time.Date(2026, 10, 12, 6, 0, 0, 0, berlin)) {
		t.Fatalf("beside a pattern that never fires: got %v %v", next, ok)
	}
	if _, ok := (policy.Routine{Schedule: []policy.Trigger{{Cron: "0 0 30 2 *"}}}).NextCron(now, berlin); ok {
		t.Fatal("a pattern that never fires has a next time")
	}
	// both day fields restricted: the first Sunday of the month, as
	// Temporal fires it, not every Sunday and every day up to the 7th
	r = policy.Routine{Schedule: []policy.Trigger{{Cron: "0 3 1-7 * 0"}}}
	if next, ok = r.NextCron(now, berlin); !ok || !next.Equal(time.Date(2026, 11, 1, 3, 0, 0, 0, berlin)) {
		t.Fatalf("the first Sunday after Monday 12 October: got %v %v, want Sunday 1 November 03:00", next, ok)
	}
	if next, ok = r.NextCron(next, berlin); !ok || !next.Equal(time.Date(2026, 12, 6, 3, 0, 0, 0, berlin)) {
		t.Fatalf("the first Sunday after 1 November: got %v %v, want Sunday 6 December 03:00", next, ok)
	}
	if _, ok := (policy.Routine{Schedule: []policy.Trigger{{Cron: "0 0 30 2 1"}}}).NextCron(now, berlin); ok {
		t.Fatal("a Monday 30 February has a next time")
	}
	if _, ok := (policy.Routine{Schedule: []policy.Trigger{{Merges: 3}}}).NextCron(now, berlin); ok {
		t.Fatal("a merges-only routine has no next time")
	}
}
