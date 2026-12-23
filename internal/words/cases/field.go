package cases

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// FieldKind is what a field of an answer takes.
type FieldKind int

const (
	FieldText FieldKind = iota
	FieldNumber
	// FieldMoney is an amount in EUR with cents.
	FieldMoney
	FieldChoice
	// FieldCheck is a box: ticked, the field is "yes". With options, it is
	// a box per option, and the field holds the ticked ones, one per line.
	FieldCheck
	// FieldFixed is a value the page fixes, such as the promise it asks
	// about: the press posts its default unseen.
	FieldFixed
)

// Option is one value of a choice field and the words it shows.
type Option struct{ Value, Label string }

// Field is one input an answer opens after its press. A required field
// has no default and its hint says what to write; every other field opens
// with its default filled in. Min and Max bound a number field, Max 0 for
// no bound.
type Field struct {
	Name, Label, Hint string
	Kind              FieldKind
	Required          bool
	Default           func(Facts) string
	Options           []Option
	Min, Max          int
}

// Answer is one answer a face offers: an action of the table, or the
// card's own choice, with the variant that names its form for one class of
// card, its one label, the line that says what happens next, and the
// fields it opens. Value is what a human card's own choice posts, "" for
// an answer posted by its key.
type Answer struct {
	Action, Variant string
	Label, Effect   string
	Fields          []Field
	Value           string
}

// OwnWords says answer a sends the human's own words.
func (a Answer) OwnWords() bool { return a.Variant == VariantOwnWords }

// Key names answer a: its action, its action and variant, or for the words
// an agent offered, "say:" and the words.
func (a Answer) Key() string {
	switch {
	case a.Value != "":
		return ChoicePrefix + a.Value
	case a.Variant == "":
		return a.Action
	case a.Variant == sayVariant:
		return SayPrefix + a.Label
	case a.Variant == VariantPlan:
		return PlanPrefix + a.Label
	}
	return a.Action + "/" + a.Variant
}

// Defaults are the values answer a's fields open with on facts f, as its
// press reads a field left empty; a required field has none.
func (a Answer) Defaults(f Facts) map[string]string {
	f.CaseFacts = f.AtCap()
	out := map[string]string{}
	for _, field := range a.Fields {
		if field.Default != nil {
			out[field.Name] = field.Default(f)
		}
	}
	return out
}

// Press is the resolution a human's press of answer a makes on facts f,
// every field at values' entry or else its default, a box posted clear
// staying clear and a bounded count posted blank staying blank, and note: the words an agent offered lead the note, a money
// field goes to the chat budget's amount, and an overrule drops the
// review's findings with the note as its reason. A required field left
// empty refuses the press, saying what to write.
func (a Answer) Press(f Facts, values map[string]string, note string) (Resolution, error) {
	defaults := a.Defaults(f)
	f.CaseFacts = f.AtCap()
	kept := map[string]bool{}
	for _, field := range a.Fields {
		kept[field.Name] = field.Kind == FieldCheck || field.Kind == FieldNumber && field.Min > 0
	}
	get := func(name string) string {
		if v, posted := values[name]; strings.TrimSpace(v) != "" || posted && kept[name] {
			return v
		}
		return defaults[name]
	}
	for _, field := range a.Fields {
		v := get(field.Name)
		if field.Name == noteField {
			v = cmpNote(v, note)
		}
		switch {
		case field.Required && strings.TrimSpace(v) == "" && field.Kind == FieldCheck:
			return Resolution{}, errors.New(field.Hint)
		case field.Required && strings.TrimSpace(v) == "":
			return Resolution{}, fmt.Errorf("%s is empty: %s", field.Label, field.Hint)
		}
	}
	args, eur, err := ArgsOf(a, get)
	if err != nil {
		return Resolution{}, err
	}
	res := Resolution{Action: a.Action, Args: args, Note: strings.TrimSpace(cmpNote(get(noteField), note))}
	switch {
	case a.Variant == sayVariant:
		res.Note = strings.TrimSpace(a.Label + "\n\n" + res.Note)
	case a.Action == AnswerFundChat && eur > 0:
		if res.Args == nil {
			res.Args = map[string]any{}
		}
		res.Args["eur"] = eur
	case a.Action == ActReverify && a.Variant == VariantOverrule:
		res.Verdicts = overruled(f.CaseFacts, res.Note)
	}
	return res, nil
}

// Recommendation is an answer a rung or the agent that asked recommends: its
// key, who recommends it and on what grounds, and the args it proposes
// the answer with, which its fields open at.
type Recommendation struct {
	Action, By, Grounds string
	Args                map[string]any
}

// factoryNames are the names of the factory's own machinery, which no face
// shows: a card's id, the chat's and the check-in's names as deciders, an
// activity's name, and an action's or a case kind's key. factoryd names a
// service a card may deploy or watch, so it is no such name.
var factoryNames = func() *regexp.Regexp {
	names := []string{kernel.ChatUser, kernel.CheckinDecider, stepnames.ActivityRunSession, stepnames.ActivityWaitChecks, stepnames.ActivityGateReproduction,
		stepnames.ActivityGateCriteria, stepnames.ActivityModelReview, stepnames.ActivityGateAudit}
	for _, a := range Actions {
		if strings.Contains(a.Name, "_") {
			names = append(names, a.Name)
		}
	}
	for _, k := range CaseKinds() {
		if strings.Contains(string(k), "_") {
			names = append(names, string(k))
		}
	}
	for i := range names {
		names[i] = regexp.QuoteMeta(names[i])
	}
	return regexp.MustCompile(`\bt-[0-9a-f]{6,}\b|\b(?:` + strings.Join(names, "|") + `)\b`)
}()

// FactoryName is the first name of the factory's own machinery s shows,
// "" for none.
func FactoryName(s string) string { return factoryNames.FindString(s) }

// notHuman are the words no text a human reads calls a human, each with
// its article: a human is a human, or named. The word counts where a
// human stands: asked, waited for or needed (askedFor), or acting
// (acting); not for software, where a product's name stands before it
// (the CNPG operator), nor for a part of a list, nor inside a name or a
// path such as cnpg-operator or operator/big.
var notHuman = []string{"an operator", "a member"}

var (
	notHumanWord = func() *regexp.Regexp {
		nouns := make([]string, len(notHuman))
		for i, phrase := range notHuman {
			_, nouns[i], _ = strings.Cut(phrase, " ")
		}
		return regexp.MustCompile(`(?i)(?:^|[^\w./-])(` + strings.Join(nouns, "|") + `)s?(?:$|[^\w/-])`)
	}()
	askedFor = regexp.MustCompile(`(?i)\b(?:ask|tell|notify|ping|page|contact|needs?|until|wait(?:s|ing)? (?:for|on))\s+(?:(?:the|an?|your|our|one)\s+)?(?:[a-z]+\s+)?$`)
	acting   = regexp.MustCompile(`(?i)^s?(?:'s|s')?\s+(?:should|must|needs?|has to|have to|can|may|will|would|decides?|approves?|press(?:es)?|answers?|reviews?|merges?|confirms?|checks?|acts?|to (?:act|decide|check|approve|press|answer|review|merge|confirm))\b`)
	product  = regexp.MustCompile(`[^\s.!?:]\s+(?:[A-Z][\w-]*)\s+$`)
)

// HumanWordFault is the fault of a text that calls a human by a word of
// notHuman, with the fitting words instead; "" for none.
func HumanWordFault(text string) string {
	for _, m := range notHumanWord.FindAllStringSubmatchIndex(text, -1) {
		before, after := text[:m[2]], text[m[3]:]
		if product.MatchString(before) || !askedFor.MatchString(before) && !acting.MatchString(after) {
			continue
		}
		noun := strings.ToLower(text[m[2]:m[3]])
		i := slices.IndexFunc(notHuman, func(phrase string) bool { return strings.HasSuffix(phrase, " "+noun) })
		return "The text calls a human " + notHuman[i] + ". Say who should act in plain words: a human, or the name."
	}
	return ""
}

// GroundsFaults are the faults of a suggestion's grounds: a name of the
// factory's own machinery. Every door where a rung or a writer files
// grounds refuses them with these lines, so the writer corrects itself.
func GroundsFaults(grounds string) []string {
	if m := FactoryName(grounds); m != "" {
		return []string{fmt.Sprintf("The text holds %q, a name of the factory's own machinery. Say what it means for the reader.", m)}
	}
	return nil
}

const (
	sayVariant   = "say"
	SayPrefix    = "say:"
	sayEffect    = "Starts a session with this answer."
	PlanPrefix   = "plan:"
	planEffect   = "Sends this answer to the planner."
	ChoicePrefix = "choice:"
)

// AnswerOf is the answer key names: its vocabulary row, or for "say:" the
// agent's words and for "plan:" the planner's choice as the label.
func AnswerOf(key string) (Answer, bool) {
	if words, ok := strings.CutPrefix(key, SayPrefix); ok && strings.TrimSpace(words) != "" {
		return Answer{Action: ActContinue, Variant: sayVariant, Label: words, Effect: sayEffect}, true
	}
	if words, ok := strings.CutPrefix(key, PlanPrefix); ok && strings.TrimSpace(words) != "" {
		return Answer{Action: AnswerPlanChoice, Variant: VariantPlan, Label: words, Effect: planEffect}, true
	}
	action, variant, _ := strings.Cut(key, "/")
	i := slices.IndexFunc(Vocabulary, func(a Answer) bool { return a.Action == action && a.Variant == variant })
	if i < 0 {
		return Answer{}, false
	}
	return Vocabulary[i], true
}

func cmpNote(field, note string) string {
	if strings.TrimSpace(note) != "" {
		return note
	}
	return field
}

// overruled are the drop verdicts a human's overrule of the review carries
// on facts f: one on each finding the head's newest review raised, the
// human's reason its evidence; nil when the review raised none.
func overruled(f CaseFacts, reason string) map[string]sessionfacts.CheckVerdict {
	var out map[string]sessionfacts.CheckVerdict
	for _, id := range f.ReviewFindings {
		if text := f.FindingTexts[id]; text != "" {
			if out == nil {
				out = map[string]sessionfacts.CheckVerdict{}
			}
			out[text] = sessionfacts.CheckVerdict{State: sessionfacts.CheckDropped, Evidence: "the human overruled the review: " + reason}
		}
	}
	return out
}

// MoneyTouched is the field of a room's press that says whether the human
// touched its money box: no while the box follows the count, yes once
// touched; a door with no box posts none.
const MoneyTouched = "money_touched"

// ArgsOf parses the fields of answer a from get, a field's posted value by
// name: the action's arguments, the variant's own among them, and the
// amount in EUR a money field holds. An empty field is left out, but a
// room's money box, which unticked gives the room without its money,
// unless the human never touched it (MoneyTouched no): then the room is
// weighed with its money, as its readout was. A room's press carries its
// guard (RoomGuard) as posted, and its count is refused off 1 to
// MaxRoomSessions, a blank one too.
func ArgsOf(a Answer, get func(name string) string) (map[string]any, float64, error) {
	args := map[string]any{}
	switch a.Action {
	case ActDenyMerge:
		args["action"] = cmp.Or(a.Variant, "request_changes")
	case ActAnswerCriteria:
		args["verdict"] = cmp.Or(a.Variant, "met")
	case ActExtend:
		args["money"] = strings.TrimSpace(get("money")) == "yes" || strings.TrimSpace(get(MoneyTouched)) == "no"
		for _, k := range RoomGuard {
			if v := strings.TrimSpace(get(k)); v != "" {
				args[k] = v
			}
		}
	}
	var eur float64
	for _, field := range a.Fields {
		v := strings.TrimSpace(get(field.Name))
		if _, set := args[field.Name]; set || v == "" || field.Name == noteField {
			continue
		}
		switch field.Kind {
		case FieldMoney:
			amount, err := strconv.ParseFloat(v, 64)
			if err != nil || amount < 0 || math.IsInf(amount, 0) {
				return nil, 0, fmt.Errorf("%s takes an amount in EUR, such as 2.50, and you wrote %q", field.Label, v)
			}
			eur = amount
		case FieldNumber:
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return nil, 0, fmt.Errorf("%s takes a whole number, such as 1, and you wrote %q", field.Label, v)
			}
			args[field.Name] = n
		default:
			args[field.Name] = v
		}
	}
	if why := (Resolution{Action: a.Action, Args: args}).RoomRefusal(); a.Action == ActExtend && why != "" {
		return nil, 0, errors.New(textutil.Capitalize(why))
	}
	if len(args) == 0 {
		args = nil
	}
	return args, eur, nil
}

// AskOffer is one answer an ask row stores under offers: the answer's key,
// its label and its effect line. A human card's choices carry no effect.
type AskOffer struct {
	Value  string `json:"value"`
	Label  string `json:"label"`
	Effect string `json:"effect"`
}

// MomentsOf are the moments a row stores under its key "moments", none for
// a row that stores none or a malformed one.
func MomentsOf(row map[string]any) kernel.Moments {
	var m kernel.Moments
	if b, err := json.Marshal(row["moments"]); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

// CaseAsk is the newest question_asked of a case: when it was asked and
// its detail, which holds the face the register wrote and the agent's view,
// and the project agent's newest analysis since the case opened.
type CaseAsk struct {
	At       time.Time
	Detail   map[string]any
	Analysis string
}

// AskOffers are the choices a human card's ask recorded: the offers that
// carry no effect line, as the card was filed, and the choices of a face
// stored on the row again (SetCaseFace), which carry their effect.
func AskOffers(detail map[string]any) []QuestionChoice {
	raw, ok := detail["offers"]
	if !ok {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var all []AskOffer
	if json.Unmarshal(b, &all) != nil {
		return nil
	}
	var out []QuestionChoice
	for _, o := range all {
		if v, stored := strings.CutPrefix(o.Value, ChoicePrefix); stored || o.Effect == "" {
			out = append(out, QuestionChoice{Value: v, Label: o.Label})
		}
	}
	return out
}

// QuestionOfAsk is the five-part question of a question_asked row's detail,
// nil for an ask whose face no template shaped.
func QuestionOfAsk(detail map[string]any) *HumanQuestion {
	ask, _ := detail["ask"].(string)
	if ask == "" {
		return nil
	}
	q := &HumanQuestion{Ask: ask, Choices: AskOffers(detail)}
	q.Why, _ = detail["why"].(string)
	q.Info, _ = detail["info"].(string)
	q.Recommendation, _ = detail["recommendation"].(string)
	q.Source, _ = detail["recommended_by"].(string)
	q.Happened, _ = detail["happened"].(string)
	q.Waits, _ = detail["waits"].(string)
	q.Check, _ = detail["check"].(string)
	q.Act, _ = detail["act"].(string)
	q.Moments = MomentsOf(detail)
	return q
}

// Facts are what a face is written from: the facts the action table
// weighs, the card, the case, and the answer a rung or the agent that asked
// recommends, if one does.
type Facts struct {
	CaseFacts
	Card      kernel.Task
	Case      Case
	Recommend Recommendation
	// Said, set by FaceOf, keeps the instants the face's words name (say)
	Said *kernel.Moments `json:"-"`
}

// Say is t in layout as a face's words say it (Moment.Words); FaceOf keeps
// the instant beside them.
func (f Facts) Say(t time.Time, layout string) string {
	if f.Said == nil {
		return kernel.Moment{At: t, Layout: layout}.Words()
	}
	return f.Said.Say(t, layout)
}

// FaceOf is the reason and the choices a case's face asks, as its trip
// stored them.
func FaceOf(c Case) (reason string, choices []string) {
	for _, k := range []string{"face", "reason"} {
		if s, _ := c.Facts[k].(string); strings.TrimSpace(s) != "" {
			reason = s
			break
		}
	}
	if reason == "" {
		reason = c.Problem
	}
	if v, ok := c.Facts["choices"].([]string); ok {
		return reason, v
	}
	if raw, ok := c.Facts["choices"].([]any); ok {
		for _, v := range raw {
			if s, ok := v.(string); ok {
				choices = append(choices, s)
			}
		}
	}
	return reason, choices
}
