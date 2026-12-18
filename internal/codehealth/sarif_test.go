package codehealth_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
)

// Identities are sha256 of the printf of rule, NUL, file, NUL and the
// fingerprints sorted by key and joined by NUL.
const twoResults = `{"version":"2.1.0","runs":[
{"results":[{"ruleId":"fuzz/FuzzX","message":{"text":"boom"},
  "locations":[{"physicalLocation":{"artifactLocation":{"uri":"file://./pkg/a.go"},"region":{"startLine":12}}},
               {"physicalLocation":{"artifactLocation":{"uri":"other.go"}}}],
  "partialFingerprints":{"input":"abc","a":"1"}}]},
{"results":[{"ruleId":"r2","message":{"text":"m2"}}]}]}`

func TestParseSARIFReadsEveryResultOfEveryRun(t *testing.T) {
	got, err := codehealth.ParseSARIF(strings.NewReader(twoResults))
	if err != nil {
		t.Fatal(err)
	}
	want := []codehealth.Finding{
		{Rule: "fuzz/FuzzX", File: "pkg/a.go", Line: 12, Message: "boom", Identity: "c75f223c77b9e06790ac57f235a2b39f1604005ad2d5a269ff9edfb3619e0e50"},
		{Rule: "r2", Message: "m2", Identity: "cbbaf3f4821bc52acf705588ab87ada38d6b33300f78d00f852f58cf2494d2b2"},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if got, err := codehealth.ParseSARIF(strings.NewReader(`{"runs":[{"results":[]}]}`)); err != nil || len(got) != 0 {
		t.Fatalf("no results: %v, %v", got, err)
	}
}

func TestParseSARIFCutsAMessageAt2000BytesOnACharacter(t *testing.T) {
	text := strings.Repeat("a", 1999) + "é"
	got, err := codehealth.ParseSARIF(strings.NewReader(`{"runs":[{"results":[{"ruleId":"r","message":{"text":"` + text + `"}}]}]}`))
	if err != nil || got[0].Message != strings.Repeat("a", 1999) {
		t.Fatalf("got %d bytes, %v", len(got[0].Message), err)
	}
}

func TestParseSARIFRefuses(t *testing.T) {
	many := strings.Repeat(`{"ruleId":"r"},`, 1000) + `{"ruleId":"r"}`
	for _, c := range []struct{ name, in, want string }{
		{"not JSON", `nope`, "sarif:"},
		{"nothing", ``, "sarif:"},
		{"no runs", `{"version":"2.1.0"}`, "no runs list"},
		{"runs not a list", `{"runs":{}}`, "sarif:"},
		{"a result without a rule", `{"runs":[{"results":[{"ruleId":"r"}]},{"results":[{"ruleId":"r"},{"message":{"text":"x"}}]}]}`, "result 2: no ruleId"},
		{"more than 1000", `{"runs":[{"results":[` + many + `]}]}`, "more than 1000"},
	} {
		_, err := codehealth.ParseSARIF(strings.NewReader(c.in))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want it to contain %q", c.name, err, c.want)
		}
	}
}
