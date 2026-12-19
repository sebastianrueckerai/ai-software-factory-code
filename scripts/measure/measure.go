package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const maxEntries = 5000

// Entry is one measurement of the tree at Path, a slash path from the root,
// "." for the whole tree. It is the format of codemap numbers.
type Entry struct {
	Metric string  `json:"metric"`
	Path   string  `json:"path"`
	Value  float64 `json:"value"`
	Unit   string  `json:"unit"`
	Better string  `json:"better"`
}

// A marker is split so that this file does not hold the text it counts.
var markers = []string{
	"#no" + "sec", "//lint" + ":ignore", "//no" + "lint", "biome" + "-ignore",
	"eslint" + "-disable", "shellcheck" + " disable=", "# no" + "qa", "# type" + ": ignore",
}

var testFile = regexp.MustCompile(`(_test\.go|\.test\.js|\.test\.ts|_test\.py|(^|/)test_[^/]*\.py|\.min\.js)$`)

// source is the files whose suppression markers count besides Go's.
var source = regexp.MustCompile(`\.(sh|py|[cm]?[jt]sx?)$`)

// measured is whether a tracked path is source the numbers cover.
func measured(p string) bool {
	if testFile.MatchString(p) {
		return false
	}
	for _, d := range []string{"/testdata/", "/vendor/", "/node_modules/"} {
		if strings.Contains("/"+p, d) {
			return false
		}
	}
	return true
}

// dirsOf lists the directories above a file, nearest first, ending in ".":
// a directory's count covers every file below it, as in codemap numbers.
func dirsOf(p string) []string {
	var ds []string
	for d := path.Dir(p); ; d = path.Dir(d) {
		ds = append(ds, d)
		if d == "." {
			return ds
		}
	}
}

// perDir sums a count per file into one per directory, "." always present.
func perDir(perFile map[string]int) map[string]int {
	out := map[string]int{".": 0}
	for p, n := range perFile {
		for _, d := range dirsOf(p) {
			out[d] += n
		}
	}
	return out
}

func round(x float64, places int) float64 {
	k := math.Pow10(places)
	return math.Round(x*k) / k
}

type sccFile struct {
	Location                  string
	Code, Comment, Complexity int
}

// sccEntries reads the JSON of scc --by-file.
func sccEntries(raw []byte) ([]Entry, error) {
	var groups []struct{ Files []sccFile }
	if err := json.Unmarshal(raw, &groups); err != nil {
		return nil, fmt.Errorf("scc output is not JSON: %w", err)
	}
	var files []sccFile
	code, comment, cx := map[string]int{}, map[string]int{}, map[string]int{}
	for _, g := range groups {
		for _, f := range g.Files {
			files = append(files, f)
			code[f.Location], comment[f.Location], cx[f.Location] = f.Code, f.Comment, f.Complexity
		}
	}
	var es []Entry
	codeDir, commentDir, cxDir := perDir(code), perDir(comment), perDir(cx)
	for d, n := range codeDir {
		es = append(es, Entry{"code_lines", d, float64(n), "lines", ""})
		if n > 0 && (d == "." || n >= 200) {
			es = append(es, Entry{"comment_ratio", d, round(float64(commentDir[d])/float64(n)*100, 1), "comment lines per 100 code lines", "lower"})
		}
	}
	es = append(es, Entry{"complexity", ".", float64(cxDir["."]), "branch points", "lower"})
	for _, f := range files {
		if f.Complexity > 0 {
			es = append(es, Entry{"complexity", f.Location, float64(f.Complexity), "branch points", "lower"})
		}
	}
	if share, ok := concentration(files); ok {
		es = append(es, Entry{"complexity_concentration", ".", share, "share", "lower"})
	}
	return es, nil
}

// concentration is the complexity of the most complex 5% of the files with
// code, at least one file, over the total complexity.
func concentration(files []sccFile) (float64, bool) {
	var cx []int
	total := 0
	for _, f := range files {
		if f.Code >= 1 {
			cx = append(cx, f.Complexity)
			total += f.Complexity
		}
	}
	if total == 0 {
		return 0, false
	}
	slices.SortFunc(cx, func(a, b int) int { return cmp.Compare(b, a) })
	top := 0
	for _, c := range cx[:(len(cx)+19)/20] {
		top += c
	}
	return round(float64(top)/float64(total), 4), true
}

var clone = regexp.MustCompile(`^(.+):(\d+)-(\d+): duplicate of (.+):(\d+)-(\d+)$`)

// duplicationEntries reads the plumbing output of dupl. lines holds the line
// count of every examined file.
func duplicationEntries(plumbing string, lines map[string]int) ([]Entry, error) {
	ranges := map[string][][2]int{}
	for _, l := range strings.Split(plumbing, "\n") {
		if l == "" {
			continue
		}
		m := clone.FindStringSubmatch(l)
		if m == nil {
			return nil, fmt.Errorf("dupl output line %q is no clone", l)
		}
		for _, i := range []int{1, 4} {
			a, _ := strconv.Atoi(m[i+1])
			b, _ := strconv.Atoi(m[i+2])
			ranges[m[i]] = append(ranges[m[i]], [2]int{a, b})
		}
	}
	dup := map[string]int{}
	for p, rs := range ranges {
		slices.SortFunc(rs, func(a, b [2]int) int { return cmp.Compare(a[0], b[0]) })
		end := 0
		for _, r := range rs {
			dup[p] += max(0, r[1]-max(r[0]-1, end))
			end = max(end, r[1])
		}
	}
	dupDir, lineDir := perDir(dup), perDir(lines)
	var es []Entry
	for d, n := range dupDir {
		if lineDir[d] > 0 && (n > 0 || d == ".") {
			es = append(es, Entry{"duplication_share", d, round(float64(n)/float64(lineDir[d]), 4), "share", "lower"})
		}
	}
	return es, nil
}

// suppressionCount is the number of lines of src that hold a marker.
func suppressionCount(src string) int {
	n := 0
	for _, l := range strings.Split(src, "\n") {
		if slices.ContainsFunc(markers, func(m string) bool { return strings.Contains(l, m) }) {
			n++
		}
	}
	return n
}

func suppressionEntries(perFile map[string]int) []Entry {
	var es []Entry
	for d, n := range perDir(perFile) {
		if n > 0 || d == "." {
			es = append(es, Entry{"suppressions", d, float64(n), "lines", "lower"})
		}
	}
	return es
}

// finish drops per-file complexity entries, lowest first, until the list fits,
// sorts it and validates it. dropped is how many it dropped.
func finish(es []Entry) (out []Entry, dropped int, err error) {
	if len(es) > maxEntries {
		var files []int
		for i, e := range es {
			if e.Metric == "complexity" && e.Path != "." {
				files = append(files, i)
			}
		}
		slices.SortFunc(files, func(a, b int) int {
			return cmp.Or(cmp.Compare(es[a].Value, es[b].Value), cmp.Compare(es[a].Path, es[b].Path))
		})
		dropped = min(len(es)-maxEntries, len(files))
		gone := map[int]bool{}
		for _, i := range files[:dropped] {
			gone[i] = true
		}
		var kept []Entry
		for i, e := range es {
			if !gone[i] {
				kept = append(kept, e)
			}
		}
		es = kept
	}
	slices.SortFunc(es, func(a, b Entry) int {
		return cmp.Or(strings.Compare(a.Metric, b.Metric), strings.Compare(a.Path, b.Path))
	})
	seen := map[[2]string]bool{}
	for _, e := range es {
		switch {
		case e.Metric == "" || e.Path == "":
			err = fmt.Errorf("entry %+v has no metric or no path", e)
		case math.IsNaN(e.Value) || math.IsInf(e.Value, 0):
			err = fmt.Errorf("entry %+v has no finite value", e)
		case e.Better != "" && e.Better != "lower" && e.Better != "higher":
			err = fmt.Errorf("entry %+v has the unknown better %q", e, e.Better)
		case seen[[2]string{e.Metric, e.Path}]:
			err = fmt.Errorf("entry %s %s is twice in the list", e.Metric, e.Path)
		}
		if err != nil {
			return nil, dropped, err
		}
		seen[[2]string{e.Metric, e.Path}] = true
	}
	if len(es) > maxEntries {
		return nil, dropped, fmt.Errorf("%d entries, over the %d the list may hold", len(es), maxEntries)
	}
	return es, dropped, nil
}
