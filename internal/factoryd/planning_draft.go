package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"text/tabwriter"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// draftCard is the kind of a plan draft's card items.
const draftCard = "card"

// draftSteps are the planner steps each draft tool serves.
var draftSteps = map[string][]string{
	policy.ToolPutCard:  {stepPlanCards},
	policy.ToolPlanList: {stepPlanCards},
	policy.ToolPlanRead: {stepPlanCards},
	policy.ToolPlanDrop: {stepPlanCards},
}

// AnswerFiled is a filing tool's result: the findings that refused the
// call, none when it stored, and the text a draft tool answers.
type AnswerFiled struct {
	Findings []string `json:"findings"`
	Text     string   `json:"text,omitempty"`
}

// FileDraft is the hand-over of the planner's draft tools: raw, the
// arguments of tool, on the draft of the step the run is at. Each call
// stores one item, drops one or reads the draft, and answers in text; a
// refusal stores nothing.
func (r *planning) FileDraft(ctx context.Context, taskID, tool string, raw json.RawMessage) (AnswerFiled, error) {
	f, step, found, err := r.planGate(ctx, taskID, tool, draftSteps[tool])
	if err != nil || found != nil {
		return AnswerFiled{Findings: found}, err
	}
	switch tool {
	case policy.ToolPutCard:
		return r.putCard(ctx, f, step, raw)
	case policy.ToolPlanDrop:
		return r.dropItem(ctx, f, step, raw)
	}
	d, _, err := r.store.PlanDraft(ctx, taskID)
	if err != nil {
		return AnswerFiled{}, err
	}
	if tool == policy.ToolPlanRead {
		return readItem(d, raw), nil
	}
	var a answers.PlanList
	if found := draftArgs(tool, raw, &a); found != nil {
		return AnswerFiled{Findings: found}, nil
	}
	if a.Of != "" && a.Of != "cards" {
		return AnswerFiled{Findings: []string{tool + `: of names one list of the draft, cards, or none for the whole draft`}}, nil
	}
	p, found, err := draftHandIn(f, d)
	if err != nil {
		return AnswerFiled{}, err
	}
	return AnswerFiled{Text: draftIndex(p, d, found, a.Of == "cards")}, nil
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

// putCard stores one card in the draft of plan f: the fields raw gives
// replace the stored card's, the others stay, and the checks that read
// the card alone run on the card that results. The card stores with its
// findings; only arguments that do not decode, a key out of pattern or a
// new card past the round's bound store nothing. A put that changes no
// field stores nothing either: it writes no row and counts no brief try.
func (r *planning) putCard(ctx context.Context, f planFiling, step string, raw json.RawMessage) (AnswerFiled, error) {
	const tool = policy.ToolPutCard
	var a answers.Card
	if found := draftArgs(tool, raw, &a); found != nil {
		return AnswerFiled{Findings: found}, nil
	}
	var given map[string]json.RawMessage
	if found := draftArgs(tool, raw, &given); found != nil {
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
	var refused string
	var found []string
	var d PlanDraft
	isNew, unchanged := false, false
	err = r.store.EditPlanDraft(ctx, f.t.ID, f.st.revision, func(draft *PlanDraft) (bool, error) {
		merged := map[string]json.RawMessage{}
		i := slices.IndexFunc(draft.Items, func(it DraftItem) bool { return it.Kind == draftCard && it.ID == a.Key })
		switch n := len(draftCards(*draft)); {
		case i >= 0:
			if err := json.Unmarshal(draft.Items[i].Body, &merged); err != nil {
				return false, fmt.Errorf("draft card %s: %w", a.Key, err)
			}
		case n >= f.shape.MaxCards:
			refused = fmt.Sprintf("%s: the draft holds %d cards, the bound of a round. Fold the work into a card it holds, or leave it to a later round", tool, n)
			return false, nil
		default:
			isNew = true
		}
		maps.Copy(merged, given)
		b, err := json.Marshal(merged)
		if err != nil {
			return false, err
		}
		var c plans.PlanCard
		if err := json.Unmarshal(b, &c); err != nil {
			return false, fmt.Errorf("draft card %s: %w", a.Key, err)
		}
		if i >= 0 {
			var was plans.PlanCard
			if err := json.Unmarshal(draft.Items[i].Body, &was); err != nil {
				return false, fmt.Errorf("draft card %s: %w", a.Key, err)
			}
			if reflect.DeepEqual(was, c) {
				unchanged, found, d = true, draft.Items[i].Findings, *draft
				return false, nil
			}
		}
		found = cardFindings(c, f.v.Document.Limits, pins)
		c.Image = cardImage(c.Image)
		key := cardBriefKey(f.t.ID, c.Key)
		briefs, err := cardBrief(&c, refs, r.briefs.Try(key))
		if err != nil {
			briefs = []string{"plan: card " + c.Key + ": " + brief.UnreadRefs(err)}
		}
		if len(briefs) > 0 {
			r.briefs.Refused(key)
		}
		found = append(found, briefs...)
		body, err := json.Marshal(c)
		if err != nil {
			return false, err
		}
		it := DraftItem{Kind: draftCard, ID: c.Key, Pos: lastPos(*draft, draftCard) + 1, Body: body, Findings: found}
		if i >= 0 {
			it.Pos = draft.Items[i].Pos
			draft.Items[i] = it
		} else {
			draft.Items = append(draft.Items, it)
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
	if !unchanged {
		r.timeline.RecordRow(ctx, f.t.ID, kernel.EventPlanItem, kernel.FactoryDecider, kernel.ViaFactoryd,
			map[string]any{"step": step, "kind": draftCard, "id": a.Key, "op": "put", "findings": len(found)})
	}
	_, lacks, err := draftHandIn(f, d)
	if err != nil {
		return AnswerFiled{}, err
	}
	delete(given, "key")
	var b strings.Builder
	switch {
	case unchanged:
		fmt.Fprintf(&b, "card %s is unchanged: it holds every field given. ", a.Key)
	case isNew:
		fmt.Fprintf(&b, "stored card %s (new). ", a.Key)
	default:
		fmt.Fprintf(&b, "stored card %s (changed: %s). ", a.Key, strings.Join(slices.Sorted(maps.Keys(given)), ", "))
	}
	if len(found) == 0 {
		b.WriteString("No findings on this card.\n")
	} else {
		fmt.Fprintf(&b, "%s on this card:\n- %s\nPut %s again with the fields that fix them.\n", textutil.Plural(len(found), "finding", "findings"), strings.Join(found, "\n- "), a.Key)
	}
	b.WriteString(handInLine(lacks))
	return AnswerFiled{Text: b.String()}, nil
}

// handInLine is what the hand-in of a draft still lacks, in one line.
func handInLine(lacks []string) string {
	if len(lacks) == 0 {
		return "The hand-in would pass: hand it in with " + policy.ToolFileCards + "."
	}
	return fmt.Sprintf("The hand-in still lacks %s: %s shows them.", textutil.Plural(len(lacks), "thing", "things"), policy.ToolPlanList)
}

// readItem answers plan_read on draft d: the card as put_card takes it,
// its state and its findings.
func readItem(d PlanDraft, raw json.RawMessage) AnswerFiled {
	const tool = policy.ToolPlanRead
	var a answers.PlanRead
	if found := draftArgs(tool, raw, &a); found != nil {
		return AnswerFiled{Findings: found}
	}
	if found := ofCard(tool, a.Of); found != nil {
		return AnswerFiled{Findings: found}
	}
	i := slices.IndexFunc(d.Items, func(it DraftItem) bool { return it.Kind == draftCard && it.ID == a.ID })
	if i < 0 {
		return AnswerFiled{Findings: []string{noItem(tool, a.ID)}}
	}
	it := d.Items[i]
	var c answers.Card
	var stamps plans.PlanCard
	if json.Unmarshal(it.Body, &c) != nil || json.Unmarshal(it.Body, &stamps) != nil {
		return AnswerFiled{Findings: []string{fmt.Sprintf("%s: card %s does not decode: put it again", tool, a.ID)}}
	}
	body, _ := json.MarshalIndent(c, "", "  ")
	var b strings.Builder
	fmt.Fprintf(&b, "card %s: drafted", a.ID)
	if stamps.Unchecked {
		b.WriteString(", its brief filed unchecked")
	}
	fmt.Fprintf(&b, ", %s.\n```json\n%s\n```\n", textutil.Plural(len(it.Findings), "finding", "findings"), body)
	if len(it.Findings) > 0 {
		b.WriteString("Findings:\n- " + strings.Join(it.Findings, "\n- ") + "\n")
	}
	return AnswerFiled{Text: b.String()}
}

// dropItem answers plan_drop on the draft of plan f: the card leaves it,
// with the reason on its row.
func (r *planning) dropItem(ctx context.Context, f planFiling, step string, raw json.RawMessage) (AnswerFiled, error) {
	const tool = policy.ToolPlanDrop
	var a answers.PlanDrop
	if found := draftArgs(tool, raw, &a); found != nil {
		return AnswerFiled{Findings: found}, nil
	}
	if found := ofCard(tool, a.Of); found != nil {
		return AnswerFiled{Findings: found}, nil
	}
	reason := strings.TrimSpace(a.Reason)
	if n := utf8.RuneCountInString(reason); n == 0 || n > answers.MaxDropReason || strings.ContainsAny(reason, "\r\n") {
		return AnswerFiled{Findings: []string{fmt.Sprintf("%s: give a reason, one line: what makes %s needless", tool, a.ID)}}, nil
	}
	var d PlanDraft
	dropped := false
	err := r.store.EditPlanDraft(ctx, f.t.ID, f.st.revision, func(draft *PlanDraft) (bool, error) {
		i := slices.IndexFunc(draft.Items, func(it DraftItem) bool { return it.Kind == draftCard && it.ID == a.ID })
		if i < 0 {
			return false, nil
		}
		draft.Items, dropped = slices.Delete(draft.Items, i, i+1), true
		d = *draft
		return true, nil
	})
	switch {
	case err != nil:
		no, err := handedIn(tool, err)
		return AnswerFiled{Findings: no}, err
	case !dropped:
		return AnswerFiled{Findings: []string{noItem(tool, a.ID)}}, nil
	}
	r.timeline.RecordRow(ctx, f.t.ID, kernel.EventPlanItem, kernel.FactoryDecider, kernel.ViaFactoryd,
		map[string]any{"step": step, "kind": draftCard, "id": a.ID, "op": "drop", "findings": 0, "reason": reason})
	var needs []string
	for _, c := range draftCards(d) {
		if slices.Contains(c.DependsOn, a.ID) {
			needs = append(needs, c.Key)
		}
	}
	if len(needs) == 0 {
		return AnswerFiled{Text: fmt.Sprintf("dropped card %s. No card's depends_on names it.", a.ID)}, nil
	}
	return AnswerFiled{Text: fmt.Sprintf("dropped card %s. Cards whose depends_on names it: %s.", a.ID, strings.Join(needs, ", "))}, nil
}

// ofCard refuses of, the kind a draft tool names, when it is no card.
func ofCard(tool, of string) []string {
	if of == draftCard {
		return nil
	}
	return []string{fmt.Sprintf("%s: of %q: this step's draft holds cards: give of card", tool, of)}
}

// noItem refuses a call of tool on card id, which the draft does not hold.
func noItem(tool, id string) string {
	return fmt.Sprintf("%s: the draft holds no card %s. %s names the cards it holds", tool, id, policy.ToolPlanList)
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

// draftCards are the cards draft d holds, in their order; a body that
// does not decode is left out.
func draftCards(d PlanDraft) []plans.PlanCard {
	var out []plans.PlanCard
	for _, it := range d.Items {
		var c plans.PlanCard
		if it.Kind == draftCard && json.Unmarshal(it.Body, &c) == nil {
			out = append(out, c)
		}
	}
	return out
}

// draftHandIn is the cards step's hand-in run dry on draft d of plan f:
// the plan the held parts and the draft's cards make, filed with no
// outline and no questions, as handInFindings judges it, and its
// findings: the ones each card was stored with, then the plan's.
func draftHandIn(f planFiling, d PlanDraft) (plans.Plan, []string, error) {
	parts, err := draftParts(d)
	if err != nil {
		return plans.Plan{}, nil, err
	}
	delete(parts, stepPlanCards)
	p, err := assemblePlan(f.path, f.st.newest, parts, draftCards(d))
	if err != nil {
		return plans.Plan{}, nil, err
	}
	p.Spec = withRules(p.Spec, f.architectRules)
	p, found := handInFindings(f.st, f.shape, p, cardsFound(d))
	return p, found, nil
}

// cardsFound are the findings draft d's cards were stored with, in their
// order.
func cardsFound(d PlanDraft) []string {
	var found []string
	for _, it := range d.Items {
		if it.Kind == draftCard {
			found = append(found, it.Findings...)
		}
	}
	return found
}

// draftIndex is draft d as its rows, the plan p it makes and the hand-in's
// findings on it: the spec, the criteria and the cards, or the cards alone.
func draftIndex(p plans.Plan, d PlanDraft, found []string, cardsOnly bool) string {
	var b strings.Builder
	if !cardsOnly {
		b.WriteString("The plan draft")
		if p.Round > 1 {
			fmt.Fprintf(&b, " of round %d", p.Round)
		}
		b.WriteString(".\n")
		if s := p.Spec; s == nil {
			b.WriteString("Spec: none.\n")
		} else {
			deploy := "no"
			if s.Deploy {
				deploy = "yes"
			}
			outcome := "empty"
			if n := utf8.RuneCountInString(s.Outcome); n > 0 {
				outcome = fmt.Sprintf("set (%d characters)", n)
			}
			off := "none"
			if len(s.RulesOff) > 0 {
				off = strings.Join(s.RulesOff, ", ")
			}
			fmt.Fprintf(&b, "Spec: outcome %s, glossary %d, deploy %s, rules off %s.\n", outcome, len(s.Glossary), deploy, off)
		}
		cited := citations(p)
		fmt.Fprintf(&b, "Criteria: %d\n", len(p.Criteria))
		rows := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		for _, c := range p.Criteria {
			fmt.Fprintf(rows, "  %s\t%s\tcited by %s\t%q\n", c.ID, c.Kind, orNone(cited[c.ID]), PromiseLine(c))
		}
		_ = rows.Flush()
		var settled []string
		for _, c := range p.Cards {
			if c.Round < p.Round {
				settled = append(settled, c.Key)
			}
		}
		if len(settled) > 0 {
			fmt.Fprintf(&b, "Merged cards of earlier rounds, kept as they are: %s.\n", strings.Join(settled, ", "))
		}
	}
	cards := slices.DeleteFunc(slices.Clone(d.Items), func(it DraftItem) bool { return it.Kind != draftCard })
	if len(cards) == 0 {
		fmt.Fprintf(&b, "Cards: none. %s stores the first.\n", policy.ToolPutCard)
	} else {
		fmt.Fprintf(&b, "Cards: %d\n", len(cards))
		rows := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		for _, it := range cards {
			var c plans.PlanCard
			_ = json.Unmarshal(it.Body, &c)
			var cites []string
			for _, item := range c.Acceptance {
				if item.Criterion != "" && !slices.Contains(cites, item.Criterion) {
					cites = append(cites, item.Criterion)
				}
			}
			state := textutil.Plural(len(it.Findings), "finding", "findings")
			if c.Unchecked {
				state += ", brief unchecked"
			}
			fmt.Fprintf(rows, "  %s\t%s\tdepends on %s\tcites %s\t%s\t%q\n", it.ID, c.Role, orNone(c.DependsOn), orNone(cites), state, c.Title)
		}
		_ = rows.Flush()
	}
	if len(found) == 0 {
		b.WriteString("The hand-in, filed with no outline, would pass.")
		return b.String()
	}
	b.WriteString("The hand-in, filed with no outline, would refuse:\n  - " + strings.Join(found, "\n  - "))
	return b.String()
}

// orNone is words joined by commas, "-" for none.
func orNone(words []string) string {
	if len(words) == 0 {
		return "-"
	}
	return strings.Join(words, ", ")
}
