package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// The planner's steps.
const (
	StepPlanSpec     = "planner-spec"
	stepPlanCriteria = "planner-criteria"
	stepPlanCards    = "planner-cards"
	StepPlanReplan   = "planner-replan"
	stepPlanRevert   = "planner-revert"
)

// plannerSteps are the planner's sessions, in the order of the first path.
var plannerSteps = []string{StepPlanSpec, stepPlanCriteria, stepPlanCards, StepPlanReplan, stepPlanRevert}

// plannerTools is the filing tool of each planner step.
var plannerTools = map[string]string{
	StepPlanSpec:     policy.ToolFileSpec,
	stepPlanCriteria: policy.ToolFileCriteria,
	stepPlanCards:    policy.ToolFileCards,
	StepPlanReplan:   policy.ToolFileReplan,
	stepPlanRevert:   policy.ToolFileRevert,
}

// PlanStepsFor are the steps a planning run executes, in order, for the
// plan's newest revision last (nil: none), the pending replan step and
// whether one is pending: the first path files a spec, criteria and cards,
// a round plans its cards on the filed spec, and a replan files the plan
// again; a replan that takes work off main first names the cards that
// come off.
func PlanStepsFor(last *plans.Plan, step plans.ReplanStep, pending bool) []string {
	switch {
	case last == nil:
		return []string{StepPlanSpec, stepPlanCriteria, stepPlanCards}
	case pending && step.Origin == kernel.ReplanRound:
		return []string{stepPlanCards}
	case pending && step.OffMain:
		return []string{stepPlanRevert, StepPlanReplan}
	}
	return []string{StepPlanReplan}
}

// planPath is PlanStepsFor under shape: a shape without an integration
// card holds no criteria, so the criteria step does not run.
func planPath(shape policy.PlanShape, last *plans.Plan, step plans.ReplanStep, pending bool) []string {
	steps := PlanStepsFor(last, step, pending)
	if !shape.Integration {
		steps = slices.DeleteFunc(steps, func(s string) bool { return s == stepPlanCriteria })
	}
	return steps
}

// notOnPath is the refusal of a filing of tool when the run holds no step for it: it names the tools of the run.
func notOnPath(tool string, path []string) []string {
	var names []string
	for _, s := range path {
		if t, ok := plannerTools[s]; ok {
			names = append(names, t)
		}
	}
	return []string{fmt.Sprintf("plan: this run has no step for %s: its tools are %s. File with your step's tool", tool, strings.Join(names, ", "))}
}

// planFragment reads part into the plan's own fields: p holds the fields of the
// answer the part carries, whose keys are the plan's.
func planFragment(part json.RawMessage) (plans.Plan, error) {
	var p plans.Plan
	return p, json.Unmarshal(part, &p)
}

// specBody is the spec a filed answer holds, nil for one that holds none.
func specBody(s answers.SpecBody) *plans.Spec {
	if strings.TrimSpace(s.Outcome) == "" && len(s.Glossary) == 0 && !s.Deploy && len(s.RulesOff) == 0 {
		return nil
	}
	return &plans.Spec{Outcome: s.Outcome, Glossary: s.Glossary, Deploy: s.Deploy, RulesOff: s.RulesOff, RulesOffReason: strings.TrimSpace(s.RulesOffReason)}
}

// The bounds of a spec's rules off: the rules it names and the words of
// its reason.
const (
	rulesOffMost     = 20
	rulesReasonWords = 60
)

// ruleEntry is the name of one structure rule.
var ruleEntry = regexp.MustCompile(`^structure/[a-z0-9-]+$`)

// rulesDoor is what the filing of a spec checks its rules_off against: the
// project's architect setting, the rule an architect's plan must hold off
// ("" for none), and the rules of the rule file on main, or why it holds
// none that can be named.
type rulesDoor struct {
	architect *policy.Architect
	must      string
	rules     []string
	unread    string
}

// rulesOffFindings are the findings on the structure rules spec s of tool
// switches off: the list given, each entry all alone or a rule of the
// rule file on main, a reason with a list, and a project with an
// architect.
func rulesOffFindings(tool string, s answers.SpecBody, door rulesDoor) []string {
	if s.RulesOff == nil {
		return []string{tool + ": spec.rules_off is missing: give the structure rules this plan breaks on purpose, or all, or an empty list for a plan that changes no architecture"}
	}
	var found []string
	named := false
	for _, e := range s.RulesOff {
		switch {
		case e == plans.RulesAll:
		case !ruleEntry.MatchString(e):
			found = append(found, fmt.Sprintf("%s: spec.rules_off: %q is no rule name: name a rule as structure/ and lower-case letters, digits and hyphens, as the check prints it, or give all", tool, e))
		case door.architect == nil:
		case door.unread != "":
			named = true
		case !slices.Contains(door.rules, e):
			found = append(found, fmt.Sprintf("%s: spec.rules_off: %q is no rule of %s on main: name one of %s, or all", tool, e, door.architect.File, strings.Join(door.rules, ", ")))
		}
	}
	if named {
		found = append(found, fmt.Sprintf("%s: spec.rules_off: %s: give an empty list and plan the work within the rules", tool, door.unread))
	}
	if slices.Contains(s.RulesOff, plans.RulesAll) && len(s.RulesOff) > 1 {
		found = append(found, tool+": spec.rules_off holds all beside other rules: give all alone, or the rules alone")
	}
	if door.must != "" && !slices.Contains(s.RulesOff, door.must) && !slices.Contains(s.RulesOff, plans.RulesAll) {
		found = append(found, fmt.Sprintf("%s: spec.rules_off lacks %s, which the architect switched off for this plan: add it", tool, door.must))
	}
	if len(s.RulesOff) == 0 {
		return found
	}
	if n := len(s.RulesOff); n > rulesOffMost {
		found = append(found, fmt.Sprintf("%s: spec.rules_off: %d rules, at most %d: give all", tool, n, rulesOffMost))
	}
	switch n := len(strings.Fields(s.RulesOffReason)); {
	case n == 0:
		found = append(found, tool+": spec.rules_off_reason is missing: say in one sentence why the plan must break the rules")
	case n > rulesReasonWords:
		found = append(found, fmt.Sprintf("%s: spec.rules_off_reason: %d words, at most %d", tool, n, rulesReasonWords))
	}
	if door.architect == nil {
		found = append(found, tool+": spec.rules_off: this project's file has no architect block, so no plan switches structure rules off: give an empty list and plan the work within the rules")
	}
	return found
}

// partDoor decodes part as step's answer and checks it at its own door,
// before the plan is whole: the findings, none when the part is sound.
// The first four steps read nothing of the plan's record; the revert
// reads the cards it may take off main.
func (r *planning) partDoor(step string, part json.RawMessage, shape policy.PlanShape, st replanState, door rulesDoor) []string {
	tool := plannerTools[step]
	switch step {
	case StepPlanSpec:
		var a answers.SpecAnswer
		if found := decodeFiling(tool, part, &a); found != nil {
			return found
		}
		p, err := planFragment(part)
		if err != nil {
			return []string{tool + ": " + err.Error()}
		}
		p.Spec = specBody(a.Spec)
		return slices.Concat(specFindings(p, shape), rulesOffFindings(tool, a.Spec, door), questionFindings(p.Questions), questionBounds(p.Questions))
	case stepPlanCriteria:
		var a answers.CriteriaAnswer
		if found := decodeFiling(tool, part, &a); found != nil {
			return found
		}
		p, err := planFragment(part)
		if err != nil {
			return []string{tool + ": " + err.Error()}
		}
		return slices.Concat(criterionFindings(p.Criteria, shape), PromiseBounds(p.Criteria))
	case stepPlanRevert:
		var a answers.RevertAnswer
		if found := decodeFiling(tool, part, &a); found != nil {
			return found
		}
		return revertFindings(st, a)
	case stepPlanCards:
		var a answers.CardsAnswer
		return decodeFiling(tool, part, &a)
	case StepPlanReplan:
		var a answers.ReplanAnswer
		if found := decodeFiling(tool, part, &a); found != nil {
			return found
		}
		var given map[string]json.RawMessage
		if json.Unmarshal(part, &given) != nil || given["spec"] == nil {
			return nil
		}
		return rulesOffFindings(tool, a.Spec, door)
	}
	return []string{tool + " files no part"}
}

// followUpFindings are the findings on the follow-up work of cards, one
// round's: each names another card of the round and what it does.
func followUpFindings(cards []plans.PlanCard) []string {
	var found []string
	for _, c := range cards {
		for _, f := range c.FollowUps {
			switch {
			case strings.TrimSpace(f.Card) == "":
				found = append(found, fmt.Sprintf("plan: card %s names follow-up work for no card: name the other card of this round that does it, or drop the line", c.Key))
			case f.Card == c.Key:
				found = append(found, fmt.Sprintf("plan: card %s names follow-up work for itself: name the other card of this round that does it, or drop the line", c.Key))
			case !slices.ContainsFunc(cards, func(o plans.PlanCard) bool { return o.Key == f.Card }):
				found = append(found, fmt.Sprintf("plan: card %s names follow-up work for card %s, which this round lacks: add that card or drop the line", c.Key, f.Card))
			case strings.TrimSpace(f.What) == "":
				found = append(found, fmt.Sprintf("plan: card %s names follow-up work for card %s in no words: say what that card does, or drop the line", c.Key, f.Card))
			}
		}
	}
	return found
}

// revertFindings are the findings on the cards a revert names: each key a
// merged card of the plan's record that may come off main, with a reason.
func revertFindings(st replanState, a answers.RevertAnswer) []string {
	old := map[string]kernel.Task{}
	for _, k := range st.old {
		old[fromRef(k)] = k
	}
	var found []string
	seen := map[string]bool{}
	for _, c := range a.Cards {
		if seen[c.Key] {
			found = append(found, fmt.Sprintf("plan: the card %s is named twice", c.Key))
			continue
		}
		seen[c.Key] = true
		if refusal := takeOffRefusal(st, old, c.Key); refusal != "" {
			found = append(found, "plan: "+refusal)
		}
		if strings.TrimSpace(c.Reason) == "" {
			found = append(found, fmt.Sprintf("plan: card %s has no reason: say what breaks if its work stays on main, or leave it out", c.Key))
		}
	}
	return found
}

// rulesDoor is the door of the rules the filing's spec switches off. A
// step that files a spec in a project with an architect reads the rules
// of its rule file on main.
func (r *planning) rulesDoor(ctx context.Context, f planFiling, step string) (rulesDoor, error) {
	_, project, _ := f.v.ProjectOf(f.t.Repository)
	door := rulesDoor{architect: project.Architect, must: ArchitectRuleOf(f.t)}
	if door.architect == nil || step != StepPlanSpec && step != StepPlanReplan {
		return door, nil
	}
	file := door.architect.File
	b, err := r.forgejo.FileAt(ctx, f.repo.Owner, f.repo.Name, kernel.MainBranch, file)
	switch {
	case errors.Is(err, kernel.ErrNotFound):
		door.unread = file + " is not on main, so there is no rule to switch off"
	case err != nil:
		return rulesDoor{}, fmt.Errorf("the rule file %s on main: %w", file, err)
	default:
		if door.rules, err = codehealth.RuleNames(b); err != nil {
			door.unread = fmt.Sprintf("%s on main cannot be read (%v), so no rule can be named", file, err)
		}
	}
	return door, nil
}

// planFiling is what a filing reads of its plan task once: the task, the
// version in force, the plan's record and the steps the run holds.
type planFiling struct {
	t     kernel.Task
	repo  kernel.Repo
	v     policy.Version
	shape policy.PlanShape
	st    replanState
	path  []string
	// architectRules are the rules the architect switched off inside the
	// plan, which each revision keeps
	architectRules []string
}

func (r *planning) readPlanFiling(ctx context.Context, t kernel.Task, repo kernel.Repo) (planFiling, error) {
	f := planFiling{t: t, repo: repo, v: r.cfg.Policy()}
	var err error
	if f.shape, _, err = planShape(f.v, t); err != nil {
		return planFiling{}, err
	}
	tl, err := r.timeline.Objects.Get(ctx, "sessions/"+t.ID+"/timeline.jsonl")
	if err != nil {
		return planFiling{}, fmt.Errorf("the timeline of %s: %w", t.ID, err)
	}
	if f.st, err = r.replanState(ctx, t, tl, 0); err != nil {
		return planFiling{}, err
	}
	step, pending, err := pendingIn(tl, t.ID)
	if err != nil {
		return planFiling{}, err
	}
	f.path = planPath(f.shape, f.st.newest, step, pending)
	f.architectRules = ArchitectRulesOf(tl)
	return f, nil
}

// StepRulesSwitchedOff is the plan root's timeline step of a rule the
// architect switched off inside the plan: the rule belongs to the plan
// from then on.
const StepRulesSwitchedOff = "rules_switched_off"

// ArchitectRulesOf are the rules the architect switched off for the plan
// whose timeline is tl, in order.
func ArchitectRulesOf(tl []byte) []string {
	var out []string
	for line := range bytes.SplitSeq(tl, []byte("\n")) {
		var m struct{ Step, Rule string }
		if json.Unmarshal(line, &m) == nil && m.Step == StepRulesSwitchedOff && m.Rule != "" && !slices.Contains(out, m.Rule) {
			out = append(out, m.Rule)
		}
	}
	return out
}

// withRules is spec s with rules among the rules it switches off: all
// stays alone.
func withRules(s *plans.Spec, rules []string) *plans.Spec {
	if len(rules) == 0 {
		return s
	}
	out := plans.Spec{}
	if s != nil {
		out = *s
	}
	if slices.Contains(out.RulesOff, plans.RulesAll) {
		return &out
	}
	out.RulesOff = slices.Clone(out.RulesOff)
	for _, rule := range rules {
		if !slices.Contains(out.RulesOff, rule) {
			out.RulesOff = append(out.RulesOff, rule)
		}
	}
	return &out
}

// FilePart is the hand-over of a planner step's filing tools: part, the
// answer of step, checked at its own door and kept in the plan draft
// between sessions. The last step of the run's path judges the whole plan
// against the version in force (judgeFiling) and stores it as the task's
// next revision under the draft's row, which the run takes as its answer
// (filed): a draft write that waited for the row sees the revision and is
// refused (HandedIn). A refusal carries every
// finding back into the session and keeps the part with them. A filing of
// a step other than the one the run is at is refused and kept nowhere.
func (r *planning) FilePart(ctx context.Context, taskID, step string, part json.RawMessage) (plans.PlanResult, error) {
	f, _, found, err := r.planGate(ctx, taskID, plannerTools[step], []string{step})
	if err != nil || found != nil {
		return plans.PlanResult{Findings: found}, err
	}
	if step == StepPlanReplan {
		// a field the part leaves out keeps what the held part gave
		if part, err = r.heldPart(ctx, taskID, step, part); err != nil {
			return plans.PlanResult{}, err
		}
	}
	refuse := func(found []string) (plans.PlanResult, error) {
		r.planRefused(ctx, taskID, step, found)
		if err := r.setPart(ctx, taskID, f.st.revision, step, part, found); err != nil {
			no, err := handedIn(plannerTools[step], err)
			return plans.PlanResult{Findings: no}, err
		}
		return plans.PlanResult{Findings: found}, nil
	}
	door, err := r.rulesDoor(ctx, f, step)
	if err != nil {
		return plans.PlanResult{}, err
	}
	if found := r.partDoor(step, part, f.shape, f.st, door); len(found) > 0 {
		return refuse(found)
	}
	if step != f.path[len(f.path)-1] {
		if err := r.setPart(ctx, taskID, f.st.revision, step, part, nil); err != nil {
			no, err := handedIn(plannerTools[step], err)
			return plans.PlanResult{Findings: no}, err
		}
		detail := map[string]any{"step": step}
		r.record(ctx, taskID, kernel.EventPlanPart, detail)
		r.timeline.RecordRow(ctx, taskID, kernel.EventPlanPart, kernel.FactoryDecider, kernel.ViaFactoryd, detail)
		return plans.PlanResult{}, nil
	}
	var p plans.Plan
	var sha string
	n, err := r.store.HandInPlanDraft(ctx, taskID, f.st.revision, func(d PlanDraft) (json.RawMessage, string, error) {
		parts, err := draftParts(d)
		if err != nil {
			return nil, "", err
		}
		parts[step] = part
		if p, err = assemblePlan(f.path, f.st.newest, parts, draftCards(d)); err != nil {
			return nil, "", err
		}
		p.Spec = withRules(p.Spec, f.architectRules)
		var raw json.RawMessage
		p, raw, sha, found, err = r.judgeFiling(ctx, f, p, cardsFound(d))
		return raw, sha, err
	})
	if err != nil {
		no, err := handedIn(plannerTools[step], err)
		return plans.PlanResult{Findings: no}, err
	}
	if len(found) > 0 {
		return refuse(found)
	}
	return r.filed(ctx, f, p, n, sha)
}

// planRefused is the row of a plan factoryd refused at step, with its
// findings: a planner step's hand-in, or the filing of a stored
// revision's cards (stepFiling).
func (r *planning) planRefused(ctx context.Context, taskID, step string, findings []string) {
	r.timeline.RecordRow(ctx, taskID, kernel.EventPlanRefused, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"step": step, "findings": findings})
}

// handedIn is err of a draft write by a call of tool: the refusal a
// *HandedIn names, a hand-in that stored the plan while the call waited
// for the draft, or err itself.
func handedIn(tool string, err error) ([]string, error) {
	var h *HandedIn
	if !errors.As(err, &h) {
		return nil, err
	}
	return handedInFindings(tool, h.Revision), nil
}

// handedInFindings refuse a call of tool on a plan handed in as revision.
func handedInFindings(tool string, revision int) []string {
	return []string{fmt.Sprintf("%s: the plan is handed in as revision %d, this session's answer: a change to it is a replan. End the session", tool, revision)}
}

// planGate reads what a call of tool on task taskID's plan reads first:
// the filing, and the step the run is at, one of steps, the steps the
// tool serves. found refuses the call: the task is not running on the plan
// track, the run's path holds none of steps, the plan has a revision whose
// draft no run started (StartPlanDraft), as after its hand-in, or the run
// is at another step.
func (r *planning) planGate(ctx context.Context, taskID, tool string, steps []string) (f planFiling, at string, found []string, err error) {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return planFiling{}, "", nil, err
	}
	switch {
	case t.Status != "running":
		return planFiling{}, "", []string{"plan: the task is " + t.Status + ", not running"}, nil
	case t.Track != policy.TrackPlan:
		return planFiling{}, "", []string{"plan: the task is not on the plan track"}, nil
	}
	if f, err = r.readPlanFiling(ctx, t, repo); err != nil {
		return planFiling{}, "", nil, err
	}
	if !slices.ContainsFunc(f.path, func(s string) bool { return slices.Contains(steps, s) }) {
		return planFiling{}, "", notOnPath(tool, f.path), nil
	}
	draft, err := r.planDraftState(ctx, taskID, f.path)
	if err != nil {
		return planFiling{}, "", nil, err
	}
	if f.st.newest != nil && draft.d.Base != f.st.revision {
		return planFiling{}, "", handedInFindings(tool, f.st.revision), nil
	}
	if at = draft.at(f.path); !slices.Contains(steps, at) {
		return planFiling{}, "", []string{fmt.Sprintf("%s: the run is at its %s step: file it with %s", tool, strings.TrimPrefix(at, "planner-"), plannerTools[at])}, nil
	}
	return f, at, nil, nil
}

// assemblePlan is the plan the parts of a run's path make, as the planner
// files it, with cards, the cards the draft holds: a first path's spec,
// criteria and cards; a round's cards on the spec and criteria of newest,
// the newest revision; and a replan of newest that changes what its part
// gives, with the cards a revert names.
func assemblePlan(path []string, newest *plans.Plan, parts map[string]json.RawMessage, cards []plans.PlanCard) (plans.Plan, error) {
	var p plans.Plan
	if newest != nil {
		p = *newest
		p.Questions, p.TakeOffMain, p.TakeOffReasons = nil, nil, nil
		if slices.Contains(path, stepPlanCards) {
			p.Outline = nil
		}
	}
	p.Cards = cards
	for _, step := range path {
		raw, ok := parts[step]
		if !ok {
			continue
		}
		frag, err := planFragment(raw)
		if err != nil {
			return plans.Plan{}, fmt.Errorf("the %s part: %w", step, err)
		}
		switch step {
		case StepPlanSpec:
			var a answers.SpecAnswer
			if err := json.Unmarshal(raw, &a); err != nil {
				return plans.Plan{}, err
			}
			p.Spec, p.Summary = specBody(a.Spec), a.Summary
			p.Questions = append(p.Questions, frag.Questions...)
		case stepPlanCriteria:
			p.Criteria = frag.Criteria
		case stepPlanCards:
			p.Outline = frag.Outline
			p.Questions = append(p.Questions, frag.Questions...)
		case StepPlanReplan:
			var a answers.ReplanAnswer
			var given map[string]json.RawMessage
			if err := json.Unmarshal(raw, &a); err != nil {
				return plans.Plan{}, err
			}
			if err := json.Unmarshal(raw, &given); err != nil {
				return plans.Plan{}, err
			}
			if given["spec"] != nil {
				p.Spec = specBody(a.Spec)
			}
			if given["summary"] != nil {
				p.Summary = a.Summary
			}
			if given["outline"] != nil {
				p.Outline = frag.Outline
			}
			if given["criteria"] != nil {
				p.Criteria = frag.Criteria
			}
			p.Questions = frag.Questions
		case stepPlanRevert:
			var a answers.RevertAnswer
			if err := json.Unmarshal(raw, &a); err != nil {
				return plans.Plan{}, err
			}
			for _, c := range a.Cards {
				p.TakeOffMain = append(p.TakeOffMain, c.Key)
				if p.TakeOffReasons == nil {
					p.TakeOffReasons = map[string]string{}
				}
				p.TakeOffReasons[c.Key] = c.Reason
			}
		}
	}
	return p, nil
}

// heldParts are the parts task taskID's plan draft holds, by step: the draft
// object's keys.
func (r *planning) heldParts(ctx context.Context, taskID string) (map[string]json.RawMessage, error) {
	d, _, err := r.store.PlanDraft(ctx, taskID)
	if err != nil {
		return nil, err
	}
	return draftParts(d)
}

// draftParts are the parts draft d holds, by step.
func draftParts(d PlanDraft) (map[string]json.RawMessage, error) {
	parts := map[string]json.RawMessage{}
	if len(d.Plan) == 0 {
		return parts, nil
	}
	if err := json.Unmarshal(d.Plan, &parts); err != nil {
		return nil, fmt.Errorf("the plan draft is no object: %w", err)
	}
	return parts, nil
}

// setPart keeps part as the draft's part of step, beside the parts it
// holds, with findings: the ones the part was refused for, none
// for a sound part. A sound revert takes the cards it names off main, so
// they leave the draft.
func (r *planning) setPart(ctx context.Context, taskID string, base int, step string, part json.RawMessage, findings []string) error {
	return r.store.EditPlanDraft(ctx, taskID, base, func(d *PlanDraft) (bool, error) {
		parts, err := draftParts(*d)
		if err != nil {
			return false, err
		}
		parts[step] = part
		d.Plan, err = json.Marshal(parts)
		d.Findings = findings
		if off := revertKeys(*d); step == stepPlanRevert && len(findings) == 0 {
			d.Items = slices.DeleteFunc(d.Items, func(it DraftItem) bool { return it.Kind == draftCard && slices.Contains(off, it.ID) })
		}
		return true, err
	})
}

// heldPart is part, the replan step's filing, over the part task taskID's
// draft holds of it: each key part gives replaces the held one, and the
// held keys it leaves out stay. A held part that does not decode as the
// step's answer is replaced whole, so a refused key never sticks; a part
// that is no object stays as it is, for the door to refuse.
func (r *planning) heldPart(ctx context.Context, taskID, step string, part json.RawMessage) (json.RawMessage, error) {
	parts, err := r.heldParts(ctx, taskID)
	if err != nil {
		return nil, err
	}
	held, given := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	raw, ok := parts[step]
	if !ok || decodeFiling(plannerTools[step], raw, &answers.ReplanAnswer{}) != nil || json.Unmarshal(raw, &held) != nil || json.Unmarshal(part, &given) != nil {
		return part, nil
	}
	maps.Copy(held, given)
	return json.Marshal(held)
}

// planDraftState is what task taskID's draft tells a run over path: the
// steps whose part it holds, and the step it was refused at, the last held
// step of path while the draft holds findings, "" for none.
type planDraftState struct {
	d       PlanDraft
	held    map[string]bool
	refused string
}

func (r *planning) planDraftState(ctx context.Context, taskID string, path []string) (planDraftState, error) {
	d, _, err := r.store.PlanDraft(ctx, taskID)
	if err != nil {
		return planDraftState{}, err
	}
	parts, err := r.heldParts(ctx, taskID)
	if err != nil {
		return planDraftState{}, err
	}
	s := planDraftState{d: d, held: map[string]bool{}}
	for _, step := range path {
		if _, ok := parts[step]; ok {
			s.held[step] = true
			if len(d.Findings) > 0 {
				s.refused = step
			}
		}
	}
	return s, nil
}

// runs tells whether a run over path runs its step i: the last always, an
// earlier one when the draft holds no part of it or its part was refused.
func (s planDraftState) runs(path []string, i int) bool {
	return i == len(path)-1 || !s.held[path[i]] || s.refused == path[i]
}

// at is the planner step a run over path is at: the first one it runs.
func (s planDraftState) at(path []string) string {
	for i, step := range path {
		if s.runs(path, i) {
			return step
		}
	}
	return ""
}

// earlierParts are the parts of the steps before step on the first path,
// as the planner of step reads them: what the spec and the criteria
// say, "" when step has none before it.
func (r *planning) earlierParts(ctx context.Context, taskID, step string) (string, error) {
	var before []string
	switch step {
	case stepPlanCriteria:
		before = []string{StepPlanSpec}
	case stepPlanCards:
		before = []string{StepPlanSpec, stepPlanCriteria}
	}
	parts, err := r.heldParts(ctx, taskID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, s := range before {
		if raw, ok := parts[s]; ok {
			fmt.Fprintf(&b, "What the %s step filed:\n```json\n%s\n```\n\n", strings.TrimPrefix(s, "planner-"), raw)
		}
	}
	return strings.TrimSpace(b.String()), nil
}
