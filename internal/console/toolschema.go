package console

import (
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/messenger"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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

// planQuestionStep is the profile of a case's wake on a plan's question or
// confirmation: the reads of the plan, its card and the planner's
// sessions, and the two ends of the case.
const planQuestionStep = "plan-question"

// step is the profile the turn runs: the read of a wake's text in its
// read on premium, a plan question's wake, else the project agent's.
func (t *turn) step() string {
	if _, read := t.reader(); read == 2 {
		return readStep
	}
	if t.planWake() {
		return planQuestionStep
	}
	return "project-agent"
}

// planWake says the turn is a case's wake whose every case is a plan's
// question or confirmation.
func (t *turn) planWake() bool {
	if !t.a.caseWake() || len(t.wakeCases) == 0 {
		return false
	}
	for _, id := range t.wakeCases {
		k, err := t.c.cfg.CaseByID(t.r.Context(), id)
		if err != nil || k.Kind != casekinds.CasePlanQuestion && k.Kind != casekinds.CasePlanConfirmation {
			return false
		}
	}
	return true
}

// stepTools are the core tools of the turn's profile.
func (t *turn) stepTools() []string {
	p, _ := prompts.ProfileOf(t.step(), policy.StepChange{})
	return p.Tools.Chat
}

// handUpTool hands the case a wake holds to a human: it runs only in a turn
// that holds one (holdsCase), where attach_analysis does not. Both stand in
// the project agent's list, so a thread's turns send one tool list.
const handUpTool = "hand_up"

// endTools are the tools of a case wake's last call: the case's two ends.
var endTools = []string{"answer", handUpTool}

// holdsCase says the turn is a case's wake (actor.caseWake): its door to a
// human is hand_up, and attach_analysis is refused in it.
func (t *turn) holdsCase() bool { return t.a.caseWake() }

// wrongDoor says tool name is the other turn's door to a human: hand_up in
// a turn that holds no case, attach_analysis in one that holds one.
func (t *turn) wrongDoor(name string) bool {
	return name == handUpTool && !t.holdsCase() || name == "attach_analysis" && t.holdsCase()
}

// stepRefusal refuses tool name in a turn whose profile or last call does
// not hold it, with what ends the turn; "" lets the call on.
func (t *turn) stepRefusal(name string) string {
	switch {
	case t.ending && !slices.Contains(endTools, name):
		ids := textutil.AndList(int64Strings(t.heldCases()))
		return fmt.Sprintf("Refused: this is the turn's last call, and it may only end case %s: `answer` as the wake says, or `hand_up` with its `case_id`, what you found and the recommended answer.", ids)
	case name == handUpTool && t.wrongDoor(name):
		return "Refused: `hand_up` hands up the case a wake holds, and this turn holds none: record what you found beside a card's ask with `attach_analysis`."
	case t.wrongDoor(name):
		return fmt.Sprintf("Refused: this turn holds case %s, and `attach_analysis` moves no case: hand it to a human with `hand_up`, or decide it with `answer`, your reasons in its text.",
			textutil.AndList(int64Strings(t.wakeCases)))
	case t.ending || name == "read_reply" || slices.Contains(t.stepTools(), name):
		return ""
	}
	switch t.step() {
	case readStep:
		id, _ := t.reader()
		return fmt.Sprintf("Refused: this read passes, rewrites or drops the text, and `%s` is none of its tools: end it with `read_reply` and `case_id` %d. "+
			"A decision on a card or another case is made in that case's own turn.", name, id)
	case planQuestionStep:
		ids := textutil.AndList(int64Strings(t.wakeCases))
		return fmt.Sprintf("Refused: this turn decides case %s, a plan's question, and `%s` is none of its tools: it reads the plan, its card and the planner's sessions. "+
			"End the case with `answer` on the plan's revision, or hand it up with `hand_up`, its `case_id` and the recommended answer.", ids, name)
	}
	return ""
}

// int64Strings are ids as decimal strings, in order.
func int64Strings(ids []int64) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = strconv.FormatInt(id, 10)
	}
	return out
}

// tier is the tier of tool name in the turn's request: tool_schema
// stands in every request beside the core tools.
func (t *turn) tier(name string) string {
	tiers := t.tiers()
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
	tiers := t.tiers()
	var core, attached, fetched, index []chatTool
	for _, tool := range t.c.chatTools() {
		if tool.name == "read_reply" && !t.ending {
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

// tiers are the tool tiers of the turn's profile; a last call's core is
// the case's two ends alone.
func (t *turn) tiers() prompts.Tools {
	if t.ending {
		return prompts.Tools{Chat: endTools}
	}
	p, _ := prompts.ProfileOf(t.step(), policy.StepChange{})
	return p.Tools
}

// def is tool's schema as the turn offers it, marked (needs OK) where the
// human decides it.
func (t *turn) def(tool chatTool) factoryd.OperatorTool {
	if m, ok := prompts.ManualTool("project-agent", t.change()); ok && tool.name == policy.ToolManual {
		return factoryd.OperatorTool{Name: m.Name, Description: m.Description, Parameters: m.Parameters}
	}
	d := tool.def(tool.memberOnly || slices.Contains(t.cfg.Confirm, tool.name))
	if tool.name == "answer" && t.step() == planQuestionStep {
		return planAnswerDef(d)
	}
	if tool.name == "answer" {
		if choices, only := t.heldCardChoices(); only {
			return choiceAnswerDef(d, choices)
		}
	}
	if tool.name != handUpTool {
		return d
	}
	if t.a.level == policy.AutonomyFullAuto {
		params := d.Parameters.(map[string]any)
		props := maps.Clone(params["properties"].(map[string]any))
		props["reason"] = map[string]any{"type": "string", "enum": factoryd.HandUpReasons, "description": factoryd.HandUpReasonMeanings()}
		params["properties"] = props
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

// planAnswerKeys are the answer tool's parameters a plan question's wake
// offers: the plan's own, no case's action.
var planAnswerKeys = []string{"task_id", "revision", "answers", "question", "decision", "holdout", "text"}

// planAnswerDef is answer's schema d in a plan question's wake:
// planAnswerKeys alone, and the reasons of a decision in text.
func planAnswerDef(d factoryd.OperatorTool) factoryd.OperatorTool {
	params := maps.Clone(d.Parameters.(map[string]any))
	props := maps.Clone(params["properties"].(map[string]any))
	maps.DeleteFunc(props, func(k string, _ any) bool { return !slices.Contains(planAnswerKeys, k) })
	props["decision"] = map[string]any{"type": "string", "enum": []string{plans.DecisionConfirm, factoryd.DecisionRevise, factoryd.DecisionKeep, factoryd.DecisionDrop},
		"description": "confirm or revise the revision's confirmation, with no question; keep or drop the extra promise holdout names"}
	props["text"] = str("your answer; with a decision, your reason")
	params["properties"] = props
	d.Parameters = params
	d.Description = "Answer the open questions of a plan's revision, keep or drop its extra promises, or confirm it."
	return d
}

// choiceAnswerKeys are the answer tool's parameters a human card's wake
// offers: its question's choice and the note, no case's action.
var choiceAnswerKeys = []string{"task_id", "case_id", "choice", "text"}

// needsText says choice c of a case needs the project agent's words: the two of
// an alert's case alone, and the hand-over.
func needsText(c string) bool {
	answer, _ := cases.ChoiceTarget(c)
	return answer == cases.AnswerGo || answer == cases.AnswerSame || answer == cases.AnswerWait
}

// choiceAnswerDef is answer's schema d in a wake that holds human cards'
// questions alone: choiceAnswerKeys, choice one of choices. With none for
// rung 2 it says that hand_up ends the case.
func choiceAnswerDef(d factoryd.OperatorTool, choices []string) factoryd.OperatorTool {
	params := maps.Clone(d.Parameters.(map[string]any))
	props := maps.Clone(params["properties"].(map[string]any))
	maps.DeleteFunc(props, func(k string, _ any) bool { return !slices.Contains(choiceAnswerKeys, k) })
	props["choice"] = map[string]any{"type": "string", "enum": choices, "description": "the value of the choice you take"}
	if slices.ContainsFunc(choices, func(c string) bool { answer, _ := cases.ChoiceTarget(c); return answer == cases.AnswerGo }) {
		props["files"] = answerFilesParam()
	}
	required := []string{"task_id", "case_id", "choice"}
	if slices.ContainsFunc(choices, needsText) {
		required = append(required, "text")
	}
	d.Description = "Answer the question of a human card's case with one of its choices and your note."
	if len(choices) == 0 {
		props["choice"] = str("Leave this out. Only a human can take a choice here.")
		required = required[:2]
		d.Description = "Only a human can take the choices of the cases you hold, and the human needs your recommendation with its reason. Call `" + handUpTool + "` for each case, with its `case_id`. In `found`, say what you learned. In `recommendation`, say what you recommend and why. If you recommend one of the choices, give its value in `recommended.answer`."
	}
	props["text"] = str("your note beside the choice: what you found")
	params["properties"], params["required"] = props, required
	d.Parameters = params
	return d
}

// heldCardChoices are the values of the choices rung 2 may take on the
// human cards' questions this turn's wakes hold, each once; only is whether
// the wakes hold such questions alone, so that answer takes no action.
func (t *turn) heldCardChoices() (choices []string, only bool) {
	for _, id := range t.wakeCases {
		held, ok := t.caseChoices(id)
		if !ok || !held.asks {
			return nil, false
		}
		for _, value := range held.takes {
			if !slices.Contains(choices, value) {
				choices = append(choices, value)
			}
		}
	}
	return choices, len(t.wakeCases) > 0
}

// cardChoices are the values rung 2 may take on a case; asks is whether the
// case is a human card's question with choices.
type cardChoices struct {
	takes []string
	asks  bool
}

// caseChoices are case id's choices, read once a turn; false when they
// could not be read.
func (t *turn) caseChoices(id int64) (cardChoices, bool) {
	if held, ok := t.choices.Load(id); ok {
		return held.(cardChoices), true
	}
	takes, humans, err := t.c.cfg.RungTwoChoices(t.r.Context(), id)
	if err != nil {
		log.Printf("console: the choices of case %d: %v", id, err)
		return cardChoices{}, false
	}
	held := cardChoices{asks: len(takes)+len(humans) > 0}
	for _, o := range takes {
		held.takes = append(held.takes, o.Value)
	}
	t.choices.Store(id, held)
	return held, true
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
// request does not carry (offered) and the thread has not fetched; one
// they may not use meets its own refusal.
func (t *turn) unfetched(name string) bool {
	return !slices.Contains(t.tiers().Chat, name) && !slices.Contains(t.fetched, name) && slices.Contains(t.rareOffered(), name)
}
