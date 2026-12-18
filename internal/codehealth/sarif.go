package codehealth

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

// Finding is one result of a SARIF document: the rule that found it, where,
// what it says and its identity, which stays the same across runs.
type Finding struct {
	Rule     string
	File     string
	Line     int
	Message  string
	Identity string
}

const (
	maxFindings        = 1000
	maxFindingMessage  = 2000
	uriFile, uriCurDir = "file://", "./"
)

type sarifDocument struct {
	Runs *[]struct {
		Results []struct {
			RuleID    string `json:"ruleId"`
			Message   struct{ Text string }
			Locations []struct {
				PhysicalLocation struct {
					ArtifactLocation struct{ URI string }
					Region           struct {
						StartLine int
					}
				}
			}
			PartialFingerprints map[string]string
		}
	}
}

// ParseSARIF reads one SARIF 2.1.0 document: every result of every run is a
// finding. A result without a rule, more than 1,000 results, or a document
// that is not JSON or holds no list of runs is refused.
func ParseSARIF(r io.Reader) ([]Finding, error) {
	var doc sarifDocument
	if err := json.NewDecoder(r).Decode(&doc); err != nil {
		return nil, fmt.Errorf("sarif: %v", err)
	}
	if doc.Runs == nil {
		return nil, fmt.Errorf("sarif: no runs list")
	}
	var out []Finding
	for _, run := range *doc.Runs {
		for _, res := range run.Results {
			if len(out) == maxFindings {
				return nil, fmt.Errorf("sarif: more than %d results", maxFindings)
			}
			if res.RuleID == "" {
				return nil, fmt.Errorf("sarif: result %d: no ruleId", len(out))
			}
			f := Finding{Rule: res.RuleID, Message: cutBytes(res.Message.Text, maxFindingMessage)}
			if len(res.Locations) > 0 {
				loc := res.Locations[0].PhysicalLocation
				f.File = strings.TrimPrefix(strings.TrimPrefix(loc.ArtifactLocation.URI, uriFile), uriCurDir)
				f.Line = loc.Region.StartLine
			}
			h := sha256.New()
			h.Write([]byte(f.Rule + "\x00" + f.File + "\x00"))
			var pairs []string
			for _, k := range slices.Sorted(maps.Keys(res.PartialFingerprints)) {
				pairs = append(pairs, k+"="+res.PartialFingerprints[k])
			}
			h.Write([]byte(strings.Join(pairs, "\x00")))
			f.Identity = hex.EncodeToString(h.Sum(nil))
			out = append(out, f)
		}
	}
	return out, nil
}

func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
