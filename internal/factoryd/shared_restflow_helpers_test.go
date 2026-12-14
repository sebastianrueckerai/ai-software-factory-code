package factoryd

import (
	"strings"

	commonpb "go.temporal.io/api/common/v1"
)

// payloadsText is the data of p's payloads, one per line.
func payloadsText(p *commonpb.Payloads) string {
	var lines []string
	for _, one := range p.GetPayloads() {
		lines = append(lines, string(one.GetData()))
	}
	return strings.Join(lines, "\n")
}
