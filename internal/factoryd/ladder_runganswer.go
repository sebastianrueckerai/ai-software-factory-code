package factoryd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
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
	for _, k := range cases.CaseKinds() {
		out = append(out, string(k))
	}
	return append(out, sessionfacts.CheckGoalConflict, sessionfacts.CheckSpend, sessionfacts.CheckAccess)
}()

// answerDecisions are the decision enum's values: the actions Offered
// lists for rung on f, in table order.
func answerDecisions(f cases.CaseFacts, rung int) []string {
	names := make([]string, 0, len(cases.Actions))
	for _, a := range Offered(f, rung) {
		names = append(names, a.Name)
	}
	return names
}

// decisionEnum is the decision enum: the offered actions, then hand_up
// for a rung that has a rung above to hand up to. The human is the last
// rung and hands up to none.
func decisionEnum(f cases.CaseFacts, rung int) []string {
	names := answerDecisions(f, rung)
	if rung < 3 {
		names = append(names, cases.RungHandUp)
	}
	return names
}

// actionsFrom are the names Offered lists for any rung from the given one
// to the human's, in table order.
func actionsFrom(f cases.CaseFacts, from int) []string {
	var offered [][]cases.Action
	for r := from; r <= 3; r++ {
		offered = append(offered, Offered(f, r))
	}
	var names []string
	for _, a := range cases.Actions {
		if slices.ContainsFunc(offered, func(o []cases.Action) bool {
			return slices.ContainsFunc(o, func(x cases.Action) bool { return x.Name == a.Name })
		}) {
			names = append(names, a.Name)
		}
	}
	return names
}

// recommendable is the recommendation's action enum for decision: the
// actions of the rungs above on a hand_up, the offered ones otherwise.
func recommendable(f cases.CaseFacts, rung int, decision string) []string {
	if decision == cases.RungHandUp {
		return actionsFrom(f, rung+1)
	}
	return answerDecisions(f, rung)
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
	if v.Verdict != nil && *v.Verdict == sessionfacts.CheckDropped && v.Evidence != nil {
		if err := json.Unmarshal(*v.Evidence, &out.Evidence); err != nil {
			return out, fmt.Errorf("the evidence on the finding is not one object with its kind: %s", textutil.Truncate(string(*v.Evidence), 200))
		}
	}
	if v.Verdict != nil && *v.Verdict == sessionfacts.CheckRemark && v.Evidence != nil {
		out.Evidence = answers.RawEvidence(string(*v.Evidence))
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
	return ", or " + cases.RungHandUp + " when it cannot resolve"
}

// offeredText names the offered actions for a refusal, none when the rung
// may take no action on the facts.
func offeredText(names []string) string {
	if len(names) == 0 {
		return "no action"
	}
	return textutil.AndList(names)
}
