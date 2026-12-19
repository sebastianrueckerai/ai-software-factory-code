package codehealth_test

import (
	"math"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
)

func FuzzParseNumstat(f *testing.F) {
	f.Add("\x00commit c1 2026-03-01T10:00:00+00:00\n3\t1\ta.go\x000\t0\t\x00old.go\x00new.go\x00\x00\x00commit c2 2026-03-02T10:00:00+00:00\n-\t-\tlogo.png\x00")
	f.Add("")
	f.Add("\x00commit c3 2026-03-03T10:00:00+00:00\n")
	f.Fuzz(func(t *testing.T, in string) {
		got, err := codehealth.ParseNumstat(strings.NewReader(in))
		if err != nil {
			return
		}
		for _, c := range got {
			if c.Commit == "" || c.Path == "" || c.Added < 0 || c.Deleted < 0 || c.CommittedAt.IsZero() || !storable(c.Path, c.PreviousPath) {
				t.Fatalf("change %+v breaks the contract", c)
			}
		}
	})
}

func FuzzParseNumbers(f *testing.F) {
	f.Add(`[` + okEntry + `,{"metric":"cov","path":"b.go","value":0.5,"unit":"","better":"higher"}]`)
	f.Add(`[]`)
	f.Add(`[{"metric":"m","path":"a","value":1e999,"unit":"","better":""}]`)
	f.Fuzz(func(t *testing.T, in string) {
		got, err := codehealth.ParseNumbers(strings.NewReader(in))
		if err != nil {
			return
		}
		if len(got) > 5000 {
			t.Fatalf("%d numbers", len(got))
		}
		var seen [][2]string
		for _, n := range got {
			key := [2]string{n.Metric, n.Path}
			if n.Metric == "" || n.Path == "" || math.IsNaN(n.Value) || math.IsInf(n.Value, 0) || !slices.Contains([]string{"", "lower", "higher"}, n.Better) || slices.Contains(seen, key) ||
				!storable(n.Metric, n.Path, n.Unit) {
				t.Fatalf("number %+v breaks the contract", n)
			}
			seen = append(seen, key)
		}
	})
}

func FuzzParseSARIF(f *testing.F) {
	f.Add(twoResults)
	f.Add(`{"runs":[]}`)
	f.Add(`{"runs":[{"results":[{"ruleId":"r","locations":[{}]}]}]}`)
	f.Fuzz(func(t *testing.T, in string) {
		got, err := codehealth.ParseSARIF(strings.NewReader(in))
		if err != nil {
			return
		}
		if len(got) > 1000 {
			t.Fatalf("%d findings", len(got))
		}
		for _, g := range got {
			if g.Rule == "" || len(g.Message) > 2000 || len(g.Identity) != 64 || !storable(g.Rule, g.File, g.Message) {
				t.Fatalf("finding %+v breaks the contract", g)
			}
		}
	})
}

// storable is whether Postgres takes each text: UTF-8 with no NUL byte.
func storable(texts ...string) bool {
	for _, s := range texts {
		if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
			return false
		}
	}
	return true
}
