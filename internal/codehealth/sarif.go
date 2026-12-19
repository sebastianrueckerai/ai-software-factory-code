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
	maxTitlePart       = 120
	uriFile, uriCurDir = "file://", "./"
)

// Title is the title of the finding's card. The rule and the file are cut
// at 120 bytes each.
func (f Finding) Title() string {
	t := "Finding: " + cutBytes(f.Rule, maxTitlePart)
	if f.File != "" {
		t += " in " + cutBytes(f.File, maxTitlePart)
	}
	return t
}

type sarifDocument struct {
	Runs *[]struct {
		Tool struct {
			Driver struct {
				Rules []struct{ ID string }
			}
		}
		Results []json.RawMessage
	}
}

type sarifResult struct {
	RuleID    string `json:"ruleId"`
	RuleIndex *int   `json:"ruleIndex"`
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

// ParseSARIF reads one SARIF 2.1.0 document: every result of every run is a
// finding. A result names its rule by ruleId or by ruleIndex into its run's
// tool.driver.rules. A result without a rule, one that is not UTF-8 or holds
// a NUL byte, more than 1,000 results, or a document that is not JSON or
// holds no list of runs is refused.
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
		for _, raw := range run.Results {
			i := len(out)
			if i == maxFindings {
				return nil, fmt.Errorf("sarif: more than %d results", maxFindings)
			}
			if !utf8.Valid(raw) {
				return nil, fmt.Errorf("sarif: result %d: not UTF-8", i)
			}
			var res sarifResult
			if err := json.Unmarshal(raw, &res); err != nil {
				return nil, fmt.Errorf("sarif: result %d: %v", i, err)
			}
			rules := run.Tool.Driver.Rules
			if res.RuleID == "" && res.RuleIndex != nil {
				if k := *res.RuleIndex; k < 0 || k >= len(rules) || rules[k].ID == "" {
					return nil, fmt.Errorf("sarif: result %d: ruleIndex %d names no rule of tool.driver.rules", i, k)
				}
				res.RuleID = rules[*res.RuleIndex].ID
			}
			if res.RuleID == "" {
				return nil, fmt.Errorf("sarif: result %d: no ruleId or ruleIndex", i)
			}
			f := Finding{Rule: res.RuleID, Message: cutBytes(res.Message.Text, maxFindingMessage)}
			if len(res.Locations) > 0 {
				loc := res.Locations[0].PhysicalLocation
				f.File = strings.TrimPrefix(strings.TrimPrefix(loc.ArtifactLocation.URI, uriFile), uriCurDir)
				f.Line = loc.Region.StartLine
			}
			if field := nulField(map[string]string{"rule": f.Rule, "file": f.File, "message": f.Message}); field != "" {
				return nil, fmt.Errorf("sarif: result %d: %s holds a NUL byte", i, field)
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
