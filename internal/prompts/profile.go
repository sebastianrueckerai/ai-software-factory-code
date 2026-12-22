// Package prompts makes every text that enters an agent's context. Each
// step has a profile under profiles/, which names the forms, the chunks,
// the paragraph and the facts renderer its prompt joins, and the tools the
// step may call. Build is the one way to a Prompt.
package prompts

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/writingguide"
)

// Profile is one step's choices: what enters its context and what it may call.
type Profile struct {
	Step      string   `yaml:"step"`      // the step's id, equal to the file name
	Purpose   string   `yaml:"purpose"`   // a policy.Purposes entry, or PurposeSession
	Reader    string   `yaml:"reader"`    // ReaderHuman, ReaderModel or ReaderCode
	Forms     []string `yaml:"forms"`     // writingguide form names, in output order
	Chunks    []string `yaml:"chunks"`    // names of chunks/<name>.md, in output order
	Paragraph string   `yaml:"paragraph"` // name of steps/<name>.md, "" for none
	Facts     string   `yaml:"facts"`     // the registered renderer
	Answer    string   `yaml:"answer"`    // the registered answer type, "" for none
	Skills    []string `yaml:"skills"`    // "<agent>/<name>" under skills/
	Tools     Tools    `yaml:"tools"`
	// Gated names, per skill by its base name, the tools whose first call
	// in a session hands the skill's text out and does nothing else.
	Gated       map[string][]string `yaml:"gated"`
	AgentsMD    bool                `yaml:"agents_md"`    // the harness loads the repository's AGENTS.md
	BudgetWords int                 `yaml:"budget_words"` // the most words the step's fixture prompt holds
	// BudgetToolWords is the most words the step's chat tools offered on a
	// fresh thread hold, by ToolWords; 0 for a step with no chat tools.
	BudgetToolWords int `yaml:"budget_tool_words"`
	// Size is what the step's session pod reserves of a node: SizeSmall
	// for a step measured to use little, "" for the default size.
	Size string `yaml:"size"`
	// Reasoning is how deep a harness session's model thinks on each
	// call, a reasoning_effort of Reasonings; "" leaves it to the model.
	Reasoning string `yaml:"reasoning"`
	// OutputTokens bounds one response of a harness session's model below
	// the session budget's limit, reasoning included; 0 keeps the budget's.
	OutputTokens int `yaml:"output_tokens"`
	// Compaction is the class a harness session compacts its context on,
	// policy.Small, when the task's classes list it: a step whose state
	// lives in the factory's draft or in files. "" compacts on the
	// session's own model.
	Compaction string `yaml:"compaction"`
}

// Reasonings are the reasoning_effort values a profile names: "none"
// turns thinking off, the others bound its depth.
var Reasonings = []string{"none", "minimal", "low", "medium", "high"}

// MinOutputTokens is the least output limit a profile names, the room of
// one tool call with a brief of a few thousand words.
const MinOutputTokens = 4096

// SessionOutput is harness step's output limit of one response within
// budget, the session budget's limit.
func SessionOutput(step string, budget int) int {
	if n := texts.profiles[step].OutputTokens; n > 0 {
		return min(budget, n)
	}
	return budget
}

// SizeSmall is the size of a step measured to use little memory, disk
// and CPU; factoryd turns a size into the pod's requests.
const SizeSmall = "small"

// SmallSession reports whether step's session pod is of SizeSmall.
func SmallSession(step string) bool { return texts.profiles[step].Size == SizeSmall }

// Tools are the tools a step may use. Every list is complete: a tool not
// named is not offered.
type Tools struct {
	Builtin  []string `yaml:"builtin"`  // a subset of BuiltinTools. Non-empty marks a harness session.
	Gateway  []string `yaml:"gateway"`  // a subset of policy.PaidTools and policy.FreeTools
	Chat     []string `yaml:"chat"`     // core chat tools: full schema on every turn
	Rare     []string `yaml:"rare"`     // chat tools behind tool_schema: one index line until fetched
	Attached []string `yaml:"attached"` // chat tools offered only while the thread holds an attachment
}

// skillNamed is the profile's skill with the base name name.
func (p Profile) skillNamed(name string) (string, bool) {
	i := slices.IndexFunc(p.Skills, func(skill string) bool { return path.Base(skill) == name })
	if i < 0 {
		return "", false
	}
	return p.Skills[i], true
}

const (
	ReaderHuman    = "human"   // a human reads the output: it may carry forms
	ReaderModel    = "model"   // another model reads it: no forms
	ReaderCode     = "code"    // code parses it: no forms
	PurposeSession = "session" // the purpose of a step the harness runs
)

// BuiltinTools are the harness's tools a profile can keep: opencode's
// built-in tools and check, outline and uses, the factory plugin's. `edit`
// stands for edit and write, which one permission switches. The tools of
// alwaysDenied are off for every step and are not listed.
var BuiltinTools = []string{"bash", "check", "edit", "glob", "grep", "outline", "read", "todowrite", "uses"}

// writing is the forms a catalog joins.
type writing struct {
	Form func(string) (string, bool)
}

// catalog is every profile with the texts they name.
type catalog struct {
	writing
	profiles   map[string]Profile
	chunks     map[string]string
	paragraphs map[string]string
	skills     map[string]string
	// err is why the texts loaded to no catalog: it is returned, so a
	// test binary names the profile in its failure instead of a panic.
	err error
}

//go:embed chunks profiles skills steps tools
var embedded embed.FS

// ToolText is the text internal/prompts/tools gives tool name, and whether
// there is one: a built-in's, which the sandbox's plugin puts in place of
// the harness's own, the description of check, the plugin's, or the
// declaration of a chat tool two agents share, as inspect.
func ToolText(name string) (string, bool) {
	b, err := fs.ReadFile(embedded, "tools/"+name+".md")
	return strings.TrimSpace(string(b)), err == nil
}

var texts = func() *catalog {
	c, err := load(embedded, writing{Form: writingguide.Form})
	if err != nil {
		return &catalog{err: err}
	}
	return c
}()

// Profiles returns every profile, sorted by step.
func Profiles() []Profile { return texts.sorted() }

// ProfileOf is step's profile with a project's change, and whether it has
// one.
func ProfileOf(step string, change policy.StepChange) (Profile, bool) {
	p := texts.resolve(step, change)
	return p, p.Step != ""
}

// resolve is step's profile with a project's change: its built-in tools
// without change.RemoveTools, its skills without change.RemoveSkills, then
// change.AddSkills. No profile is the zero Profile, unchanged.
func (c *catalog) resolve(step string, change policy.StepChange) Profile {
	p, ok := c.profiles[step]
	if !ok {
		return Profile{}
	}
	for _, list := range []*[]string{&p.Tools.Builtin, &p.Tools.Gateway, &p.Tools.Chat, &p.Tools.Rare, &p.Tools.Attached} {
		*list = slices.DeleteFunc(slices.Clone(*list), func(tool string) bool { return slices.Contains(change.RemoveTools, tool) })
	}
	p.Skills = slices.Concat(slices.DeleteFunc(slices.Clone(p.Skills), func(skill string) bool { return slices.Contains(change.RemoveSkills, skill) }), change.AddSkills)
	return p
}

// CheckStepChange refuses a project's change to step that does not fit
// its profile: step is no harness session, a removed tool or skill is not
// the profile's, no built-in tool is left, an added skill has no well-formed
// file or is the profile's already, or two resulting skills share a base
// name.
func CheckStepChange(step string, change policy.StepChange) error {
	return texts.checkStepChange(step, change)
}

func (c *catalog) checkStepChange(step string, change policy.StepChange) error {
	if c.err != nil {
		return c.err
	}
	p, ok := c.profiles[step]
	if !ok || len(p.Tools.Builtin) == 0 {
		var harness []string
		for _, q := range c.sorted() {
			if len(q.Tools.Builtin) > 0 {
				harness = append(harness, q.Step)
			}
		}
		state := "has no profile"
		if ok {
			state = "is no harness session"
		}
		return fmt.Errorf("step %s %s: change a harness step, one of %s", step, state, strings.Join(harness, ", "))
	}
	bad := func(format string, args ...any) error {
		return fmt.Errorf("step %s: "+format, append([]any{step}, args...)...)
	}
	for _, tool := range change.RemoveTools {
		if !slices.Contains(p.Tools.Builtin, tool) {
			return bad("remove_tools names %s, which the step lacks: name one of %s", tool, strings.Join(p.Tools.Builtin, ", "))
		}
	}
	for _, skill := range change.AddSkills {
		text, ok := c.skills[skill]
		switch {
		case !ok:
			return bad("add_skills names %s, which has no file skills/%s.md: name one of %s", skill, skill, strings.Join(slices.Sorted(maps.Keys(c.skills)), ", "))
		case slices.Contains(p.Skills, skill):
			return bad("add_skills names %s, which the step has already: drop it from add_skills", skill)
		}
		if _, _, ok := skillBody(text); !ok {
			return bad("add_skills names %s, which is not a trigger, a blank line and a body: fix skills/%s.md", skill, skill)
		}
	}
	for _, skill := range change.RemoveSkills {
		switch {
		case len(p.Skills) == 0:
			return bad("remove_skills names %s, but the step has no skills: drop remove_skills", skill)
		case !slices.Contains(p.Skills, skill):
			return bad("remove_skills names %s, which the step lacks: name one of %s", skill, strings.Join(p.Skills, ", "))
		}
	}
	r := c.resolve(step, change)
	if len(r.Tools.Builtin) == 0 {
		return bad("remove_tools takes every built-in tool: keep at least one of %s", strings.Join(p.Tools.Builtin, ", "))
	}
	for i, skill := range r.Skills {
		for _, prev := range r.Skills[:i] {
			if path.Base(prev) == path.Base(skill) {
				return bad("skills %s and %s share the base name %s: keep one of them", prev, skill, path.Base(skill))
			}
		}
	}
	return nil
}

func (c *catalog) sorted() []Profile {
	var out []Profile
	for _, step := range slices.Sorted(maps.Keys(c.profiles)) {
		out = append(out, c.profiles[step])
	}
	return out
}

func load(fsys fs.FS, w writing) (*catalog, error) {
	c := &catalog{writing: w, profiles: map[string]Profile{}}
	var err error
	if c.chunks, err = readTexts(fsys, "chunks"); err != nil {
		return nil, err
	}
	if c.paragraphs, err = readTexts(fsys, "steps"); err != nil {
		return nil, err
	}
	if c.skills, err = readSkills(fsys); err != nil {
		return nil, err
	}
	files, err := fs.Glob(fsys, "profiles/*.yaml")
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		b, err := fs.ReadFile(fsys, file)
		if err != nil {
			return nil, err
		}
		var p Profile
		dec := yaml.NewDecoder(bytes.NewReader(b))
		dec.KnownFields(true)
		if err := dec.Decode(&p); err != nil {
			if errors.Is(err, io.EOF) {
				err = errors.New("empty document")
			}
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if name := strings.TrimSuffix(path.Base(file), ".yaml"); p.Step != name {
			return nil, fmt.Errorf("%s: step %s, want %s", file, p.Step, name)
		}
		if err := c.check(p); err != nil {
			return nil, err
		}
		c.profiles[p.Step] = p
	}
	return c, nil
}

// readTexts reads dir/<name>.md, trimmed, by name; no dir is none.
func readTexts(fsys fs.FS, dir string) (map[string]string, error) {
	files, err := fs.Glob(fsys, dir+"/*.md")
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, file := range files {
		b, err := fs.ReadFile(fsys, file)
		if err != nil {
			return nil, err
		}
		out[strings.TrimSuffix(path.Base(file), ".md")] = strings.TrimSpace(string(b))
	}
	return out, nil
}

func (c *catalog) check(p Profile) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("step %s: "+format, append([]any{p.Step}, args...)...)
	}
	if p.Size != "" && p.Size != SizeSmall {
		return bad("size %q, want %s or none (the default size)", p.Size, SizeSmall)
	}
	if p.Size != "" && len(p.Tools.Builtin) == 0 {
		return bad("size needs tools.builtin: only a harness session has a pod")
	}
	if (p.Reasoning != "" || p.OutputTokens != 0 || p.Compaction != "") && len(p.Tools.Builtin) == 0 {
		return bad("reasoning, output_tokens and compaction need tools.builtin: they bound a harness session's model")
	}
	if p.Compaction != "" && p.Compaction != policy.Small {
		return bad("compaction %q, want %s or none", p.Compaction, policy.Small)
	}
	if p.Reasoning != "" && !slices.Contains(Reasonings, p.Reasoning) {
		return bad("reasoning %q, want one of %v or none", p.Reasoning, Reasonings)
	}
	if p.OutputTokens != 0 && p.OutputTokens < MinOutputTokens {
		return bad("output_tokens %d, want %d or more, or none for the session budget's", p.OutputTokens, MinOutputTokens)
	}
	if p.Purpose != PurposeSession && !slices.Contains(policy.Purposes, p.Purpose) {
		return bad("purpose %q is neither a policy purpose nor %s", p.Purpose, PurposeSession)
	}
	if !slices.Contains([]string{ReaderHuman, ReaderModel, ReaderCode}, p.Reader) {
		return bad("reader %q, want %s, %s or %s", p.Reader, ReaderHuman, ReaderModel, ReaderCode)
	}
	if p.Facts == "" {
		return bad("facts names no renderer")
	}
	if p.BudgetWords <= 0 {
		return bad("budget_words is %d, want the most words its fixture prompt holds", p.BudgetWords)
	}
	for _, list := range []struct {
		key   string
		names []string
	}{{"forms", p.Forms}, {"chunks", p.Chunks}, {"skills", p.Skills}, {"tools.builtin", p.Tools.Builtin}, {"tools.gateway", p.Tools.Gateway},
		{"tools.chat", p.Tools.Chat}, {"tools.rare", p.Tools.Rare}, {"tools.attached", p.Tools.Attached}} {
		for i, name := range list.names {
			if slices.Contains(list.names[:i], name) {
				return bad("%s name %q twice", list.key, name)
			}
		}
	}
	switch {
	case p.Reader != ReaderHuman && len(p.Forms) > 0:
		return bad("reader %s carries forms", p.Reader)
	}
	for _, f := range p.Forms {
		if _, ok := c.Form(f); !ok {
			return bad("form %q is no form", f)
		}
	}
	for _, name := range p.Chunks {
		if _, ok := c.chunks[name]; !ok {
			return bad("chunk %q has no file chunks/%s.md", name, name)
		}
	}
	if _, ok := c.paragraphs[p.Paragraph]; p.Paragraph != "" && !ok {
		return bad("paragraph %q has no file steps/%s.md", p.Paragraph, p.Paragraph)
	}
	if err := c.checkSkills(p, bad); err != nil {
		return err
	}
	for _, tool := range p.Tools.Builtin {
		if !slices.Contains(BuiltinTools, tool) {
			return bad("builtin tool %q is not one of %v", tool, BuiltinTools)
		}
	}
	for _, tool := range p.Tools.Gateway {
		if !slices.Contains(policy.PaidTools, tool) && !slices.Contains(policy.FreeTools, tool) {
			return bad("gateway tool %q is not a policy tool", tool)
		}
	}
	for _, tool := range slices.Concat(p.Tools.Chat, p.Tools.Rare, p.Tools.Attached) {
		if !slices.Contains(policy.ChatTools, tool) {
			return bad("chat tool %q is not one of policy.ChatTools", tool)
		}
	}
	for _, pair := range [][2]string{{"chat", "rare"}, {"chat", "attached"}, {"rare", "attached"}} {
		lists := map[string][]string{"chat": p.Tools.Chat, "rare": p.Tools.Rare, "attached": p.Tools.Attached}
		for _, tool := range lists[pair[0]] {
			if slices.Contains(lists[pair[1]], tool) {
				return bad("chat tool %q is in tools.%s and tools.%s", tool, pair[0], pair[1])
			}
		}
	}
	harness := len(p.Tools.Builtin) > 0
	switch {
	case len(p.Tools.Rare)+len(p.Tools.Attached) > 0 && (len(p.Tools.Chat) == 0 || harness):
		return bad("tools.rare and tools.attached need tools.chat and no tools.builtin: they are the console chat's tiers")
	case len(p.Tools.Gateway) > 0 && !harness:
		return bad("tools.gateway needs tools.builtin: only a harness session calls the gateway's tools")
	case p.AgentsMD && !harness:
		return bad("agents_md needs tools.builtin: only the harness loads AGENTS.md")
	case len(p.Tools.Chat) > 0 && harness:
		return bad("tools.chat with tools.builtin: a harness session has no chat tools")
	case p.BudgetToolWords < 0 || (p.BudgetToolWords > 0) != (len(p.Tools.Chat) > 0):
		return bad("budget_tool_words is %d with %d chat tools, want the most words its chat tools hold, and 0 without chat tools", p.BudgetToolWords, len(p.Tools.Chat))
	}
	return nil
}
