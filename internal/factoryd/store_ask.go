package factoryd

import (
	"cmp"
	"context"
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// askStore is the ask part's store: its SQL on the base's pool.
type askStore struct{ *storeBase }

// AskAnchors are card taskID's ask anchors (askAnchorsOf), read from its
// record.
func (s *askStore) AskAnchors(ctx context.Context, taskID string) ([]cases.AskAnchor, error) {
	cases, err := s.CasesOf(ctx, taskID)
	if err != nil {
		return nil, err
	}
	faces, err := s.caseSteps(ctx, `SELECT `+caseStepColumns+` FROM case_steps WHERE rung = 3 AND actor = $2
		AND case_id IN (SELECT id FROM cases WHERE task_id = $1) ORDER BY id`, taskID, kernel.FactoryDecider)
	if err != nil {
		return nil, err
	}
	newest := func(kind, where string) (map[int64]kernel.Event, error) {
		evs, err := s.QueryEvents(ctx, `SELECT DISTINCT ON (detail->>'case_id') `+EventColumns+` FROM events
			WHERE task_id = $1 AND kind = $2 AND detail->>'case_id' IS NOT NULL `+where+` ORDER BY detail->>'case_id', id DESC`, taskID, kind)
		if err != nil {
			return nil, err
		}
		return byCase(evs), nil
	}
	asks, err := newest(kernel.EventQuestionAsked, "")
	if err != nil {
		return nil, err
	}
	withdrawn, err := newest(kernel.EventQuestionWithdrawn, "AND detail->>'withdrawal' IS NOT NULL")
	if err != nil {
		return nil, err
	}
	return askAnchorsOf(cases, faces, asksOf(asks), withdrawalsOf(withdrawn)), nil
}

// askAnchorsOf is the one function that builds the anchors of a card from
// its record: its cases, the face steps (a rung-3 step the factory took,
// carrying its comment), each case's newest question_asked row and its
// newest withdrawal with a comment. Cases an answer on the card does not
// end (OwnAnswer) take no anchor. Anchors come oldest comment first.
func askAnchorsOf(ofCard []cases.Case, faces []cases.CaseStep, asks map[int64]cases.CaseAsk, withdrawals map[int64]int64) []cases.AskAnchor {
	var out []cases.AskAnchor
	for _, c := range ofCard {
		if cases.KindRow(c.Kind).OwnAnswer {
			continue
		}
		ask := asks[c.ID]
		for _, f := range faces {
			if f.CaseID != c.ID {
				continue
			}
			body := cases.AskBody(c)
			a := cases.AskAnchor{CaseID: c.ID, Comment: f.CommentID, Question: cases.CaseQuestion(c), Body: body,
				Shaped: cases.QuestionOfAsk(ask.Detail), Choices: askChoices(c, ask.Detail), Asked: f.StartedAt, Withdrawn: withdrawals[c.ID]}
			if facts, ok := cases.AskedOf(c); ok {
				a.Facts = &facts
			}
			a.Stop = StopOfCase(c)
			out = append(out, a)
		}
	}
	slices.SortStableFunc(out, func(a, b cases.AskAnchor) int {
		return cmp.Or(cmp.Compare(a.Comment, b.Comment), a.Asked.Compare(b.Asked))
	})
	return out
}

// caseAskOf is the newest question_asked row of a case as the readers take it.
func caseAskOf(e kernel.Event) cases.CaseAsk { return cases.CaseAsk{At: e.At, Detail: e.Detail} }

// withdrawalComment is the comment a question_withdrawn row left on the
// issue, 0 for none.
func withdrawalComment(e kernel.Event) int64 {
	id, _ := sessionfacts.ToInt(e.Detail["withdrawal"])
	return int64(id)
}

// byCase keys events by the case they name.
func byCase(evs []kernel.Event) map[int64]kernel.Event {
	out := map[int64]kernel.Event{}
	for _, e := range evs {
		id, _ := sessionfacts.ToInt(e.Detail["case_id"])
		if id != 0 {
			out[int64(id)] = e
		}
	}
	return out
}

func asksOf(evs map[int64]kernel.Event) map[int64]cases.CaseAsk {
	out := map[int64]cases.CaseAsk{}
	for id, e := range evs {
		out[id] = caseAskOf(e)
	}
	return out
}

func withdrawalsOf(evs map[int64]kernel.Event) map[int64]int64 {
	out := map[int64]int64{}
	for id, e := range evs {
		out[id] = withdrawalComment(e)
	}
	return out
}

// stopFacts are the facts a stop's kind reads, which the code that words
// the stop sets (Stop.Facts).
var stopFacts = []string{"gate", "reason_kind", cases.FactLeftQueue, casekinds.FactFloorUnread, cases.FactCapAtCall, cases.FactAtCap}

// StopOfCase is the stop that opened case c as c names it: its kind and
// its stop facts, with no words of its own (the case keeps them).
func StopOfCase(c cases.Case) cases.Stop {
	s := cases.Stop{Kind: c.Kind}
	for _, k := range stopFacts {
		if v, ok := c.Facts[k]; ok {
			if s.Facts == nil {
				s.Facts = map[string]any{}
			}
			s.Facts[k] = v
		}
	}
	return s
}
