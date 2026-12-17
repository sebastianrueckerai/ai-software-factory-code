package factoryd

import (
	"context"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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
