package codehealth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

// Number is one measured value of a path (or of "" for the project).
type Number struct {
	Metric string
	Path   string
	Value  float64
	Unit   string
	Better string
}

const maxNumbers = 5000

type numberEntry struct {
	Metric *string  `json:"metric"`
	Path   *string  `json:"path"`
	Value  *float64 `json:"value"`
	Unit   *string  `json:"unit"`
	Better *string  `json:"better"`
}

// ParseNumbers reads the output of a measure run: a JSON list of objects
// with exactly the keys metric, path, value, unit and better, in UTF-8 and
// with no NUL byte. Each refusal names the entry's index.
func ParseNumbers(r io.Reader) ([]Number, error) {
	dec := json.NewDecoder(r)
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return nil, fmt.Errorf("numbers: not a list of objects")
	}
	var out []Number
	seen := map[[2]string]bool{}
	for i := 0; dec.More(); i++ {
		if i == maxNumbers {
			return nil, fmt.Errorf("numbers: more than %d entries", maxNumbers)
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, fmt.Errorf("numbers: entry %d: %v", i, err)
		}
		if !utf8.Valid(raw) {
			return nil, fmt.Errorf("numbers: entry %d: not UTF-8", i)
		}
		var e numberEntry
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if err := d.Decode(&e); err != nil {
			return nil, fmt.Errorf("numbers: entry %d: %v", i, err)
		}
		if e.Metric == nil || e.Path == nil || e.Value == nil || e.Unit == nil || e.Better == nil {
			return nil, fmt.Errorf("numbers: entry %d: needs the keys metric, path, value, unit and better", i)
		}
		n := Number{*e.Metric, *e.Path, *e.Value, *e.Unit, *e.Better}
		if field := nulField(map[string]string{"metric": n.Metric, "path": n.Path, "unit": n.Unit, "better": n.Better}); field != "" {
			return nil, fmt.Errorf("numbers: entry %d: %s holds a NUL byte", i, field)
		}
		switch {
		case n.Metric == "":
			return nil, fmt.Errorf("numbers: entry %d: metric is empty", i)
		case n.Path == "":
			return nil, fmt.Errorf("numbers: entry %d: path is empty", i)
		case n.Better != "" && n.Better != "lower" && n.Better != "higher":
			return nil, fmt.Errorf("numbers: entry %d: better is %q, want \"\", \"lower\" or \"higher\"", i, n.Better)
		case math.IsNaN(n.Value) || math.IsInf(n.Value, 0):
			return nil, fmt.Errorf("numbers: entry %d: value is not finite", i)
		case seen[[2]string{n.Metric, n.Path}]:
			return nil, fmt.Errorf("numbers: entry %d: duplicate metric %q and path %q", i, n.Metric, n.Path)
		}
		seen[[2]string{n.Metric, n.Path}] = true
		out = append(out, n)
	}
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("numbers: %v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("numbers: data after the list")
	}
	return out, nil
}

// nulField is the first name of fields, in their order by name, whose text
// holds a NUL byte, which Postgres refuses in text: "" for none.
func nulField(fields map[string]string) string {
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		if strings.ContainsRune(fields[k], 0) {
			return k
		}
	}
	return ""
}
