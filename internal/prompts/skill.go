package prompts

import (
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// GuideToolName is the tool that fetches a step's skills. A profile with
// skills offers it by itself, so no tool list names it.
const GuideToolName = "guide"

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
	if len(gatedBy) > 0 && p.Gated.Lead == "" {
		return bad("a skill gates a tool, so gated.lead must hold the guide tool's first line in a gated session")
	}
	if p.Gated.Drop != "" && !strings.Contains(c.paragraphs[p.Paragraph], " "+p.Gated.Drop) {
		return bad("gated.drop is no sentence of steps/%s.md", p.Paragraph)
	}
	for _, list := range [][]string{p.Tools.Gateway, p.Tools.Chat, p.Tools.Rare, p.Tools.Attached} {
		if slices.Contains(list, GuideToolName) {
			return bad("tool %s comes from the skills key, no tool list names it", GuideToolName)
		}
	}
	return nil
}

// Skill is name's body for step with a project's change: the skill file
// without its trigger and blank line. Not a skill of the job is false, and
// the string is the refusal the guide tool answers with.
func Skill(step, name string, change policy.StepChange) (string, bool) {
	return texts.skill(step, name, change)
}

func (c *catalog) skill(step, name string, change policy.StepChange) (string, bool) {
	p := c.resolve(step, change)
	if p.Step == "" {
		return "", false
	}
	var names []string
	for _, skill := range p.Skills {
		base := path.Base(skill)
		if base == name {
			_, body, _ := skillBody(c.skills[skill])
			return body, true
		}
		names = append(names, base)
	}
	return "guide: " + name + " is no skill of this job: read one of " + strings.Join(names, ", "), false
}

// GuideTool is step's guide tool with a project's change: its description
// the one head line and one <name>: <trigger> line per skill, its parameter
// name the enum of the base names. A step with no skills offers none. In a
// gated session the head line is the profile's gated.lead, and a skill that
// gates a tool has no line: its tool hands it out.
func GuideTool(step string, change policy.StepChange) (Tool, bool) {
	return texts.guideTool(step, change)
}

func (c *catalog) guideTool(step string, change policy.StepChange) (Tool, bool) {
	p := c.resolve(step, change)
	if len(p.Skills) == 0 {
		return Tool{}, false
	}
	description := []string{"Read a skill of your job before you act on it."}
	if change.Gated() {
		description[0] = p.Gated.Lead
	}
	names := make([]string, 0, len(p.Skills))
	for _, skill := range p.Skills {
		if change.Gated() && len(p.Gated.Skills[path.Base(skill)]) > 0 {
			continue
		}
		trigger, _, _ := skillBody(c.skills[skill])
		description = append(description, path.Base(skill)+": "+trigger)
		names = append(names, path.Base(skill))
	}
	if len(names) == 0 {
		return Tool{}, false
	}
	return Tool{
		Name:        GuideToolName,
		Description: strings.Join(description, "\n"),
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{"type": "string", "enum": names},
			},
			"required": []string{"name"},
		},
	}, true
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
