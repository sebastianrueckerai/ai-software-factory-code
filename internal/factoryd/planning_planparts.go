package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
// a stage turn adds the stage's criteria and cuts its cards, and a replan
// files the plan again; a replan that takes work off main first names the
// cards that come off.
func PlanStepsFor(last *plans.Plan, step plans.ReplanStep, pending bool) []string {
	switch {
	case last == nil:
		return []string{StepPlanSpec, stepPlanCriteria, stepPlanCards}
	case pending && step.Origin == kernel.ReplanStage:
		return []string{stepPlanCriteria, stepPlanCards}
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
// switches off, a list it gives: each entry all alone or a rule of the
// rule file on main, a reason with a list, and a project with an
// architect.
func rulesOffFindings(tool string, s answers.SpecBody, door rulesDoor) []string {
	var found []string
	named := false
	for _, e := range s.RulesOff {
		switch {
		case e == plans.RulesAll:
		case !ruleEntry.MatchString(e):
			found = append(found, fmt.Sprintf("%s: rules_off: %q is no rule name: name a rule as structure/ and lower-case letters, digits and hyphens, as the check prints it, or give all", tool, e))
		case door.architect == nil:
		case door.unread != "":
			named = true
		case !slices.Contains(door.rules, e):
			found = append(found, fmt.Sprintf("%s: rules_off: %q is no rule of %s on main: name one of %s, or all", tool, e, door.architect.File, strings.Join(door.rules, ", ")))
		}
	}
	if named {
		found = append(found, fmt.Sprintf("%s: rules_off: %s: give an empty list and plan the work within the rules", tool, door.unread))
	}
	if slices.Contains(s.RulesOff, plans.RulesAll) && len(s.RulesOff) > 1 {
		found = append(found, tool+": rules_off holds all beside other rules: give all alone, or the rules alone")
	}
	if door.must != "" && !slices.Contains(s.RulesOff, door.must) && !slices.Contains(s.RulesOff, plans.RulesAll) {
		found = append(found, fmt.Sprintf("%s: rules_off lacks %s, which the architect switched off for this plan: add it", tool, door.must))
	}
	if len(s.RulesOff) == 0 {
		return found
	}
	if n := len(s.RulesOff); n > rulesOffMost {
		found = append(found, fmt.Sprintf("%s: rules_off: %d rules, at most %d: give all", tool, n, rulesOffMost))
	}
	switch n := len(strings.Fields(s.RulesOffReason)); {
	case n == 0:
		found = append(found, tool+": rules_off_reason is missing: say in one sentence why the plan must break the rules")
	case n > rulesReasonWords:
		found = append(found, fmt.Sprintf("%s: rules_off_reason: %d words, at most %d", tool, n, rulesReasonWords))
	}
	if door.architect == nil {
		found = append(found, tool+": rules_off: this project's file has no architect block, so no plan switches structure rules off: give an empty list and plan the work within the rules")
	}
	return found
}

// followUpFindings are the findings on the follow-up work of cards, one
// stage's: each names another card of the stage and what it does.
func followUpFindings(cards []plans.PlanCard) []string {
	var found []string
	for _, c := range cards {
		for _, f := range c.FollowUps {
			switch {
			case strings.TrimSpace(f.Card) == "":
				found = append(found, fmt.Sprintf("plan: card %s names follow-up work for no card: %s it with the other card of this stage that does it, or without the line", c.Key, policy.ToolPutCard))
			case f.Card == c.Key:
				found = append(found, fmt.Sprintf("plan: card %s names follow-up work for itself: %s it with the other card of this stage that does it, or without the line", c.Key, policy.ToolPutCard))
			case !slices.ContainsFunc(cards, func(o plans.PlanCard) bool { return o.Key == f.Card }):
				found = append(found, fmt.Sprintf("plan: card %s names follow-up work for card %s, which this stage lacks: %s that card, or %s %s without the line", c.Key, f.Card, policy.ToolPutCard, policy.ToolPutCard, c.Key))
			case strings.TrimSpace(f.What) == "":
				found = append(found, fmt.Sprintf("plan: card %s names follow-up work for card %s in no words: %s it with what that card does, or without the line", c.Key, f.Card, policy.ToolPutCard))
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
	var found, keys []string
	for _, c := range a.Cards {
		keys = append(keys, c.Key)
	}
	seen := map[string]bool{}
	for _, c := range a.Cards {
		if seen[c.Key] {
			found = append(found, fmt.Sprintf("plan: the card %s is named twice", c.Key))
			continue
		}
		seen[c.Key] = true
		if refusal := takeOffRefusal(st, old, c.Key, keys); refusal != "" {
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
	// back is the revision the draft went back to, and backPlan its plan,
	// when a human undid the change of the newest revision (undoneTo); 0
	// for none
	back     int
	backPlan *plans.Plan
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
	if f.st.newest != nil {
		if f.back, f.backPlan, err = r.undoneTo(ctx, t.ID, f.st.revision); err != nil {
			return planFiling{}, err
		}
	}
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

// FilePart is the hand-in of a planner step: part, the hand-in's own
// arguments of step, on the draft the run's draft tools stored. A step
// before the last of the run's path judges its items and part
// (stepFindings, revertFindings) and is handed in on the draft. The last
// step judges the whole plan against the version in force (judgeFiling)
// and stores it as the task's next revision under the draft's row, which
// the run takes as its answer (filed): a draft write that waited for the
// row sees the revision and is refused (HandedIn). A refusal carries
// every finding back into the session and keeps them on the draft, whose
// items stay as they are. A filing of a step other than the one the run
// is at is refused and kept nowhere.
func (r *planning) FilePart(ctx context.Context, taskID, step string, part json.RawMessage) (plans.PlanResult, error) {
	tool := plannerTools[step]
	f, _, found, err := r.planGate(ctx, taskID, tool, []string{step})
	if err != nil || found != nil {
		return plans.PlanResult{Findings: found, Gated: true}, err
	}
	refuse := func(found []string) (plans.PlanResult, error) {
		r.planRefused(ctx, taskID, step, found)
		if err := r.store.EditPlanDraft(ctx, taskID, f.st.revision, func(d *PlanDraft) (bool, error) {
			d.Findings = found
			return true, nil
		}); err != nil {
			no, err := handedIn(tool, err)
			return plans.PlanResult{Findings: no}, err
		}
		return plans.PlanResult{Findings: found}, nil
	}
	if found := decodeFiling(tool, part, answerOf(step)); found != nil {
		return refuse(found)
	}
	if step != f.path[len(f.path)-1] {
		if err := r.store.EditPlanDraft(ctx, taskID, f.st.revision, func(d *PlanDraft) (bool, error) {
			found, err = handStep(f, step, d, part)
			return err == nil, err
		}); err != nil {
			no, err := handedIn(tool, err)
			return plans.PlanResult{Findings: no}, err
		}
		if len(found) > 0 {
			r.planRefused(ctx, taskID, step, found)
			return plans.PlanResult{Findings: found}, nil
		}
		detail := map[string]any{"step": step}
		r.record(ctx, taskID, kernel.EventPlanPart, detail)
		r.timeline.RecordRow(ctx, taskID, kernel.EventPlanPart, kernel.FactoryDecider, kernel.ViaFactoryd, detail)
		return plans.PlanResult{}, nil
	}
	var p plans.Plan
	var sha string
	n, err := r.store.HandInPlanDraft(ctx, taskID, f.st.revision, func(d PlanDraft) (json.RawMessage, string, error) {
		var err error
		if p, err = draftPlan(f, d, part); err != nil {
			return nil, "", err
		}
		var raw json.RawMessage
		p, raw, sha, found, err = r.judgeFiling(ctx, f, p, draftFound(d))
		return raw, sha, err
	})
	if err != nil {
		no, err := handedIn(tool, err)
		return plans.PlanResult{Findings: no}, err
	}
	if len(found) > 0 {
		return refuse(found)
	}
	return r.filed(ctx, f, p, n, sha)
}

// answerOf is a new answer of step's hand-in, to decode its part into.
func answerOf(step string) any {
	switch step {
	case StepPlanSpec:
		return &answers.SpecAnswer{}
	case stepPlanCriteria:
		return &answers.CriteriaAnswer{}
	case stepPlanCards:
		return &answers.CardsAnswer{}
	case StepPlanReplan:
		return &answers.ReplanAnswer{}
	}
	return &answers.RevertAnswer{}
}

// handStep hands step, a step before the last of plan f's run, in on
// draft d with part, its hand-in's arguments: the findings that refuse
// it, kept on d, or none, and d names the step handed in. The spec's
// hand-in keeps its questions on the spec, and a revert's its cards,
// which leave the draft's cards.
func handStep(f planFiling, step string, d *PlanDraft, part json.RawMessage) ([]string, error) {
	var a struct {
		Questions []plans.PlanQuestion `json:"questions"`
		Cards     []answers.Revert     `json:"cards"`
	}
	if err := json.Unmarshal(part, &a); err != nil {
		return nil, err
	}
	var found []string
	if step == stepPlanRevert {
		found = revertFindings(f.st, answers.RevertAnswer{Cards: a.Cards})
	} else {
		p, err := draftPlan(f, *d, nil)
		if err != nil {
			return nil, err
		}
		_, found = stepFindings(f, step, *d, p, a.Questions)
	}
	if d.Findings = found; len(found) > 0 {
		return found, nil
	}
	switch step {
	case StepPlanSpec:
		i := itemIndex(*d, draftSpec, draftSpec)
		s, _ := draftSpecOf(*d)
		s.Questions = a.Questions
		body, err := json.Marshal(s)
		if err != nil {
			return nil, err
		}
		d.Items[i].Body = body
	case stepPlanRevert:
		d.TakeOff = a.Cards
		off := revertKeys(*d)
		d.Items = slices.DeleteFunc(d.Items, func(it DraftItem) bool {
			return (it.Kind == draftCard || it.Kind == draftBrief) && slices.Contains(off, it.ID)
		})
	}
	d.Handed = append(d.Handed, step)
	return nil, nil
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
	return []string{fmt.Sprintf("%s: the plan is filed as revision %d, this session's answer: a change to it is a replan. End the session", tool, revision)}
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
		return planFiling{}, "", []string{"plan: the task is " + t.Status + ", not running: end the session"}, nil
	case t.Track != policy.TrackPlan:
		return planFiling{}, "", []string{"plan: the task is not on the plan track"}, nil
	}
	// the draft before the filing: a hand-in stores its revision and drops
	// the draft in one statement, so a draft read first is never newer
	// than the filing read beside it
	draft, err := r.planDraftState(ctx, taskID)
	if err != nil {
		return planFiling{}, "", nil, err
	}
	if f, err = r.readPlanFiling(ctx, t, repo); err != nil {
		return planFiling{}, "", nil, err
	}
	if !slices.ContainsFunc(f.path, func(s string) bool { return slices.Contains(steps, s) }) {
		return planFiling{}, "", notOnPath(tool, f.path), nil
	}
	if f.st.newest != nil && draft.d.Base != f.st.revision {
		return planFiling{}, "", handedInFindings(tool, f.st.revision), nil
	}
	if at = draft.at(f.path); !slices.Contains(steps, at) {
		return planFiling{}, "", []string{fmt.Sprintf("%s: the run is at its %s step, which this tool does not serve: use that step's tools, and file with %s", tool, strings.TrimPrefix(at, "planner-"), plannerTools[at])}, nil
	}
	return f, at, nil, nil
}

// assemblePlan is the plan draft d makes on a run's path, with part, the
// hand-in's own arguments of its last step (nil for none): a first
// path's spec, stages, criteria and cards; and a replan of newest, the
// newest revision, which the draft copies, with the cards a revert names.
// The last step's part gives its questions.
func assemblePlan(path []string, newest *plans.Plan, d PlanDraft, part json.RawMessage) (plans.Plan, error) {
	var p plans.Plan
	if newest != nil {
		p = *newest
		p.Questions, p.TakeOffMain, p.TakeOffReasons, p.NotDone = nil, nil, nil, ""
	}
	if s, ok := draftSpecOf(d); ok {
		p.Spec, p.Summary, p.OrderWhy = specBody(s.SpecBody), s.Summary, s.OrderWhy
		p.Questions = append(p.Questions, s.Questions...)
	}
	p.Stages, p.Criteria, p.Cards = draftStages(d), draftCriteria(d), draftCards(d)
	for _, c := range d.TakeOff {
		p.TakeOffMain = append(p.TakeOffMain, c.Key)
		if p.TakeOffReasons == nil {
			p.TakeOffReasons = map[string]string{}
		}
		p.TakeOffReasons[c.Key] = c.Reason
	}
	if len(part) == 0 {
		return p, nil
	}
	var a struct {
		Questions []plans.PlanQuestion `json:"questions"`
		NotDone   string               `json:"not_done"`
	}
	if err := json.Unmarshal(part, &a); err != nil {
		return plans.Plan{}, fmt.Errorf("the %s part: %w", path[len(path)-1], err)
	}
	p.Questions = append(p.Questions, a.Questions...)
	p.NotDone = SingleSpaced(a.NotDone)
	return p, nil
}

// planDraftState is what task taskID's draft tells a run: the steps of
// its path whose hand-in passed.
type planDraftState struct {
	d PlanDraft
}

func (r *planning) planDraftState(ctx context.Context, taskID string) (planDraftState, error) {
	d, _, err := r.store.PlanDraft(ctx, taskID)
	return planDraftState{d: d}, err
}

// runs tells whether a run over path runs its step i: the last always,
// an earlier one unless its hand-in passed.
func (s planDraftState) runs(path []string, i int) bool {
	return i == len(path)-1 || !slices.Contains(s.d.Handed, path[i])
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
