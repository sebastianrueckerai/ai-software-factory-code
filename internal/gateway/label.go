package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// Labeler asks Jev, TypeSafe AI's label model (policy.Label), one
// question about a state: a choice among named options, or yes or no,
// each answered with its probability. It writes no text.
type Labeler struct {
	BaseURL string // https://api.typesafe.ai
	Key     string
	HTTP    *http.Client
}

// jevModel is the Jev release the label steps' bounds were measured on;
// a new release is measured before it replaces this one.
const jevModel = "jev-1.14.0"

// Choice is one answer a label question offers: its name and what it
// means.
type Choice struct {
	Name  string `json:"name"`
	Means string `json:"means,omitempty"`
}

// jevQuestion is one question of a Jev request: noul or choice, and its
// criteria in the choices' order.
type jevQuestion struct {
	Type         string          `json:"type"`
	Instructions string          `json:"instructions"`
	Criteria     json.RawMessage `json:"criteria"`
}

// yesNo: the choices true and false, in that order, ask yes or no.
func yesNo(choices []Choice) bool {
	return len(choices) == 2 && choices[0].Name == "true" && choices[1].Name == "false"
}

// Label asks question about input with choices in their order, which
// Jev's answers lean on: the choice it picked, its probability and the
// input tokens it billed. Jev answers yes or no with the probability of
// yes; the label is the likelier side at its own probability.
func (l *Labeler) Label(ctx context.Context, question string, choices []Choice, input json.RawMessage) (choice string, p float64, tokens int, err error) {
	var criteria bytes.Buffer
	criteria.WriteByte('{')
	for i, c := range choices {
		if i > 0 {
			criteria.WriteByte(',')
		}
		name, _ := json.Marshal(c.Name)
		means, _ := json.Marshal(c.Means)
		criteria.Write(name)
		criteria.WriteByte(':')
		criteria.Write(means)
	}
	criteria.WriteByte('}')
	kind := "choice"
	if yesNo(choices) {
		kind = "noul"
	}
	body := struct {
		Model     string                 `json:"model"`
		State     json.RawMessage        `json:"state"`
		Questions map[string]jevQuestion `json:"questions"`
	}{jevModel, input, map[string]jevQuestion{"label": {kind, question, criteria.Bytes()}}}
	b, err := call(ctx, l.HTTP, http.MethodPost, l.BaseURL+"/v1/systemone", http.Header{"Authorization": {"Bearer " + l.Key}}, body)
	if err != nil {
		return "", 0, 0, fmt.Errorf("jev: %w", err)
	}
	var res struct {
		Answers struct {
			Label struct {
				Choice        string             `json:"choice"`
				Probabilities map[string]float64 `json:"probabilities"`
				Noul          *float64           `json:"noul"`
			} `json:"label"`
		} `json:"answers"`
		Usage struct {
			InputTokens int `json:"input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return "", 0, 0, fmt.Errorf("jev: unreadable answer: %w", err)
	}
	a, tokens := res.Answers.Label, res.Usage.InputTokens
	switch {
	case kind == "noul" && a.Noul != nil:
		p = *a.Noul
	case kind == "choice" && a.Choice != "":
		p = a.Probabilities[a.Choice]
	default:
		return "", 0, tokens, fmt.Errorf("jev: the answer holds no %s: %s", kind, strings.TrimSpace(string(b)))
	}
	switch {
	case !(p >= 0 && p <= 1):
		return "", 0, tokens, fmt.Errorf("jev: the probability %v is outside 0 to 1", p)
	case kind == "choice":
		return a.Choice, p, tokens, nil
	case p >= 0.5:
		return "true", p, tokens, nil
	}
	return "false", math.Round((1-p)*1e6) / 1e6, tokens, nil
}

// LabelIn is the label door's body: the step's question, its choices in
// their fixed order and the state it asks about.
type LabelIn struct {
	Question string          `json:"question"`
	Choices  []Choice        `json:"choices"`
	Input    json.RawMessage `json:"input"`
}

// LabelOut is the label door's answer.
type LabelOut struct {
	Choice string  `json:"choice"`
	P      float64 `json:"p"`
}

// MaxLabelBody bounds a label door body: Jev reads at most 32k tokens a
// question, which a body this long holds at the densest text's bytes per
// token.
const MaxLabelBody = (32 << 10) * textutil.DenseTokenBytes

// maxLabelChoices is the most options a Jev choice takes.
const maxLabelChoices = 255

// labelCap is the label door's tool cap: none of its own, the task's,
// day's and month's headroom alone bound it, at a few hundredths of a
// cent a call.
var labelCap = policy.ToolCap{MaxRequests: math.MaxInt, MaxEUR: math.Inf(1)}

// label is one label call of in for c: its worst case every byte a
// token, its cost the input tokens Jev billed, none for a refusal, at the
// policy's prices.label.
func (s *Server) label(c *toolCaller, in LabelIn, size int) paidCall {
	perToken := c.pv.Document.Prices.Label.EURPerMillionInputTokens / 1e6
	return paidCall{
		prepare: func(context.Context) (float64, string, string) {
			if strings.TrimSpace(in.Question) == "" {
				return refusedArgs("label: the body names no question: send the step's question")
			}
			if len(in.Choices) < 1 || len(in.Choices) > maxLabelChoices {
				return refusedArgs(fmt.Sprintf("label: %d choices: send 1 to %d choices", len(in.Choices), maxLabelChoices))
			}
			seen := map[string]bool{}
			for _, c := range in.Choices {
				switch {
				case strings.TrimSpace(c.Name) == "":
					return refusedArgs("label: a choice has no name: name each choice")
				case seen[c.Name]:
					return refusedArgs(fmt.Sprintf("label: the choices name %s twice: name each choice once", c.Name))
				}
				seen[c.Name] = true
			}
			if !json.Valid(in.Input) {
				return refusedArgs("label: the input is no JSON value: send the state the question asks about")
			}
			return float64(size) * perToken, "", ""
		},
		run: func(ctx context.Context) (string, *float64, error) {
			choice, p, tokens, err := s.opts.Labeler.Label(ctx, in.Question, in.Choices, in.Input)
			if err != nil {
				if billedNothing(err) {
					return "", &zero, err
				}
				return "", nil, err
			}
			cost := float64(tokens) * perToken
			out, err := json.Marshal(LabelOut{choice, p})
			return string(out), &cost, err
		},
	}
}
