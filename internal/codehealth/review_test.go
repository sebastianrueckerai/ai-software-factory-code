package codehealth_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
)

var reviewNow = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

// daysAgo is a ValueFunc of the whole days before reviewNow.
func daysAgo(f func(d int) (float64, bool)) codehealth.ValueFunc {
	return func(t time.Time) (float64, bool) { return f(int(reviewNow.Sub(t).Hours() / 24)) }
}

// Sizes 1 3 5 2 4 6 in any order: the middle two of 1..6 are 3 and 4.
func TestMedianOfSizes(t *testing.T) {
	for _, c := range []struct {
		in   []float64
		want float64
	}{
		{nil, 0},
		{[]float64{3, 1}, 2},
		{[]float64{5, 1, 3}, 3},
		{[]float64{6, 1, 5, 2, 4, 3}, 3.5},
	} {
		if got := codehealth.Median(c.in); got != c.want {
			t.Errorf("Median(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

// v(d) = 1000 - d: every pair a month apart differs by 30, and at weekly
// points d = 7k with 7k + 30 <= limit. Limit 400: k = 0..52 all fit, 53
// sizes. Limit 44: k = 0, 1, 2 (their months back are 30, 37, 44), 3 sizes.
// Limit 43: k = 2 needs 44, so 2 sizes.
func TestUsualChangeIsTheMedianOfTheMonthlySizes(t *testing.T) {
	line := func(limit int) codehealth.ValueFunc {
		return daysAgo(func(d int) (float64, bool) { return float64(1000 - d), d <= limit })
	}
	for _, c := range []struct {
		limit, sizes int
		usual        float64
	}{{400, 53, 30}, {44, 3, 30}, {43, 2, 30}} {
		usual, sizes := codehealth.UsualChange(line(c.limit), reviewNow)
		if usual != c.usual || sizes != c.sizes {
			t.Errorf("limit %d: usual %v over %d sizes, want %v over %d", c.limit, usual, sizes, c.usual, c.sizes)
		}
	}
}

// Rising line v(d) = 1000 - d, value now 1000, usual 30, factor 2: the
// threshold is 60. Lower is worse when it rose by more than 60 above the
// base, higher is worse when it fell by more than 60 below it.
func TestReviewIsClearlyWorseAboveFactorTimesTheUsualChange(t *testing.T) {
	line := daysAgo(func(d int) (float64, bool) { return float64(1000 - d), d <= 400 })
	// the value now is 1100 against a line that holds 970 a month before
	jumpUp := daysAgo(func(d int) (float64, bool) {
		if d == 0 {
			return 1100, true
		}
		return float64(1000 - d), d <= 400
	})
	// falling value for better higher: 900 now against 1030 a month before
	jumpDown := daysAgo(func(d int) (float64, bool) {
		if d == 0 {
			return 900, true
		}
		return float64(1000 + d), d <= 400
	})
	flat := daysAgo(func(d int) (float64, bool) {
		if d == 0 {
			return 9, true
		}
		return 5, d <= 400
	})
	short := daysAgo(func(d int) (float64, bool) {
		if d == 0 {
			return 1100, true
		}
		return float64(1000 - d), d <= 43
	})
	only := daysAgo(func(d int) (float64, bool) { return 1, d == 0 })
	for _, c := range []struct {
		name   string
		better string
		at     codehealth.ValueFunc
		stored map[string]codehealth.Verdict
		worse  bool
		hasB   bool
		base   float64
		usual  float64
	}{
		{"lower, change 60 is not above 2 x 30", "lower", line, map[string]codehealth.Verdict{"n": {Value: 940}}, false, true, 940, 30},
		{"lower, change 61 is", "lower", line, map[string]codehealth.Verdict{"n": {Value: 939}}, true, true, 939, 30},
		{"higher, fall of 60 is not", "higher", line, map[string]codehealth.Verdict{"n": {Value: 1060}}, false, true, 1060, 30},
		{"higher, fall of 61 is", "higher", line, map[string]codehealth.Verdict{"n": {Value: 1061}}, true, true, 1061, 30},
		{"lower, a fall is better", "lower", line, map[string]codehealth.Verdict{"n": {Value: 1100}}, false, true, 1100, 30},
		{"higher, a rise is better", "higher", line, map[string]codehealth.Verdict{"n": {Value: 940}}, false, true, 940, 30},
		{"the 30-day base: 1000 - 970 = 30 is not above 60", "lower", line, nil, false, true, 970, 30},
		{"the 30-day base, lower: 1100 - 970 = 130", "lower", jumpUp, nil, true, true, 970, 30},
		{"the 30-day base, higher: 1030 - 900 = 130", "higher", jumpDown, nil, true, true, 1030, 30},
		{"the stored base beats the 30-day base: 1100 - 1100 = 0", "lower", jumpUp, map[string]codehealth.Verdict{"n": {Value: 1100}}, false, true, 1100, 30},
		{"usual 0, change 4", "lower", flat, nil, true, true, 5, 0},
		{"usual 0, change 0", "lower", flat, map[string]codehealth.Verdict{"n": {Value: 9}}, false, true, 9, 0},
		{"too little history", "lower", short, nil, false, true, 970, 30},
		{"no base", "lower", only, nil, false, false, 0, 0},
	} {
		vs := codehealth.Compare([]codehealth.Examined{{Name: "n", Better: c.better, At: c.at}}, reviewNow, 2, c.stored)
		if len(vs) != 1 {
			t.Fatalf("%s: %d verdicts", c.name, len(vs))
		}
		v := vs[0]
		if v.Worse != c.worse || v.HasBase != c.hasB || v.Base != c.base || (c.hasB && !v.Short() && v.Usual != c.usual) {
			t.Errorf("%s: %+v, want worse %v base %v (has %v) usual %v", c.name, v, c.worse, c.base, c.hasB, c.usual)
		}
	}
	if vs := codehealth.Compare([]codehealth.Examined{{Name: "gone", Better: "lower", At: daysAgo(func(d int) (float64, bool) { return 1, d > 5 })}}, reviewNow, 2, nil); len(vs) != 0 {
		t.Errorf("a number with no value now has a verdict: %+v", vs)
	}
	if v := codehealth.Compare([]codehealth.Examined{{Name: "n", Better: "lower", At: short}}, reviewNow, 2, nil)[0]; !v.Short() {
		t.Errorf("a number with 1 size is not short: %+v", v)
	}
}

// Every week before this one holds 6 events on 157 cards, 3.82 per 100, so the
// usual change is 0 and any rise passes the factor. Now 11 cards merged: 3 events make 27.27 per 100 and are too few, 4 make 36.36 and
// are too few, 5 make 45.45 and are enough. A number with no count needs none.
func TestAProjectValueWithFewEventsIsNotClearlyWorse(t *testing.T) {
	for _, c := range []struct {
		events int
		count  func(time.Time) (int, int)
		worse  bool
	}{
		{3, func(time.Time) (int, int) { return 3, 11 }, false},
		{4, func(time.Time) (int, int) { return 4, 11 }, false},
		{5, func(time.Time) (int, int) { return 5, 11 }, true},
		{3, nil, true},
	} {
		at := daysAgo(func(d int) (float64, bool) {
			if d == 0 {
				return float64(c.events) / 11 * 100, true
			}
			return 6.0 / 157 * 100, d <= 400
		})
		v := codehealth.Compare([]codehealth.Examined{{Name: "alerts_reverts", Better: "lower", At: at, Count: c.count}}, reviewNow, 2, nil)[0]
		if v.Worse != c.worse || !v.HasBase || v.Usual != 0 {
			t.Errorf("%d events, counted %t: %+v, want worse %t", c.events, c.count != nil, v, c.worse)
		}
	}
}

// 40 cards merged now with 5 events, 12.5 per 100, and every week before was at
// 0, so the usual change is 0. The base counts from 5 merged cards, however few
// events it has. A stored base of fewer, or one stored with no count, gives way
// to the value a month before; with none there it stays the base, too thin to
// judge by.
func TestABaseOfFewCardsMakesNoNumberClearlyWorse(t *testing.T) {
	for name, c := range map[string]struct {
		stored map[string]codehealth.Verdict
		month  int
		base   float64
		worse  bool
	}{
		"2 cards a month before":                 {nil, 2, 0, false},
		"4 cards a month before":                 {nil, 4, 0, false},
		"5 cards and no event a month before":    {nil, 5, 0, true},
		"a stored base of 5 cards":               {map[string]codehealth.Verdict{"n": {Value: 10, Cards: 5}}, 2, 10, true},
		"a stored base of 5 cards, no rise":      {map[string]codehealth.Verdict{"n": {Value: 12.5, Cards: 5}}, 40, 12.5, false},
		"a stored base of 4, a month of 40":      {map[string]codehealth.Verdict{"n": {Value: 12.5, Cards: 4}}, 40, 0, true},
		"a stored base of 4, a month of 4":       {map[string]codehealth.Verdict{"n": {Value: 10, Cards: 4}}, 4, 0, false},
		"a base stored without a count":          {map[string]codehealth.Verdict{"n": {Value: 12.5}}, 40, 0, true},
		"a thin stored base, no month before it": {map[string]codehealth.Verdict{"n": {Value: 10, Cards: 4}}, -1, 10, false},
	} {
		at := daysAgo(func(d int) (float64, bool) {
			if d == 0 {
				return 12.5, true
			}
			return 0, d <= 400 && (d != 30 || c.month >= 0)
		})
		count := func(t time.Time) (int, int) {
			if t.Equal(reviewNow) {
				return 5, 40
			}
			return 0, c.month
		}
		v := codehealth.Compare([]codehealth.Examined{{Name: "n", Better: "lower", At: at, Count: count}}, reviewNow, 2, c.stored)[0]
		if v.Worse != c.worse || v.Base != c.base || !v.HasBase || v.Usual != 0 || v.Cards != 40 {
			t.Errorf("%s: %+v, want base %v, worse %t and 40 cards", name, v, c.base, c.worse)
		}
	}
}

// Level by weeks back w: 100, plus 100 while w <= 40, plus 100 while w <= 10
// (200 from week 40 on, 300 from week 10 on). Every weekly point k has its
// month-back base at week k + 4. Sizes |V(a) - V(a+4)| are 0 but at the
// steps (a = 40, and a = 10 with 37..40), so the usual change is 0 and any
// rise is worse. k = 52..41: no change. k = 40: 200 against 100, filed, the
// base is 200. k = 39..11: 200, no change. k = 10: 300 against 200, filed,
// the base is 300. k = 9..1: 300, no change. Two filings.
func TestReplayFilesAtTheWeeklyPointsWhereTheRuleWould(t *testing.T) {
	level := daysAgo(func(d int) (float64, bool) {
		w := d / 7
		v := 100.0
		if w <= 40 {
			v += 100
		}
		if w <= 10 {
			v += 100
		}
		return v, d <= 700
	})
	got := codehealth.Replay([]codehealth.Examined{{Name: "n", Better: "lower", At: level}}, reviewNow, 2)
	want := []time.Time{reviewNow.AddDate(0, 0, -280), reviewNow.AddDate(0, 0, -70)}
	if len(got) != 2 || !got[0].Equal(want[0]) || !got[1].Equal(want[1]) {
		t.Errorf("replay %v, want %v", got, want)
	}
}

func TestReviewTitleAndNumbersWithFourDigits(t *testing.T) {
	if got := codehealth.ReviewTitle(1); got != "Code review: 1 number got worse" {
		t.Error(got)
	}
	if got := codehealth.ReviewTitle(3); got != "Code review: 3 numbers got worse" {
		t.Error(got)
	}
	for in, want := range map[float64]string{12345.6: "12350", 1.2346: "1.235", 0.00012345: "0.0001234", 7: "7", 0: "0", 0.1: "0.1"} {
		if got := codehealth.Sig(in); got != want {
			t.Errorf("Sig(%v) = %q, want %q", in, got, want)
		}
	}
}

// Places: long_functions names a and b, cost names b again and the root, so
// the distinct places are a, b and the root, in that order. The root shows as
// a dot. Sig(1.2346) = 1.235 and Sig(12345.6) = 12350.
func TestReviewBodyListsNumbersPlacesCostsAndCandidates(t *testing.T) {
	worse := []codehealth.Verdict{
		{Name: "long_functions", Unit: "functions", Value: 20, Base: 12, Usual: 1},
		{Name: "cost", Unit: "EUR", Value: 1.2346, Base: 0.9, Usual: 0.1},
	}
	where := map[string][]string{"long_functions": {"internal/a", "internal/b"}, "cost": {"internal/b", ""}}
	facts := map[string]codehealth.DirFacts{
		"internal/a": {AlertsReverts: 2, Failed: 1, MedianCost: 0.5, HasCost: true, Hotspots: []string{"internal/a/x.go", "internal/a/y.go"}},
		"internal/b": {},
		"":           {AlertsReverts: 1, Failed: 3, MedianCost: 12345.6, HasCost: true, Hotspots: []string{"main.go"}},
	}
	got := codehealth.ReviewBody(worse, where, facts, map[string]float64{"internal/a": 4, "": 2})
	want := `long_functions: 12 -> 20 functions (usual monthly change 1)
cost: 0.9 -> 1.235 EUR (usual monthly change 0.1)

Where:
long_functions: internal/a, internal/b
cost: internal/b, .

What these places cost:
internal/a: alerts and reverts 2, median cost 0.5 EUR, failed checks 1, hotspots internal/a/x.go, internal/a/y.go
internal/b: alerts and reverts 0, median cost: fewer than 3 cards, failed checks 0
.: alerts and reverts 1, median cost 12350 EUR, failed checks 3, hotspots main.go

Candidates for unused code:
internal/a: 4
.: 2

Scope for a cleanup: the places listed under "Where".`
	if got != want {
		t.Errorf("body:\n%s\nwant:\n%s", got, want)
	}
}

// 17 numbers: 15 are listed and "and 2 more numbers" closes the list. Each
// names 5 own places, 8 of the 75 are described: 16 lines, blank, Where, 15,
// blank, header, 8, blank, header, 8, blank, scope = 55.
func TestReviewBodyStaysWithinSixtyLines(t *testing.T) {
	var worse []codehealth.Verdict
	where := map[string][]string{}
	facts := map[string]codehealth.DirFacts{}
	unused := map[string]float64{}
	for i := range 17 {
		name := fmt.Sprintf("n%d", i)
		worse = append(worse, codehealth.Verdict{Name: name, Value: 2, Base: 1})
		for j := range 5 {
			d := fmt.Sprintf("d%d_%d", i, j)
			where[name] = append(where[name], d)
			unused[d] = 1
		}
	}
	got := codehealth.ReviewBody(worse, where, facts, unused)
	lines := strings.Split(got, "\n")
	if len(lines) != 55 || lines[15] != "and 2 more numbers" || strings.Contains(got, "n15:") {
		t.Errorf("%d lines, line 15 %q:\n%s", len(lines), lines[15], got)
	}
}
