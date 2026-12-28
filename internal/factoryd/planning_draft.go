package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// The kinds of a plan draft's items: its one spec, its stages, its
// criteria, its cards' rows and their briefs, each brief by its card's
// key.
const (
	draftSpec      = "spec"
	draftStage     = "stage"
	draftCriterion = "criterion"
	draftCard      = "card"
	draftBrief     = "brief"
)

// draftSteps are the planner steps each draft tool serves.
var draftSteps = map[string][]string{
	policy.ToolPutSpec:      {StepPlanSpec, StepPlanReplan},
	policy.ToolPutStage:     {StepPlanSpec, stepPlanCriteria, StepPlanReplan},
	policy.ToolPutCriterion: {stepPlanCriteria, StepPlanReplan},
	policy.ToolPutCard:      {stepPlanCards, StepPlanReplan},
	policy.ToolWriteBrief:   {stepPlanCards, StepPlanReplan},
	policy.ToolEditBrief:    {stepPlanCards, StepPlanReplan},
	policy.ToolPlanList:     {StepPlanSpec, stepPlanCriteria, stepPlanCards, StepPlanReplan},
	policy.ToolPlanRead:     {StepPlanSpec, stepPlanCriteria, stepPlanCards, StepPlanReplan},
	policy.ToolPlanDrop:     {StepPlanSpec, stepPlanCriteria, stepPlanCards, StepPlanReplan},
}

// putTools are the tools that store each kind of item: a step drops the
// kinds it puts.
var putTools = map[string]string{draftSpec: policy.ToolPutSpec, draftStage: policy.ToolPutStage, draftCriterion: policy.ToolPutCriterion, draftCard: policy.ToolPutCard}

// specItem is the body of a draft's spec item: the spec's fields and the
// summary put_spec stores, and the questions its step's hand-in gave.
type specItem struct {
	answers.SpecPut
	Questions []plans.PlanQuestion `json:"questions,omitempty"`
}

// briefItem is the body of a draft's brief item: a card's brief, and
// whether it stored unchecked on its writer's last try.
type briefItem struct {
	Text      string `json:"text"`
	Unchecked bool   `json:"unchecked,omitempty"`
}

// The states of a card row of the draft, from the plan's record: a
// drafted card is free, an in-work card keeps its entry, and a done card
// is merged and on main and stays as it is.
const (
	rowDrafted = "drafted"
	rowInWork  = "in work"
	rowDone    = "done"
)

// recordCard is the last of the plan's old cards that ref names as a
// from does (fromRef), and whether one does.
func (st replanState) recordCard(ref string) (kernel.Task, bool) {
	for i := len(st.old) - 1; i >= 0; i-- {
		if fromRef(st.old[i]) == ref {
			return st.old[i], true
		}
	}
	return kernel.Task{}, false
}

// rowState is the state of the draft's card key in the plan's record st:
// a card that ended after the draft copied it shows how it ended.
func rowState(st replanState, key string) string {
	k, ok := st.recordCard(key)
	if ended := stoppedState(st, k); ok && ended != "" {
		return endedLine(ended)
	}
	if ok && st.merged[k.ID] && !st.reverted[k.ID] {
		return rowDone
	}
	if _, ok := st.started[key]; ok {
		return rowInWork
	}
	return rowDrafted
}

// fixedEntry tells whether card key is merged or in work: putRefusal then
// takes its filed entry alone, which passed the door at its filing, so the
// draft stores it with no finding, as a run's copy does.
func fixedEntry(st replanState, key string) bool {
	row := rowState(st, key)
	return row == rowDone || row == rowInWork
}

// stoppedState is how the plan's old card k ended when it is a row of the
// record and no card of the draft: closed, failed or taken off main; ""
// for a card the draft may hold.
func stoppedState(st replanState, k kernel.Task) string {
	switch {
	case st.reverted[k.ID]:
		return "taken off main"
	case k.Status == "closed" || k.Status == "failed":
		return k.Status
	}
	return ""
}

// StartPlanDraft is the start of a planning run on task taskID's plan:
// the copy of its newest revision as the run's draft (copyDraft). A draft
// tool reaches a plan with a revision only through the draft a run started.
func (r *planning) StartPlanDraft(ctx context.Context, taskID string) error {
	t, repo, err := r.Task(ctx, taskID)
	if err != nil {
		return err
	}
	f, err := r.readPlanFiling(ctx, t, repo)
	if err != nil {
		return err
	}
	return r.copyDraft(ctx, f)
}

// copyDraft starts the draft of a run on plan f's newest revision as its
// copy: the revision's spec with its summary and why its first stage comes
// first, its stages, its criteria, and its cards
// in its order, but each whose card is a row of the record (stoppedState),
// and an in-work card with the entry it runs on, the one of the revision
// it started against. A newest revision whose change a human undid is
// copied as the revision the draft goes back to (f.back) instead. A stage
// turn's copy retires the criteria a human waived at the end of the stage
// before. A draft that copied the newest is continued, so a session cut
// short loses nothing; a plan with no revision keeps its draft as it is.
func (r *planning) copyDraft(ctx context.Context, f planFiling) error {
	if f.st.newest == nil {
		return nil
	}
	st := f.st
	if f.back > 0 {
		st.newest = f.backPlan
	}
	newest := *st.newest
	var waived []string
	if f.st.step.Origin == kernel.ReplanStage && f.st.step.Stage != newest.Stage {
		var err error
		if waived, err = r.waivedCriteria(ctx, f.t.ID, newest); err != nil {
			return err
		}
	}
	err := r.store.EditPlanDraft(ctx, f.t.ID, f.st.revision, func(d *PlanDraft) (bool, error) {
		if d.Base == f.st.revision {
			return false, nil
		}
		*d = PlanDraft{TaskID: d.TaskID, Base: f.st.revision}
		body, err := json.Marshal(filedSpec(newest))
		if err != nil {
			return false, err
		}
		d.Items = append(d.Items, DraftItem{Kind: draftSpec, ID: draftSpec, Pos: 1, Body: body})
		for i, st := range newest.Stages {
			body, err := json.Marshal(st)
			if err != nil {
				return false, err
			}
			d.Items = append(d.Items, DraftItem{Kind: draftStage, ID: st.ID, Pos: i + 1, Body: body})
		}
		for i, c := range newest.Criteria {
			if slices.Contains(waived, c.ID) {
				continue
			}
			body, err := json.Marshal(c)
			if err != nil {
				return false, err
			}
			d.Items = append(d.Items, DraftItem{Kind: draftCriterion, ID: c.ID, Pos: i + 1, Body: body})
		}
		for _, c := range st.filedCards() {
			if body, text, pos := filedItem(st, draftCard, c.Key); body != nil {
				d.Items = append(d.Items, DraftItem{Kind: draftCard, ID: c.Key, Pos: pos, Body: body}, DraftItem{Kind: draftBrief, ID: c.Key, Pos: pos, Body: text})
			}
		}
		return true, nil
	})
	var h *HandedIn
	if errors.As(err, &h) {
		return nil
	}
	return err
}

// filedSpec is the spec item of plan revision p, the way a run's draft
// copies it.
func filedSpec(p plans.Plan) specItem {
	var spec specItem
	if s := p.Spec; s != nil {
		spec.SpecBody = answers.SpecBody{Outcome: s.Outcome, Glossary: s.Glossary, Deploy: s.Deploy, RulesOff: s.RulesOff, RulesOffReason: s.RulesOffReason}
	}
	spec.Summary, spec.OrderWhy = p.Summary, p.OrderWhy
	return spec
}

// filedItem is the body of the draft's item kind id as the plan's newest
// revision in record st holds it, the way a run's draft copies it, and
// its place among the kind's items there; nil for none. A card's row has
// the entry an in-work card started on and comes with the body of its
// brief; a card that ended is none.
func filedItem(st replanState, kind, id string) (body, brief json.RawMessage, pos int) {
	if st.newest == nil {
		return nil, nil, 0
	}
	switch kind {
	case draftStage:
		for i, sg := range st.newest.Stages {
			if sg.ID == id {
				body, _ = json.Marshal(sg)
				return body, nil, i + 1
			}
		}
	case draftCriterion:
		for i, c := range st.newest.Criteria {
			if c.ID == id {
				body, _ = json.Marshal(c)
				return body, nil, i + 1
			}
		}
	case draftCard:
		for _, c := range st.filedCards() {
			if k, ok := st.recordCard(c.Key); ok && stoppedState(st, k) != "" {
				continue
			}
			if pos++; c.Key != id {
				continue
			}
			if e, ok := st.started[c.Key]; ok && !sameEntry(c, e) {
				e.FollowUps = c.FollowUps
				c = e
			}
			// the row's own door passed at the filing: a revision's
			// unchecked stamp is its brief's
			b := briefItem{Text: c.Brief, Unchecked: c.Unchecked}
			c.Brief, c.Unchecked = "", false
			body, _ = json.Marshal(c)
			brief, _ = json.Marshal(b)
			return body, brief, pos
		}
	}
	return nil, nil, 0
}

// placeAt is pos when no item of kind in draft d holds that place, else
// the place after the kind's last.
func placeAt(d PlanDraft, kind string, pos int) int {
	if slices.ContainsFunc(d.Items, func(it DraftItem) bool { return it.Kind == kind && it.Pos == pos }) {
		return lastPos(d, kind) + 1
	}
	return pos
}

// waivedCriteria are the ids of the criteria of plan id's p whose standing
// row on the integration card of the stage p cuts is a human's waiver.
func (r *planning) waivedCriteria(ctx context.Context, id string, p plans.Plan) ([]string, error) {
	cards, err := r.store.PlanCards(ctx, id)
	if err != nil {
		return nil, err
	}
	integration, ok := integrationCardOf(cards, p)
	if !ok {
		return nil, nil
	}
	rows, err := r.store.CriteriaVerdicts(ctx, integration.ID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range p.Criteria {
		if v, ok := StandingRow(rows, c); ok && v.Verdict == "waived" {
			out = append(out, c.ID)
		}
	}
	return out, nil
}

// AnswerFiled is a filing tool's result: the findings that refused the
// call, none when it stored, and the text a draft tool answers. Gated:
// the findings refused the call before its answer was read, each with its
// own way on, so the refusal asks for no call again.
type AnswerFiled struct {
	Findings []string `json:"findings"`
	Text     string   `json:"text,omitempty"`
	Gated    bool     `json:"gated,omitempty"`
}

// FileDraft is the hand-over of the planner's draft tools: raw, the
// arguments of tool, on the draft of the step the run is at. Each call
// stores one item, drops one or reads the draft, and answers in text; a
// refusal stores nothing.
func (r *planning) FileDraft(ctx context.Context, taskID, tool string, raw json.RawMessage) (AnswerFiled, error) {
	f, step, found, err := r.planGate(ctx, taskID, tool, draftSteps[tool])
	if err != nil || found != nil {
		return AnswerFiled{Findings: found, Gated: true}, err
	}
	switch tool {
	case policy.ToolPutSpec:
		return r.putSpec(ctx, f, step, raw)
	case policy.ToolPutStage:
		return r.putStage(ctx, f, step, raw)
	case policy.ToolPutCriterion:
		return r.putCriterion(ctx, f, step, raw)
	case policy.ToolPutCard:
		return r.putCard(ctx, f, step, raw)
	case policy.ToolWriteBrief, policy.ToolEditBrief:
		return r.putBrief(ctx, f, step, tool, raw)
	case policy.ToolPlanDrop:
		return r.dropItem(ctx, f, step, raw)
	}
	d, _, err := r.store.PlanDraft(ctx, taskID)
	if err != nil {
		return AnswerFiled{}, err
	}
	p, found, err := dryHandIn(f, step, d)
	if err != nil {
		return AnswerFiled{}, err
	}
	rows, err := r.store.PlanProofs(ctx, taskID)
	if err != nil {
		return AnswerFiled{}, err
	}
	// a proposal swept as dropped was never decided, so the planner reads
	// it as the proposer does: not at all
	holdouts := slices.DeleteFunc(rows, func(pp gateresults.PlanProof) bool {
		return pp.Origin != gateresults.ProofOriginHoldout || pp.DropReason == sweptReason
	})
	if tool == policy.ToolPlanRead {
		return readItem(f, d, p, step, holdouts, raw), nil
	}
	var a answers.PlanList
	if found := draftArgs(tool, raw, &a); found != nil {
		return AnswerFiled{Findings: found}, nil
	}
	if a.Of == draftHoldouts {
		return AnswerFiled{Text: holdoutRows(holdouts)}, nil
	}
	text := draftRows(f, p, d, step, a.Of)
	if a.Of == "" && len(holdouts) > 0 {
		text += holdoutRows(holdouts)
	}
	return AnswerFiled{Text: text + handInTail(found)}, nil
}

// draftHoldouts is plan_list's name of the plan's extra promises, and
// draftHoldout plan_read's of one: the hold-outs, which no draft tool
// changes.
const (
	draftHoldouts = "extra_promises"
	draftHoldout  = "extra_promise"
)

// holdoutStates are a hold-out's states as the planner reads them.
var holdoutStates = map[string]string{gateresults.ProofProposed: "waits for the human", gateresults.ProofOkayed: "kept", gateresults.ProofFiled: "kept, its test written",
	gateresults.ProofStored: "kept, its test stored", gateresults.ProofOpened: "kept, its test opened at the gate", gateresults.ProofDropped: "dropped"}

// holdoutRows are the plan's hold-outs as plan_list shows them, each by
// its name (cases.HoldoutName), never its own, which may name its test,
// with its state and claim: the human's, read-only.
func holdoutRows(holdouts []gateresults.PlanProof) string {
	if len(holdouts) == 0 {
		return "Extra promises: none.\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Extra promises: %d, kept or dropped by the human on the plan's card. A kept one runs at the gate beside your criteria: cut cards that make it pass, and write no criterion that repeats it. "+
		"No tool of yours changes one. %s of %s shows one whole.\n", len(holdouts), policy.ToolPlanRead, draftHoldout)
	rows := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	for _, h := range holdouts {
		fmt.Fprintf(rows, "  %s\t%s\t%q\n", cases.HoldoutName(h.Idx), holdoutStates[h.State], textutil.Truncate(h.Claim, maxHoldoutClaimEcho))
	}
	_ = rows.Flush()
	return b.String()
}

// maxHoldoutClaimEcho bounds a hold-out's claim on its plan_list row.
const maxHoldoutClaimEcho = 160

// readHoldouts answers plan_read of the plan's hold-out of name id,
// or of every one for none: its state, its claim, its inputs and what it
// expects, a drop with its reason.
func readHoldouts(holdouts []gateresults.PlanProof, id string) AnswerFiled {
	var b strings.Builder
	for _, h := range holdouts {
		if id != "" && cases.HoldoutName(h.Idx) != id {
			continue
		}
		fmt.Fprintf(&b, "extra promise %s: %s, the human's: no tool of yours changes it.\nclaim: %s\ninputs: %s\nexpected: %s\n", cases.HoldoutName(h.Idx), holdoutStates[h.State], h.Claim, h.Inputs, h.Expected)
		if h.DropReason != "" {
			fmt.Fprintf(&b, "dropped because: %s\n", h.DropReason)
		}
	}
	switch {
	case b.Len() > 0:
		return AnswerFiled{Text: b.String()}
	case id == "":
		return AnswerFiled{Text: "The plan holds no extra promises.\n"}
	}
	return AnswerFiled{Findings: []string{fmt.Sprintf("%s: the plan holds no extra promise %s. %s of %s names them", policy.ToolPlanRead, id, policy.ToolPlanList, draftHoldouts)}}
}

// draftArgs decodes raw, the arguments of tool, into v, refusing a field
// v lacks.
func draftArgs(tool string, raw json.RawMessage, v any) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return []string{fmt.Sprintf("%s: the arguments do not decode: %v. Give the fields by %s's schema", tool, err, tool)}
	}
	return nil
}

// putArgs decodes raw, the arguments of put tool, into v and into the
// fields it gives.
func putArgs(tool string, raw json.RawMessage, v any) (map[string]json.RawMessage, []string) {
	if found := draftArgs(tool, raw, v); found != nil {
		return nil, found
	}
	var given map[string]json.RawMessage
	if found := draftArgs(tool, raw, &given); found != nil {
		return nil, found
	}
	return given, nil
}

// itemIndex is the place of draft d's item kind id in its items, -1 for
// none.
func itemIndex(d PlanDraft, kind, id string) int {
	return slices.IndexFunc(d.Items, func(it DraftItem) bool { return it.Kind == kind && it.ID == id })
}

// mergeItem is item i of draft d with the fields given in place of its
// own, decoded into v, and whether d's item already decodes into v as the
// merge does: the put changes nothing. For i -1, d holding no such item,
// the fields given take the place of filed's, the item's body as the
// plan's newest revision holds it (filedItem), nil for none.
func mergeItem(d PlanDraft, i int, filed json.RawMessage, given map[string]json.RawMessage, v any) (unchanged bool, err error) {
	merged := map[string]json.RawMessage{}
	switch {
	case i >= 0:
		if err := json.Unmarshal(d.Items[i].Body, &merged); err != nil {
			return false, fmt.Errorf("draft %s %s: %w", d.Items[i].Kind, d.Items[i].ID, err)
		}
	case filed != nil:
		if err := json.Unmarshal(filed, &merged); err != nil {
			return false, fmt.Errorf("filed item: %w", err)
		}
	}
	maps.Copy(merged, given)
	b, err := json.Marshal(merged)
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return false, fmt.Errorf("draft item: %w", err)
	}
	if i < 0 {
		return false, nil
	}
	was := reflect.New(reflect.TypeOf(v).Elem())
	if err := json.Unmarshal(d.Items[i].Body, was.Interface()); err != nil {
		return false, fmt.Errorf("draft %s %s: %w", d.Items[i].Kind, d.Items[i].ID, err)
	}
	return reflect.DeepEqual(was.Elem().Interface(), reflect.ValueOf(v).Elem().Interface()), nil
}

// setItem stores v as draft d's item kind id with found, in place of item
// i or after the kind's last.
func setItem(d *PlanDraft, i int, kind, id string, v any, found []string) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	it := DraftItem{Kind: kind, ID: id, Pos: lastPos(*d, kind) + 1, Body: body, Findings: found}
	if i >= 0 {
		it.Pos = d.Items[i].Pos
		d.Items[i] = it
	} else {
		d.Items = append(d.Items, it)
	}
	return nil
}

// put is what a put stored, for its answer: the item's kind and id,
// whether it is new or unchanged, the fields given or a brief's change,
// and the item's findings.
type put struct {
	kind, id         string
	isNew, unchanged bool
	// filed tells that the item came back as the newest revision holds it
	filed bool
	given map[string]json.RawMessage
	found []string
	// change names what a brief's put changed, which gives no fields
	change string
}

// stored writes the row of the put p by step, unless it changed nothing,
// and answers it: what it stored, the item's findings and what the
// hand-in of step on draft d of plan f still lacks. also is a sentence
// after the stored line.
func (r *planning) stored(ctx context.Context, f planFiling, step string, d PlanDraft, p put, also string) (AnswerFiled, error) {
	if !p.unchanged {
		detail := map[string]any{"step": step, "kind": p.kind, "id": p.id, "op": "put", "findings": len(p.found)}
		r.timeline.RecordRow(ctx, f.t.ID, kernel.EventPlanItem, kernel.FactoryDecider, kernel.ViaFactoryd, detail)
	}
	_, lacks, err := dryHandIn(f, step, d)
	if err != nil {
		return AnswerFiled{}, err
	}
	name, change, again := p.kind+" "+p.id, strings.Join(slices.Sorted(maps.Keys(p.given)), ", "), "Put "+p.id+" again with the fields that fix them."
	switch p.kind {
	case draftSpec:
		name, again = draftSpec, "Put it again with the fields that fix them."
	case draftBrief:
		name, change, again = "the brief of card "+p.id, p.change, fmt.Sprintf("Replace the passages that fix them with %s, or write it again.", policy.ToolEditBrief)
	}
	var b strings.Builder
	switch {
	case p.unchanged && p.kind == draftBrief:
		fmt.Fprintf(&b, "%s is unchanged: it holds that text. ", name)
	case p.unchanged:
		fmt.Fprintf(&b, "%s is unchanged: it holds every field given. ", name)
	case p.isNew:
		fmt.Fprintf(&b, "stored %s (new). ", name)
	case p.filed && change == "":
		fmt.Fprintf(&b, "stored %s (back as revision %d holds it). ", name, f.st.revision)
	case p.filed:
		fmt.Fprintf(&b, "stored %s (back as revision %d holds it, changed: %s). ", name, f.st.revision, change)
	default:
		fmt.Fprintf(&b, "stored %s (changed: %s). ", name, change)
	}
	b.WriteString(also)
	if len(p.found) == 0 {
		fmt.Fprintf(&b, "No findings on this %s.\n", p.kind)
	} else {
		fmt.Fprintf(&b, "%s on this %s:\n- %s\n%s\n", textutil.Plural(len(p.found), "finding", "findings"), p.kind, strings.Join(p.found, "\n- "), again)
	}
	b.WriteString(handInLine(step, lacks))
	return AnswerFiled{Text: b.String()}, nil
}

// putSpec stores the spec of the draft of plan f: the fields raw gives
// replace the stored spec's, the others stay, and the checks that read
// the spec alone run on the spec that results: its outcome, and the
// rules it switches off once it names them. Only arguments that do not
// decode store nothing.
func (r *planning) putSpec(ctx context.Context, f planFiling, step string, raw json.RawMessage) (AnswerFiled, error) {
	const tool = policy.ToolPutSpec
	given, found := putArgs(tool, raw, &answers.SpecPut{})
	if found != nil {
		return AnswerFiled{Findings: found}, nil
	}
	door, err := r.rulesDoor(ctx, f, step)
	if err != nil {
		return AnswerFiled{}, err
	}
	p := put{kind: draftSpec, id: draftSpec, given: given}
	var d PlanDraft
	err = r.store.EditPlanDraft(ctx, f.t.ID, f.st.revision, func(draft *PlanDraft) (bool, error) {
		i := itemIndex(*draft, draftSpec, draftSpec)
		var s specItem
		unchanged, err := mergeItem(*draft, i, nil, given, &s)
		if err != nil {
			return false, err
		}
		d, p.isNew = *draft, i < 0
		if unchanged {
			p.unchanged, p.found = true, draft.Items[i].Findings
			return false, nil
		}
		p.found = specFindings(plans.Plan{Spec: specBody(s.SpecBody)}, f.shape)
		if s.RulesOff != nil {
			p.found = append(p.found, rulesOffFindings(tool, s.SpecBody, door)...)
		}
		if err := setItem(draft, i, draftSpec, draftSpec, s, p.found); err != nil {
			return false, err
		}
		d = *draft
		return true, nil
	})
	if err != nil {
		no, err := handedIn(tool, err)
		return AnswerFiled{Findings: no}, err
	}
	return r.stored(ctx, f, step, d, p, "")
}

// putStage stores one stage in the draft of plan f: the fields raw gives
// replace the stored stage's, the others stay, a position moves it among
// the stages, a new one without lands last, and the checks that read the
// stage alone run on the stage that results. It stores with its findings;
// arguments that do not decode, an id out of pattern, a shape without an
// integration card, a done or running stage and a position at or before
// the running stage store nothing.
func (r *planning) putStage(ctx context.Context, f planFiling, step string, raw json.RawMessage) (AnswerFiled, error) {
	const tool = policy.ToolPutStage
	var a answers.StagePut
	given, found := putArgs(tool, raw, &a)
	switch {
	case found != nil:
		return AnswerFiled{Findings: found}, nil
	case !cardKey.MatchString(a.ID):
		return AnswerFiled{Findings: []string{fmt.Sprintf("%s: id %q: lowercase letters, digits and dashes, 2 to 32. Choose another id", tool, a.ID)}}, nil
	case !f.shape.Integration:
		return AnswerFiled{Findings: []string{tool + ": this process's plans have no integration card, so a plan is one block of work and has no stages. Store none"}}, nil
	case a.Position < 0:
		return AnswerFiled{Findings: []string{fmt.Sprintf("%s: position %d: give 1 or more, or leave it out", tool, a.Position)}}, nil
	}
	delete(given, "position")
	p := put{kind: draftStage, id: a.ID, given: given}
	var refused string
	var d PlanDraft
	err := r.store.EditPlanDraft(ctx, f.t.ID, f.st.revision, func(draft *PlanDraft) (bool, error) {
		i := itemIndex(*draft, draftStage, a.ID)
		order := draftStages(*draft)
		at := slices.IndexFunc(order, func(st plans.Stage) bool { return st.ID == a.ID })
		if refused = stageRefusal(tool, f, step, *draft, a.ID); refused != "" {
			return false, nil
		}
		if run := runningAt(f, *draft); a.Position > 0 && a.Position <= run+1 {
			refused = fmt.Sprintf("%s: position %d lies before stage %s, which runs now. Give a position after %d", tool, a.Position, order[run].ID, run+1)
			return false, nil
		}
		var filed json.RawMessage
		pos := 0
		if i < 0 {
			filed, _, pos = filedItem(f.st, draftStage, a.ID)
		}
		var st plans.Stage
		unchanged, err := mergeItem(*draft, i, filed, given, &st)
		if err != nil {
			return false, err
		}
		d, p.isNew, p.filed = *draft, i < 0 && filed == nil, filed != nil
		if moved := a.Position > 0 && min(a.Position-1, len(order)-1) != at; unchanged && !moved {
			p.unchanged, p.found = true, draft.Items[i].Findings
			return false, nil
		}
		p.found = stageFindings(st)
		if filed != nil {
			pos = placeAt(*draft, draftStage, pos)
		}
		if err := setItem(draft, i, draftStage, st.ID, st, p.found); err != nil {
			return false, err
		}
		if filed != nil {
			draft.Items[len(draft.Items)-1].Pos = pos
		}
		if a.Position > 0 {
			placeStage(draft, st.ID, a.Position)
		}
		d = *draft
		return true, nil
	})
	switch {
	case err != nil:
		no, err := handedIn(tool, err)
		return AnswerFiled{Findings: no}, err
	case refused != "":
		return AnswerFiled{Findings: []string{refused}}, nil
	}
	delete(p.given, "id")
	if a.Position > 0 {
		p.given["position"] = json.RawMessage(strconv.Itoa(a.Position))
	}
	return r.stored(ctx, f, step, d, p, "")
}

// stageRefusal is the refusal of tool's change at step to stage id of
// draft d of plan f, "" for none: once the plan has a revision, a done
// stage and the running one stay as they are. Only the steps that put
// stages reach it, and only one that also puts cards can change the
// running stage's cards.
func stageRefusal(tool string, f planFiling, step string, d PlanDraft, id string) string {
	if f.st.newest == nil {
		return ""
	}
	at := slices.IndexFunc(draftStages(d), func(st plans.Stage) bool { return st.ID == id })
	switch run := runningAt(f, d); {
	case at < 0:
	case at < run:
		return fmt.Sprintf("%s: stage %s is done: its work is on the record. Put a new stage after the running one", tool, id)
	case at == run:
		way := "Put a new stage after it"
		if stepHolds(step, policy.ToolPutCard) {
			way = "Change its cards, or put a new stage after it"
		}
		return fmt.Sprintf("%s: stage %s is running: its cards are cut now. %s", tool, id, way)
	}
	return ""
}

// stepHolds tells that the planner's step holds the draft tool.
func stepHolds(step, tool string) bool {
	return slices.Contains(draftSteps[tool], step)
}

// laterStage tells that a planner at step on plan f can move work to a
// later stage: the step holds put_stage and the plan has stages.
func laterStage(f planFiling, step string) bool {
	return f.shape.Integration && stepHolds(step, policy.ToolPutStage)
}

// runningAt is the place among draft d's stages of the stage that runs:
// the one plan f's run cuts once the plan has a revision, -1 before, and
// for a stage with no id.
func runningAt(f planFiling, d PlanDraft) int {
	if f.st.newest == nil {
		return -1
	}
	return cutAt(f, d)
}

// cutAt is the place among draft d's stages of the stage plan f's run
// cuts, -1 for a stage with no id.
func cutAt(f planFiling, d PlanDraft) int {
	stage := cutStage(f, d)
	return slices.IndexFunc(draftStages(d), func(st plans.Stage) bool { return st.ID == stage })
}

// placeStage moves stage id of draft d to position, 1 for the first, or
// last when position is past the last.
func placeStage(d *PlanDraft, id string, position int) {
	var ids []string
	for _, st := range draftStages(*d) {
		if st.ID != id {
			ids = append(ids, st.ID)
		}
	}
	ids = slices.Insert(ids, min(position-1, len(ids)), id)
	for n, sid := range ids {
		d.Items[itemIndex(*d, draftStage, sid)].Pos = n + 1
	}
}

// stageFindings are the findings on stage st alone: a title and a
// summary, whose bounds put_stage's schema holds, and no after that names
// the stage itself.
func stageFindings(st plans.Stage) []string {
	var out []string
	add := func(format string, args ...any) {
		out = append(out, fmt.Sprintf("plan: stage "+st.ID+": "+format, args...))
	}
	if strings.TrimSpace(st.Title) == "" {
		add("title empty: say what the stage builds in at most %d characters", answers.MaxStageTitle)
	}
	if strings.TrimSpace(st.Summary) == "" {
		add("summary empty: say in a few sentences what the stage builds")
	}
	if slices.Contains(st.After, st.ID) {
		add("after names the stage itself: name the earlier stages it builds on")
	}
	return out
}

// putCriterion stores one criterion in the draft of plan f: the fields
// raw gives replace the stored criterion's, the others stay, and the
// checks that read the criterion alone run on the criterion that
// results. It stores with its findings; arguments that do not decode, an
// id out of pattern, kind human set on a project at full auto, a
// definition a revision holds under another, a replaces that names no
// current criterion of the plan and a new criterion past the bound store
// nothing. A criterion that replaces
// another takes it out of the draft's criteria, and a new one its place.
func (r *planning) putCriterion(ctx context.Context, f planFiling, step string, raw json.RawMessage) (AnswerFiled, error) {
	const tool = policy.ToolPutCriterion
	var a answers.Criterion
	given, found := putArgs(tool, raw, &a)
	if found != nil {
		return AnswerFiled{Findings: found}, nil
	}
	if !criterionID.MatchString(a.ID) {
		return AnswerFiled{Findings: []string{fmt.Sprintf("%s: id %q: snake_case, 2 to 32. Choose another id", tool, a.ID)}}, nil
	}
	if a.Kind == plans.CriterionHuman && r.autonomyOf(f.t) == policy.AutonomyFullAuto {
		return AnswerFiled{Findings: []string{humanAtFullAuto(step)}}, nil
	}
	var revisions []plans.Plan
	if f.st.newest != nil {
		var err error
		if revisions, err = r.planRevisions(ctx, f.t.ID, f.st.revision, f.st.read); err != nil {
			return AnswerFiled{}, err
		}
	}
	p := put{kind: draftCriterion, id: a.ID, given: given}
	var refused, replaced, back string
	var d PlanDraft
	err := r.store.EditPlanDraft(ctx, f.t.ID, f.st.revision, func(draft *PlanDraft) (bool, error) {
		i := itemIndex(*draft, draftCriterion, a.ID)
		var filed json.RawMessage
		pos := 0
		if i < 0 {
			filed, _, pos = filedItem(f.st, draftCriterion, a.ID)
		}
		var c plans.PlanCriterion
		unchanged, err := mergeItem(*draft, i, filed, given, &c)
		if err != nil {
			return false, err
		}
		d, p.isNew, p.filed = *draft, i < 0 && filed == nil, filed != nil
		if unchanged {
			p.unchanged, p.found = true, draft.Items[i].Findings
			return false, nil
		}
		// a replacement takes the place of the criterion it replaces, and
		// a criterion put back as filed the place of its replacement
		j := itemIndex(*draft, draftCriterion, c.Replaces)
		if c.Replaces == c.ID {
			j = -1
		}
		if filed != nil {
			j = slices.IndexFunc(draft.Items, func(it DraftItem) bool {
				var e plans.PlanCriterion
				return it.Kind == draftCriterion && json.Unmarshal(it.Body, &e) == nil && e.Replaces == c.ID
			})
		}
		if refused = criterionRefusal(f, step, revisions, *draft, c, i < 0); refused != "" {
			return false, nil
		}
		p.found = append(criterionFindings(c), PromiseBounds([]plans.PlanCriterion{c})...)
		if filed != nil {
			pos = placeAt(*draft, draftCriterion, pos)
		}
		if err := setItem(draft, i, draftCriterion, c.ID, c, p.found); err != nil {
			return false, err
		}
		if filed != nil {
			draft.Items[len(draft.Items)-1].Pos = pos
		}
		if j >= 0 {
			if i < 0 {
				draft.Items[len(draft.Items)-1].Pos = draft.Items[j].Pos
			}
			gone := draft.Items[j].ID
			if filed != nil {
				back = gone
			} else {
				replaced = gone
			}
			draft.Items = slices.Delete(draft.Items, j, j+1)
		}
		d = *draft
		return true, nil
	})
	switch {
	case err != nil:
		no, err := handedIn(tool, err)
		return AnswerFiled{Findings: no}, err
	case refused != "":
		return AnswerFiled{Findings: []string{refused}}, nil
	}
	delete(p.given, "id")
	also := ""
	switch {
	case replaced != "":
		also = fmt.Sprintf("It replaces %s, which leaves the draft's criteria. ", replaced)
	case back != "":
		also = fmt.Sprintf("%s, which replaced it, leaves the draft's criteria. ", back)
	}
	return r.stored(ctx, f, step, d, p, also)
}

// humanAtFullAuto refuses a put at step that sets kind human on a
// project at full auto, and names where step records a claim it leaves
// out: the replan's not_done, which the criteria step does not file.
func humanAtFullAuto(step string) string {
	out := "leave it out"
	if step == StepPlanReplan {
		out += fmt.Sprintf(", and name it in %s's not_done", policy.ToolFileReplan)
	}
	return fmt.Sprintf("%s: kind human: this project runs at full auto, where no human checks a criterion. "+
		"State what a test in the sandbox can show, under another kind. "+
		"What only a browser, a device or an outside service could show is no criterion of this plan: %s", policy.ToolPutCriterion, out)
}

// criterionRefusal is the refusal of a put at step that makes criterion c
// in draft d of a plan whose stored revisions are revisions, "" for none: an
// id never changes its meaning, a replaces names a criterion of the
// newest revision, and the stage the run cuts on plan f adds or replaces
// at most the shape's bound of criteria (stageCriteria). isNew tells that
// d holds no criterion of c's id.
func criterionRefusal(f planFiling, step string, revisions []plans.Plan, d PlanDraft, c plans.PlanCriterion, isNew bool) string {
	const tool = policy.ToolPutCriterion
	known := false
	for i := len(revisions) - 1; i >= 0; i-- {
		if slices.ContainsFunc(revisions[i].Criteria, func(e plans.PlanCriterion) bool { return e.ID == c.ID && !plans.SameDefinition(e, c) }) {
			back := ""
			if n := len(revisions); itemIndex(d, draftCriterion, c.ID) < 0 && slices.ContainsFunc(revisions[n-1].Criteria, func(e plans.PlanCriterion) bool { return e.ID == c.ID }) {
				back = fmt.Sprintf(", or put the id alone to put it back as revision %d holds it", n)
			}
			return fmt.Sprintf(`%s: an id never changes its meaning: revision %d holds %s with another definition. Put it under a new id with "replaces": "%s"%s`, tool, i+1, c.ID, c.ID, back)
		}
		known = known || slices.ContainsFunc(revisions[i].Criteria, func(e plans.PlanCriterion) bool { return plans.SameDefinition(e, c) })
	}
	// a criterion a revision holds with this definition carries its
	// replaces as history, not as a replacement it makes now
	if c.Replaces != "" && !known {
		var current []plans.PlanCriterion
		if len(revisions) > 0 {
			current = revisions[len(revisions)-1].Criteria
		}
		if c.Replaces == c.ID || !slices.ContainsFunc(current, func(e plans.PlanCriterion) bool { return e.ID == c.Replaces }) {
			return fmt.Sprintf("%s: replaces %s, which is no current criterion of the plan. Name the id of a criterion the plan's newest revision holds, or leave replaces out", tool, c.Replaces)
		}
	}
	// a criterion put back as filed takes the place of its replacement
	others := slices.DeleteFunc(draftCriteria(d), func(o plans.PlanCriterion) bool { return o.ID == c.Replaces || o.Replaces == c.ID })
	stage := cutStage(f, d)
	if n := len(stageCriteria(f.st.newest, others, stage)); isNew && len(stageCriteria(f.st.newest, []plans.PlanCriterion{c}, stage)) > 0 && n >= f.shape.CriteriaBound() {
		way := fmt.Sprintf("%s one it adds or replaces, or fold this one's claim into another", policy.ToolPlanDrop)
		if laterStage(f, step) {
			way = fmt.Sprintf("Leave this one to a later stage with %s, or %s one it adds or replaces", policy.ToolPutStage, policy.ToolPlanDrop)
		}
		return fmt.Sprintf("%s: %s adds or replaces %d criteria, its bound. %s", tool, stageWords(stage), n, way)
	}
	return ""
}

// stageCriteria are the criteria of criteria, a draft's or a plan's, that
// stage adds or replaces on newest, the plan's newest revision (nil for
// none): those stamped with it and those newest does not hold.
func stageCriteria(newest *plans.Plan, criteria []plans.PlanCriterion, stage string) []plans.PlanCriterion {
	return slices.DeleteFunc(slices.Clone(criteria), func(c plans.PlanCriterion) bool {
		return c.Stage != stage && newest != nil && slices.ContainsFunc(newest.Criteria, func(o plans.PlanCriterion) bool { return o.ID == c.ID })
	})
}

// stageWords names stage in a sentence: "stage <id>", or the plan for
// its one stage with no id.
func stageWords(stage string) string {
	if stage == "" {
		return "the plan"
	}
	return "stage " + stage
}

// putCard stores one card's row in the draft of plan f: the fields raw
// gives replace the stored row's, the others stay, and the checks that
// read the row alone run on the row that results, its title, why line and
// summary through the filing door (brief.AdmitRow) on the row's own try.
// The row stores with its findings, and the filed entry of a merged card or
// one in work with none (fixedEntry); only arguments that do not decode, a
// key out of pattern, a new card past the stage's bound and what a replan
// may not change store nothing. A put that changes no field stores
// nothing either: it writes no row and counts no try.
func (r *planning) putCard(ctx context.Context, f planFiling, step string, raw json.RawMessage) (AnswerFiled, error) {
	const tool = policy.ToolPutCard
	var a answers.Card
	given, found := putArgs(tool, raw, &a)
	if found != nil {
		return AnswerFiled{Findings: found}, nil
	}
	if !cardKey.MatchString(a.Key) {
		return AnswerFiled{Findings: []string{fmt.Sprintf("%s: key %q: lowercase letters, digits and dashes, 2 to 32. Choose another key", tool, a.Key)}}, nil
	}
	refs, err := r.BotRefs(ctx, f.v.Tree, f.t)
	if err != nil {
		return AnswerFiled{}, err
	}
	pins := ProjectPins(f.v, f.t.Repository)
	p := put{kind: draftCard, id: a.Key, given: given}
	var refused string
	var d PlanDraft
	err = r.store.EditPlanDraft(ctx, f.t.ID, f.st.revision, func(draft *PlanDraft) (bool, error) {
		i := itemIndex(*draft, draftCard, a.Key)
		if n := len(cutCards(f, *draft)); i < 0 && n >= f.shape.MaxCards {
			way := "Drop a card that has not started with " + policy.ToolPlanDrop + ", or put the work into a card that the draft holds"
			if laterStage(f, step) {
				way += ", or move it to a later stage with " + policy.ToolPutStage
			}
			refused = fmt.Sprintf("%s: %s holds %d cards, its bound. %s.", tool, stageWords(cutStage(f, *draft)), n, way)
			return false, nil
		}
		var filed, filedBrief json.RawMessage
		pos := 0
		if i < 0 {
			filed, filedBrief, pos = filedItem(f.st, draftCard, a.Key)
		}
		var c plans.PlanCard
		unchanged, err := mergeItem(*draft, i, filed, given, &c)
		if err != nil {
			return false, err
		}
		d, p.isNew, p.filed = *draft, i < 0 && filed == nil, filed != nil
		fixed := fixedEntry(f.st, a.Key)
		if unchanged && !(fixed && len(draft.Items[i].Findings) > 0) {
			p.unchanged, p.found = true, draft.Items[i].Findings
			return false, nil
		}
		if c.Role == kernel.RoleIntegration && len(a.Acceptance) > 0 {
			refused = fmt.Sprintf("%s: factoryd writes the integration card's acceptance items, one per criterion %s adds or replaces. Leave acceptance out", tool, stageWords(cutStage(f, *draft)))
			return false, nil
		}
		var held *plans.PlanCard
		if i >= 0 {
			was, _ := draftCardOf(*draft, a.Key)
			held = &was
		}
		// a card put back as filed comes with its filed brief when the
		// draft holds none
		var back *briefItem
		if j := itemIndex(*draft, draftBrief, a.Key); filed != nil && j < 0 {
			back = &briefItem{}
			_ = json.Unmarshal(filedBrief, back)
		}
		_, from := given["from"]
		joined := c
		joined.Brief, joined.Unchecked = withBrief(*draft, c)
		if back != nil {
			joined.Brief, joined.Unchecked = back.Text, c.Unchecked || back.Unchecked
		}
		if refused = putRefusal(tool, f.st, *draft, joined, held, from); refused != "" {
			return false, nil
		}
		if !fixed {
			p.found = cardFindings(c, f.v.Document.Limits, pins)
			if c.Rung == "" {
				p.found = append(p.found, noRung(c.Key))
			}
			c.Image = cardImage(c.Image)
			p.found = append(p.found, r.passDoor(&c, brief.AdmitRow, true, refs, cardBriefKey(f.t.ID, c.Key))...)
		}
		if filed != nil {
			pos = placeAt(*draft, draftCard, pos)
		}
		if err := setItem(draft, i, draftCard, c.Key, c, p.found); err != nil {
			return false, err
		}
		if filed != nil {
			draft.Items[len(draft.Items)-1].Pos = pos
		}
		if back != nil {
			if err := setItem(draft, -1, draftBrief, c.Key, *back, nil); err != nil {
				return false, err
			}
			draft.Items[len(draft.Items)-1].Pos = pos
		}
		d = *draft
		return true, nil
	})
	switch {
	case err != nil:
		no, err := handedIn(tool, err)
		return AnswerFiled{Findings: no}, err
	case refused != "":
		return AnswerFiled{Findings: []string{refused}}, nil
	}
	delete(p.given, "key")
	also := ""
	if itemIndex(d, draftBrief, a.Key) < 0 {
		also = fmt.Sprintf("Its brief is missing: %s stores it. ", policy.ToolWriteBrief)
	}
	return r.stored(ctx, f, step, d, p, also)
}

// passDoor passes card c through admit (cardDoor) on the try of key in
// the tally of refused briefs, and counts a refused try: a read of refs
// that failed is the finding.
func (r *planning) passDoor(c *plans.PlanCard, admit func(brief.Text, brief.Job, brief.RefResolver, int) (bool, []string, error), section bool, refs brief.RefResolver, key string) []string {
	found, err := cardDoor(c, admit, section, refs, r.briefs.Try(key))
	if err != nil {
		found = []string{"plan: card " + c.Key + ": " + brief.UnreadRefs(err)}
	}
	if len(found) > 0 {
		r.briefs.Refused(key)
	}
	return found
}

// putBrief stores the brief of one card of the draft of plan f: whole,
// by write_brief, or with one passage replaced, by edit_brief, which
// names a passage the stored brief holds exactly once. The brief passes
// the filing door (brief.AdmitBody) on its own try and stores with its
// findings; arguments that do not decode, a card the draft does not
// hold, a passage that matches no place or several, and what a replan
// may not change store nothing. A brief that changes nothing stores
// nothing either.
func (r *planning) putBrief(ctx context.Context, f planFiling, step, tool string, raw json.RawMessage) (AnswerFiled, error) {
	var write answers.BriefWrite
	var edit answers.BriefEdit
	key := ""
	if tool == policy.ToolWriteBrief {
		if found := draftArgs(tool, raw, &write); found != nil {
			return AnswerFiled{Findings: found}, nil
		}
		key = write.Key
	} else {
		if found := draftArgs(tool, raw, &edit); found != nil {
			return AnswerFiled{Findings: found}, nil
		}
		key = edit.Key
	}
	refs, err := r.BotRefs(ctx, f.v.Tree, f.t)
	if err != nil {
		return AnswerFiled{}, err
	}
	p := put{kind: draftBrief, id: key, change: "the whole text"}
	var refused string
	var d PlanDraft
	err = r.store.EditPlanDraft(ctx, f.t.ID, f.st.revision, func(draft *PlanDraft) (bool, error) {
		d = *draft
		c, ok := draftCardOf(*draft, key)
		if !ok {
			refused = fmt.Sprintf("%s: the draft holds no card %s. %s stores its row first, or %s names the cards it holds", tool, key, policy.ToolPutCard, policy.ToolPlanList)
			return false, nil
		}
		i := itemIndex(*draft, draftBrief, key)
		var was briefItem
		if i >= 0 {
			_ = json.Unmarshal(draft.Items[i].Body, &was)
		}
		text := write.Text
		if tool == policy.ToolEditBrief {
			if text, refused = editedBrief(key, was.Text, i >= 0, edit); refused != "" {
				return false, nil
			}
			p.change = fmt.Sprintf("one passage, %d characters in place of %d", utf8.RuneCountInString(edit.New), utf8.RuneCountInString(edit.Old))
		}
		if text = clampShellTimeouts(text); strings.TrimSpace(text) == "" {
			way := "Give the card's whole brief"
			if tool == policy.ToolEditBrief {
				way = "Keep some text, or write the brief again with " + policy.ToolWriteBrief
			}
			refused = fmt.Sprintf("%s: the brief of card %s would be empty. %s", tool, key, way)
			return false, nil
		}
		fixed := fixedEntry(f.st, key)
		if p.isNew = i < 0; i >= 0 && text == was.Text && !(fixed && len(draft.Items[i].Findings) > 0) {
			p.unchanged, p.found = true, draft.Items[i].Findings
			return false, nil
		}
		held := c
		c.Brief = text
		if refused = putRefusal(tool, f.st, *draft, c, &held, false); refused != "" {
			return false, nil
		}
		if !fixed {
			p.found = r.passDoor(&c, brief.AdmitBody, false, refs, cardBriefKey(f.t.ID, key)+" brief")
		}
		if err := setItem(draft, i, draftBrief, key, briefItem{Text: text, Unchecked: c.Unchecked}, p.found); err != nil {
			return false, err
		}
		d = *draft
		return true, nil
	})
	switch {
	case err != nil:
		no, err := handedIn(tool, err)
		return AnswerFiled{Findings: no}, err
	case refused != "":
		return AnswerFiled{Findings: []string{refused}}, nil
	}
	return r.stored(ctx, f, step, d, p, "")
}

// editedBrief is text, the stored brief of card key (stored tells whether
// the draft holds one), with edit's passage replaced, or the refusal
// that names why the passage matches no one place.
func editedBrief(key, text string, stored bool, edit answers.BriefEdit) (string, string) {
	const tool = policy.ToolEditBrief
	read := fmt.Sprintf("%s card %s", policy.ToolPlanRead, key)
	switch n := strings.Count(text, edit.Old); {
	case !stored:
		return "", fmt.Sprintf("%s: card %s has no brief yet. %s stores it whole", tool, key, policy.ToolWriteBrief)
	case edit.Old == "":
		return "", fmt.Sprintf("%s: old is empty. Give the passage to replace as %s shows it", tool, read)
	case n > 1:
		return "", fmt.Sprintf("%s: the brief of card %s holds old %d times. Give more of the text around it, so it matches once", tool, key, n)
	case n == 0 && strings.Contains(strings.Join(strings.Fields(text), " "), strings.Join(strings.Fields(edit.Old), " ")):
		return "", fmt.Sprintf("%s: the brief of card %s holds old with other spaces or line breaks. Copy the passage as %s shows it", tool, key, read)
	case n == 0:
		return "", fmt.Sprintf("%s: the brief of card %s holds no passage equal to old. Copy the passage as %s shows it", tool, key, read)
	}
	return strings.Replace(text, edit.Old, edit.New, 1), ""
}

// handInLine is what the hand-in of step's draft still lacks, in one line.
func handInLine(step string, lacks []string) string {
	if len(lacks) == 0 {
		return "The filing would pass: file it with " + plannerTools[step] + "."
	}
	return fmt.Sprintf("The filing still lacks %s: %s shows them.", textutil.Plural(len(lacks), "thing", "things"), policy.ToolPlanList)
}

// cutCards are the cards of draft d of plan f that belong to the stage
// the run cuts (cutStage): those the newest revision holds of that stage,
// and those it does not hold.
func cutCards(f planFiling, d PlanDraft) []plans.PlanCard {
	stage := cutStage(f, d)
	return slices.DeleteFunc(draftCards(d), func(c plans.PlanCard) bool {
		return c.Stage != stage && f.st.newest != nil && slices.ContainsFunc(f.st.newest.Cards, func(o plans.PlanCard) bool { return o.Key == c.Key })
	})
}

// cutStage is the stage the run on plan f's draft d cuts (filingStage).
func cutStage(f planFiling, d PlanDraft) string {
	return filingStage(f.st.step, f.st.newest, draftStages(d))
}

// putRefusal is the refusal of tool's put that makes card c in draft d
// of the plan whose record is st, "" for none: what a replan may not
// change, judged on the one card. held is the card d holds under c's key,
// nil for none; from tells whether the put gives c's from.
func putRefusal(tool string, st replanState, d PlanDraft, c plans.PlanCard, held *plans.PlanCard, from bool) string {
	off := revertKeys(d)
	k, row := st.recordCard(c.Key)
	switch ended := stoppedState(st, k); {
	case row && slices.Contains(off, c.Key):
		return fmt.Sprintf("%s: card %s comes off main with this replan, so the draft holds it no more and its key is spent. Put new work under a new key", tool, c.Key)
	case row && st.merged[k.ID] && !st.reverted[k.ID]:
		if slices.ContainsFunc(st.filedCards(), func(f plans.PlanCard) bool { return sameEntry(f, c) }) {
			return "" // the merged card in the draft as filed
		}
		return fmt.Sprintf("%s: card %s is merged and on main, so its entry stays as it is. Put a new card under a new key that changes its work", tool, c.Key)
	case row && ended == "taken off main":
		return fmt.Sprintf(`%s: card %s was taken off main, so its key is spent. Put a new card under a new key with "from": "%s" to land it again from salvage`, tool, c.Key, c.Key)
	case row && ended != "" && k.PlanRevision == 0:
		return fmt.Sprintf("%s: card %s ended %s before it started, so its key is spent. Put its work under a new key", tool, c.Key, ended)
	case row && ended != "":
		return fmt.Sprintf(`%s: card %s ended %s, so its key is spent. Put a new card under a new key with "from": "%s" to go on from its work`, tool, c.Key, ended, c.Key)
	}
	if entry, ok := st.started[c.Key]; ok {
		if !sameEntry(c, entry) {
			return fmt.Sprintf("%s: card %s started against revision %d, so its entry stays as revision %d has it. Leave it, or %s it with stops_running true to stop it", tool, c.Key, k.PlanRevision, k.PlanRevision, policy.ToolPlanDrop)
		}
	}
	if held == nil && row {
		for _, o := range draftCards(d) {
			if o.From == c.Key && o.Key != c.Key {
				return fmt.Sprintf("%s: card %s starts from %s, so %s's work goes on there. Put that work under a new key, or %s %s first", tool, o.Key, c.Key, c.Key, policy.ToolPlanDrop, o.Key)
			}
		}
	}
	if !from || c.From == "" || held != nil && held.From == c.From {
		return ""
	}
	x, known := st.recordCard(c.From)
	switch {
	case row:
		return fmt.Sprintf("%s: card %s is a row of the plan's record, so it cannot start from another card. Put a new card under a new key with from", tool, c.Key)
	case !known:
		return fmt.Sprintf("%s: from %s names no card of this plan's record. Name an old card's key, or #<issue> of a card the record lists without a key", tool, c.From)
	case slices.Contains(off, c.From):
		return fmt.Sprintf("%s: from %s, which this replan takes off main: its work leaves main only after the filing. Start from main, or leave from out", tool, c.From)
	case st.merged[x.ID] && !st.reverted[x.ID]:
		return fmt.Sprintf("%s: from %s, which merged: its work is on main, so leave from out and start from main", tool, c.From)
	case itemIndex(d, draftCard, c.From) >= 0:
		return fmt.Sprintf("%s: from %s, which the draft still holds: %s %s first, or leave from out", tool, c.From, policy.ToolPlanDrop, c.From)
	}
	return ""
}

// revertKeys are the keys of the cards the revert of draft d takes off
// main, in its order.
func revertKeys(d PlanDraft) []string {
	var keys []string
	for _, c := range d.TakeOff {
		keys = append(keys, c.Key)
	}
	return keys
}

// readItem answers plan_read on draft d of plan f, which makes plan p:
// the spec as put_spec takes it, a stage or every one as put_stage takes
// them with their states, a criterion or every one as put_criterion
// takes them, or a card as put_card takes it with its state, each with
// its findings; or one of the plan's hold-outs or every one, read-only.
// The schema's enum admits no other of.
func readItem(f planFiling, d PlanDraft, p plans.Plan, step string, holdouts []gateresults.PlanProof, raw json.RawMessage) AnswerFiled {
	st := f.st
	const tool = policy.ToolPlanRead
	var a answers.PlanRead
	if found := draftArgs(tool, raw, &a); found != nil {
		return AnswerFiled{Findings: found}
	}
	switch a.Of {
	case draftSpec:
		return readSpec(st, d)
	case draftStage:
		return readStages(f, d, step, a.ID)
	case draftCriterion:
		if read := readCriteria(st, d, p, a.ID); len(read.Findings) == 0 || !slices.ContainsFunc(holdouts, func(h gateresults.PlanProof) bool { return cases.HoldoutName(h.Idx) == a.ID }) {
			return read
		}
		return AnswerFiled{Findings: []string{fmt.Sprintf("%s: %s is an extra promise of the plan, no criterion: %s of %s shows it", tool, a.ID, tool, draftHoldout)}}
	case draftHoldout:
		return readHoldouts(holdouts, a.ID)
	}
	i := itemIndex(d, draftCard, a.ID)
	filed, filedBrief, _ := filedItem(st, draftCard, a.ID)
	if i < 0 {
		if k, ok := st.recordCard(a.ID); ok && k.PlanKey != "" {
			if ended := stoppedState(st, k); ended != "" {
				return AnswerFiled{Text: fmt.Sprintf("card %s (#%d) is a row of the plan's record, no card of the draft: it %s. Its key is spent; its record is card-%d.md in your clone.\n", a.ID, k.IssueNumber, endedLine(ended), k.IssueNumber) + askedBlock(st, k)}
			}
		}
		if filed != nil {
			return AnswerFiled{Text: fmt.Sprintf("card %s leaves the plan with the filing. %s with its key alone puts it back with its brief, as revision %d files it:\n```json\n%s\n```\n",
				a.ID, policy.ToolPutCard, st.revision, filedCardRow(filed))}
		}
		return AnswerFiled{Findings: []string{noItem(tool, draftCard, a.ID)}}
	}
	it := d.Items[i]
	var c answers.Card
	stamps, ok := draftCardOf(d, a.ID)
	if json.Unmarshal(it.Body, &c) != nil || !ok {
		return AnswerFiled{Findings: []string{fmt.Sprintf("%s: card %s does not decode: put it again", tool, a.ID)}}
	}
	body, _ := json.MarshalIndent(c, "", "  ")
	var b strings.Builder
	fmt.Fprintf(&b, "card %s: %s", a.ID, rowCell(st, a.ID))
	if stamps.Unchecked {
		b.WriteString(", filed unchecked")
	}
	fmt.Fprintf(&b, ", %s on its row.\n```json\n%s\n```\n", textutil.Plural(len(it.Findings), "finding", "findings"), body)
	b.WriteString(findingsBlock(it.Findings))
	j := itemIndex(d, draftBrief, a.ID)
	if j < 0 {
		fmt.Fprintf(&b, "Its brief: none. %s stores it.\n", policy.ToolWriteBrief)
		return AnswerFiled{Text: b.String()}
	}
	fmt.Fprintf(&b, "Its brief, %d characters, %s, between the two marker lines:\n%s\n%s\n%s\n", utf8.RuneCountInString(stamps.Brief),
		textutil.Plural(len(d.Items[j].Findings), "finding", "findings"), briefMarker, stamps.Brief, briefMarker)
	b.WriteString(findingsBlock(d.Items[j].Findings))
	b.WriteString(filedOtherwise(st, a.ID, body, stamps.Brief, filed, filedBrief))
	return AnswerFiled{Text: b.String()}
}

// filedCardRow is a card's row body as put_card takes it, indented.
func filedCardRow(body json.RawMessage) []byte {
	var c answers.Card
	_ = json.Unmarshal(body, &c)
	out, _ := json.MarshalIndent(c, "", "  ")
	return out
}

// filedOtherwise is what plan_read adds to draft card key, its row as
// put_card takes it and its brief, when either differs from the newest
// revision's in record st, filed and filedBrief (filedItem): the filed
// row or brief and how to put it back; "" when both are as filed or the
// revision holds no such card.
func filedOtherwise(st replanState, key string, row []byte, brief string, filed, filedBrief json.RawMessage) string {
	if filed == nil {
		return ""
	}
	var fb briefItem
	_ = json.Unmarshal(filedBrief, &fb)
	var b strings.Builder
	if was := filedCardRow(filed); string(was) != string(row) {
		fmt.Fprintf(&b, "Revision %d files its row otherwise:\n```json\n%s\n```\n", st.revision, was)
	}
	if fb.Text != brief {
		fmt.Fprintf(&b, "Revision %d files another brief, %d characters, between the two marker lines:\n%s\n%s\n%s\n", st.revision, utf8.RuneCountInString(fb.Text), briefMarker, fb.Text, briefMarker)
	}
	if b.Len() > 0 {
		fmt.Fprintf(&b, "To take the draft's change back, %s card %s, then %s with its key alone.\n", policy.ToolPlanDrop, key, policy.ToolPutCard)
	}
	return b.String()
}

// briefMarker opens and closes a brief plan_read shows: the text between
// is the brief as edit_brief matches it.
const briefMarker = "----- brief -----"

// findingsBlock lists an item's findings under their head, "" for none.
func findingsBlock(found []string) string {
	if len(found) == 0 {
		return ""
	}
	return "Findings:\n- " + strings.Join(found, "\n- ") + "\n"
}

// readSpec answers plan_read of the spec of draft d of the plan whose
// record is st, with the spec of the newest revision while the draft's
// differs.
func readSpec(st replanState, d PlanDraft) AnswerFiled {
	i := itemIndex(d, draftSpec, draftSpec)
	if i < 0 {
		return AnswerFiled{Findings: []string{fmt.Sprintf("%s: the draft holds no spec. %s stores it", policy.ToolPlanRead, policy.ToolPutSpec)}}
	}
	var s specItem
	if json.Unmarshal(d.Items[i].Body, &s) != nil {
		return AnswerFiled{Findings: []string{policy.ToolPlanRead + ": the spec does not decode: put it again"}}
	}
	body, _ := json.MarshalIndent(s.SpecPut, "", "  ")
	var b strings.Builder
	fmt.Fprintf(&b, "The spec, in the form of %s, %s.\n```json\n%s\n```\n", policy.ToolPutSpec, textutil.Plural(len(d.Items[i].Findings), "finding", "findings"), body)
	b.WriteString(findingsBlock(d.Items[i].Findings))
	if st.newest != nil {
		if was, _ := json.MarshalIndent(filedSpec(*st.newest).SpecPut, "", "  "); string(was) != string(body) {
			fmt.Fprintf(&b, "Revision %d files it otherwise:\n```json\n%s\n```\n", st.revision, was)
		}
	}
	return AnswerFiled{Text: b.String()}
}

// askedBlock is the note ended card k's work came back to the planner with
// under the pending replan, in a fence; "" for none.
func askedBlock(st replanState, k kernel.Task) string {
	if st.asked[k.ID] == "" {
		return ""
	}
	return "The card's work came back to you with this note:\n" + gateresults.Fenced(st.asked[k.ID]) + "\n"
}

// readStages answers plan_read of stage id of draft d of plan f at step,
// or of every stage for none: each as put_stage takes it, with its state
// and the stage of the newest revision while the draft's differs.
func readStages(f planFiling, d PlanDraft, step, id string) AnswerFiled {
	var b strings.Builder
	for _, it := range d.Items {
		if it.Kind != draftStage || id != "" && it.ID != id {
			continue
		}
		var st plans.Stage
		if json.Unmarshal(it.Body, &st) != nil {
			fmt.Fprintf(&b, "stage %s does not decode: put it again.\n", it.ID)
			continue
		}
		body, _ := json.MarshalIndent(st, "", "  ")
		fmt.Fprintf(&b, "stage %s: %s, %s.\n```json\n%s\n```\n", it.ID, draftStageState(f, d, step, it.ID), textutil.Plural(len(it.Findings), "finding", "findings"), body)
		b.WriteString(findingsBlock(it.Findings))
		if filed, _, _ := filedItem(f.st, draftStage, it.ID); filed != nil {
			if was := filedStage(filed); string(was) != string(body) {
				fmt.Fprintf(&b, "Revision %d files it otherwise:\n```json\n%s\n```\n", f.st.revision, was)
			}
		}
	}
	switch {
	case b.Len() > 0:
		return AnswerFiled{Text: b.String()}
	case id == "":
		return AnswerFiled{Text: fmt.Sprintf("The draft holds no stages: the plan is one block of work. %s stores one.\n", policy.ToolPutStage)}
	}
	if filed, _, _ := filedItem(f.st, draftStage, id); filed != nil {
		return AnswerFiled{Text: fmt.Sprintf("stage %s leaves the plan with the filing. %s with its id alone puts it back as revision %d holds it:\n```json\n%s\n```\n",
			id, policy.ToolPutStage, f.st.revision, filedStage(filed))}
	}
	return AnswerFiled{Findings: []string{noItem(policy.ToolPlanRead, draftStage, id)}}
}

// filedStage is a stage's body as put_stage takes it, indented.
func filedStage(body json.RawMessage) []byte {
	var st plans.Stage
	_ = json.Unmarshal(body, &st)
	out, _ := json.MarshalIndent(st, "", "  ")
	return out
}

// draftStageState is the state of stage id of draft d of plan f at
// step: the stage the run cuts runs, or comes next at the spec and the
// criteria steps (cutsNext), those before it are done, those after ahead.
func draftStageState(f planFiling, d PlanDraft, step, id string) string {
	at := slices.IndexFunc(draftStages(d), func(st plans.Stage) bool { return st.ID == id })
	switch run := cutAt(f, d); {
	case at < run:
		return stageDone
	case at == run && cutsNext(step):
		return stageNext
	case at == run:
		return stageRunning
	}
	return stageAhead
}

// cutsNext tells whether a run at step cuts its stage's cards at a later
// step: the spec's and the criteria's, before the cards step.
func cutsNext(step string) bool { return step == StepPlanSpec || step == stepPlanCriteria }

// readCriteria answers plan_read of criterion id of draft d of the plan
// whose record is st and which makes plan p, or of every criterion for
// none.
func readCriteria(st replanState, d PlanDraft, p plans.Plan, id string) AnswerFiled {
	const tool = policy.ToolPlanRead
	cited := citations(p)
	var b strings.Builder
	for _, it := range d.Items {
		if it.Kind != draftCriterion || id != "" && it.ID != id {
			continue
		}
		var c answers.Criterion
		if json.Unmarshal(it.Body, &c) != nil {
			fmt.Fprintf(&b, "criterion %s does not decode: put it again.\n", it.ID)
			continue
		}
		body, _ := json.MarshalIndent(c, "", "  ")
		fmt.Fprintf(&b, "criterion %s: cited by %s, %s.\n```json\n%s\n```\n", it.ID, orNone(cited[it.ID]), textutil.Plural(len(it.Findings), "finding", "findings"), body)
		b.WriteString(findingsBlock(it.Findings))
	}
	switch {
	case b.Len() > 0:
		return AnswerFiled{Text: b.String()}
	case id == "":
		return AnswerFiled{Text: fmt.Sprintf("The draft holds no criteria. %s stores one.\n", policy.ToolPutCriterion)}
	}
	if gone := leaving(d, st.newest, id); gone != "" {
		var c answers.Criterion
		filed, _, _ := filedItem(st, draftCriterion, id)
		_ = json.Unmarshal(filed, &c)
		body, _ := json.MarshalIndent(c, "", "  ")
		return AnswerFiled{Text: fmt.Sprintf("criterion %s leaves the plan's criteria with the filing: %s. %s with its id alone puts it back as revision %d holds it:\n```json\n%s\n```\n",
			id, gone, policy.ToolPutCriterion, st.revision, body)}
	}
	return AnswerFiled{Findings: []string{noItem(tool, draftCriterion, id)}}
}

// leaving is how criterion id of newest, the plan's newest revision,
// left draft d's criteria: "replaced by <x>" or "retired"; "" for an id
// the draft holds or newest lacks.
func leaving(d PlanDraft, newest *plans.Plan, id string) string {
	if newest == nil || itemIndex(d, draftCriterion, id) >= 0 || !slices.ContainsFunc(newest.Criteria, func(c plans.PlanCriterion) bool { return c.ID == id }) {
		return ""
	}
	for _, c := range draftCriteria(d) {
		if c.Replaces == id {
			return "replaced by " + c.ID
		}
	}
	return "retired"
}

// endedLine is how a card that ended as stoppedState names it reads.
func endedLine(ended string) string {
	if ended == "taken off main" {
		return "was taken off main"
	}
	return "ended " + ended
}

// rowCell is the state of the draft's card key as its row shows it: the
// state, and the card's issue when it has one.
func rowCell(st replanState, key string) string {
	state := rowState(st, key)
	if k, ok := st.recordCard(key); ok && k.PlanKey != "" && k.IssueNumber > 0 {
		return fmt.Sprintf("%s #%d", state, k.IssueNumber)
	}
	return state
}

// dropItem answers plan_drop on the draft of plan f: the stage, the
// criterion or the card leaves it, with the reason on its row. A step
// drops only the kinds it puts. A done stage and the running one stay. A
// criterion of the plan's newest revision retires; one that already left
// is named so. A merged card on main stays, but the
// integration card, which a revision that adds cards replaces; an in-work
// card leaves only with StopsRunning; a card a human holds stays, for only
// a human closes it.
func (r *planning) dropItem(ctx context.Context, f planFiling, step string, raw json.RawMessage) (AnswerFiled, error) {
	const tool = policy.ToolPlanDrop
	var a answers.PlanDrop
	if found := draftArgs(tool, raw, &a); found != nil {
		return AnswerFiled{Findings: found}, nil
	}
	if found := dropsKind(step, a.Of); found != nil {
		return AnswerFiled{Findings: found}, nil
	}
	reason := strings.TrimSpace(a.Reason)
	if n := utf8.RuneCountInString(reason); n == 0 || n > answers.MaxDropReason || strings.ContainsAny(reason, "\r\n") {
		return AnswerFiled{Findings: []string{fmt.Sprintf("%s: the reason is empty, longer than %d characters or more than one line: give one line on what makes %s needless", tool, answers.MaxDropReason, a.ID)}}, nil
	}
	if k, ok := f.st.recordCard(a.ID); a.Of == draftCard && ok && k.Held() {
		v, err := holdView(ctx, r.store, k)
		if err != nil {
			return AnswerFiled{}, err
		}
		return AnswerFiled{Findings: []string{fmt.Sprintf("%s: card %s (#%d) is %s. Only a human closes a held card, so it stays in the plan and gets the entry this revision gives it. "+
			"If the plan no longer needs it, ask in a question of this revision that the human close it or press “Release the hold” on the opened card", tool, a.ID, k.IssueNumber, v.Line)}}, nil
	}
	var d PlanDraft
	var refused, replaced string
	var was plans.Plan
	dropped := false
	err := r.store.EditPlanDraft(ctx, f.t.ID, f.st.revision, func(draft *PlanDraft) (bool, error) {
		i := itemIndex(*draft, a.Of, a.ID)
		if i < 0 {
			d = *draft
			return false, nil
		}
		if a.Of == draftStage {
			if refused = stageRefusal(tool, f, step, *draft, a.ID); refused != "" {
				return false, nil
			}
		}
		if a.Of == draftCard {
			var c plans.PlanCard
			if err := json.Unmarshal(draft.Items[i].Body, &c); err != nil {
				return false, fmt.Errorf("draft card %s: %w", a.ID, err)
			}
			if rowState(f.st, a.ID) == rowDone && c.Role != kernel.RoleIntegration {
				refused = fmt.Sprintf("%s: card %s is merged and on main, so it stays in the plan. If its work must come off main, ask the human in a question of this revision", tool, a.ID)
				return false, nil
			}
		}
		if a.Of == draftCard && rowState(f.st, a.ID) == rowInWork && !a.StopsRunning {
			k, _ := f.st.recordCard(a.ID)
			refused = fmt.Sprintf("%s: card %s (#%d) is in work: it started against revision %d, and a drop stops it. If the plan still needs this work, leave the card in the draft under its key. If the work must stop, call %s again with stops_running true", tool, a.ID, k.IssueNumber, k.PlanRevision, tool)
			return false, nil
		}
		if a.Of == draftCriterion {
			var c plans.PlanCriterion
			_ = json.Unmarshal(draft.Items[i].Body, &c)
			replaced = c.Replaces
			was.Criteria = draftCriteria(*draft)
			was.Replaced = replacedSince(f.st.newest, was)
		}
		draft.Items, dropped = slices.Delete(draft.Items, i, i+1), true
		if j := itemIndex(*draft, draftBrief, a.ID); a.Of == draftCard && j >= 0 {
			draft.Items = slices.Delete(draft.Items, j, j+1)
		}
		d = *draft
		return true, nil
	})
	switch {
	case err != nil:
		no, err := handedIn(tool, err)
		return AnswerFiled{Findings: no}, err
	case refused != "":
		return AnswerFiled{Findings: []string{refused}}, nil
	case !dropped && a.Of == draftCriterion && leaving(d, f.st.newest, a.ID) != "":
		return AnswerFiled{Findings: []string{fmt.Sprintf("%s: criterion %s is already %s", tool, a.ID, leaving(d, f.st.newest, a.ID))}}, nil
	case !dropped:
		return AnswerFiled{Findings: []string{noItem(tool, a.Of, a.ID)}}, nil
	}
	r.timeline.RecordRow(ctx, f.t.ID, kernel.EventPlanItem, kernel.FactoryDecider, kernel.ViaFactoryd,
		map[string]any{"step": step, "kind": a.Of, "id": a.ID, "op": "drop", "findings": 0, "reason": reason})
	if a.Of == draftStage {
		var on []string
		for _, st := range draftStages(d) {
			if slices.Contains(st.After, a.ID) {
				on = append(on, st.ID)
			}
		}
		text := fmt.Sprintf("dropped stage %s. No stage builds on it.", a.ID)
		if len(on) > 0 {
			text = fmt.Sprintf("dropped stage %s. Stages whose after names it: %s.", a.ID, strings.Join(on, ", "))
		}
		return AnswerFiled{Text: text + putBack(f.st, a.Of, a.ID)}, nil
	}
	if a.Of == draftCriterion {
		var cites, merged []string
		for _, c := range draftCards(d) {
			switch {
			case !was.Cites(c, a.ID):
			case rowState(f.st, c.Key) == rowDone:
				merged = append(merged, c.Key)
			case c.Role == kernel.RoleIntegration:
			default:
				cites = append(cites, c.Key)
			}
		}
		text := "dropped criterion " + a.ID + "."
		switch {
		case len(cites) > 0:
			text += fmt.Sprintf(" Cards that cite it: %s.", strings.Join(cites, ", "))
		case len(merged) == 0:
			text += " No card cites it."
		}
		if len(merged) > 0 {
			text += fmt.Sprintf(" Merged cards keep their citation as history: %s.", strings.Join(merged, ", "))
		}
		back := a.ID
		if replaced != "" && leaving(d, f.st.newest, replaced) == "retired" {
			text += fmt.Sprintf(" Criterion %s, which it replaced, is now retired.", replaced)
			back = replaced
		}
		return AnswerFiled{Text: text + putBack(f.st, a.Of, back)}, nil
	}
	var needs []string
	for _, c := range draftCards(d) {
		if slices.Contains(c.DependsOn, a.ID) {
			needs = append(needs, c.Key)
		}
	}
	text := fmt.Sprintf("dropped card %s. No card's depends_on names it.", a.ID)
	if len(needs) > 0 {
		text = fmt.Sprintf("dropped card %s. Cards whose depends_on names it: %s.", a.ID, strings.Join(needs, ", "))
	}
	if rowState(f.st, a.ID) == rowInWork {
		text += " Its card stops when the hand-in passes, before the plan is confirmed."
	}
	return AnswerFiled{Text: text + putBack(f.st, a.Of, a.ID)}, nil
}

// putBack is the sentence that tells how item kind id, which left the
// draft, comes back as the plan's newest revision in record st holds it;
// "" for an item it does not hold.
func putBack(st replanState, kind, id string) string {
	if body, _, _ := filedItem(st, kind, id); body == nil {
		return ""
	}
	switch kind {
	case draftCard:
		return fmt.Sprintf(" %s with key %s alone puts it back as revision %d files it.", policy.ToolPutCard, id, st.revision)
	case draftStage:
		return fmt.Sprintf(" %s with id %s alone puts it back as revision %d holds it.", policy.ToolPutStage, id, st.revision)
	}
	return fmt.Sprintf(" %s with id %s alone puts it back as revision %d holds it.", policy.ToolPutCriterion, id, st.revision)
}

// dropsKind refuses a drop of kind of at step when the step puts no item
// of that kind: it names the kind the step drops.
func dropsKind(step, of string) []string {
	var own []string
	for _, kind := range []string{draftStage, draftCriterion, draftCard} {
		if stepHolds(step, putTools[kind]) {
			own = append(own, "of "+kind)
		}
	}
	if slices.Contains(own, "of "+of) {
		return nil
	}
	return []string{fmt.Sprintf("%s: of %q: the %s step drops no %s. Give %s", policy.ToolPlanDrop, of, strings.TrimPrefix(step, "planner-"), plural(of), orJoin(own))}
}

// plural is the plural of an item's kind.
func plural(kind string) string {
	if kind == draftCriterion {
		return "criteria"
	}
	return kind + "s"
}

// noItem refuses a call of tool on item id of kind, which the draft does
// not hold.
func noItem(tool, kind, id string) string {
	return fmt.Sprintf("%s: the draft holds no %s %s. %s names the %s it holds", tool, kind, id, policy.ToolPlanList, plural(kind))
}

// lastPos is the place of the last of draft d's items of kind, 0 for none.
func lastPos(d PlanDraft, kind string) int {
	n := 0
	for _, it := range d.Items {
		if it.Kind == kind {
			n = max(n, it.Pos)
		}
	}
	return n
}

// draftCards are the cards draft d holds, in their order, each with its
// brief (withBrief); a body that does not decode is left out.
func draftCards(d PlanDraft) []plans.PlanCard {
	var out []plans.PlanCard
	for _, it := range d.Items {
		var c plans.PlanCard
		if it.Kind == draftCard && json.Unmarshal(it.Body, &c) == nil {
			c.Brief, c.Unchecked = withBrief(d, c)
			out = append(out, c)
		}
	}
	return out
}

// draftCardOf is card key of draft d with its brief, and whether d holds
// the card.
func draftCardOf(d PlanDraft, key string) (plans.PlanCard, bool) {
	var c plans.PlanCard
	if i := itemIndex(d, draftCard, key); i < 0 || json.Unmarshal(d.Items[i].Body, &c) != nil {
		return plans.PlanCard{}, false
	}
	c.Brief, c.Unchecked = withBrief(d, c)
	return c, true
}

// withBrief is the brief draft d holds for card row c, "" for none, and
// the card's unchecked stamp: a card files unchecked when its row or its
// brief stored so on its writer's last try.
func withBrief(d PlanDraft, c plans.PlanCard) (string, bool) {
	var b briefItem
	if i := itemIndex(d, draftBrief, c.Key); i >= 0 {
		_ = json.Unmarshal(d.Items[i].Body, &b)
	}
	return b.Text, c.Unchecked || b.Unchecked
}

// draftFound are the findings draft d's items were stored with, the
// spec's, the stages' and the criteria's, then each card's row's and
// brief's in the cards' order.
func draftFound(d PlanDraft) []string {
	found := itemsFound(d, draftSpec, draftStage, draftCriterion)
	for _, it := range d.Items {
		if it.Kind != draftCard {
			continue
		}
		found = append(found, it.Findings...)
		if i := itemIndex(d, draftBrief, it.ID); i >= 0 {
			found = append(found, d.Items[i].Findings...)
		}
	}
	return found
}

// draftStages are the stages draft d holds, in their order; a body that
// does not decode is left out.
func draftStages(d PlanDraft) []plans.Stage {
	items := slices.DeleteFunc(slices.Clone(d.Items), func(it DraftItem) bool { return it.Kind != draftStage })
	slices.SortStableFunc(items, func(a, b DraftItem) int { return a.Pos - b.Pos })
	var out []plans.Stage
	for _, it := range items {
		var st plans.Stage
		if json.Unmarshal(it.Body, &st) == nil {
			out = append(out, st)
		}
	}
	return out
}

// draftCriteria are the criteria draft d holds, in their order; a body
// that does not decode is left out.
func draftCriteria(d PlanDraft) []plans.PlanCriterion {
	var out []plans.PlanCriterion
	for _, it := range d.Items {
		var c plans.PlanCriterion
		if it.Kind == draftCriterion && json.Unmarshal(it.Body, &c) == nil {
			out = append(out, c)
		}
	}
	return out
}

// draftSpecOf is the spec item draft d holds, and whether it holds one
// that decodes.
func draftSpecOf(d PlanDraft) (specItem, bool) {
	var s specItem
	i := itemIndex(d, draftSpec, draftSpec)
	return s, i >= 0 && json.Unmarshal(d.Items[i].Body, &s) == nil
}

// itemsFound are the findings draft d's items of kinds were stored with:
// the kinds in their order, each kind's items in theirs.
func itemsFound(d PlanDraft, kinds ...string) []string {
	var found []string
	for _, kind := range kinds {
		for _, it := range d.Items {
			if it.Kind == kind {
				found = append(found, it.Findings...)
			}
		}
	}
	return found
}

// draftPlan is the plan draft d of plan f makes with part, the hand-in's
// own arguments of the run's last step (nil for none), as the hand-in
// files it: assemblePlan, with the rules the architect switched off.
func draftPlan(f planFiling, d PlanDraft, part json.RawMessage) (plans.Plan, error) {
	p, err := assemblePlan(f.path, f.st.newest, d, part)
	if err != nil {
		return plans.Plan{}, err
	}
	p.Spec = withRules(p.Spec, f.architectRules)
	return p, nil
}

// dryHandIn is the hand-in of step run dry on draft d of plan f: the
// plan the draft makes, and the findings the hand-in would refuse it
// for (stepFindings). The dry run files no questions.
func dryHandIn(f planFiling, step string, d PlanDraft) (plans.Plan, []string, error) {
	p, err := draftPlan(f, d, nil)
	if err != nil {
		return plans.Plan{}, nil, err
	}
	p, found := stepFindings(f, step, d, p, nil)
	return p, found, nil
}

// stepFindings are the findings the hand-in of step refuses draft d of
// plan f for, which makes plan p, with questions, those the hand-in
// asks, and p as the hand-in stores it. The spec's and the criteria's
// steps judge their items and the stages: the findings each was stored
// with, then the sets'. The last step of a path judges the whole plan
// (handInFindings) on the findings every item was stored with.
func stepFindings(f planFiling, step string, d PlanDraft, p plans.Plan, questions []plans.PlanQuestion) (plans.Plan, []string) {
	switch step {
	case StepPlanSpec:
		s, ok := draftSpecOf(d)
		if !ok {
			return p, []string{fmt.Sprintf("%s: the draft holds no spec: %s stores it", policy.ToolFileSpec, policy.ToolPutSpec)}
		}
		found := itemsFound(d, draftSpec, draftStage)
		if s.RulesOff == nil {
			found = append(found, fmt.Sprintf("%s: the spec names no rules_off: %s rules_off with the structure rules this plan breaks on purpose, or all, or an empty list for a plan that changes no architecture", policy.ToolFileSpec, policy.ToolPutSpec))
		}
		return p, slices.Concat(found, stageSetFindings(policy.ToolFileSpec, p, f.shape), questionFindings(questions), questionBounds(questions))
	case stepPlanCriteria:
		return p, slices.Concat(itemsFound(d, draftStage, draftCriterion), stageSetFindings(policy.ToolFileCriteria, p, f.shape), criteriaSetFindings(p.Criteria, f.shape))
	case stepPlanRevert:
		return p, nil
	}
	return handInFindings(f, p, draftFound(d))
}

// draftRows are the rows of draft d of plan f, which makes plan p, as
// step's session reads them: of the spec, the stages, the criteria and
// the cards, of the lists the step reads, or of one list.
// A card row shows its state in the record; the record's cards that
// ended, which the draft no longer holds, and the cards a revert takes
// off main follow.
func draftRows(f planFiling, p plans.Plan, d PlanDraft, step, of string) string {
	st := f.st
	var b strings.Builder
	lists := []string{draftSpec, draftStage, draftCriterion, draftCard}
	switch {
	case of == "stages":
		lists = []string{draftStage}
	case of == "criteria":
		lists = []string{draftCriterion}
	case of == "cards":
		lists = []string{draftCard}
	case step == StepPlanSpec:
		lists = []string{draftSpec, draftStage}
	case step == stepPlanCriteria:
		lists = []string{draftSpec, draftStage, draftCriterion}
	}
	stages := draftStages(d)
	if of == "" {
		b.WriteString("The plan draft")
		switch {
		case f.back > 0:
			fmt.Fprintf(&b, ". The factory put the draft back to revision %d: a human undid the change of revision %d", f.back, d.Base)
		case d.Base > 0:
			fmt.Fprintf(&b, ", a copy of revision %d", d.Base)
		}
		b.WriteString(".")
		if at := cutAt(f, d); at >= 0 {
			run := "This run"
			if cutsNext(step) {
				run = "This run's cards step"
			}
			fmt.Fprintf(&b, " %s plans stage %s, %d of %d.", run, stages[at].ID, at+1, len(stages))
		}
		b.WriteString("\n")
	}
	// none is the line of an empty list: its put tool, for the step that
	// puts it
	none := func(head, kind string) {
		if stepHolds(step, putTools[kind]) {
			fmt.Fprintf(&b, "%s: none. %s stores it.\n", head, putTools[kind])
			return
		}
		fmt.Fprintf(&b, "%s: none.\n", head)
	}
	for _, list := range lists {
		switch list {
		case draftSpec:
			i := itemIndex(d, draftSpec, draftSpec)
			if i < 0 {
				none("Spec", draftSpec)
				continue
			}
			s, _ := draftSpecOf(d)
			outcome := "empty"
			if n := utf8.RuneCountInString(s.Outcome); n > 0 {
				outcome = fmt.Sprintf("set (%d characters)", n)
			}
			deploy := "no"
			if s.Deploy {
				deploy = "yes"
			}
			off := "not given"
			switch {
			case len(s.RulesOff) > 0:
				off = strings.Join(s.RulesOff, ", ")
			case s.RulesOff != nil:
				off = "none"
			}
			found := ""
			if n := len(d.Items[i].Findings); n > 0 {
				found = ", " + textutil.Plural(n, "finding", "findings")
			}
			fmt.Fprintf(&b, "Spec: outcome %s, glossary %d, deploy %s, rules off %s, summary %d characters%s. %s spec shows it whole.\n",
				outcome, len(s.Glossary), deploy, off, utf8.RuneCountInString(s.Summary), found, policy.ToolPlanRead)
		case draftStage:
			if puts := slices.Contains(draftSteps[policy.ToolPutStage], step); len(stages) == 0 {
				if of == "" && !puts {
					continue
				}
				b.WriteString("Stages: none, so the plan is one block of work.")
				if puts {
					fmt.Fprintf(&b, " %s stores one.", policy.ToolPutStage)
				}
				b.WriteString("\n")
				continue
			}
			fmt.Fprintf(&b, "Stages: %d, in build order\n", len(stages))
			rows := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
			for _, s := range stages {
				it := d.Items[itemIndex(d, draftStage, s.ID)]
				fmt.Fprintf(rows, "  %s\t%s\tbuilds on %s\t%s\t%q\n", s.ID, draftStageState(f, d, step, s.ID), orNone(s.After), textutil.Plural(len(it.Findings), "finding", "findings"), s.Title)
			}
			_ = rows.Flush()
		case draftCriterion:
			criteria := slices.DeleteFunc(slices.Clone(d.Items), func(it DraftItem) bool { return it.Kind != draftCriterion })
			if len(criteria) == 0 {
				none("Criteria", draftCriterion)
			} else {
				cited := citations(p)
				fmt.Fprintf(&b, "Criteria: %d\n", len(criteria))
				rows := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
				for _, it := range criteria {
					var c plans.PlanCriterion
					_ = json.Unmarshal(it.Body, &c)
					fmt.Fprintf(rows, "  %s\t%s\tcited by %s\t%s\t%q", it.ID, c.Kind, orNone(cited[it.ID]), textutil.Plural(len(it.Findings), "finding", "findings"), PromiseLine(c))
					if v := st.verdicts[it.ID]; v != "" {
						fmt.Fprintf(rows, "\t%s", v)
					}
					fmt.Fprintln(rows)
				}
				_ = rows.Flush()
			}
			if st.newest != nil {
				var gone []string
				for _, c := range st.newest.Criteria {
					if why := leaving(d, st.newest, c.ID); why != "" {
						gone = append(gone, fmt.Sprintf("%s (%s)", c.ID, why))
					}
				}
				if len(gone) > 0 {
					fmt.Fprintf(&b, "Leaving the plan's criteria with the filing: %s.\n", strings.Join(gone, ", "))
				}
			}
		case draftCard:
			cardRows(&b, st, p, d, step)
		}
	}
	return b.String()
}

// cardRows writes the card rows of draft d of the plan whose record is st
// and which makes plan p into b, as step's session reads them.
func cardRows(b *strings.Builder, st replanState, p plans.Plan, d PlanDraft, step string) {
	cards := slices.DeleteFunc(slices.Clone(d.Items), func(it DraftItem) bool { return it.Kind != draftCard })
	if len(cards) == 0 {
		if slices.Contains(draftSteps[policy.ToolPutCard], step) {
			fmt.Fprintf(b, "Cards: none. %s stores the first.\n", policy.ToolPutCard)
		} else {
			b.WriteString("Cards: none.\n")
		}
	} else {
		fmt.Fprintf(b, "Cards: %d\n", len(cards))
		rows := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
		for _, it := range cards {
			var c plans.PlanCard
			_ = json.Unmarshal(it.Body, &c)
			var cites []string
			for _, item := range c.Acceptance {
				if item.Criterion != "" && !slices.Contains(cites, item.Criterion) {
					cites = append(cites, item.Criterion)
				}
			}
			fmt.Fprintf(rows, "  %s\t%s\t%s\tdepends on %s\tcites %s\t%s\t%s\t%q\n", it.ID, c.Role, rowCell(st, it.ID), orNone(c.DependsOn), orNone(cites),
				textutil.Plural(len(it.Findings), "finding", "findings"), briefCell(d, it.ID), c.Title)
		}
		_ = rows.Flush()
	}
	var ended []string
	for _, k := range st.old {
		if last, _ := st.recordCard(k.PlanKey); k.PlanKey == "" || last.ID != k.ID || stoppedState(st, k) == "" ||
			slices.ContainsFunc(cards, func(it DraftItem) bool { return it.ID == k.PlanKey }) {
			continue
		}
		title, _, _ := strings.Cut(k.Objective, "\n")
		ended = append(ended, fmt.Sprintf("  %s\t#%d\t%s\t%q\n", k.PlanKey, k.IssueNumber, endedLine(stoppedState(st, k)), textutil.OneLine(sanitize.Inbound(title))))
	}
	if len(ended) > 0 {
		b.WriteString("Ended cards of the record, not in the draft. Their keys are spent:\n")
		rows := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
		for _, line := range ended {
			_, _ = rows.Write([]byte(line))
		}
		_ = rows.Flush()
	}
	if len(p.TakeOffMain) > 0 {
		var off []string
		for _, k := range p.TakeOffMain {
			off = append(off, fmt.Sprintf("%s (%s)", k, p.TakeOffReasons[k]))
		}
		fmt.Fprintf(b, "Coming off main after the filing: %s.\n", strings.Join(off, ", "))
	}
}

// briefCell is the state of the brief of draft d's card key as its row
// shows it: missing, stored, or stored with its findings, and unchecked.
func briefCell(d PlanDraft, key string) string {
	i := itemIndex(d, draftBrief, key)
	if i < 0 {
		return "brief missing"
	}
	var b briefItem
	_ = json.Unmarshal(d.Items[i].Body, &b)
	cell := "brief stored"
	if n := len(d.Items[i].Findings); n > 0 {
		cell += " with " + textutil.Plural(n, "finding", "findings")
	}
	if b.Unchecked {
		cell += ", unchecked"
	}
	return cell
}

// handInTail is what the hand-in would do with the draft, whose dry run
// found found.
func handInTail(found []string) string {
	head := "The filing"
	if len(found) == 0 {
		return head + " would pass."
	}
	return head + " would refuse:\n  - " + strings.Join(found, "\n  - ")
}

// orNone is words joined by commas, "-" for none.
func orNone(words []string) string {
	if len(words) == 0 {
		return "-"
	}
	return strings.Join(words, ", ")
}
