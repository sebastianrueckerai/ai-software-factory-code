package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Two sessions of one hour each on Oct 6, the window's last week:
//
//	s1: check 15 min (runs 5 and 10), other 5 min, tool edit 6 min, longest 10 min check
//	s2: check_changed 2 min (one run), tool edit 3 min
//
// Commands 20 + 2 = 22 min and checks 15 + 2 = 17 min over 120 min of wall.
func TestSessionTimeSplitsWallTimeIntoClassesAndTools(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	min := time.Minute
	s1 := factoryd.SessionTimeFact{Session: "s1", Started: time.Date(2026, 10, 6, 10, 0, 0, 0, time.UTC), Commands: 20 * min,
		Classes: map[string]*factoryd.ClassTime{
			"check": {Total: 15 * min, Count: 2, Runs: []time.Duration{5 * min, 10 * min}},
			"other": {Total: 5 * min, Count: 1}},
		Tools:   map[string]time.Duration{"edit": 6 * min},
		Longest: &factoryd.LongestCommand{Class: "check", Took: 10 * min, Command: "go test ./..."}}
	s2 := factoryd.SessionTimeFact{Session: "s2", Started: time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC), Commands: 2 * min,
		Classes: map[string]*factoryd.ClassTime{"check_changed": {Total: 2 * min, Count: 1, Runs: []time.Duration{2 * min}}},
		Tools:   map[string]time.Duration{"edit": 3 * min},
		Longest: &factoryd.LongestCommand{Class: "check_changed", Took: 2 * min, Command: "go vet"}}
	for _, f := range []factoryd.SessionTimeFact{s1, s2} {
		if _, err := s.Record(ctx, f.Event("c1", "sf/sess", 1, f.Started.Add(time.Hour))); err != nil {
			t.Fatal(err)
		}
	}
	r := reportOf(t, s, "sf/sess")
	st := r.SessionTime
	if st.Sessions != 2 || st.WallHours != 2 {
		t.Fatalf("sessions = %d over %v h, want 2 over 2", st.Sessions, st.WallHours)
	}
	for name, got := range map[string]struct {
		f    factoryd.Figure
		want float64
	}{"check share": {st.CheckShare, 17.0 / 120}, "command share": {st.CommandShare, 22.0 / 120}} {
		if !got.f.Has || got.f.PrevHas || !near(got.f.Value, got.want) || !near(got.f.Weeks[6], got.want) || got.f.Weeks[5] != 0 {
			t.Fatalf("%s = %+v, want %v in the window and the last week only", name, got.f, got.want)
		}
	}
	wantClass := map[string]float64{"check": 0.25, "other": 5.0 / 60, "check_changed": 2.0 / 60}
	if len(st.ClassHours) != 3 {
		t.Fatalf("class hours = %v, want %v", st.ClassHours, wantClass)
	}
	for k, v := range wantClass {
		if !near(st.ClassHours[k], v) {
			t.Fatalf("class hours = %v, want %v", st.ClassHours, wantClass)
		}
	}
	if len(st.ToolHours) != 1 || !near(st.ToolHours["edit"], 9.0/60) {
		t.Fatalf("tool hours = %v, want edit 0.15", st.ToolHours)
	}
	if st.CheckRuns != 2 || st.CheckMedianS != 450 {
		t.Fatalf("check runs = %d median %v s, want 2 and 450", st.CheckRuns, st.CheckMedianS)
	}
	if st.Longest != (factoryd.LongestRun{Class: "check", Seconds: 600, Command: "go test ./..."}) {
		t.Fatalf("longest = %+v, want the 10 minute go test", st.Longest)
	}
}

// Plans closed with no round in any row land in the unknown bucket; one
// closed Oct 6 (last week) and one Sep 20 (the previous window, week 3).
func TestPlansClosedWithoutRoundsFillTheUnknownSpans(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	for i, plan := range []string{"p1", "p2"} {
		if err := s.InsertTask(ctx, kernel.Task{ID: plan, Status: "done", Objective: "plan", Repository: "sf/rounds", Kind: "agent",
			Source: "api", Track: policy.TrackPlan, BudgetEUR: 5, IssueNumber: int64(100 + i)}, ""); err != nil {
			t.Fatal(err)
		}
	}
	for plan, at := range map[string]time.Time{"p1": time.Date(2026, 10, 6, 9, 0, 0, 0, time.UTC), "p2": time.Date(2026, 9, 20, 9, 0, 0, 0, time.UTC)} {
		if _, err := s.Record(ctx, kernel.Event{Repository: "sf/rounds", TaskID: plan, Kind: factoryd.EventPlanClosed,
			Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd, Detail: map[string]any{"criteria": 3}, At: at}); err != nil {
			t.Fatal(err)
		}
	}
	r := reportOf(t, s, "sf/rounds")
	d := r.DivideConquer
	if len(d.PlansByRounds) != 1 || d.PlansByRounds[0] != (factoryd.NamedCount{Name: "unknown", Count: 1}) {
		t.Fatalf("plans by rounds = %+v, want one unknown", d.PlansByRounds)
	}
	want := factoryd.NamedFigure{Name: "unknown", Figure: factoryd.Figure{Value: 1, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1, 0, 0, 1}}}
	if len(d.PlansByRoundsSpans) != 1 || d.PlansByRoundsSpans[0] != want {
		t.Fatalf("spans = %+v, want %+v", d.PlansByRoundsSpans, want)
	}
}
