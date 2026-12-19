package codehealth_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
)

const okEntry = `{"metric":"loc","path":"a.go","value":3,"unit":"lines","better":"lower"}`

func TestParseNumbersAcceptsAList(t *testing.T) {
	got, err := codehealth.ParseNumbers(strings.NewReader(`[` + okEntry + `,{"metric":"cov","path":"b.go","value":0.5,"unit":"","better":""}]`))
	if err != nil {
		t.Fatal(err)
	}
	want := []codehealth.Number{{"loc", "a.go", 3, "lines", "lower"}, {"cov", "b.go", 0.5, "", ""}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got, err := codehealth.ParseNumbers(strings.NewReader(`[]`)); err != nil || len(got) != 0 {
		t.Fatalf("empty list: %v, %v", got, err)
	}
}

func TestParseNumbersRefusesAndNamesTheEntry(t *testing.T) {
	var many []string
	for i := range 5001 {
		many = append(many, `{"metric":"m","path":"p`+strconv.Itoa(i)+`","value":1,"unit":"","better":""}`)
	}
	for _, c := range []struct{ name, in, want string }{
		{"an object", `{}`, "not a list"},
		{"nothing", ``, "not a list"},
		{"more than 5000", "[" + strings.Join(many, ",") + "]", "more than 5000"},
		{"an empty metric", `[` + okEntry + `,{"metric":"","path":"a","value":1,"unit":"","better":""}]`, "entry 1: metric is empty"},
		{"an empty path", `[{"metric":"m","path":"","value":1,"unit":"","better":""}]`, "entry 0: path is empty"},
		{"a bad better", `[{"metric":"m","path":"a","value":1,"unit":"","better":"up"}]`, `entry 0: better is "up"`},
		{"a value too large to be finite", `[{"metric":"m","path":"a","value":1e999,"unit":"","better":""}]`, "entry 0"},
		{"a string value", `[{"metric":"m","path":"a","value":"1","unit":"","better":""}]`, "entry 0"},
		{"a duplicate", `[` + okEntry + `,` + okEntry + `]`, "entry 1: duplicate"},
		{"an unknown key", `[{"metric":"m","path":"a","value":1,"unit":"","better":"","x":1}]`, "entry 0"},
		{"a missing key", `[{"metric":"m","path":"a","value":1,"unit":""}]`, "entry 0: needs the keys"},
		{"a non-object entry", `[` + okEntry + `,3]`, "entry 1"},
		{"a null entry", `[null]`, "entry 0: needs the keys"},
		{"data after the list", `[] []`, "data after the list"},
		{"an unclosed list", `[` + okEntry, "numbers:"},
		{"a NUL in a metric", `[{"metric":"m\u0000","path":"a","value":1,"unit":"","better":""}]`, "entry 0: metric holds a NUL byte"},
		{"a NUL in a unit", `[` + okEntry + `,{"metric":"m","path":"b","value":1,"unit":"\u0000","better":""}]`, "entry 1: unit holds a NUL byte"},
		{"a path that is not UTF-8", `[` + okEntry + `,{"metric":"m","path":"a` + "\xff" + `","value":1,"unit":"","better":""}]`, "entry 1: not UTF-8"},
	} {
		_, err := codehealth.ParseNumbers(strings.NewReader(c.in))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want it to contain %q", c.name, err, c.want)
		}
	}
}
