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
	"strings"
	"text/tabwriter"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// draftCard is the kind of a plan draft's card items.
const draftCard = "card"

// draftSteps are the planner steps each draft tool serves.
var draftSteps = map[string][]string{
	policy.ToolPutCard:  {stepPlanCards, StepPlanReplan},
	policy.ToolPlanList: {stepPlanCards, StepPlanReplan},
	policy.ToolPlanRead: {stepPlanCards, StepPlanReplan},
	policy.ToolPlanDrop: {stepPlanCards, StepPlanReplan},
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
// copy: the revision's cards in its order, but each whose card is a row of
// the record (stoppedState), and an in-work card with the entry it runs
// on, the one of the revision it started against. A draft that copied the newest is continued,
// so a session cut short loses nothing; a plan with no revision keeps its
// draft as it is.
func (r *planning) copyDraft(ctx context.Context, f planFiling) error {
	if f.st.newest == nil {
		return nil
	}
	err := r.store.EditPlanDraft(ctx, f.t.ID, f.st.revision, func(d *PlanDraft) (bool, error) {
		if d.Base == f.st.revision {
			return false, nil
		}
		*d = PlanDraft{TaskID: d.TaskID, Base: f.st.revision, Plan: json.RawMessage("{}")}
		for _, c := range f.st.newest.Cards {
			if k, ok := f.st.recordCard(c.Key); ok && stoppedState(f.st, k) != "" {
				continue
			}
			if e, ok := f.st.started[c.Key]; ok && !sameEntry(c, e) {
				e.FollowUps = c.FollowUps
				c = e
			}
			body, err := json.Marshal(c)
			if err != nil {
				return false, err
			}
			d.Items = append(d.Items, DraftItem{Kind: draftCard, ID: c.Key, Pos: len(d.Items) + 1, Body: body})
		}
		return true, nil
	})
	var h *HandedIn
	if errors.As(err, &h) {
		return nil
	}
	return err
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
	p, found, err := draftHandIn(f, d)
	if err != nil {
		return AnswerFiled{}, err
	}
	if tool == policy.ToolPlanRead {
		return readItem(f.st, d, p, raw), nil
	}
	var a answers.PlanList
	if found := draftArgs(tool, raw, &a); found != nil {
		return AnswerFiled{Findings: found}, nil
	}
	if a.Of != "" && a.Of != "cards" {
		return AnswerFiled{Findings: []string{tool + `: of names one list of the draft, cards, or none for the whole draft`}}, nil
	}
	return AnswerFiled{Text: draftRows(f.st, p, d, a.Of == "cards") + handInTail(step, found)}, nil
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
		switch n := len(roundOf(draftCards(*draft), filingRound(f.st.step, f.st.newest))); {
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
		var held *plans.PlanCard
		if i >= 0 {
			var was plans.PlanCard
			if err := json.Unmarshal(draft.Items[i].Body, &was); err != nil {
				return false, fmt.Errorf("draft card %s: %w", a.Key, err)
			}
			if reflect.DeepEqual(was, c) {
				unchanged, found, d = true, draft.Items[i].Findings, *draft
				return false, nil
			}
			held = &was
		}
		_, from := given["from"]
		if refused = putRefusal(f.st, *draft, c, held, from); refused != "" {
			return false, nil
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
	b.WriteString(handInLine(step, lacks))
	return AnswerFiled{Text: b.String()}, nil
}

// handInLine is what the hand-in of step's draft still lacks, in one line.
func handInLine(step string, lacks []string) string {
	if len(lacks) == 0 {
		return "The hand-in would pass: hand it in with " + plannerTools[step] + "."
	}
	return fmt.Sprintf("The hand-in still lacks %s: %s shows them.", textutil.Plural(len(lacks), "thing", "things"), policy.ToolPlanList)
}

// roundOf are the cards of cards that round files: those a revision of an
// earlier round stamped stay as they are.
func roundOf(cards []plans.PlanCard, round int) []plans.PlanCard {
	return slices.DeleteFunc(cards, func(c plans.PlanCard) bool { return c.Round != 0 && c.Round < round })
}

// putRefusal is the refusal of a put that makes card c in draft d of the
// plan whose record is st, "" for none: what a replan may not change,
// judged on the one card. held is the card d holds under c's key, nil for
// none; from tells whether the put gives c's from.
func putRefusal(st replanState, d PlanDraft, c plans.PlanCard, held *plans.PlanCard, from bool) string {
	const tool = policy.ToolPutCard
	off := revertKeys(d)
	k, row := st.recordCard(c.Key)
	switch ended := stoppedState(st, k); {
	case row && slices.Contains(off, c.Key):
		return fmt.Sprintf("%s: card %s comes off main with this replan, so the draft holds it no more and its key is spent. Put new work under a new key", tool, c.Key)
	case row && st.merged[k.ID] && !st.reverted[k.ID]:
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
			return fmt.Sprintf("%s: card %s started against revision %d, so its entry stays as revision %d has it. Leave it, or %s it to stop it", tool, c.Key, k.PlanRevision, k.PlanRevision, policy.ToolPlanDrop)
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
		return fmt.Sprintf("%s: card %s has a card row and names from. Put the card under a new key", tool, c.Key)
	case !known:
		return fmt.Sprintf("%s: from %s names no card of this plan's record. Name an old card's key, or #<issue> of a card the record lists without a key", tool, c.From)
	case slices.Contains(off, c.From):
		return fmt.Sprintf("%s: from %s, which this replan takes off main: its work leaves main only after the hand-in. Start from main, or leave from out", tool, c.From)
	case st.merged[x.ID] && !st.reverted[x.ID]:
		return fmt.Sprintf("%s: from %s, which merged: its work is on main, so leave from out and start from main", tool, c.From)
	case slices.ContainsFunc(d.Items, func(it DraftItem) bool { return it.Kind == draftCard && it.ID == c.From }):
		return fmt.Sprintf("%s: from %s, which the draft still holds: %s %s first, or leave from out", tool, c.From, policy.ToolPlanDrop, c.From)
	}
	return ""
}

// revertKeys are the keys of the cards the revert part of draft d takes
// off main, in its order.
func revertKeys(d PlanDraft) []string {
	parts, err := draftParts(d)
	if err != nil {
		return nil
	}
	var a answers.RevertAnswer
	if raw, ok := parts[stepPlanRevert]; !ok || json.Unmarshal(raw, &a) != nil {
		return nil
	}
	var keys []string
	for _, c := range a.Cards {
		keys = append(keys, c.Key)
	}
	return keys
}

// readItem answers plan_read on draft d of the plan whose record is st and
// which makes plan p: a card as put_card takes it, its state and its
// findings, or the spec with its summary and outline, or the criteria, as
// p holds them.
func readItem(st replanState, d PlanDraft, p plans.Plan, raw json.RawMessage) AnswerFiled {
	const tool = policy.ToolPlanRead
	var a answers.PlanRead
	if found := draftArgs(tool, raw, &a); found != nil {
		return AnswerFiled{Findings: found}
	}
	var whole any
	switch a.Of {
	case "spec":
		whole = struct {
			Spec    *plans.Spec `json:"spec"`
			Summary string      `json:"summary"`
			Outline []string    `json:"outline,omitempty"`
		}{p.Spec, p.Summary, p.Outline}
	case "criteria":
		whole = struct {
			Criteria []plans.PlanCriterion `json:"criteria"`
		}{p.Criteria}
	}
	if whole != nil {
		body, _ := json.MarshalIndent(whole, "", "  ")
		return AnswerFiled{Text: fmt.Sprintf("The plan's %s, as the hand-in files them:\n```json\n%s\n```\n", a.Of, body)}
	}
	if found := ofCard(tool, a.Of); found != nil {
		return AnswerFiled{Findings: found}
	}
	i := slices.IndexFunc(d.Items, func(it DraftItem) bool { return it.Kind == draftCard && it.ID == a.ID })
	if i < 0 {
		if k, ok := st.recordCard(a.ID); ok && k.PlanKey != "" {
			if ended := stoppedState(st, k); ended != "" {
				return AnswerFiled{Text: fmt.Sprintf("card %s (#%d) is a row of the plan's record, no card of the draft: it %s. Its key is spent; its record is card-%d.md in your clone.\n", a.ID, k.IssueNumber, endedLine(ended), k.IssueNumber)}
			}
		}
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
	fmt.Fprintf(&b, "card %s: %s", a.ID, rowCell(st, a.ID))
	if stamps.Unchecked {
		b.WriteString(", its brief filed unchecked")
	}
	fmt.Fprintf(&b, ", %s.\n```json\n%s\n```\n", textutil.Plural(len(it.Findings), "finding", "findings"), body)
	if len(it.Findings) > 0 {
		b.WriteString("Findings:\n- " + strings.Join(it.Findings, "\n- ") + "\n")
	}
	return AnswerFiled{Text: b.String()}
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

// dropItem answers plan_drop on the draft of plan f: the card leaves it,
// with the reason on its row. A merged card on main stays, but the
// integration card, which a revision that adds cards replaces; a card a
// human holds stays, for only a human closes it.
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
	if k, ok := f.st.recordCard(a.ID); ok && k.Held() {
		v, err := holdView(ctx, r.store, k)
		if err != nil {
			return AnswerFiled{}, err
		}
		return AnswerFiled{Findings: []string{fmt.Sprintf("%s: card %s (#%d) is %s. Only a human closes a held card, so it stays in the plan and takes the entry this revision gives it. "+
			"If the plan no longer needs it, ask in a question of this revision that the human close it or press “Release the hold” on the opened card", tool, a.ID, k.IssueNumber, v.Line)}}, nil
	}
	var d PlanDraft
	var refused string
	dropped := false
	err := r.store.EditPlanDraft(ctx, f.t.ID, f.st.revision, func(draft *PlanDraft) (bool, error) {
		i := slices.IndexFunc(draft.Items, func(it DraftItem) bool { return it.Kind == draftCard && it.ID == a.ID })
		if i < 0 {
			return false, nil
		}
		var c plans.PlanCard
		if err := json.Unmarshal(draft.Items[i].Body, &c); err != nil {
			return false, fmt.Errorf("draft card %s: %w", a.ID, err)
		}
		if rowState(f.st, a.ID) == rowDone && c.Role != kernel.RoleIntegration {
			refused = fmt.Sprintf("%s: card %s is merged and on main. A human's replan that takes work off main can take it off", tool, a.ID)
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
	case refused != "":
		return AnswerFiled{Findings: []string{refused}}, nil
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
	text := fmt.Sprintf("dropped card %s. No card's depends_on names it.", a.ID)
	if len(needs) > 0 {
		text = fmt.Sprintf("dropped card %s. Cards whose depends_on names it: %s.", a.ID, strings.Join(needs, ", "))
	}
	if rowState(f.st, a.ID) == rowInWork {
		text += " Its card stops when the plan is handed in."
	}
	return AnswerFiled{Text: text}, nil
}

// ofCard refuses of, the kind a draft tool names, when it is no card.
func ofCard(tool, of string) []string {
	if of == draftCard {
		return nil
	}
	if tool == policy.ToolPlanRead {
		return []string{fmt.Sprintf("%s: of %q: give of card with a card's key, or of spec or criteria", tool, of)}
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

// draftHandIn is the hand-in of the draft's last step run dry on draft d
// of plan f: the plan the held parts and the draft's cards make, as
// handInFindings judges it, and its findings: the ones each card was
// stored with, then the plan's. The cards step's dry run files no outline
// and no questions; a replan's keeps what its held part does not give.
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

// draftRows are the rows of draft d of the plan whose record is st and
// which makes plan p: the spec, the criteria and the cards, or the cards
// alone. A card row shows its state in the record; the record's cards
// that ended, which the draft no longer holds, and the cards a revert
// takes off main follow.
func draftRows(st replanState, p plans.Plan, d PlanDraft, cardsOnly bool) string {
	var b strings.Builder
	if !cardsOnly {
		b.WriteString("The plan draft")
		if p.Round > 1 {
			fmt.Fprintf(&b, " of round %d", p.Round)
		}
		if d.Base > 0 {
			fmt.Fprintf(&b, ", a copy of revision %d", d.Base)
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
			fmt.Fprintf(&b, "Spec: outcome %s, glossary %d, deploy %s, rules off %s. %s spec shows it whole.\n", outcome, len(s.Glossary), deploy, off, policy.ToolPlanRead)
		}
		cited := citations(p)
		fmt.Fprintf(&b, "Criteria: %d\n", len(p.Criteria))
		rows := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		for _, c := range p.Criteria {
			fmt.Fprintf(rows, "  %s\t%s\tcited by %s\t%q\n", c.ID, c.Kind, orNone(cited[c.ID]), PromiseLine(c))
		}
		_ = rows.Flush()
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
			fmt.Fprintf(rows, "  %s\t%s\t%s\tdepends on %s\tcites %s\t%s\t%q\n", it.ID, c.Role, rowCell(st, it.ID), orNone(c.DependsOn), orNone(cites), state, c.Title)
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
		b.WriteString("Ended, rows of the record and no cards of the draft: their keys are spent.\n")
		rows := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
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
		fmt.Fprintf(&b, "Coming off main after the hand-in: %s.\n", strings.Join(off, ", "))
	}
	return b.String()
}

// handInTail is what the hand-in of step would do with the draft, whose
// dry run found found.
func handInTail(step string, found []string) string {
	head := "The hand-in"
	if step == stepPlanCards {
		head += ", filed with no outline,"
	}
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
