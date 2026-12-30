package codehealth

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

const (
	week = 7 * 24 * time.Hour
	// MonthBack is how far before a point in time its base lies.
	MonthBack = 30 * 24 * time.Hour
	// historyWeeks is how far back the usual monthly change reads.
	historyWeeks = 52
	// minSizes is the fewest monthly changes that make a history.
	minSizes = 3
	// minCount is the least count of events, and of cards, behind a project
	// value that can be clearly worse.
	minCount = 5
	// DefaultFactor is the factor of a review that sets none.
	DefaultFactor = 2.0
)

// ValueFunc is a number's value at a point in time, false when it has none.
type ValueFunc func(t time.Time) (float64, bool)

// Examined is a number the comparison looks at: lower or higher is better.
// Count is how many events and merged cards stand behind its value at a point
// in time; nil for a number that is measured whole.
type Examined struct {
	Name, Unit, Better string
	At                 ValueFunc
	Count              func(t time.Time) (events, cards int)
}

// Verdict is the comparison's finding for one number. HasBase is false for
// a number with no base to compare to. Cards are the merged cards behind
// Value, for a number with a Count.
type Verdict struct {
	Name    string  `json:"name"`
	Unit    string  `json:"unit,omitempty"`
	Better  string  `json:"better"`
	Value   float64 `json:"value"`
	Base    float64 `json:"base"`
	Usual   float64 `json:"usual"`
	Sizes   int     `json:"sizes"`
	HasBase bool    `json:"has_base"`
	Worse   bool    `json:"worse"`
	Cards   int     `json:"cards,omitempty"`
}

// Short says the number has too little history to be clearly worse.
func (v Verdict) Short() bool { return v.HasBase && v.Sizes < minSizes }

// Median is the middle of xs, the mean of the two middle ones for an even
// count, 0 for none.
func Median(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Sorted(slices.Values(xs))
	if n := len(s); n%2 == 1 {
		return s[n/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// UsualChange is the median size of the number's change over a month, read
// at now and every week before it up to 52 weeks back, at each point where
// the number has a value and had one a month earlier; sizes is how many
// points that was.
func UsualChange(at ValueFunc, now time.Time) (usual float64, sizes int) {
	var diffs []float64
	for k := 0; k <= historyWeeks; k++ {
		t := now.Add(-time.Duration(k) * week)
		a, ok := at(t)
		if !ok {
			continue
		}
		b, ok := at(t.Add(-MonthBack))
		if !ok {
			continue
		}
		diffs = append(diffs, math.Abs(a-b))
	}
	return Median(diffs), len(diffs)
}

// Compare compares each number that has a value at now with its base: the
// value stored with the last review when stored holds the name, else its
// value a month before now. A stored value of a number with a Count that has
// fewer than minCount cards, or none stored, gives way to the value a month
// before when there is one. A number is clearly worse when it moved in the
// bad direction by more than factor times its usual monthly change, which
// needs at least three monthly changes of history and, for a number with a
// Count, minCount events and cards at now and minCount cards at the base.
func Compare(nums []Examined, now time.Time, factor float64, stored map[string]Verdict) []Verdict {
	var out []Verdict
	for _, e := range nums {
		v, ok := e.At(now)
		if !ok {
			continue
		}
		d := Verdict{Name: e.Name, Unit: e.Unit, Better: e.Better, Value: v}
		enough := true
		if e.Count != nil {
			var events int
			events, d.Cards = e.Count(now)
			enough = min(events, d.Cards) >= minCount
		}
		last, ok := stored[e.Name]
		d.Base, d.HasBase = last.Value, ok
		solid := e.Count == nil || last.Cards >= minCount
		if month := now.Add(-MonthBack); !ok || !solid {
			if b, ok := e.At(month); ok {
				d.Base, d.HasBase = b, true
				if e.Count != nil {
					_, cards := e.Count(month)
					solid = cards >= minCount
				}
			}
		}
		if d.HasBase {
			d.Usual, d.Sizes = UsualChange(e.At, now)
			change := d.Value - d.Base
			if e.Better == "higher" {
				change = -change
			}
			d.Worse = d.Sizes >= minSizes && change > 0 && change > factor*d.Usual && enough && solid
		}
		out = append(out, d)
	}
	return out
}

// Stored is the verdicts by name: their values are the base of the next review.
func Stored(vs []Verdict) map[string]Verdict {
	m := make(map[string]Verdict, len(vs))
	for _, v := range vs {
		m[v.Name] = v
	}
	return m
}

// Replay is the weekly points of the 52 weeks before now at which the rule
// would have filed a review, oldest first, with the base moving to each
// filing.
func Replay(nums []Examined, now time.Time, factor float64) []time.Time {
	var filed []time.Time
	var stored map[string]Verdict
	for k := historyWeeks; k >= 1; k-- {
		p := now.Add(-time.Duration(k) * week)
		vs := Compare(nums, p, factor, stored)
		if slices.ContainsFunc(vs, func(v Verdict) bool { return v.Worse }) {
			filed = append(filed, p)
			stored = Stored(vs)
		}
	}
	return filed
}

// DirFacts is what a directory costs over the last 28 days.
type DirFacts struct {
	AlertsReverts float64
	Failed        float64
	MedianCost    float64
	HasCost       bool
	Hotspots      []string
}

// A review card names at most maxListed numbers and describes at most
// maxPlaces places, which keeps its body within 60 lines.
const (
	maxListed = 15
	maxPlaces = 8
)

// ReviewTitle is the title of a review card for n numbers.
func ReviewTitle(n int) string {
	return "Code review: " + textutil.Plural(n, "number got", "numbers got") + " worse"
}

// Sig is v with at most four significant digits.
func Sig(v float64) string {
	r, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'g', 4, 64), 64)
	return strconv.FormatFloat(r, 'f', -1, 64)
}

func place(dir string) string {
	if dir == "" {
		return "."
	}
	return dir
}

// ReviewBody is the text of a review card: the numbers that got worse, the
// places that carry each (where, by number name), what the first eight of
// those places cost (facts, by directory) and their candidates for unused
// code (unused, by directory). Directory "" is the repository's root.
func ReviewBody(worse []Verdict, where map[string][]string, facts map[string]DirFacts, unused map[string]float64) string {
	listed := worse[:min(len(worse), maxListed)]
	var places []string
	var moves, wheres []string
	for _, v := range listed {
		unit := ""
		if v.Unit != "" {
			unit = " " + v.Unit
		}
		moves = append(moves, fmt.Sprintf("%s: %s -> %s%s (usual monthly change %s)", v.Name, Sig(v.Base), Sig(v.Value), unit, Sig(v.Usual)))
		dirs := where[v.Name]
		if len(dirs) == 0 {
			wheres = append(wheres, v.Name+": no single place stands out")
			continue
		}
		names := make([]string, len(dirs))
		for i, d := range dirs {
			names[i] = place(d)
		}
		wheres = append(wheres, v.Name+": "+strings.Join(names, ", "))
		for _, d := range dirs {
			if !slices.Contains(places, d) && len(places) < maxPlaces {
				places = append(places, d)
			}
		}
	}
	if more := len(worse) - len(listed); more > 0 {
		moves = append(moves, fmt.Sprintf("and %d more %s", more, map[bool]string{true: "number", false: "numbers"}[more == 1]))
	}
	out := append(moves, "", "Where:")
	out = append(out, wheres...)
	if len(places) > 0 {
		out = append(out, "", "What these places cost:")
		for _, d := range places {
			f := facts[d]
			cost := "median cost: fewer than 3 cards"
			if f.HasCost {
				cost = "median cost " + Sig(f.MedianCost) + " EUR"
			}
			line := fmt.Sprintf("%s: alerts and reverts %s, %s, failed checks %s", place(d), Sig(f.AlertsReverts), cost, Sig(f.Failed))
			if len(f.Hotspots) > 0 {
				line += ", hotspots " + strings.Join(f.Hotspots, ", ")
			}
			out = append(out, line)
		}
		var cands []string
		for _, d := range places {
			if n, ok := unused[d]; ok {
				cands = append(cands, fmt.Sprintf("%s: %s", place(d), Sig(n)))
			}
		}
		if len(cands) > 0 {
			out = append(append(out, "", "Candidates for unused code:"), cands...)
		}
	}
	out = append(out, "", `Scope for a cleanup: the places listed under "Where".`)
	return strings.Join(out, "\n")
}
