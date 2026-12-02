package prompts

import (
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Offered is the gateway tools a session of step may call: the tools the
// task's classes allow (Document.Tools), in the order given, that the
// step's profile names. The brief, SandboxFacts and the harness read this one
// list.
func Offered(step string, allowed []string, change policy.StepChange) []string {
	return texts.offered(step, allowed, change)
}

func (c *catalog) offered(step string, allowed []string, change policy.StepChange) []string {
	p := c.resolve(step, change)
	named := p.Tools.Gateway
	out := []string{}
	for _, tool := range allowed {
		if slices.Contains(named, tool) {
			out = append(out, tool)
		}
	}
	return out
}
