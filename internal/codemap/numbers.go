package codemap

import (
	"math"
	"path"
	"slices"
	"strings"
)

// Number is one measurement of the tree at Path, a slash path from the
// root, "." for the whole tree. Better is "lower", "higher" or "".
type Number struct {
	Metric string  `json:"metric"`
	Path   string  `json:"path"`
	Value  float64 `json:"value"`
	Unit   string  `json:"unit"`
	Better string  `json:"better"`
}

// Numbers measures the code outside tests, sorted by metric and path. A
// directory's count covers every file below it, and the root "." has a row
// of each count, also at 0. A function is long when it has more than long
// lines.
func (x *Index) Numbers(long int) ([]Number, error) {
	if x.over != "" {
		return nil, x.tooBig()
	}
	ns := []Number{}
	perDir := func(metric, unit string, counts map[string]int) {
		for d, n := range counts {
			if n > 0 || d == "." {
				ns = append(ns, Number{metric, d, float64(n), unit, "lower"})
			}
		}
	}
	add := func(counts map[string]int, p string) {
		for d := path.Dir(p); ; d = path.Dir(d) {
			counts[d]++
			if d == "." {
				return
			}
		}
	}
	longs, unused := map[string]int{".": 0}, map[string]int{".": 0}
	var lengths []int
	dirLines, total := map[string]int{}, 0
	for _, p := range x.paths {
		f := x.files[p]
		if f.lang == nil || f.test || f.left != "" {
			continue
		}
		dirLines[path.Dir(p)] += f.lines
		total += f.lines
		for _, d := range f.decls {
			if d.Test {
				continue
			}
			isFunc := d.Kind == "func" || d.Kind == "method"
			if isFunc {
				n := d.Last - d.First + 1
				lengths = append(lengths, n)
				if n > long {
					add(longs, p)
				}
			}
			if (d.Kind == "func" || d.Kind == "type") && d.Used == 0 && d.UsedByName == 0 && !(d.Kind == "func" && (d.Name == "main" || d.Name == "init")) {
				add(unused, p)
			}
		}
	}
	perDir("long_functions", "functions", longs)
	perDir("unused_candidates", "declarations", unused)
	if len(lengths) > 0 {
		slices.Sort(lengths)
		i := int(math.Ceil(0.95*float64(len(lengths)))) - 1
		ns = append(ns, Number{"function_length_p95", ".", float64(lengths[i]), "lines", "lower"})
	}
	if total > 0 {
		most := slices.Max(slices.Collect(func(yield func(int) bool) {
			for _, n := range dirLines {
				if !yield(n) {
					return
				}
			}
		}))
		ns = append(ns, Number{"largest_package_share", ".", math.Round(float64(most)/float64(total)*1e4) / 1e4, "share", "lower"})
	}
	slices.SortFunc(ns, func(a, b Number) int {
		if c := strings.Compare(a.Metric, b.Metric); c != 0 {
			return c
		}
		return strings.Compare(a.Path, b.Path)
	})
	return ns, nil
}
