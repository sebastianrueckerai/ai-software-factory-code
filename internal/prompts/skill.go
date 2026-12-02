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
	for _, name := range slices.Sorted(maps.Keys(p.Gated.Skills)) {
		skill, ok := p.skillNamed(name)
		if !ok {
			return bad("gated.skills names %s, which is no skill of the step", name)
		}
		for _, tool := range p.Gated.Skills[name] {
			if !slices.Contains(offered, tool) {
				return bad("skill %s gates %s, which the step lacks", skill, tool)
			}
			if prev, ok := gatedBy[tool]; ok {
				return bad("skills %s and %s both gate %s", prev, skill, tool)
			}
			gatedBy[tool] = skill
		}
	}
	if p.Gated.Drop != "" && !strings.Contains(c.paragraphs[p.Paragraph], " "+p.Gated.Drop) {
		return bad("gated.drop is no sentence of steps/%s.md", p.Paragraph)
	}
	if len(p.Skills) > 0 && !slices.Contains(slices.Concat(p.Tools.Gateway, p.Tools.Chat), policy.ToolManual) {
		return bad("skills are topics of the tool %s, which the step lacks", policy.ToolManual)
	}
	return nil
}

// Skill is name's body for step with a project's change: the skill file
// without its trigger and blank line. Not a skill of the job is false, and
// the string is the refusal the manual tool answers with.
func Skill(step, name string, change policy.StepChange) (string, bool) {
	return texts.skill(step, name, change)
}

func (c *catalog) skill(step, name string, change policy.StepChange) (string, bool) {
	p := c.resolve(step, change)
	names := []string{ManualFactory}
	for _, skill := range p.Skills {
		base := path.Base(skill)
		if p.lacksToolsOf(base) {
			continue
		}
		if base == name {
			_, body, _ := skillBody(c.skills[skill])
			return body, true
		}
		names = append(names, base)
	}
	return policy.ToolManual + ": " + name + " is no topic of this job: read one of " + strings.Join(names, ", "), false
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
// <topic>: <line> per topic, the factory's first. A skill about tools the
// session lacks has no line. In a gated session a skill that gates a tool
// has none either: its tool hands it out.
func ManualIndex(step string, change policy.StepChange) string {
	_, lines := texts.manualTopics(step, change)
	return "Call manual with one of these topics:\n" + strings.Join(lines, "\n")
}

func (c *catalog) manualTopics(step string, change policy.StepChange) (names, lines []string) {
	p := c.resolve(step, change)
	names = []string{ManualFactory}
	lines = []string{ManualFactory + ": how the factory works: the card states, the gates, the process"}
	for _, skill := range p.Skills {
		if change.Gated() && len(p.Gated.Skills[path.Base(skill)]) > 0 || p.lacksToolsOf(path.Base(skill)) {
			continue
		}
		trigger, _, _ := skillBody(c.skills[skill])
		names = append(names, path.Base(skill))
		lines = append(lines, path.Base(skill)+": "+trigger)
	}
	return names, lines
}

// lacksToolsOf is whether the skill named base is about tools and the
// profile, with its change, holds none of them.
func (p Profile) lacksToolsOf(base string) bool {
	tools := p.Gated.Skills[base]
	offered := slices.Concat(p.Tools.Gateway, p.Tools.Chat, p.Tools.Rare, p.Tools.Attached)
	return len(tools) > 0 && !slices.ContainsFunc(tools, func(tool string) bool { return slices.Contains(offered, tool) })
}

// SkillTools are the tools of step that a skill is about.
func SkillTools(step string) []string {
	var tools []string
	for _, list := range texts.profiles[step].Gated.Skills {
		tools = append(tools, list...)
	}
	slices.Sort(tools)
	return tools
}

// Gate is the hand-out of tool's first call in a gated session of step: the
// base name of the skill that gates it, and the text the call answers with
// in place of running, the skill's body and one line that names the next
// call. A session without the gate, or a tool no skill gates, is false.
func Gate(step, tool string, change policy.StepChange) (skill, text string, ok bool) {
	return texts.gate(step, tool, change)
}

func (c *catalog) gate(step, tool string, change policy.StepChange) (skill, text string, ok bool) {
	if !change.Gated() {
		return "", "", false
	}
	p := c.resolve(step, change)
	for _, skill := range p.Skills {
		if slices.Contains(p.Gated.Skills[path.Base(skill)], tool) {
			_, body, _ := skillBody(c.skills[skill])
			return path.Base(skill), body + "\n\nNow call " + tool + " again, written this way.", true
		}
	}
	return "", "", false
}

// GatedBy is the base name of the skill of step that gates tool with a
// project's change, whether or not the session runs with the gate.
func GatedBy(step, tool string, change policy.StepChange) (string, bool) {
	change.Gate = policy.GateOn
	skill, _, ok := texts.gate(step, tool, change)
	return skill, ok
}
