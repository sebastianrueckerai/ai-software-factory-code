package digest

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

func init() {
	for name, n := range map[string]int{
		"editHeadlineMax": editHeadlineMax,
		"editSummaryMax":  editSummaryMax,
		"editEffectMax":   editEffectMax,
		"editDetailMax":   editDetailMax,
	} {
		prompts.RegisterLimit(name, n)
	}
	prompts.RegisterAnswer[CardEditAnswer]("card-edit")
	prompts.RegisterFacts("card-edit", cardEditPrompt)
	prompts.RegisterStep("card-editor", []string{"digest.(*CardEditor).Ask"}, CardEditFacts{Refused: true})
}

// CardEditAnswer is the card editor's three levels of a card that needs a
// human: the headline, the summary, one effect sentence for each choice,
// and the detail.
type CardEditAnswer struct {
	Headline string       `json:"headline" max:"editHeadlineMax" desc:"the problem of this card in one sentence"`
	Summary  string       `json:"summary" max:"editSummaryMax" desc:"at most three sentences: what the card was to do, what stopped it, and why a human must decide"`
	Effects  []CardEffect `json:"effects" desc:"one sentence for each choice, under its label: what the choice causes, what it gains and what it costs in work, time or risk, and no sum of money"`
	Detail   string       `json:"detail,omitempty" max:"editDetailMax" desc:"what a careful decision needs and no field above holds, empty if nothing"`
}

// CardEffect is the effect sentence of one choice, which it names by the
// label the editor was shown.
type CardEffect struct {
	Choice string `json:"choice" desc:"the label of the choice, as the list of choices shows it"`
	Effect string `json:"effect" max:"editEffectMax" desc:"the one sentence"`
}

// The bounds of a card editor's answer, in characters.
const (
	editHeadlineMax = 110
	editSummaryMax  = 600
	editEffectMax   = 240
	editDetailMax   = 4000
)

// Faults are the faults of an edit of the facts input, which lists the
// choices: a headline of more than one sentence, a summary of more than
// three, an effect for each choice and one sentence each, no sum of money
// below the headline, and no sentence in two levels. Each is a fault of
// one text's form, naming its field, a sum the stop's money and an effect
// its choice as the facts that keep its meaning, but an effect missing,
// empty, named twice or naming no choice: writing that needs the case.
func (a CardEditAnswer) Faults(input any) []prompts.Fault {
	var faults []prompts.Fault
	if n := len(sentencesOf(a.Headline)); n > 1 {
		faults = append(faults, prompts.Fault{Line: fmt.Sprintf("`headline` holds %d sentences: write one", n), Field: "headline"})
	}
	if n := len(sentencesOf(a.Summary)); n > 3 {
		faults = append(faults, prompts.Fault{Line: fmt.Sprintf("`summary` holds %d sentences: write at most three", n), Field: "summary"})
	}
	var in struct {
		Choices []struct {
			Label string `json:"label"`
		} `json:"choices"`
		Stop struct {
			Money json.RawMessage `json:"money"`
		} `json:"stop"`
	}
	if raw, err := json.Marshal(input); err == nil {
		_ = json.Unmarshal(raw, &in)
	}
	var labels []string
	for _, c := range in.Choices {
		labels = append(labels, c.Label)
	}
	sum := func(field, text string, facts map[string]any) {
		if m := currencyAmount.FindString(text); m != "" {
			if len(in.Stop.Money) > 0 && string(in.Stop.Money) != "null" {
				facts["money"] = in.Stop.Money
			}
			faults = append(faults, prompts.Fault{Line: fmt.Sprintf("`%s` names the sum %q: the card shows the money next to your text. Name sessions or a session's worth in place of the sum", field, m),
				Field: field, Facts: facts})
		}
	}
	type text struct{ level, field, text string }
	texts := []text{{"headline", "headline", a.Headline}, {"summary", "summary", a.Summary}}
	listed := map[string]int{}
	var unknown []string
	for i, e := range a.Effects {
		listed[e.Choice]++
		field, choice := fmt.Sprintf("effects[%d].effect", i), map[string]any{"choice": e.Choice}
		texts = append(texts, text{"effects", field, e.Effect})
		switch n := len(sentencesOf(e.Effect)); {
		case !slices.Contains(labels, e.Choice):
			if !slices.Contains(unknown, e.Choice) {
				unknown = append(unknown, e.Choice)
			}
		case n == 0:
			faults = append(faults, prompts.Fault{Line: fmt.Sprintf("`effects` holds no sentence for the choice %q: say what it causes", e.Choice)})
		case n > 1:
			faults = append(faults, prompts.Fault{Line: fmt.Sprintf("`%s` holds %d sentences for the choice %q: write one", field, n, e.Choice), Field: field, Facts: choice})
		}
		sum(field, e.Effect, map[string]any{"choice": e.Choice})
	}
	var missing []string
	for _, l := range labels {
		switch listed[l] {
		case 0:
			missing = append(missing, l)
		case 1:
		default:
			faults = append(faults, prompts.Fault{Line: fmt.Sprintf("`effects` names the choice %q %d times: keep one sentence for it", l, listed[l])})
		}
	}
	if len(missing) > 0 {
		faults = append(faults, prompts.Fault{Line: fmt.Sprintf("`effects` has no sentence for %s: add one for each, naming the choice by its label", quotedList(missing))})
	}
	if len(unknown) > 0 {
		faults = append(faults, prompts.Fault{Line: fmt.Sprintf("`effects` names %s, which no choice is called: the choices are %s, name each by its label", quotedList(unknown), quotedList(labels))})
	}
	sum("summary", a.Summary, map[string]any{})
	sum("detail", a.Detail, map[string]any{})
	seen := map[string]string{}
	for _, t := range append(texts, text{"detail", "detail", a.Detail}) {
		for _, sentence := range sentencesOf(t.text) {
			key := strings.ToLower(strings.TrimRight(sentence, ".?!"))
			if first, ok := seen[key]; ok && first != t.level {
				faults = append(faults, prompts.Fault{Line: fmt.Sprintf("`%s` repeats the sentence %q of `%s`: state each fact in one field", t.field, sentence, first), Field: t.field})
				continue
			}
			seen[key] = t.level
		}
	}
	return faults
}

// quotedList is labels, each quoted, as one list.
func quotedList(labels []string) string {
	q := make([]string, len(labels))
	for i, l := range labels {
		q[i] = strconv.Quote(l)
	}
	return strings.Join(q, ", ")
}

// FirstSentence is the first sentence of text by the rule the editor's
// check counts sentences with, "" for none.
func FirstSentence(text string) string {
	if s := sentencesOf(text); len(s) > 0 {
		return s[0]
	}
	return ""
}

// sentencesOf are text's sentences, each on one line, none empty.
func sentencesOf(text string) []string {
	text = textutil.OneLine(text)
	if text == "" {
		return nil
	}
	var out []string
	start := 0
	for _, b := range brief.SentenceBreaks(text) {
		out = append(out, text[start:b[2]+1])
		start = b[3]
	}
	return append(out, text[start:])
}

// currencyAmount finds an amount of money in a line: a number beside a
// currency code or sign, on either side.
var currencyAmount = regexp.MustCompile(`(?i)\b(?:EUR|USD|GBP|CHF)\s?\d[\d.,]*|\d[\d.,]*\s?(?:EUR|USD|GBP|CHF|euros?|dollars?)\b|[€$£]\s?\d[\d.,]*|\d[\d.,]*\s?[€$£]`)
