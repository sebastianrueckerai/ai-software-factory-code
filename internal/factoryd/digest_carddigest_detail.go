package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// CardStep returns one step of the card's digest in full: a session's steps, a gate's full result,
// a check-in's record with its calls, an ask's five parts and its answer, a prover's filing or
// store, a funding event's detail.
// n is the step's number before the fold; one the digest lacks is ErrNoStep, which names cardRead,
// the caller's tool that reads the digest with its numbers.
func (r *digest) CardStep(ctx context.Context, taskID string, n int, cardRead string, transcript cardfaces.TranscriptPointer) (string, error) {
	rows, err := r.readCard(ctx, taskID)
	if err != nil {
		return "", err
	}
	d, err := r.cardDigest(ctx, rows)
	if err != nil {
		return "", err
	}
	if n < 1 || n > len(d.Steps) {
		return "", cardfaces.ErrNoStep(fmt.Sprintf("#%d has steps 1 to %d; %s numbers them", d.Head.Issue, len(d.Steps), cardRead))
	}
	s := d.Steps[n-1]
	var b strings.Builder
	fmt.Fprintf(&b, "#%d step %d of %d at %s\n%s", d.Head.Issue, n, len(d.Steps), s.At.UTC().Format("2006-01-02 15:04:05 UTC"), carddigest.DigestLine(s))
	lines := bytes.Split(rows.Timeline, []byte("\n"))
	line, _ := strconv.Atoi(s.Ref.Step)
	switch {
	case s.Kind == "filed":
		cardfaces.FiledDetail(&b, s.Actor, rows.Task, d.Head, rows.Deps)
	case s.Kind == "criteria" && s.Ref.Event == "":
		cardfaces.CriteriaDetail(&b, s, rows.Verdicts)
	case s.Kind == "session" && rows.Task.Source == kernel.SourceProver:
		// a prover's transcript holds its tests: no read points at it
		cardfaces.SessionDetail(&b, s.Ref.Session, lines, func(string, int) string { return "" })
	case s.Kind == "session":
		cardfaces.SessionDetail(&b, s.Ref.Session, lines, transcript)
	case s.Kind == "ask":
		if err := r.askDetail(ctx, &b, s, rows); err != nil {
			return "", err
		}
	case s.Kind == "proofs" && s.Ref.Event != "":
		if i := cardfaces.EventIndex(rows.Events, s.Ref.Event); i >= 0 {
			cardfaces.ProofsEventDetail(&b, rows.Events[i])
		}
	case s.Kind == "opened":
		if i := cardfaces.EventIndex(rows.Events, s.Ref.Event); i >= 0 {
			cardfaces.OpenedDetail(&b, rows.Events[i])
		}
	case s.Ref.Event != "":
		if i := cardfaces.EventIndex(rows.Events, s.Ref.Event); i >= 0 {
			cardfaces.WriteFields(&b, rows.Events[i].Detail)
		}
	case line < 1:
		// a helper's step has no line: its digest line is all there is
	case s.Kind == "checkin":
		cardfaces.CheckinDetail(&b, lines[line-1])
	case s.Kind == "judgement":
		cardfaces.JudgementDetail(&b, lines[line-1])
	case s.Kind == "proofs" && s.Actor == "runner":
		mainDetail(&b, lines[line-1])
	case s.Kind == "proofs":
		cardfaces.ProofsDetail(&b, lines[line-1])
	default:
		cardfaces.WriteFields(&b, cardfaces.LineFields(lines[line-1]))
	}
	return r.Scrub.String(b.String()), nil
}

// askDetail is the ask's five parts, the answer that came before the next
// ask, and its case with the case's steps.
func (r *digest) askDetail(ctx context.Context, b *strings.Builder, s carddigest.DigestStep, rows cardfaces.CardRows) error {
	i := cardfaces.EventIndex(rows.Events, s.Ref.Event)
	if i < 0 {
		return nil
	}
	e := rows.Events[i]
	word := func(k string) string { v, _ := e.Detail[k].(string); return cmp.Or(v, "none") }
	var choices []string
	switch c := e.Detail["choices"].(type) {
	case []string:
		choices = c
	case []any:
		for _, v := range c {
			choices = append(choices, fmt.Sprint(v))
		}
	}
	fmt.Fprintf(b, "Ask: %s\nWhy: %s\nInfo: %s\nRecommendation: %s\nChoices: %s\n", cmp.Or(askSentence(e), "none"), word("why"), word("info"),
		word("recommendation"), cmp.Or(strings.Join(choices, "; "), "none"))
	b.WriteString(cardfaces.AskAnswer(rows.Events, i) + "\n")
	c := slices.IndexFunc(rows.Cases, func(c cases.Case) bool { return strconv.FormatInt(c.ID, 10) == s.Ref.Case })
	if c < 0 {
		return nil
	}
	k := rows.Cases[c]
	fmt.Fprintf(b, "case %d %s, %s", k.ID, k.Kind, k.Status)
	if res := k.Resolution; res != nil {
		b.WriteString(" by " + res.By)
		if res.Action != "" {
			b.WriteString(": " + res.Action)
		}
		if why := cardfaces.FactoryClosedReason(k); why != "" {
			b.WriteString(" because " + why)
		}
	}
	b.WriteString("\n")
	steps, err := r.store.CaseSteps(ctx, k.ID)
	if err != nil {
		return err
	}
	for _, st := range steps {
		fmt.Fprintf(b, " rung %d by %s → %s", st.Rung, st.Actor, st.Outcome)
		if st.Decision != "" {
			b.WriteString(", " + st.Decision)
		}
		b.WriteString("\n")
	}
	return nil
}

// mainDetail is a proofs_at_main line in full: its head and each
// criterion's outcome.
func mainDetail(b *strings.Builder, raw []byte) {
	var l cardfaces.TimelineLine
	if json.Unmarshal(raw, &l) != nil {
		return
	}
	fmt.Fprintf(b, "main at %s\n", l.Head)
	var entries []mainOutcome
	_ = json.Unmarshal(l.Criteria, &entries)
	for _, c := range entries {
		fmt.Fprintf(b, "%s %s\n", c.ID, c.Outcome)
	}
}
