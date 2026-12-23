package factoryd

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"

	"encoding/json"
	"errors"
	"math"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// RungEnd is why a rung's step ended.
type RungEnd string

const (
	// RungAnswered: a valid answer with a decision to run.
	RungAnswered RungEnd = "answered"
	// RungHandedUp: the rung judged and answered hand_up.
	RungHandedUp RungEnd = "handed_up"
	// The rung did not judge: a cap, a refused call or refused answers
	// ended it before an answer.
	RungTimeCap    RungEnd = "time_cap"
	RungCallCap    RungEnd = "call_cap"
	RungRefused    RungEnd = "calls_refused"
	RungUnreadable RungEnd = "answers_refused"
	// RungStopped: the case ended while the rung ran, so its next call
	// never came.
	RungStopped RungEnd = "stopped"
)

// RungOutcome is how a rung's step ended: an Answer to run, or handed up.
// A hand_up answer sets HandedUp and keeps the Answer for its
// recommendation; every end that did not judge sets HandedUp with Found
// naming the cause and no Answer. End tells them apart.
type RungOutcome struct {
	Answer   *RungAnswer
	End      RungEnd
	HandedUp bool
	Found    string
	Read     []cases.CaseRead
	CostEUR  float64
}

// runRung asks the model of rung's step for its answer on f: every call
// posts the answer tool beside the evidence tools and the last forces it.
// An answer outside the schema's enums is refused with the refusal named
// and re-asked once, on a forced call past the call cap when it came on
// the last one; a second refusal hands the rung up. It acts on nothing.
func (r *session) runRung(ctx context.Context, chat checkinChat, taskID, alias string, f cases.CaseFacts, rung int, system prompts.Prompt, statement string, evidence []CheckinTool, tools podTools, callCap int, timeCap time.Duration) RungOutcome {
	var parsed RungAnswer
	end := converse(ctx, chat, tools, taskID, alias, conversation{
		System:    system,
		Statement: statement,
		Evidence:  evidence,
		Answer:    RungAnswerTool(f, rung),
		Parse: func(text string) error {
			a, err := ParseRungAnswer(f, rung, text)
			for _, id := range slices.Sorted(maps.Keys(a.Verdicts)) {
				if err == nil {
					v := a.Verdicts[id]
					if err = citeVerdict(ctx, tools, r.scrub, "the verdict on "+id, &v.verdictCitation); err == nil {
						a.Verdicts[id] = v
					}
				}
			}
			parsed = a
			return err
		},
		CallCap:       callCap,
		TimeCap:       timeCap,
		Scrub:         r.scrub,
		RepairPastCap: true,
		DueOwnLine:    true,
	})
	out := RungOutcome{CostEUR: end.CostEUR}
	for _, c := range end.Evidence {
		out.Read = append(out.Read, cases.CaseRead{Tool: c.Name, Args: c.Args, Bytes: c.ResultBytes})
	}
	switch end.Kind {
	case convAnswered:
		out.Answer = &parsed
		out.End = RungAnswered
		if parsed.Decision == cases.RungHandUp {
			out.End, out.HandedUp = RungHandedUp, true
		}
		return out
	case convTimeCap:
		out.End, out.Found = RungTimeCap, "the rung's time cap of "+timeCap.String()+" ended it before an answer"+refusedText(end.Refusals)
	case convCallCap:
		out.End, out.Found = RungCallCap, fmt.Sprintf("the rung's call cap of %d calls ended it before an answer", callCap)+refusedText(end.Refusals)
	case convRefused:
		out.End, out.Found = RungRefused, markProviderRefused+": "+end.Detail
	case convUnreadable:
		out.End, out.Found = RungUnreadable, "the rung's answers were refused twice: "+strings.Join(end.Refusals, "; ")
	case convStopped:
		out.End, out.Found = RungStopped, end.Detail
	}
	out.HandedUp = true
	return out
}

// RungAnswerTool is the answer tool every call of rung's step on f posts:
// its schema the one AnswerSchema derives from f and rung.
func RungAnswerTool(f cases.CaseFacts, rung int) CheckinTool {
	return CheckinTool{Name: CheckinAnswerTool, Description: "your answer, one JSON object as this tool's arguments", Parameters: AnswerSchema(f, rung)}
}

// refusedText closes a cap's Found with the answers the rung had refused.
func refusedText(refusals []string) string {
	if len(refusals) == 0 {
		return ""
	}
	return "; its answer was refused: " + strings.Join(refusals, "; ")
}

// AnswerSchema derives the answer tool's JSON schema from f and rung: the
// decision an enum of the action names Offered lists for the rung and
// hand_up while a rung is above, reason_kind the closed enum
// answerReasonKinds holds, the verdicts an object keyed by the finding
// ids on f, each the check-in's verdictCitation with its verdict closed
// to the three verdicts, a note, a recommendation with its grounds whose
// action is one the rung offers or a rung above can take, an optional
// model for a handover, and an optional draw: the room an extend gives,
// or the room that rides beside the decision. The same facts and rung
// derive the same schema.
func AnswerSchema(f cases.CaseFacts, rung int) map[string]any {
	verdicts := map[string]any{"type": "object", "additionalProperties": false,
		"description": "the verdict on every finding the statement lists, keyed by the finding's id: each value is one object with verdict and evidence, never a string"}
	if len(f.Findings) > 0 {
		props := make(map[string]any, len(f.Findings))
		one := verdictCitationTool.WithEnum("verdict", checkVerdicts).Parameters
		for _, id := range f.Findings {
			props[id] = one
		}
		verdicts["properties"] = props
		verdicts["required"] = slices.Clone(f.Findings)
	}
	s := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"decision": map[string]any{
				"type":        "string",
				"enum":        decisionEnum(f, rung),
				"description": "the action you take, one of the offered actions, or hand_up when you cannot resolve",
			},
			"model": map[string]any{
				"type":        "string",
				"enum":        slices.Clone(cases.HandoverModels),
				"description": "the model of the next session, required with the decision handover",
			},
			"verdicts": verdicts,
			"note":     map[string]any{"type": "string", "description": "the note the answer hands the card"},
			"recommendation": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action":  map[string]any{"type": "string", "enum": actionsFrom(f, rung), "description": "the action the answer recommends: one of the offered actions, or on hand_up one a later step can take"},
					"grounds": map[string]any{"type": "string", "description": "why, in plain words"},
				},
				"required":             []string{"action", "grounds"},
				"additionalProperties": false,
			},
			"draw": map[string]any{
				"type":        "object",
				"description": "more room for the card in sessions' worth of its own time and money, which the factory works out from its sessions: the room the decision extend gives, or the room that rides beside another decision",
				"properties": map[string]any{
					"sessions": map[string]any{"type": "integer", "minimum": 1, "maximum": cases.MaxRoomSessions, "description": "how many sessions' worth"},
					"money":    map[string]any{"type": "boolean", "description": "true to give the money with the time and the starts, false to give the time and the starts alone"},
				},
				"required":             []string{"sessions", "money"},
				"additionalProperties": false,
			},
		},
		"required":             []string{"decision", "verdicts", "note", "recommendation"},
		"additionalProperties": false,
	}
	if rung != 1 {
		s["properties"].(map[string]any)["reason_kind"] = map[string]any{
			"type":        "string",
			"enum":        slices.Clone(answerReasonKinds),
			"description": "the kind of reason the answer answers",
		}
		s["required"] = []string{"decision", "reason_kind", "verdicts", "note", "recommendation"}
	}
	return s
}

// ParseRungAnswer reads the model's answer text against the schema
// AnswerSchema derives for rung on f, and refuses what that schema
// refuses: an answer that is not one JSON object, one that holds a field
// the schema does not have or leaves a required field out, a decision
// outside the rung's offered actions and hand_up, a recommended action
// outside the offered actions (outside the actions of the rungs above on
// a hand_up), a reason_kind outside the closed enum (code sets rung 1's
// from the case kind, whatever the answer names), a verdict on an id
// the facts do not hold, a finding without one or a null one, a verdict
// outside the check-in's three or without its evidence, a draw whose count
// is no whole number from 1 to MaxRoomSessions or that leaves its money
// out, an extend with no draw, and a session's action the action table
// refuses on f (a handover's model among them). A verdict the rung composed as one string — the verdict
// alone, with its evidence after a separator, or the JSON encoding of
// the object itself — reads as that object. The refusal names what the
// answer broke, for runRung's one re-ask.
func ParseRungAnswer(f cases.CaseFacts, rung int, text string) (RungAnswer, error) {
	var raw any
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return RungAnswer{}, fmt.Errorf("the answer is not JSON: %w", err)
	}
	if _, ok := raw.(map[string]any); !ok {
		return RungAnswer{}, errors.New("the answer is not one JSON object")
	}
	var j rungAnswerJSON
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&j); err != nil {
		if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			return RungAnswer{}, fmt.Errorf("the answer holds the field %s, which the schema does not have; the fields are decision, verdicts, model, note, recommendation and draw (a draw holds sessions and money; a recommendation action and grounds; a verdict verdict and evidence), and reason_kind on rung 2", field)
		}
		return RungAnswer{}, fmt.Errorf("the answer is malformed: %w", err)
	}
	offered := answerDecisions(f, rung)
	if rung == 1 {
		kind := string(f.Kind)
		j.ReasonKind = &kind
	}
	switch {
	case j.Decision == nil:
		return RungAnswer{}, errors.New("the answer leaves decision out; the rung answers with " + offeredText(offered) + handUpText(rung))
	case j.ReasonKind == nil:
		return RungAnswer{}, errors.New("the answer leaves reason_kind out")
	case j.Verdicts == nil:
		return RungAnswer{}, errors.New("the answer leaves verdicts out; with no findings it is an empty object")
	case j.Note == nil:
		return RungAnswer{}, errors.New("the answer leaves note out")
	case j.Recommendation == nil:
		return RungAnswer{}, errors.New("the answer leaves recommendation out")
	}
	if enumCheck("decision", *j.Decision, decisionEnum(f, rung)) != nil {
		return RungAnswer{}, fmt.Errorf("decision %q is not offered at this rung: the rung answers with %s%s", *j.Decision, offeredText(offered), handUpText(rung))
	}
	if enumCheck("reason_kind", *j.ReasonKind, answerReasonKinds) != nil {
		return RungAnswer{}, fmt.Errorf("reason_kind %q is outside the closed enum of the case kinds and the check reasons", *j.ReasonKind)
	}
	ids := make(map[string]bool, len(f.Findings))
	for _, id := range f.Findings {
		ids[id] = true
	}
	var unknown []string
	for id := range j.Verdicts {
		if !ids[id] {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		held := strings.Join(f.Findings, ", ")
		if held == "" {
			held = "none"
		}
		return RungAnswer{}, fmt.Errorf("the answer verdicts %s, which the facts do not hold; the findings are %s", textutil.AndList(unknown), held)
	}
	var missing []string
	for _, id := range f.Findings {
		if _, ok := j.Verdicts[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return RungAnswer{}, fmt.Errorf("the answer holds no verdict on %s; every finding needs one", textutil.AndList(missing))
	}
	verdicts := make(map[string]RungVerdict, len(f.Findings))
	for _, id := range f.Findings {
		v := j.Verdicts[id]
		if v == nil {
			return RungAnswer{}, fmt.Errorf("the verdict on %s is null; give it as an object with verdict, evidence and why", id)
		}
		if v.Verdict == nil {
			return RungAnswer{}, fmt.Errorf("the verdict on %s leaves verdict out", id)
		}
		if err := enumCheck("verdict", *v.Verdict, checkVerdicts); err != nil {
			return RungAnswer{}, fmt.Errorf("the verdict %q on %s is not one of %s", *v.Verdict, id, textutil.AndList(checkVerdicts))
		}
		cited, err := v.citation()
		if err != nil {
			return RungAnswer{}, fmt.Errorf("the verdict on %s: %v", id, err)
		}
		if fault := verdictFault(&cited); fault != "" {
			return RungAnswer{}, fmt.Errorf("the verdict on %s: %s", id, fault)
		}
		verdicts[id] = RungVerdict{cited}
	}
	if j.Recommendation.Action == nil {
		return RungAnswer{}, errors.New("the recommendation leaves action out")
	}
	if j.Recommendation.Grounds == nil {
		return RungAnswer{}, errors.New("the recommendation leaves grounds out")
	}
	if faults := cases.GroundsFaults(*j.Recommendation.Grounds); len(faults) > 0 {
		return RungAnswer{}, fmt.Errorf("the recommendation's grounds: %s", strings.Join(faults, " "))
	}
	if enumCheck("action", *j.Recommendation.Action, recommendable(f, rung, *j.Decision)) != nil {
		if *j.Decision == cases.RungHandUp {
			return RungAnswer{}, fmt.Errorf("the recommended action %q is not an action for the rungs above: they answer with %s", *j.Recommendation.Action, offeredText(recommendable(f, rung, cases.RungHandUp)))
		}
		return RungAnswer{}, fmt.Errorf("the recommended action %q is not offered at this rung: the rung answers with %s", *j.Recommendation.Action, offeredText(offered))
	}
	var draw *RungDraw
	switch d := j.Draw; {
	case d == nil && *j.Decision == cases.ActExtend:
		return RungAnswer{}, errors.New("an extend leaves draw out: the draw names its room, sessions from 1 to " + fmt.Sprint(cases.MaxRoomSessions) + " and money true or false")
	case d == nil:
	case d.Sessions == nil || *d.Sessions != math.Trunc(*d.Sessions) || *d.Sessions < 1 || *d.Sessions > cases.MaxRoomSessions:
		return RungAnswer{}, errors.New(cases.RoomCountRefusal)
	case d.Money == nil:
		return RungAnswer{}, errors.New("the draw leaves money out: true gives the money with the time and the starts, false the time and the starts alone")
	default:
		draw = &RungDraw{Sessions: int(*d.Sessions), Money: *d.Money}
	}
	out := RungAnswer{
		Decision:       *j.Decision,
		ReasonKind:     *j.ReasonKind,
		Verdicts:       verdicts,
		Note:           *j.Note,
		Recommendation: RungRecommendation{Action: *j.Recommendation.Action, Grounds: *j.Recommendation.Grounds},
		Draw:           draw,
	}
	if j.Model != nil {
		out.Model = *j.Model
	}
	if a, ok := cases.ActionByName(out.Decision); ok && out.Decision != cases.ActExtend && slices.Contains(sessionActions, out.Decision) {
		// a session's action the facts leave no room for is asked again, not
		// handed up for Act to refuse
		if why := a.Refusal(f.ForRung(rung), rung, rungResolution(out, f)); why != "" {
			return RungAnswer{}, fmt.Errorf("the answer %s is refused on these facts: %s; the rung answers with %s%s", out.Decision, why, offeredText(offered), handUpText(rung))
		}
	}
	return out, nil
}
