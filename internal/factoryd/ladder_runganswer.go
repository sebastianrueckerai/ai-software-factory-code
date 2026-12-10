package factoryd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// The rung answer contract: the JSON schema of the answer tool a rung's
// model call is forced through, the typed answer its arguments parse
// into, and the validator that refuses an answer outside the schema's
// enums. All pure functions on CaseFacts; the conversation that asks and
// the re-ask on a refusal are runRung's business.

// answerReasonKinds is the closed enum of an answer's reason_kind: every
// case kind, then the check-in's reason constants, the shapes of a stop
// only a human can act on; the policy class is a case kind and listed once.
// A new kind joins CaseKinds and lands here with it; no free text does.
var answerReasonKinds = func() []string {
	var out []string
	for _, k := range CaseKinds() {
		out = append(out, string(k))
	}
	return append(out, CheckGoalConflict, CheckSpend, CheckAccess)
}()

// answerDecisions are the decision enum's values: the actions Offered
// lists for rung on f, in table order.
func answerDecisions(f CaseFacts, rung int) []string {
	names := make([]string, 0, len(Actions))
	for _, a := range Offered(f, rung) {
		names = append(names, a.Name)
	}
	return names
}

// RungHandUp is the decision of a rung that cannot resolve: it takes no
// action and recommends one to the rung above.
const RungHandUp = "hand_up"

// decisionEnum is the decision enum: the offered actions, then hand_up
// for a rung that has a rung above to hand up to. The human is the last
// rung and hands up to none.
func decisionEnum(f CaseFacts, rung int) []string {
	names := answerDecisions(f, rung)
	if rung < 3 {
		names = append(names, RungHandUp)
	}
	return names
}

// actionsFrom are the names Offered lists for any rung from the given one
// to the human's, in table order.
func actionsFrom(f CaseFacts, from int) []string {
	var offered [][]Action
	for r := from; r <= 3; r++ {
		offered = append(offered, Offered(f, r))
	}
	var names []string
	for _, a := range Actions {
		if slices.ContainsFunc(offered, func(o []Action) bool {
			return slices.ContainsFunc(o, func(x Action) bool { return x.Name == a.Name })
		}) {
			names = append(names, a.Name)
		}
	}
	return names
}

// recommendable is the recommendation's action enum for decision: the
// actions of the rungs above on a hand_up, the offered ones otherwise.
func recommendable(f CaseFacts, rung int, decision string) []string {
	if decision == RungHandUp {
		return actionsFrom(f, rung+1)
	}
	return answerDecisions(f, rung)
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
func AnswerSchema(f CaseFacts, rung int) map[string]any {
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
				"enum":        slices.Clone(handoverModels),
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
					"sessions": map[string]any{"type": "integer", "minimum": 1, "maximum": MaxRoomSessions, "description": "how many sessions' worth"},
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

// verdictCitationTool is the answer tool of one finding's verdict, its
// schema the one both the check-in and the rungs post: the verdict, the
// evidence a drop stands on, and the why.
var verdictCitationTool = prompts.AnswerTool(reflect.TypeFor[verdictCitation]())

// RungAnswer is a rung's answer as the model's tool call parses it: the
// decision from the rung's offered actions or hand_up, its reason kind, a verdict on
// every finding keyed by the finding's id, a note, a recommendation with
// grounds, and the room the draw asks for.
type RungAnswer struct {
	Decision       string                 `json:"decision"`
	ReasonKind     string                 `json:"reason_kind"`
	Verdicts       map[string]RungVerdict `json:"verdicts"`
	Model          string                 `json:"model,omitempty"`
	Note           string                 `json:"note"`
	Recommendation RungRecommendation     `json:"recommendation"`
	Draw           *RungDraw              `json:"draw,omitempty"`
}

// RungVerdict is the answer's verdict on one finding, keyed by the
// finding's id: one of the check-in's three verdicts, the evidence a
// drop stands on, its why, and the evidence as code read it at the call.
type RungVerdict struct {
	verdictCitation
}

// RungRecommendation is the action the answer recommends with its
// grounds, for the rung above when the answer hands up.
type RungRecommendation struct {
	Action  string `json:"action"`
	Grounds string `json:"grounds"`
}

// RungDraw is the room an answer asks for: a count of sessions' worth and
// whether its money is in it.
type RungDraw struct {
	Sessions int  `json:"sessions"`
	Money    bool `json:"money"`
}

// rungAnswerJSON is the answer with every required field a pointer, so a
// field the answer left out reads as absent, not as a zero value.
type rungAnswerJSON struct {
	Decision       *string                     `json:"decision"`
	ReasonKind     *string                     `json:"reason_kind"`
	Verdicts       map[string]*rungVerdictJSON `json:"verdicts"`
	Model          *string                     `json:"model"`
	Note           *string                     `json:"note"`
	Recommendation *rungRecommendationJSON     `json:"recommendation"`
	Draw           *rungDrawJSON               `json:"draw"`
}

// rungDrawJSON is the draw as the answer sends it: a count, which a
// fraction leaves no whole number, and a money a draw may leave out.
type rungDrawJSON struct {
	Sessions *float64 `json:"sessions"`
	Money    *bool    `json:"money"`
}

// rungVerdictJSON is one finding's verdict as the answer sends it: the
// object the schema posts — verdict, evidence and why — or, as the rung
// composes it when it collapses it into one string, the verdict alone or
// the JSON encoding of the object itself, the readings UnmarshalJSON
// takes below. The evidence stays raw until the verdict says whether it
// is read: a confirm and a remark need none.
type rungVerdictJSON struct {
	Verdict  *string          `json:"verdict"`
	Evidence *json.RawMessage `json:"evidence"`
	Why      *string          `json:"why"`
}

// errNoVerdict names the shapes a verdict takes, for the refusal of
// anything else.
var errNoVerdict = errors.New("a verdict is one object with verdict, evidence and why, or the verdict alone as one string")

// UnmarshalJSON reads one finding's verdict as the object the schema
// posts, or as the one string the rung composes when it collapses it:
// the verdict alone, or the JSON encoding of the object itself.
// Everything else refuses with the shapes named, so the re-ask can
// repair it.
func (v *rungVerdictJSON) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil && string(b) != "null" {
		return v.fromString(s)
	}
	return v.object(b)
}

// object reads the verdict as the object the schema posts, keeping the
// unknown-field refusal and refusing anything that is not the object.
func (v *rungVerdictJSON) object(b []byte) error {
	type fields rungVerdictJSON
	var o fields
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil {
		if strings.HasPrefix(err.Error(), "json: unknown field ") {
			return err
		}
		return errNoVerdict
	}
	*v = rungVerdictJSON(o)
	return nil
}

// fromString reads the verdict the rung composed as one string: the JSON
// encoding of the object itself, or one of the check-in's three verdicts
// alone, which carries no evidence and no why. A string that names no
// verdict refuses with the shapes named.
func (v *rungVerdictJSON) fromString(s string) error {
	t := strings.TrimSpace(s)
	if strings.HasPrefix(t, "{") {
		if err := v.object([]byte(t)); err == nil {
			return nil
		}
	}
	if slices.Contains(checkVerdicts, t) {
		v.Verdict, v.Evidence, v.Why = &t, nil, nil
		return nil
	}
	return fmt.Errorf("the verdict %q names none of %s; %v", t, textutil.AndList(checkVerdicts), errNoVerdict)
}

// citation is the verdict as the typed answer keeps it, once its verdict
// is one of the three: the evidence is read only for a drop, and a
// confirm keeps neither evidence nor why.
func (v rungVerdictJSON) citation() (verdictCitation, error) {
	out := verdictCitation{Verdict: *v.Verdict}
	if v.Why != nil {
		out.Why = *v.Why
	}
	if v.Verdict != nil && *v.Verdict == CheckDropped && v.Evidence != nil {
		if err := json.Unmarshal(*v.Evidence, &out.Evidence); err != nil {
			return out, fmt.Errorf("the evidence on the finding is not one object with its kind: %s", textutil.Truncate(string(*v.Evidence), 200))
		}
	}
	if v.Verdict != nil && *v.Verdict == CheckRemark && v.Evidence != nil {
		out.Evidence = CheckEvidence{raw: textutil.Truncate(string(*v.Evidence), 200)}
	}
	return out, nil
}

type rungRecommendationJSON struct {
	Action  *string `json:"action"`
	Grounds *string `json:"grounds"`
}

// handUpText closes a decision refusal with the way out of a rung that
// cannot resolve.
func handUpText(rung int) string {
	if rung >= 3 {
		return ""
	}
	return ", or " + RungHandUp + " when it cannot resolve"
}

// offeredText names the offered actions for a refusal, none when the rung
// may take no action on the facts.
func offeredText(names []string) string {
	if len(names) == 0 {
		return "no action"
	}
	return textutil.AndList(names)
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
// outside the check-in's three or without its evidence, a model outside
// handoverModels or left out of a handover, a draw whose count is no
// whole number from 1 to MaxRoomSessions or that leaves its money out, and
// an extend with no draw. A verdict the rung composed as one string — the verdict
// alone, with its evidence after a separator, or the JSON encoding of
// the object itself — reads as that object. The refusal names what the
// answer broke, for runRung's one re-ask.
func ParseRungAnswer(f CaseFacts, rung int, text string) (RungAnswer, error) {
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
	if faults := GroundsFaults(*j.Recommendation.Grounds); len(faults) > 0 {
		return RungAnswer{}, fmt.Errorf("the recommendation's grounds: %s", strings.Join(faults, " "))
	}
	if enumCheck("action", *j.Recommendation.Action, recommendable(f, rung, *j.Decision)) != nil {
		if *j.Decision == RungHandUp {
			return RungAnswer{}, fmt.Errorf("the recommended action %q is not an action for the rungs above: they answer with %s", *j.Recommendation.Action, offeredText(recommendable(f, rung, RungHandUp)))
		}
		return RungAnswer{}, fmt.Errorf("the recommended action %q is not offered at this rung: the rung answers with %s", *j.Recommendation.Action, offeredText(offered))
	}
	if j.Model != nil && enumCheck("model", *j.Model, handoverModels) != nil {
		return RungAnswer{}, fmt.Errorf("model %q is not one of %s", *j.Model, textutil.AndList(handoverModels))
	}
	if *j.Decision == ActHandover && j.Model == nil {
		return RungAnswer{}, errors.New("a handover leaves model out; it names the model of the next session: " + textutil.AndList(handoverModels))
	}
	var draw *RungDraw
	switch d := j.Draw; {
	case d == nil && *j.Decision == ActExtend:
		return RungAnswer{}, errors.New("an extend leaves draw out: the draw names its room, sessions from 1 to " + fmt.Sprint(MaxRoomSessions) + " and money true or false")
	case d == nil:
	case d.Sessions == nil || *d.Sessions != math.Trunc(*d.Sessions) || *d.Sessions < 1 || *d.Sessions > MaxRoomSessions:
		return RungAnswer{}, errors.New(roomCountRefusal)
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
	if a, ok := ActionByName(out.Decision); ok && out.Decision != ActExtend && slices.Contains(sessionActions, out.Decision) {
		// a session's action the facts leave no room for is asked again, not
		// handed up for Act to refuse
		if why := a.refusal(f.forRung(rung), rung, rungResolution(out, f)); why != "" {
			return RungAnswer{}, fmt.Errorf("the answer %s is refused on these facts: %s; the rung answers with %s%s", out.Decision, why, offeredText(offered), handUpText(rung))
		}
	}
	return out, nil
}
