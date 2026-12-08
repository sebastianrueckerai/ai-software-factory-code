package policy

import (
	"slices"
	"strings"
	"testing"
)

func TestParseUpdateFile(t *testing.T) {
	f, findings := ParseUpdateFile([]byte("list: [node, scripts/update.mjs, list]\napply: [node, scripts/update.mjs, apply]\negress: [registry.npmjs.org, proxy.golang.org, \"*-docker.pkg.dev\"]\npins: [go.mod]\n"))
	if len(findings) != 0 {
		t.Fatalf("findings %v", findings)
	}
	if !slices.Equal(f.List, []string{"node", "scripts/update.mjs", "list"}) || !slices.Equal(f.Apply, []string{"node", "scripts/update.mjs", "apply"}) ||
		!slices.Equal(f.Egress, []string{"registry.npmjs.org", "proxy.golang.org", "*-docker.pkg.dev"}) || !slices.Equal(f.Pins, []string{"go.mod"}) {
		t.Fatalf("parsed %+v", f)
	}
	for name, tc := range map[string]struct{ file, want string }{
		"an unknown key":     {"list: [a]\napply: [b]\nrun: [c]\n", "update.yaml: "},
		"no list":            {"apply: [b]\n", "update.yaml: list is a command, 1 to 16 words"},
		"no apply":           {"list: [a]\n", "update.yaml: apply is a command, 1 to 16 words"},
		"an empty argument":  {"list: [a, \"\"]\napply: [b]\n", "update.yaml: list word 2: 1 to 256 characters without control characters"},
		"a newline":          {"list: [a]\napply: [\"b\\nc\"]\n", "update.yaml: apply word 1: 1 to 256 characters without control characters"},
		"an address":         {"list: [a]\napply: [b]\negress: [10.0.0.1]\n", `update.yaml: egress 1: "10.0.0.1" is no host name`},
		"a whole-label star": {"list: [a]\napply: [b]\negress: [\"*.example.com\"]\n", `update.yaml: egress 1: "*.example.com" is no host name`},
		"a host given twice": {"list: [a]\napply: [b]\negress: [a.example, a.example]\n", `update.yaml: egress 2: "a.example" is given twice`},
		"a host with a port": {"list: [a]\napply: [b]\negress: [\"a.example:443\"]\n", `update.yaml: egress 1: "a.example:443" is no host name`},
	} {
		t.Run(name, func(t *testing.T) {
			_, findings := ParseUpdateFile([]byte(tc.file))
			if !slices.ContainsFunc(findings, func(f string) bool { return strings.HasPrefix(f, tc.want) }) {
				t.Fatalf("findings %v, want one starting %q", findings, tc.want)
			}
		})
	}
}
