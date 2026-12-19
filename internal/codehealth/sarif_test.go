package codehealth_test

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
)

// An identity is the sha256 of rule, NUL, file, NUL and the fingerprints as
// key=value sorted by key and joined by NUL.
func identity(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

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
		{Rule: "fuzz/FuzzX", File: "pkg/a.go", Line: 12, Message: "boom", Identity: identity("fuzz/FuzzX\x00pkg/a.go\x00a=1\x00input=abc")},
		{Rule: "r2", Message: "m2", Identity: identity("r2\x00\x00")},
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
		{"a ruleIndex past the rules", `{"runs":[{"tool":{"driver":{"rules":[{"id":"G101"},{"id":"G204"}]}},"results":[{"ruleIndex":2}]}]}`, "result 0: ruleIndex 2 names no rule"},
		{"a rule that is not UTF-8", `{"runs":[{"results":[{"ruleId":"r"},{"ruleId":"r` + "\xff" + `"}]}]}`, "result 1: not UTF-8"},
		{"a NUL in a file", `{"runs":[{"results":[{"ruleId":"r","locations":[{"physicalLocation":{"artifactLocation":{"uri":"a\u0000.go"}}}]}]}]}`, "result 0: file holds a NUL byte"},
		{"a NUL in a message", `{"runs":[{"results":[{"ruleId":"r","message":{"text":"a\u0000"}}]}]}`, "result 0: message holds a NUL byte"},
		{"a NUL in a rule of the driver", `{"runs":[{"tool":{"driver":{"rules":[{"id":"G\u0000"}]}},"results":[{"ruleIndex":0}]}]}`, "result 0: rule holds a NUL byte"},
	} {
		_, err := codehealth.ParseSARIF(strings.NewReader(c.in))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want it to contain %q", c.name, err, c.want)
		}
	}
}

// A result that names its rule by its index in tool.driver.rules gets the
// rule's id; index 0 is a rule too.
func TestParseSARIFTakesTheRuleOfARuleIndexFromTheDriver(t *testing.T) {
	got, err := codehealth.ParseSARIF(strings.NewReader(`{"runs":[{"tool":{"driver":{"rules":[{"id":"G101"},{"id":"G204"}]}},
		"results":[{"ruleIndex":1,"message":{"text":"m"}},{"ruleIndex":0},{"ruleId":"own","ruleIndex":0}]}]}`))
	if err != nil || len(got) != 3 || got[0].Rule != "G204" || got[1].Rule != "G101" || got[2].Rule != "own" {
		t.Fatalf("got %+v, %v, want the rules G204, G101 and own", got, err)
	}
	if got[0].Identity != identity("G204\x00\x00") {
		t.Errorf("identity %s, want the one of rule G204 with no file", got[0].Identity)
	}
}

// The title cuts the rule and the file at 120 bytes each on a character:
// 119 bytes of r and a two-byte é past them leave the 119; 121 bytes of f
// leave 120.
func TestAFindingsTitleCutsRuleAndFileAt120Bytes(t *testing.T) {
	f := codehealth.Finding{Rule: strings.Repeat("r", 119) + "é", File: strings.Repeat("f", 121)}
	if got, want := f.Title(), "Finding: "+strings.Repeat("r", 119)+" in "+strings.Repeat("f", 120); got != want {
		t.Errorf("title %q, want %q", got, want)
	}
	if got := (codehealth.Finding{Rule: "r"}).Title(); got != "Finding: r" {
		t.Errorf("title without a file %q, want %q", got, "Finding: r")
	}
}
