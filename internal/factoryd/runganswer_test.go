package factoryd

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// answerFacts are seeded facts of a card at its budget floor with two
// findings: rung 3 answers reverify, extend, successor, replan, close and
// note on them.
var answerFacts = CaseFacts{Head: "h1", PR: 9, PROpen: true, Checks: "green", ReviewApproved: true, Attempts: 3, SessionCap: 3,
	AgentTimeS: 900, AgentTimeCapS: 1800, BudgetEUR: 5, SpentEUR: 5, LeftEUR: 0, FloorEUR: 0.3, CeilingEUR: 5, MonthLeftEUR: 40,
	Findings: []string{idA, idB}}

// wantReasonKinds is the closed enum of reason_kind: every case kind in
// the order cases.go declares them, then the check-in's reason constants.
var wantReasonKinds = []string{
	"session_cap", "agent_time_cap", "budget_floor", "day_cap",
	"month_cap", "factory_month_cap", "project_cap", "checkin_human", "checkin_share", "checkin_failed",
	"gate_stop", "findings_repeated", "dependency_closed", "dependency_failed",
	"wait_expired", "pod_never_started", "provider_refused", "no_answer",
	"content_filter", "image_wait", "screening_suspect", "agent_escalate",
	"agent_request_info", "plan_question", "plan_confirmation", "merge_approval",
	"human_card", "other", "monitor_flag", "judgment_budget",
	"policy_class", "red_main", "roll_held", "config_refused", "plan_criteria", "plan_held", "provider_freeze",
	"platform_fault", "platform_deaths", "provider_outage", "wake_reply", "goal_conflict", "spend_above_policy", "access_factory_lacks",
}

// answerPart is schema's part named part, failing the test when the
// schema holds no such part.
func answerPart(t *testing.T, schema map[string]any, part string) map[string]any {
	t.Helper()
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("the schema holds no properties: %v", schema["properties"])
	}
	got, ok := props[part].(map[string]any)
	if !ok {
		t.Fatalf("the schema holds no %s: %v", part, props[part])
	}
	return got
}

// answerEnum is part's enum as a list of strings, failing the test when
// part holds none.
func answerEnum(t *testing.T, schema map[string]any, part string) []string {
	t.Helper()
	got, ok := answerPart(t, schema, part)["enum"].([]string)
	if !ok {
		t.Fatalf("the schema's %s holds no enum of strings: %v", part, answerPart(t, schema, part)["enum"])
	}
	return got
}

// Code sets rung 1's reason_kind from the case kind: an answer to a
// budget case stores budget_floor, whether the model names none or names
// gate_stop.
func TestRung1ReasonKindIsTheCaseKind(t *testing.T) {
	f := CaseFacts{Kind: CaseBudgetFloor}
	decision := decisionEnum(f, 1)[0]
	recommend := decision
	if decision == RungHandUp {
		recommend = decisionEnum(f, 2)[0]
	}
	for _, named := range []string{"", `"reason_kind":"gate_stop",`} {
		a, err := ParseRungAnswer(f, 1, fmt.Sprintf(`{"decision":%q,%s"verdicts":{},"note":"the floor","recommendation":{"action":%q,"grounds":"it keeps the card under its floor"}}`, decision, named, recommend))
		if err != nil {
			t.Fatal(err)
		}
		if a.ReasonKind != string(CaseBudgetFloor) {
			t.Errorf("answer naming %q: reason_kind = %q, want %q: code sets rung 1's from the case kind", named, a.ReasonKind, CaseBudgetFloor)
		}
	}
}

// answerRequired is schema's required list as an array of strings,
// failing the test when it is anything else.
func answerRequired(t *testing.T, schema map[string]any) []string {
	t.Helper()
	got, ok := schema["required"].([]string)
	if !ok {
		t.Fatalf("required is %T, want an array of strings: %v", schema["required"], schema["required"])
	}
	return got
}

// The schema's decision enum is the offered action names of the rung in
// table order, then hand_up below the human's rung, the recommendation's
// enum is the offered actions of the rung and every rung above it,
// reason_kind is the closed enum of the case kinds and the check
// reasons, and every required list is an array of strings.
func TestAnswerSchemaDerivesFromOffered(t *testing.T) {
	noFindings := answerFacts
	noFindings.Findings = nil
	// the union of the actions offered from the rung itself up to the human's
	handUpWant := map[int][]string{
		0: {ActRouteApproval, ActReverify, ActExtend, ActSuccessor, ActReplan, ActClose, ActWithdraw, ActNote},
		1: {ActRouteApproval, ActReverify, ActExtend, ActSuccessor, ActReplan, ActClose, ActNote},
		2: {ActRouteApproval, ActReverify, ActExtend, ActSuccessor, ActReplan, ActClose, ActNote},
		3: {ActReverify, ActExtend, ActSuccessor, ActReplan, ActClose, ActNote},
	}
	for _, c := range []struct {
		name string
		f    CaseFacts
	}{
		{"two findings", answerFacts},
		{"no findings", noFindings},
	} {
		for rung := 0; rung <= 3; rung++ {
			schema := AnswerSchema(c.f, rung)
			offered := offeredNames(c.f, rung)
			wantDecision := slices.Clone(offered)
			if rung < 3 {
				wantDecision = append(wantDecision, RungHandUp)
			}
			if got := answerEnum(t, schema, "decision"); !slices.Equal(got, wantDecision) {
				t.Errorf("%s, rung %d: the decision enum is %v, want the offered actions, then hand_up below the human's rung: %v", c.name, rung, got, wantDecision)
			}
			if got, want := answerEnum(t, answerPart(t, schema, "recommendation"), "action"), handUpWant[rung]; !slices.Equal(got, want) {
				t.Errorf("%s, rung %d: the recommendation's action enum is %v, want %v", c.name, rung, got, want)
			}
			if rung == 1 {
				if _, there := schema["properties"].(map[string]any)["reason_kind"]; there {
					t.Errorf("%s, rung 1: the schema holds reason_kind, want none: code sets it from the case kind", c.name)
				}
				if got, want := answerRequired(t, schema), []string{"decision", "verdicts", "note", "recommendation"}; !slices.Equal(got, want) {
					t.Errorf("%s, rung 1: required is %v, want %v", c.name, got, want)
				}
			} else {
				if got := answerEnum(t, schema, "reason_kind"); !slices.Equal(got, wantReasonKinds) {
					t.Errorf("%s, rung %d: the reason_kind enum is %v, want %v", c.name, rung, got, wantReasonKinds)
				}
				if got, want := answerRequired(t, schema), []string{"decision", "reason_kind", "verdicts", "note", "recommendation"}; !slices.Equal(got, want) {
					t.Errorf("%s, rung %d: required is %v, want %v", c.name, rung, got, want)
				}
			}
			if got, want := answerRequired(t, answerPart(t, schema, "recommendation")), []string{"action", "grounds"}; !slices.Equal(got, want) {
				t.Errorf("%s, rung %d: the recommendation's required is %v, want %v", c.name, rung, got, want)
			}
			if schema["type"] != "object" || schema["additionalProperties"] != false {
				t.Errorf("%s, rung %d: the schema is %v, want a closed object", c.name, rung, schema)
			}
		}
	}
	// the decision enum is the offered actions of that rung, not of every
	// rung: rung 3 answers the caps, rung 0 routes the approval and
	// withdraws instead of closing
	schema := AnswerSchema(answerFacts, 3)
	if got, want := answerEnum(t, schema, "decision"), []string{ActReverify, ActExtend, ActSuccessor, ActReplan, ActClose, ActNote}; !slices.Equal(got, want) {
		t.Errorf("rung 3's decision enum is %v, want %v", got, want)
	}
	if got, want := answerEnum(t, AnswerSchema(answerFacts, 0), "decision"), []string{ActRouteApproval, ActReverify, ActSuccessor, ActReplan, ActWithdraw, RungHandUp}; !slices.Equal(got, want) {
		t.Errorf("rung 0's decision enum is %v, want %v", got, want)
	}
}

// A pull request that no longer merges into main takes no gate rerun from
// rung 1 or rung 2: their decision enums hold neither route_approval nor
// reverify, which they hold on the same head with no conflict, and still
// hold the answers that start a session, extend and continue.
func TestAMergeConflictTakesNoGateRerunFromTheRungs(t *testing.T) {
	f := rungFacts
	f.ReviewApproved = true
	conflict := f
	conflict.MergeConflict = "the branch conflicts with its base"
	for rung := 1; rung <= 2; rung++ {
		if got := answerDecisions(f, rung); !slices.Contains(got, ActRouteApproval) || !slices.Contains(got, ActReverify) {
			t.Errorf("rung %d, no conflict: decisions %v, want route_approval and reverify among them", rung, got)
		}
		got := answerDecisions(conflict, rung)
		if slices.Contains(got, ActRouteApproval) || slices.Contains(got, ActReverify) {
			t.Errorf("rung %d, conflict: decisions %v hold a gate rerun", rung, got)
		}
		if !slices.Contains(got, ActExtend) || !slices.Contains(got, ActContinue) {
			t.Errorf("rung %d, conflict: decisions %v, want extend and continue among them", rung, got)
		}
	}
}

// The verdicts part is keyed by the facts' finding ids: each id holds
// one of the check-in's three verdicts with the evidence a drop stands
// on, the same evidence object the check-in posts, and its why, and the
// findings themselves are the required list. Facts without findings
// take an empty verdicts object that names no id. The draw is no
// required part of the answer.
func TestAnswerSchemaVerdictsAndDraw(t *testing.T) {
	verdicts := answerPart(t, AnswerSchema(answerFacts, 3), "verdicts")
	props, ok := verdicts["properties"].(map[string]any)
	if !ok {
		t.Fatalf("the verdicts hold no properties: %v", verdicts["properties"])
	}
	if len(props) != 2 || props[idA] == nil || props[idB] == nil {
		t.Fatalf("the verdicts are keyed %v, want exactly %s and %s", props, idA, idB)
	}
	for _, id := range []string{idA, idB} {
		one, ok := props[id].(map[string]any)
		if !ok {
			t.Fatalf("the verdict on %s is %v, want an object", id, props[id])
		}
		if got, want := answerEnum(t, one, "verdict"), []string{CheckConfirmed, CheckDropped, CheckRemark}; !slices.Equal(got, want) {
			t.Errorf("the verdict on %s picks from %v, want %v", id, got, want)
		}
		kind := answerPart(t, answerPart(t, one, "evidence"), "kind")
		if got, ok := kind["enum"].([]string); !ok || !slices.Equal(got, evidenceKinds) {
			t.Errorf("the evidence on %s picks its kind from %v, want %v", id, kind["enum"], evidenceKinds)
		}
		answerPart(t, one, "why")
		if got, want := answerRequired(t, one), []string{"verdict"}; !slices.Equal(got, want) {
			t.Errorf("the verdict on %s requires %v, want %v", id, got, want)
		}
	}
	if got, want := answerRequired(t, verdicts), []string{idA, idB}; !slices.Equal(got, want) {
		t.Errorf("the verdicts require %v, want the findings %v", got, want)
	}
	if verdicts["additionalProperties"] != false {
		t.Errorf("the verdicts take unknown ids: %v", verdicts)
	}
	noFindings := answerFacts
	noFindings.Findings = nil
	empty := answerPart(t, AnswerSchema(noFindings, 3), "verdicts")
	if _, has := empty["properties"]; has {
		t.Errorf("facts without findings still key verdicts: %v", empty["properties"])
	}
	if _, has := empty["required"]; has {
		t.Errorf("facts without findings still require verdicts: %v", empty["required"])
	}
	if slices.Contains(answerRequired(t, AnswerSchema(answerFacts, 3)), "draw") {
		t.Error("the draw is required, want it beside the decision")
	}
}

// answerBody is a valid answer on answerFacts at rung 3, changed by
// edit before it is marshalled.
func answerBody(t *testing.T, edit func(map[string]any)) string {
	t.Helper()
	body := map[string]any{
		"decision":    ActExtend,
		"reason_kind": string(CaseSessionCap),
		"verdicts": map[string]any{
			idA: map[string]any{"verdict": CheckConfirmed},
			idB: map[string]any{"verdict": CheckRemark, "why": "carddigest.go:49 reads as the same shape as idA"},
		},
		"note":           "one red test is left, extend by two sessions",
		"recommendation": map[string]any{"action": ActReverify, "grounds": "the head is green again on a reverify"},
		"draw":           map[string]any{"sessions": 2, "money": true},
	}
	if edit != nil {
		edit(body)
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal the answer: %v", err)
	}
	return string(b)
}

// A valid answer parses into the typed struct, with its verdicts keyed
// by finding id and its draw beside the decision, and the validator
// refuses every answer the schema refuses.
func TestParseRungAnswer(t *testing.T) {
	got, err := ParseRungAnswer(answerFacts, 3, answerBody(t, nil))
	if err != nil {
		t.Fatalf("a valid answer is refused: %v", err)
	}
	if got.Decision != ActExtend || got.ReasonKind != string(CaseSessionCap) || got.Note != "one red test is left, extend by two sessions" {
		t.Errorf("the answer parsed into %+v", got)
	}
	if want := (RungVerdict{verdictCitation: verdictCitation{Verdict: CheckConfirmed}}); got.Verdicts[idA] != want {
		t.Errorf("the verdict on %s is %+v, want %+v", idA, got.Verdicts[idA], want)
	}
	if want := (RungVerdict{verdictCitation: verdictCitation{Verdict: CheckRemark, Why: "carddigest.go:49 reads as the same shape as idA"}}); got.Verdicts[idB] != want {
		t.Errorf("the verdict on %s is %+v, want the remark with its note and no evidence", idB, got.Verdicts[idB])
	}
	if len(got.Verdicts) != 2 {
		t.Errorf("the answer holds %d verdicts, want one per finding", len(got.Verdicts))
	}
	if want := (RungRecommendation{Action: ActReverify, Grounds: "the head is green again on a reverify"}); got.Recommendation != want {
		t.Errorf("the recommendation is %+v, want %+v", got.Recommendation, want)
	}
	if got.Draw == nil || *got.Draw != (RungDraw{Sessions: 2, Money: true}) {
		t.Errorf("the draw is %+v, want 2 sessions' worth with money", got.Draw)
	}
	got, err = ParseRungAnswer(answerFacts, 3, answerBody(t, func(m map[string]any) { m["decision"] = ActReverify; delete(m, "draw") }))
	if err != nil {
		t.Fatalf("a valid answer without a draw is refused: %v", err)
	}
	if got.Draw != nil {
		t.Errorf("the answer without a draw parsed a draw: %+v", got.Draw)
	}
	noFindings := answerFacts
	noFindings.Findings = nil
	if got, err = ParseRungAnswer(noFindings, 3, answerBody(t, func(m map[string]any) { m["verdicts"] = map[string]any{} })); err != nil || len(got.Verdicts) != 0 {
		t.Errorf("an empty verdicts object on facts without findings: %v, %v", got.Verdicts, err)
	}
	for _, c := range []struct {
		name    string
		f       CaseFacts
		rung    int
		text    string
		wantErr string
	}{
		{"not JSON", answerFacts, 3, "not one object", "the answer is not JSON"},
		{"a JSON string", answerFacts, 3, `"extend"`, "not one JSON object"},
		{"a JSON array", answerFacts, 3, `[1]`, "not one JSON object"},
		{"no decision", answerFacts, 3, answerBody(t, func(m map[string]any) { delete(m, "decision") }), "leaves decision out"},
		{"no reason_kind", answerFacts, 3, answerBody(t, func(m map[string]any) { delete(m, "reason_kind") }), "leaves reason_kind out"},
		{"no verdicts", answerFacts, 3, answerBody(t, func(m map[string]any) { delete(m, "verdicts") }), "leaves verdicts out"},
		{"no note", answerFacts, 3, answerBody(t, func(m map[string]any) { delete(m, "note") }), "leaves note out"},
		{"no recommendation", answerFacts, 3, answerBody(t, func(m map[string]any) { delete(m, "recommendation") }), "leaves recommendation out"},
		{"a decision outside the enum", answerFacts, 3, answerBody(t, func(m map[string]any) { m["decision"] = "teleport" }), "is not offered at this rung"},
		{"a decision of another rung", answerFacts, 2, answerBody(t, nil), "is not offered at this rung"},
		{"a reason_kind of free text", answerFacts, 3, answerBody(t, func(m map[string]any) { m["reason_kind"] = "policy class" }), "outside the closed enum"},
		{"a recommended action outside the enum", answerFacts, 3, answerBody(t, func(m map[string]any) {
			m["recommendation"] = map[string]any{"action": "teleport", "grounds": "why"}
		}), "is not offered at this rung"},
		{"a verdict on an id the facts do not hold", answerFacts, 3, answerBody(t, func(m map[string]any) {
			m["verdicts"].(map[string]any)["000000000000"] = map[string]any{"verdict": CheckRemark, "why": "nothing"}
		}), "which the facts do not hold"},
		{"a verdict on facts without findings", noFindings, 3, answerBody(t, func(m map[string]any) {
			m["verdicts"].(map[string]any)["000000000000"] = map[string]any{"verdict": CheckRemark, "why": "nothing"}
		}), "the findings are none"},
		{"a finding without its verdict", answerFacts, 3, answerBody(t, func(m map[string]any) {
			delete(m["verdicts"].(map[string]any), idB)
		}), "holds no verdict on"},
		{"a verdict outside the three", answerFacts, 3, answerBody(t, func(m map[string]any) {
			m["verdicts"].(map[string]any)[idA].(map[string]any)["verdict"] = "maybe"
		}), "is not one of"},
		{"a drop without its evidence", answerFacts, 3, answerBody(t, func(m map[string]any) {
			m["verdicts"].(map[string]any)[idA] = map[string]any{"verdict": CheckDropped, "why": "the line already guards it"}
		}), "a dropped verdict needs its `evidence`"},
		{"a drop whose evidence is a string", answerFacts, 3, answerBody(t, func(m map[string]any) {
			m["verdicts"].(map[string]any)[idA] = map[string]any{"verdict": CheckDropped, "evidence": "x.go:3 at head: the line is gone", "why": "the line is gone"}
		}), "is not one object with its `kind`"},
		{"a drop without its why", answerFacts, 3, answerBody(t, func(m map[string]any) {
			m["verdicts"].(map[string]any)[idA] = map[string]any{"verdict": CheckDropped, "evidence": map[string]any{"kind": EvidenceRecord, "record": 7}}
		}), "a dropped verdict needs its `why`"},
		{"a remark with evidence", answerFacts, 3, answerBody(t, func(m map[string]any) {
			m["verdicts"].(map[string]any)[idB] = map[string]any{"verdict": CheckRemark, "why": "a style preference", "evidence": map[string]any{"kind": EvidenceRecord, "record": 7}}
		}), "it carries its `why` and no `evidence`"},
		{"a count of 0", answerFacts, 3, answerBody(t, func(m map[string]any) {
			m["draw"].(map[string]any)["sessions"] = 0
		}), "a room counts 1 to 5 sessions' worth"},
	} {
		_, err := ParseRungAnswer(c.f, c.rung, c.text)
		if err == nil || !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%s: refusal is %v, want it to name %q", c.name, err, c.wantErr)
		}
	}
}

// The rung's real answer shape parses: a verdict composed as one string,
// the verdict alone or the JSON encoding of the object itself, reads as
// that object, while a verdict with its evidence in one string is the
// free text the typed evidence replaces, and a field the schema does not
// have still refuses. The parser takes exactly the fields the schema
// posts, so a drift between the rung's shape and the schema fails here,
// not in an escalation.
func TestParseRungAnswerTakesTheRungsRealAnswerShape(t *testing.T) {
	for _, c := range []struct {
		name    string
		verdict any
		want    RungVerdict
	}{
		{"the verdict alone", CheckConfirmed, RungVerdict{verdictCitation: verdictCitation{Verdict: CheckConfirmed}}},
		{"the JSON encoding of the object itself", `{"verdict":"` + CheckRemark + `","why":"a style preference"}`, RungVerdict{verdictCitation: verdictCitation{Verdict: CheckRemark, Why: "a style preference"}}},
	} {
		text := answerBody(t, func(m map[string]any) {
			m["verdicts"] = map[string]any{idA: c.verdict, idB: map[string]any{"verdict": CheckRemark, "why": "kept as the object"}}
		})
		got, err := ParseRungAnswer(answerFacts, 3, text)
		if err != nil {
			t.Errorf("%s: the rung's real shape is refused: %v", c.name, err)
			continue
		}
		if got.Verdicts[idA] != c.want {
			t.Errorf("%s: the verdict on %s is %+v, want %+v", c.name, idA, got.Verdicts[idA], c.want)
		}
	}
	for _, c := range []struct {
		name, verdict, wantErr string
	}{
		{"the finding as the verdict", "the finding stands as written", "names none of confirmed, dropped and remark"},
		{"the verdict with its evidence after a colon", CheckDropped + ": x.go:3 at head: the line is gone", "names none of confirmed, dropped and remark"},
		{"the verdict with its evidence after a dash", CheckRemark + " - carddigest.go:49 the same shape as the other", "names none of confirmed, dropped and remark"},
	} {
		_, err := ParseRungAnswer(answerFacts, 3, answerBody(t, func(m map[string]any) {
			m["verdicts"] = map[string]any{idA: c.verdict, idB: map[string]any{"verdict": CheckRemark, "why": "kept as the object"}}
		}))
		if err == nil || !strings.Contains(err.Error(), c.wantErr) || !strings.Contains(err.Error(), "one object with verdict, evidence and why, or the verdict alone as one string") {
			t.Errorf("%s: err = %v, want the string that names no verdict refused with the shape named", c.name, err)
		}
	}
	if _, err := ParseRungAnswer(answerFacts, 3, answerBody(t, func(m map[string]any) { m["finding"] = "main.go:3 reads the flag unchecked" })); err == nil ||
		!strings.Contains(err.Error(), `the answer holds the field "finding", which the schema does not have`) {
		t.Errorf("err = %v, want the finding field the schema does not have refused", err)
	}
	// the drift guard: the parser takes every field the schema posts and
	// no other, so the two vocabularies cannot drift apart silently
	props := AnswerSchema(answerFacts, 3)["properties"].(map[string]any)
	if got, want := slices.Sorted(maps.Keys(props)), []string{"decision", "draw", "model", "note", "reason_kind", "recommendation", "verdicts"}; !slices.Equal(got, want) {
		t.Fatalf("the schema posts %v, want %v", got, want)
	}
	if _, err := ParseRungAnswer(answerFacts, 3, answerBody(t, func(m map[string]any) { m["model"] = "same" })); err != nil {
		t.Errorf("an answer holding every field the schema posts is refused: %v", err)
	}
	one := answerPart(t, answerPart(t, AnswerSchema(answerFacts, 3), "verdicts"), idA)
	if got, want := slices.Sorted(maps.Keys(one["properties"].(map[string]any))), []string{"evidence", "verdict", "why"}; !slices.Equal(got, want) {
		t.Fatalf("a verdict's object posts %v, want %v", got, want)
	}
	if _, err := ParseRungAnswer(answerFacts, 3, answerBody(t, func(m map[string]any) {
		m["verdicts"].(map[string]any)[idA] = map[string]any{"verdict": CheckDropped, "why": "the line is gone", "evidence": map[string]any{"kind": EvidenceAbsent, "path": "x.go", "ref": "head"}}
	})); err != nil {
		t.Errorf("a drop with every field the schema posts is refused: %v", err)
	}
}

// A handover at the cap parses for rung 1 with a room of 1 beside it and
// is refused at the parse without one, so rung 1 is asked again instead of
// handing up for Act to refuse, with the stop, the answers the card holds
// there and the answers the rung may give. By hand: 3 of 3 sessions used, the card's
// draw left holds 2 sessions.
func TestParseRungAnswerRefusesAHandoverAtTheCapWithNoDraw(t *testing.T) {
	f := answerFacts
	f.Kind, f.LeftEUR, f.SpentEUR = CaseSessionCap, 4, 1
	f.CardDrawLeft = policy.Draw{Sessions: 2, AgentTime: time.Hour, EUR: 4}
	f.PoolLeft = policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60}
	handover := func(draw map[string]any) string {
		return answerBody(t, func(m map[string]any) {
			m["decision"], m["model"], m["draw"] = ActHandover, "same", draw
			m["recommendation"] = map[string]any{"action": ActHandover, "grounds": "one session fixes it"}
		})
	}
	if got, err := ParseRungAnswer(f, 1, handover(map[string]any{"sessions": 1, "money": true})); err != nil || got.Decision != ActHandover {
		t.Fatalf("with a draw: %+v, %v; want the handover accepted", got, err)
	}
	_, err := ParseRungAnswer(f, 1, handover(nil))
	// the card has an open pull request, so its cap's face holds a successor
	// beside the extend, the close and the note; the check-in takes the
	// first two
	want := "the answer handover is refused on these facts: the session cap of 3 is reached" +
		" (the card's answers at this stop that the check-in may take: `extend` and `successor`);" +
		" the rung answers with handover, route_approval, reverify, extend, successor and replan, or hand_up when it cannot resolve"
	if err == nil || err.Error() != want {
		t.Fatalf("with no draw: %v, want the refusal naming the cap and the answers: %s", err, want)
	}
}

// A rung's draw is a room: a count of sessions' worth from 1 to 5 and its
// money, both required, and no agent time or EUR. An extend carries its
// room as its args; a draw with agent time is refused for its field, one
// outside the count for its range, and one that leaves its money out for
// that.
func TestRungAnswerSchemaTakesSessionsAndMoney(t *testing.T) {
	draw := answerPart(t, AnswerSchema(answerFacts, 3), "draw")
	parts, ok := draw["properties"].(map[string]any)
	if !ok {
		t.Fatalf("the draw holds no properties: %v", draw["properties"])
	}
	if got := slices.Sorted(maps.Keys(parts)); !slices.Equal(got, []string{"money", "sessions"}) {
		t.Errorf("the draw holds %v, want sessions and money alone", got)
	}
	sessions, _ := parts["sessions"].(map[string]any)
	if sessions["type"] != "integer" || sessions["minimum"] != 1 || sessions["maximum"] != MaxRoomSessions {
		t.Errorf("the draw's sessions are %v, want an integer from 1 to %d", sessions, MaxRoomSessions)
	}
	if money, _ := parts["money"].(map[string]any); money["type"] != "boolean" {
		t.Errorf("the draw's money is %v, want a boolean", money)
	}
	if got, ok := draw["required"].([]string); !ok || !slices.Equal(got, []string{"sessions", "money"}) {
		t.Errorf("the draw requires %v, want sessions and money", draw["required"])
	}
	with := func(d map[string]any) string {
		return answerBody(t, func(m map[string]any) { m["draw"] = d })
	}
	got, err := ParseRungAnswer(answerFacts, 3, with(map[string]any{"sessions": 2, "money": false}))
	if err != nil || got.Draw == nil || *got.Draw != (RungDraw{Sessions: 2, Money: false}) {
		t.Fatalf("a room of 2 without money = %+v, %v", got.Draw, err)
	}
	if res := rungResolution(got, answerFacts); res.Room != nil || res.Args["sessions"] != 2 || res.Args["money"] != false {
		t.Errorf("the extend's resolution = %+v, want its room as its args", res)
	}
	for _, tc := range []struct {
		name string
		draw map[string]any
		want string
	}{
		{"agent time", map[string]any{"sessions": 1, "money": true, "agent_time_s": 60}, `the answer holds the field "agent_time_s", which the schema does not have`},
		{"eur", map[string]any{"sessions": 1, "money": true, "eur": 0.5}, `the answer holds the field "eur", which the schema does not have`},
		{"a count of 0", map[string]any{"sessions": 0, "money": true}, "a room counts 1 to 5 sessions' worth"},
		{"a count of 6", map[string]any{"sessions": 6, "money": true}, "a room counts 1 to 5 sessions' worth"},
		{"a fraction", map[string]any{"sessions": 1.5, "money": true}, "a room counts 1 to 5 sessions' worth"},
		{"no money", map[string]any{"sessions": 1}, "the draw leaves money out"},
	} {
		if _, err := ParseRungAnswer(answerFacts, 3, with(tc.draw)); err == nil || !strings.HasPrefix(err.Error(), tc.want) {
			t.Errorf("%s: %v, want it refused with %q", tc.name, err, tc.want)
		}
	}
	if _, err := ParseRungAnswer(answerFacts, 3, answerBody(t, func(m map[string]any) { delete(m, "draw") })); err == nil ||
		!strings.HasPrefix(err.Error(), "an extend leaves draw out") {
		t.Errorf("an extend with no draw = %v, want it refused naming the draw", err)
	}
}
