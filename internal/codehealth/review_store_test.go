package codehealth_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
)

func TestLastReviewIsTheNewestOfTheRepository(t *testing.T) {
	s, _ := store(t)
	ctx := context.Background()
	if _, ok, err := s.LastReview(ctx, "sf/code"); err != nil || ok {
		t.Fatalf("no review: %v %v", ok, err)
	}
	first := codehealth.Review{At: at(12, 1), TaskID: "t1", Numbers: []codehealth.Verdict{{Name: "a", Value: 1}}}
	second := codehealth.Review{At: at(12, 8), Numbers: []codehealth.Verdict{{Name: "a", Value: 2, Base: 1, Usual: 0.5, Sizes: 9, HasBase: true, Worse: true, Better: "lower", Unit: "x", Cards: 7}}}
	for _, r := range []codehealth.Review{second, first} {
		if err := s.AddReview(ctx, "sf/code", r); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddReview(ctx, "sf/other", codehealth.Review{At: at(12, 20), Numbers: nil}); err != nil {
		t.Fatal(err)
	}
	r, ok, err := s.LastReview(ctx, "sf/code")
	if err != nil || !ok || !r.At.Equal(second.At) || r.TaskID != "" || !reflect.DeepEqual(r.Numbers, second.Numbers) {
		t.Errorf("got %+v, %v, %v, want %+v", r, ok, err, second)
	}
}

// With the history of the fixture and now = Dec 29, the 28 days are its
// window: 5 cards and 5 alerts and reverts (100 per 100 cards), 4 failed
// checks (0.8 a card) and median cost 3. m1 (Dec 10) measured long_functions
// 7 (lower), coverage 0.5 (higher) and plain 1 (no better, not examined), so
// before Dec 10 there are no measured values.
func TestExaminedReadsProjectValuesAndMeasuredNumbersAtAPoint(t *testing.T) {
	s := history(t)
	ctx := context.Background()
	if err := s.AddNumbers(ctx, "sf/code", "m1", at(12, 10), []codehealth.Number{
		{Metric: "long_functions", Path: ".", Value: 7, Unit: "functions", Better: "lower"},
		{Metric: "coverage", Path: ".", Value: 0.5, Unit: "share", Better: "higher"},
		{Metric: "plain", Path: ".", Value: 1}}); err != nil {
		t.Fatal(err)
	}
	nums, failed, err := s.Examined(ctx, "sf/code", nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	got := map[string]float64{}
	for _, n := range nums {
		names = append(names, n.Name)
		if v, ok := n.At(winTo); ok {
			got[n.Name] = v
		}
	}
	if want := []string{"alerts_reverts", "cost", "failed_checks", "coverage", "long_functions"}; !reflect.DeepEqual(names, want) {
		t.Errorf("examined %v, want %v", names, want)
	}
	want := map[string]float64{"alerts_reverts": 100, "cost": 3, "failed_checks": 0.8, "coverage": 0.5, "long_functions": 7}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("values %v, want %v", got, want)
	}
	// 5 cards: 5 alerts and reverts, a cost each, 4 failed checks
	for i, want := range []int{5, 5, 4} {
		if events, cards := nums[i].Count(winTo); events != want || cards != 5 {
			t.Errorf("%s counts %d events on %d cards, want %d on 5", nums[i].Name, events, cards, want)
		}
	}
	if nums[3].Count != nil {
		t.Error("coverage, a measured number, has a count")
	}
	if _, ok := nums[3].At(at(12, 9)); ok {
		t.Error("coverage has a value before its measurement")
	}
	if err := failed(); err != nil {
		t.Error(err)
	}
	some, _, err := s.Examined(ctx, "sf/code", []string{"cost", "nothing"})
	if err != nil || len(some) != 1 || some[0].Name != "cost" {
		t.Errorf("starts: %+v, %v", some, err)
	}
}

// m1 (Dec 10) and m2 (Dec 25) measured long_functions per directory, a 2 then 6,
// b 5 then 5, c 1 then none, e none then 3, the file a/x.go none then 100 and
// the project 8 then 14, which is no place. Base Dec 12 holds m1: a/x.go rose
// 100, a 4, e 3, b 0. Coverage (higher) fell in a from 0.5 to 0.3 and rose in b.
func TestRisesNameThePlacesThatMovedMostInTheBadDirection(t *testing.T) {
	s := history(t)
	ctx := context.Background()
	put := func(commit string, day int, rows ...codehealth.Number) {
		t.Helper()
		if err := s.AddNumbers(ctx, "sf/code", commit, at(12, day), rows); err != nil {
			t.Fatal(err)
		}
	}
	put("m1", 10,
		codehealth.Number{Metric: "long_functions", Path: ".", Value: 8, Better: "lower"}, codehealth.Number{Metric: "long_functions", Path: "a", Value: 2, Better: "lower"},
		codehealth.Number{Metric: "long_functions", Path: "b", Value: 5, Better: "lower"}, codehealth.Number{Metric: "long_functions", Path: "c", Value: 1, Better: "lower"},
		codehealth.Number{Metric: "coverage", Path: "a", Value: 0.5, Better: "higher"}, codehealth.Number{Metric: "coverage", Path: "b", Value: 0.5, Better: "higher"})
	put("m2", 25,
		codehealth.Number{Metric: "long_functions", Path: ".", Value: 14, Better: "lower"}, codehealth.Number{Metric: "long_functions", Path: "a", Value: 6, Better: "lower"},
		codehealth.Number{Metric: "long_functions", Path: "b", Value: 5, Better: "lower"}, codehealth.Number{Metric: "long_functions", Path: "e", Value: 3, Better: "lower"},
		codehealth.Number{Metric: "long_functions", Path: "a/x.go", Value: 100, Better: "lower"},
		codehealth.Number{Metric: "coverage", Path: "a", Value: 0.3, Better: "higher"}, codehealth.Number{Metric: "coverage", Path: "b", Value: 0.6, Better: "higher"},
		codehealth.Number{Metric: codehealth.UnusedMetric, Path: "a", Value: 3, Better: "lower"}, codehealth.Number{Metric: codehealth.UnusedMetric, Path: ".", Value: 9, Better: "lower"},
		codehealth.Number{Metric: codehealth.UnusedMetric, Path: "zz", Value: 1, Better: "lower"})
	got1, err := s.Rises(ctx, "sf/code", "long_functions", "lower", at(12, 12), at(12, 26))
	got(t, "rises lower", got1, err, []string{"a/x.go", "a", "e"})
	got2, err := s.Rises(ctx, "sf/code", "coverage", "higher", at(12, 12), at(12, 26))
	got(t, "rises higher", got2, err, []string{"a"})
	un, err := s.Unused(ctx, "sf/code", []string{"a", "", "b"}, at(12, 26))
	got(t, "unused", un, err, map[string]float64{"a": 3, "": 9})
}

// Window Dec 1 to Dec 29: alerts and reverts a 3, b 2; median cost a 2 from 3 cards (b has 2: none);
// failed checks a 3, b 1; hotspots a/x.go 3648 and b/y.go 945 (the root has no file in the window). The
// place a/x.go is a file: it is its own hotspot, and the values of cards count for directories alone.
func TestDirFactsAndCarriersReadTheLast28Days(t *testing.T) {
	s := history(t)
	ctx := context.Background()
	facts, err := s.DirFacts(ctx, "sf/code", []string{"a", "b", "", "a/x.go"}, winTo)
	got(t, "facts", facts, err, map[string]codehealth.DirFacts{
		"a":      {AlertsReverts: 3, Failed: 3, MedianCost: 2, HasCost: true, Hotspots: []string{"a/x.go"}},
		"b":      {AlertsReverts: 2, Failed: 1, Hotspots: []string{"b/y.go"}},
		"":       {},
		"a/x.go": {Hotspots: []string{"a/x.go"}},
	})
	for name, want := range map[string][]string{codehealth.AlertsRevertsName: {"a", "b"}, codehealth.CostName: {"a"}, codehealth.FailedChecksName: {"a", "b"}} {
		dirs, err := s.Carriers(ctx, "sf/code", name, winTo)
		got(t, name, dirs, err, want)
	}
}
