package prompts

import (
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// ManualFactory is the manual tool's topic that answers with the factory's
// manual. The other topics are the step's skills.
const ManualFactory = "factory"

// ManualAbout is the manual tool's line in a list that is not built for
// one session.
const ManualAbout = "Learn about your tools, your skills and the factory you work in: call with no topic for the topics."

// readSkills reads skills/<agent>/<name>.md, trimmed, by "<agent>/<name>".
func readSkills(fsys fs.FS) (map[string]string, error) {
	files, err := fs.Glob(fsys, "skills/*/*.md")
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, file := range files {
		b, err := fs.ReadFile(fsys, file)
		if err != nil {
			return nil, err
		}
		out[strings.TrimPrefix(strings.TrimSuffix(file, ".md"), "skills/")] = strings.TrimSpace(string(b))
	}
	return out, nil
}

// skillBody is the file's body below its trigger line and the blank line.
func skillBody(text string) (trigger, body string, ok bool) {
	trigger, body, ok = strings.Cut(text, "\n\n")
	return trigger, body, ok && trigger != "" && !strings.Contains(trigger, "\n")
}

func (c *catalog) checkSkills(p Profile, bad func(string, ...any) error) error {
	if len(p.Skills) == 1 {
		return bad("one skill belongs in the paragraph, not in skills")
	}
	for i, skill := range p.Skills {
		for _, prev := range p.Skills[:i] {
			if path.Base(prev) == path.Base(skill) {
				return bad("skills %s and %s share the base name %s", prev, skill, path.Base(skill))
			}
		}
		if text, ok := c.skills[skill]; !ok {
			return bad("skill %s has no file skills/%s.md", skill, skill)
		} else if _, _, ok = skillBody(text); !ok {
			return bad("skill %s is not a trigger, a blank line and a body", skill)
		}
	}
	offered := slices.Concat(p.Tools.Gateway, p.Tools.Chat, p.Tools.Rare, p.Tools.Attached)
	gatedBy := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(p.Gated)) {
		skill, ok := p.skillNamed(name)
		if !ok {
			return bad("gated names %s, which is no skill of the step", name)
		}
		for _, tool := range p.Gated[name] {
			if !slices.Contains(offered, tool) {
				return bad("skill %s gates %s, which the step lacks", skill, tool)
			}
			if prev, ok := gatedBy[tool]; ok {
				return bad("skills %s and %s both gate %s", prev, skill, tool)
			}
			gatedBy[tool] = skill
		}
	}
	if len(p.Skills) > 0 && !slices.Contains(slices.Concat(p.Tools.Gateway, p.Tools.Chat), policy.ToolManual) {
		return bad("skills are topics of the tool %s, which the step lacks", policy.ToolManual)
	}
	return nil
}

// Skill is what the manual tool answers topic for step with a project's
// change: the base name of the skill the topic reads and its body, the
// skill file without its trigger and blank line. A topic is a skill's base
// name, or a tool whose instructions the skill is. Not a topic of the job
// is false, and the body is the refusal the manual tool answers with.
func Skill(step, topic string, change policy.StepChange) (skill, body string, ok bool) {
	return texts.skill(step, topic, change)
}

func (c *catalog) skill(step, topic string, change policy.StepChange) (string, string, bool) {
	names, _ := c.manualTopics(step, change)
	if topic == ManualFactory || !slices.Contains(names, topic) {
		return "", policy.ToolManual + ": " + topic + " is no topic of this job: read one of " + strings.Join(names, ", "), false
	}
	p := c.resolve(step, change)
	for _, skill := range p.Skills {
		if base := path.Base(skill); base == topic || slices.Contains(p.Gated[base], topic) {
			_, body, _ := skillBody(c.skills[skill])
			return base, body, true
		}
	}
	return "", "", false
}

// ManualTool is step's manual tool with a project's change, for a step
// whose manual holds more than the factory's topic: a description that
// says what a call answers, with one of the session's own topics as its
// example, and the parameter topic with the enum of the topics. A step with the one topic is false: its manual tool takes no
// field and answers with the factory's manual.
func ManualTool(step string, change policy.StepChange) (Tool, bool) {
	return texts.manualTool(step, change)
}

func (c *catalog) manualTool(step string, change policy.StepChange) (Tool, bool) {
	names, _ := c.manualTopics(step, change)
	if len(names) == 1 {
		return Tool{}, false
	}
	return Tool{
		Name: policy.ToolManual,
		Description: "Learn about your tools, your skills and the factory you work in. " +
			`Call with no topic for the list of topics, with topic "` + ManualFactory + `" for the process, ` +
			`or with another, such as "` + names[1] + `", for that part of your job.`,
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"topic": map[string]any{"type": "string", "enum": names},
			},
		},
	}, true
}

// ManualIndex is what step's manual tool answers a call with no topic: one
// <topic>: <line> per topic, the factory's first, then the skills that
// belong to no tool, then under one heading the instructions of each tool
// the session holds, named after the tool.
func ManualIndex(step string, change policy.StepChange) string {
	_, lines := texts.manualTopics(step, change)
	return "Call manual with one of these topics:\n" + strings.Join(lines, "\n")
}

func (c *catalog) manualTopics(step string, change policy.StepChange) (names, lines []string) {
	p := c.resolve(step, change)
	names = []string{ManualFactory}
	lines = []string{ManualFactory + ": Card flow, gates and how a plan becomes a feature. Read when a state, a gate or a refusal is unclear."}
	var tools, toolLines []string
	for _, skill := range p.Skills {
		base := path.Base(skill)
		trigger, _, _ := skillBody(c.skills[skill])
		gated, ok := p.Gated[base]
		if !ok {
			names, lines = append(names, base), append(lines, base+": "+trigger)
			continue
		}
		first := ""
		for _, tool := range slices.DeleteFunc(slices.Clone(gated), func(tool string) bool { return !p.offers(tool) }) {
			line := trigger
			if first != "" {
				line = "The same text as " + first + "."
			} else {
				first = tool
			}
			tools, toolLines = append(tools, tool), append(toolLines, tool+": "+line)
		}
	}
	if len(tools) > 0 {
		lines = append(append(lines, "Instructions of a tool, which the tool also gives at its first call:"), toolLines...)
	}
	return append(names, tools...), lines
}

// offers is whether the profile, with its change, offers tool.
func (p Profile) offers(tool string) bool {
	return slices.Contains(slices.Concat(p.Tools.Gateway, p.Tools.Chat, p.Tools.Rare, p.Tools.Attached), tool)
}

// SkillTools are the tools of step that a skill is about.
func SkillTools(step string) []string {
	var tools []string
	for _, list := range texts.profiles[step].Gated {
		tools = append(tools, list...)
	}
	slices.Sort(tools)
	return tools
}

// Gate is the hand-out of tool's first call in a session of step: the
// base name of the skill that gates it, and the text the call answers with
// in place of running, the skill's body and one line that names the next
// call. A tool no skill gates is false.
func Gate(step, tool string, change policy.StepChange) (skill, text string, ok bool) {
	return texts.gate(step, tool, change)
}

func (c *catalog) gate(step, tool string, change policy.StepChange) (skill, text string, ok bool) {
	p := c.resolve(step, change)
	for _, skill := range p.Skills {
		if slices.Contains(p.Gated[path.Base(skill)], tool) {
			_, body, _ := skillBody(c.skills[skill])
			return path.Base(skill), body + "\n\nNow call " + tool + " again, written this way.", true
		}
	}
	return "", "", false
}
