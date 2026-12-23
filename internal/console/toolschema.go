package console

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// ToolSchemaName is the one tool that fetches a rare tool's schema.
const ToolSchemaName = "tool_schema"

// chatTiers are the project agent's profile's tool tiers: the core tools,
// the rare ones behind tool_schema and the ones an attachment brings.
func chatTiers() prompts.Tools {
	p, _ := prompts.ProfileOf("project-agent", policy.StepChange{})
	return p.Tools
}

// readStep is the profile of the read on premium of a wake's text, which
// passes, rewrites or drops it: read_reply and the reads that judge the
// text, no tool that acts.
const readStep = "tell-read"

// step is the profile the turn runs: the read of a wake's text in its
// read on premium, else the project agent's.
func (t *turn) step() string {
	if _, read := t.reader(); read == 2 {
		return readStep
	}
	return "project-agent"
}

// readTools are the reads of readStep's profile.
func readTools() []string {
	p, _ := prompts.ProfileOf(readStep, policy.StepChange{})
	return p.Tools.Chat
}

// readRefusal refuses tool name in the read of case id, with how the read
// ends.
func readRefusal(name string, id int64) string {
	return fmt.Sprintf("Refused: this read passes, rewrites or drops the text, and `%s` is none of its tools: end it with `read_reply` and `case_id` %d. "+
		"A decision on a card or another case is made in that case's own turn.", name, id)
}

// chatTier is the tier of the project agent's tool name: tool_schema
// stands in every request beside the core tools.
func chatTier(name string) string {
	tiers := chatTiers()
	switch {
	case name == ToolSchemaName || slices.Contains(tiers.Chat, name):
		return agentdoc.TierCore
	case slices.Contains(tiers.Rare, name):
		return agentdoc.TierRare
	case slices.Contains(tiers.Attached, name):
		return agentdoc.TierAttached
	}
	return ""
}

// threadTools are the rare tools the thread has fetched: the names of its
// rows' tool_schema calls that name a rare tool, in policy.ChatTools order.
func threadTools(rows []messenger.ChatMessage) []string {
	rare := chatTiers().Rare
	fetched := map[string]bool{}
	for _, m := range rows {
		for _, c := range m.ToolCalls {
			if c.Name != ToolSchemaName {
				continue
			}
			var in struct {
				Name string `json:"name"`
			}
			if json.Unmarshal([]byte(c.Arguments), &in) == nil && slices.Contains(rare, in.Name) {
				fetched[in.Name] = true
			}
		}
	}
	return slices.DeleteFunc(slices.Clone(policy.ChatTools), func(name string) bool { return !fetched[name] })
}

// change is the project agent's step as the thread runs it: without the
// tools of a skill that the thread is not offered.
func (t *turn) change() policy.StepChange {
	return policy.StepChange{RemoveTools: slices.DeleteFunc(prompts.SkillTools("project-agent"), t.offers)}
}

// threadSkills are the skills whose text the thread's rows hold: the topics
// its manual calls read, and the skill each handed-out call names.
func threadSkills(rows []messenger.ChatMessage, change policy.StepChange) []string {
	var skills []string
	for _, m := range rows {
		for _, c := range m.ToolCalls {
			var in toolInput
			if c.Name == policy.ToolManual && json.Unmarshal([]byte(c.Arguments), &in) == nil {
				if skill, _, ok := prompts.Skill("project-agent", in.Topic, change); ok {
					skills = append(skills, skill)
				}
			} else if c.Handed != "" {
				skills = append(skills, c.Handed)
			}
		}
	}
	return skills
}

// gate sets result to the skill's text at the first call of a tool with
// instructions in a thread, which then does not run. False lets the call
// run.
func (t *turn) gate(tool string, result *string) bool {
	skill, text, ok := prompts.Gate("project-agent", tool, t.change())
	if !ok || slices.Contains(t.skills, skill) {
		return false
	}
	t.skills, t.handed, *result = append(t.skills, skill), skill, text
	return true
}

// fetch adds name to the turn's fetched rare tools, kept in ChatTools order.
func (t *turn) fetch(name string) {
	if slices.Contains(t.fetched, name) {
		return
	}
	t.fetched = slices.DeleteFunc(slices.Clone(policy.ChatTools), func(n string) bool { return n != name && !slices.Contains(t.fetched, n) })
}

// offered builds the request's tool list: the turn's profile's core tools, the
// attached tools when a row of the thread carries an attachment, the
// fetched rare tools, and tool_schema when any rare tool is not fetched,
// each one the turn's human holds the access table's roles for and none
// an agent tool on a project without agents.
func (t *turn) offered() []factoryd.OperatorTool {
	p, _ := prompts.ProfileOf(t.step(), policy.StepChange{})
	tiers := p.Tools
	var core, attached, fetched, index []chatTool
	for _, tool := range t.c.chatTools() {
		if tool.name == "read_reply" {
			// in every turn: the tools of a thread's turns on one class are
			// one list, which the provider's prompt cache serves
			core = append(core, tool)
			continue
		}
		if !t.offers(tool.name) || t.p.Agents == policy.AgentsNone && slices.Contains(agentTools, tool.name) {
			continue
		}
		switch {
		case slices.Contains(tiers.Chat, tool.name):
			core = append(core, tool)
		case slices.Contains(tiers.Attached, tool.name) && t.attached:
			attached = append(attached, tool)
		case slices.Contains(tiers.Rare, tool.name) && slices.Contains(t.fetched, tool.name):
			fetched = append(fetched, tool)
		case slices.Contains(tiers.Rare, tool.name):
			index = append(index, tool)
		}
	}
	var defs []factoryd.OperatorTool
	for _, tool := range slices.Concat(core, attached, fetched) {
		defs = append(defs, t.def(tool))
	}
	if len(index) > 0 {
		defs = append(defs, toolSchemaDef(index))
	}
	return defs
}

// def is tool's schema as the turn offers it, marked (needs OK) where the
// human decides it.
func (t *turn) def(tool chatTool) factoryd.OperatorTool {
	if m, ok := prompts.ManualTool("project-agent", t.change()); ok && tool.name == policy.ToolManual {
		return factoryd.OperatorTool{Name: m.Name, Description: m.Description, Parameters: m.Parameters}
	}
	d := tool.def(tool.memberOnly || slices.Contains(t.cfg.Confirm, tool.name))
	if tool.name != "attach_analysis" {
		return d
	}
	if choices := t.heldPlanChoices(); len(choices) > 0 {
		params := d.Parameters.(map[string]any)
		props := maps.Clone(params["properties"].(map[string]any))
		props["recommended"] = map[string]any{"type": "object", "description": "the plan answer the human is asked to take", "required": []string{"answer"},
			"properties": map[string]any{"answer": map[string]any{"type": "string", "enum": choices,
				"description": "a choice of the question you hold, as written; confirm or revise on a confirmation"}}}
		params["properties"] = props
	}
	return d
}

// heldPlanChoices are the answers rung 2 may recommend on the cases this
// turn's wakes hold when each is a plan's question with choices or its
// confirmation, each once; none when a case holds no such list.
func (t *turn) heldPlanChoices() []string {
	var choices []string
	for _, id := range t.wakeCases {
		c, err := t.c.cfg.CaseByID(t.r.Context(), id)
		var add []string
		switch {
		case err != nil:
		case c.Kind == casekinds.CasePlanConfirmation:
			add = []string{plans.DecisionConfirm, factoryd.DecisionRevise}
		case c.Kind == casekinds.CasePlanQuestion:
			add = cardfaces.FactStrings(c, "choices")
		}
		if len(add) == 0 {
			return nil
		}
		for _, a := range add {
			if !slices.Contains(choices, a) {
				choices = append(choices, a)
			}
		}
	}
	return choices
}

// toolSchemaDef is tool_schema with the index of the rare tools not yet
// fetched, one name: about line each.
func toolSchemaDef(index []chatTool) factoryd.OperatorTool {
	lines := []string{"Fetch the full schema of one tool below, then call it."}
	for _, tool := range index {
		lines = append(lines, tool.name+": "+tool.about)
	}
	return factoryd.OperatorTool{Name: ToolSchemaName, Description: strings.Join(lines, "\n"), Parameters: map[string]any{
		"type": "object", "properties": map[string]any{"name": str("the tool's name, as the list gives it")}, "required": []string{"name"}}}
}

// toolSchema answers a tool_schema call: the rare tool's schema as the
// next model call holds it, which the turn's tool list gains.
func (t *turn) toolSchema(args string) string {
	var in struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(args), &in); err != nil {
		return "The arguments are no JSON object of " + ToolSchemaName + "'s parameters."
	}
	tiers := chatTiers()
	if slices.Contains(tiers.Chat, in.Name) || slices.Contains(tiers.Attached, in.Name) && t.attached || slices.Contains(t.fetched, in.Name) {
		return in.Name + " is already in your tool list."
	}
	rare := t.rareOffered()
	if !slices.Contains(rare, in.Name) {
		return fmt.Sprintf("There is no rare tool %s. The rare tools are: %s.", in.Name, strings.Join(rare, ", "))
	}
	tool, _ := t.c.chatTool(in.Name)
	b, err := json.Marshal(t.def(tool))
	if err != nil {
		return "The schema of " + in.Name + " could not be built: " + err.Error()
	}
	t.fetch(in.Name)
	return string(b)
}

// manual answers a manual call: the list of topics for no topic, the
// factory's manual for the topic factory, and else one of the project
// agent's skills, or the refusal that names the topics to read instead.
func (t *turn) manual(topic string) (string, error) {
	switch topic {
	case "":
		return prompts.ManualIndex("project-agent", t.change()), nil
	case prompts.ManualFactory:
		return t.systemText()
	}
	skill, body, ok := prompts.Skill("project-agent", topic, t.change())
	if ok {
		t.skills = append(t.skills, skill)
	}
	return body, nil
}

// rareOffered are the rare tools the turn's human may use, in ChatTools
// order: the ones tool_schema fetches.
func (t *turn) rareOffered() []string {
	var rare []string
	for _, tool := range t.c.chatTools() {
		if slices.Contains(chatTiers().Rare, tool.name) && t.offers(tool.name) && (t.p.Agents != policy.AgentsNone || !slices.Contains(agentTools, tool.name)) {
			rare = append(rare, tool.name)
		}
	}
	return rare
}

// unfetched is true for a rare tool the human may use whose schema the
// thread has not fetched; one they may not use meets its own refusal.
func (t *turn) unfetched(name string) bool {
	return !slices.Contains(t.fetched, name) && slices.Contains(t.rareOffered(), name)
}
