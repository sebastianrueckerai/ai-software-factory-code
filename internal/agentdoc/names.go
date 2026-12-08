package agentdoc

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// gatewayToolPrefix is the prefix opencode puts before each tool of the
// gateway's MCP server, which a prompt names by the bare name.
const gatewayToolPrefix = "factory-tools_"

// promptName is the shape of a name in backticks: a tool, a field or a
// value. A span with a space, a slash or a dot is code or a path.
var promptName = regexp.MustCompile("`([a-z][a-z0-9_-]*)`")

// UnknownNames are the names in backticks that a span of the step's own
// texts holds and that the request does not carry: no tool, no field of a
// tool's schema or of a JSON message, and no value of a field's enum. A
// quoted line is an example of a text the step writes, not an instruction,
// and is not read.
func UnknownNames(b Body, spans []Span) []string {
	known := map[string]bool{}
	for _, t := range b.Tools {
		known[t.Name] = true
		if name, ok := strings.CutPrefix(t.Name, gatewayToolPrefix); ok {
			known[name] = true
		}
		var schema any
		if json.Unmarshal(t.Raw, &schema) == nil {
			schemaNames(schema, known)
		}
	}
	for _, m := range b.Messages {
		if m.Role == "system" {
			continue
		}
		texts := []string{m.Content}
		for _, p := range m.Parts {
			texts = append(texts, p.Text)
		}
		for _, text := range texts {
			var v any
			if json.Unmarshal([]byte(text), &v) == nil {
				keyNames(v, known)
			}
		}
	}
	var unknown []string
	for _, sp := range spans {
		if sp.Symbol != "prompts.Build" {
			continue
		}
		for _, line := range strings.Split(sp.Text, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), ">") {
				continue
			}
			for _, m := range promptName.FindAllStringSubmatch(line, -1) {
				if !known[m[1]] && !slices.Contains(unknown, m[1]) {
					unknown = append(unknown, m[1])
				}
			}
		}
	}
	return unknown
}

// schemaNames adds each property name and each enum value under v.
func schemaNames(v any, known map[string]bool) {
	switch v := v.(type) {
	case map[string]any:
		if props, ok := v["properties"].(map[string]any); ok {
			for k := range props {
				known[k] = true
			}
		}
		if enum, ok := v["enum"].([]any); ok {
			for _, e := range enum {
				known[fmt.Sprint(e)] = true
			}
		}
		for _, sub := range v {
			schemaNames(sub, known)
		}
	case []any:
		for _, sub := range v {
			schemaNames(sub, known)
		}
	}
}

// keyNames adds each object key under v.
func keyNames(v any, known map[string]bool) {
	switch v := v.(type) {
	case map[string]any:
		for k, sub := range v {
			known[k] = true
			keyNames(sub, known)
		}
	case []any:
		for _, sub := range v {
			keyNames(sub, known)
		}
	}
}
