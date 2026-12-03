package prompts

import (
	"fmt"
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// alwaysDenied are the built-in tools no step is offered: task runs a
// subsession the gates cannot see, webfetch reaches hosts the sandbox
// cannot resolve, and skill, denied, also hides the home and project
// skill folders, skills.paths and skills.urls, so no harness skill
// (opencode's own customize-opencode) reaches a session.
var alwaysDenied = []string{"skill", "task", "webfetch"}

// SessionConfig is the opencode config fragment for harness step, with a
// project's change to it: agent.build.prompt (the step's Standing) and
// permission, with a deny for every alwaysDenied tool, for every
// BuiltinTools entry the changed profile lacks and for every
// factory-tools_<tool> over policy.PaidTools and policy.FreeTools the
// profile lacks; guide comes with the changed profile's skills and is never
// denied there. A change CheckStepChange refuses is an error.
func SessionConfig(step string, change policy.StepChange) (map[string]any, error) {
	return texts.sessionConfig(step, change)
}

// ToolOrder is the order of harness step's tools in a model request: its
// factory tools as factory-tools_<tool>, then its built-in tools, each in
// the profile's order. The harness sends its tools sorted by name.
func ToolOrder(step string) []string {
	p := texts.profiles[step]
	var order []string
	for _, tool := range p.Tools.Gateway {
		order = append(order, "factory-tools_"+tool)
	}
	return append(order, p.Tools.Builtin...)
}

// SessionEnv is the process environment: OPENCODE_DISABLE_PROJECT_CONFIG=1
// when the profile has agents_md false.
func SessionEnv(step string) ([]string, error) { return texts.sessionEnv(step) }

func (c *catalog) session(step string, change policy.StepChange) (Profile, error) {
	p, ok := c.profiles[step]
	switch {
	case !ok:
		return Profile{}, fmt.Errorf("step %s has no profile: write internal/prompts/profiles/%s.yaml", step, step)
	case len(p.Tools.Builtin) == 0:
		return Profile{}, fmt.Errorf("step %s is no harness session: its profile lists no tools.builtin", step)
	}
	if err := c.checkStepChange(step, change); err != nil {
		return Profile{}, err
	}
	return c.resolve(step, change), nil
}

func (c *catalog) sessionConfig(step string, change policy.StepChange) (map[string]any, error) {
	p, err := c.session(step, change)
	if err != nil {
		return nil, err
	}
	standing, err := c.build(step, nil)
	if err != nil {
		return nil, err
	}
	permission := map[string]any{}
	for _, tool := range alwaysDenied {
		permission[tool] = "deny"
	}
	for _, tool := range BuiltinTools {
		if !slices.Contains(p.Tools.Builtin, tool) {
			permission[tool] = "deny"
		}
	}
	for _, tool := range slices.Concat(policy.PaidTools, policy.FreeTools) {
		if !slices.Contains(p.Tools.Gateway, tool) {
			permission["factory-tools_"+tool] = "deny"
		}
	}
	return map[string]any{
		"agent":      map[string]any{"build": map[string]any{"prompt": standing.Standing()}},
		"permission": permission,
	}, nil
}

func (c *catalog) sessionEnv(step string) ([]string, error) {
	p, err := c.session(step, policy.StepChange{})
	if err != nil || p.AgentsMD {
		return nil, err
	}
	return []string{"OPENCODE_DISABLE_PROJECT_CONFIG=1"}, nil
}
