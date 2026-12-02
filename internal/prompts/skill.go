package prompts

import (
	"io/fs"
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

// skillBody is the file's body: the trigger on the first line, a blank
// line, then the body. Not that shape is false.
func skillBody(text string) (trigger, body string, ok bool) {
	trigger, body, found := strings.Cut(text, "\n\n")
	return trigger, body, found && trigger != "" && !strings.Contains(trigger, "\n")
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
// name the enum of the base names. A step with no skills offers none.
func GuideTool(step string, change policy.StepChange) (Tool, bool) {
	return texts.guideTool(step, change)
}

func (c *catalog) guideTool(step string, change policy.StepChange) (Tool, bool) {
	p := c.resolve(step, change)
	if len(p.Skills) == 0 {
		return Tool{}, false
	}
	description := []string{"Read a skill of your job before you act on it."}
	names := make([]string, 0, len(p.Skills))
	for _, skill := range p.Skills {
		base := path.Base(skill)
		trigger, _, _ := skillBody(c.skills[skill])
		description = append(description, base+": "+trigger)
		names = append(names, base)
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
