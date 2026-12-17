package factoryd

import (
	"context"
	"encoding/json"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// digestStore is the digest part's store: its SQL on the base's pool.
type digestStore struct {
	*storeBase
	*planningStore
	*workflowStore
}

func (s *digestStore) CardBrief(ctx context.Context, taskID string) (CardBrief, error) {
	return ReadCardBrief(ctx, s, taskID)
}

// CaseDesk reads repository's CaseDesk.
func (s *digestStore) CaseDesk(ctx context.Context, repository string) (CaseDesk, error) {
	var d CaseDesk
	var err error
	if d.Cases, err = s.OpenCasesIn(ctx, repository); err != nil {
		return d, err
	}
	if d.Asks, err = s.caseAsks(ctx, repository); err != nil {
		return d, err
	}
	return d, s.caseAnalyses(ctx, repository, d.Asks)
}

// caseAnalyses adds to asks the project agent's newest analysis of each
// live case of repository, one recorded on its card since the case opened
// that names the case by its id (AttachAnalysis).
func (s *digestStore) caseAnalyses(ctx context.Context, repository string, asks map[int64]cases.CaseAsk) error {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ON (c.id) c.id, e.detail
		FROM cases c JOIN events e ON e.task_id = c.task_id AND e.kind = $2 AND e.at >= c.opened_at
		AND e.detail->>'case_id' = c.id::text
		WHERE c.repository = $1 AND c.`+cases.CaseLive+` ORDER BY c.id, e.id DESC`, repository, kernel.EventAnalysisAttached)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return err
		}
		var detail map[string]any
		if err := json.Unmarshal(raw, &detail); err != nil {
			return err
		}
		a := asks[id]
		a.Analysis = AnalysisLine(detail)
		asks[id] = a
	}
	return rows.Err()
}

// caseAsks are the newest question_asked of each live case of repository,
// by case id: every ask names the case it opened or went to.
func (s *digestStore) caseAsks(ctx context.Context, repository string) (map[int64]cases.CaseAsk, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ON (c.id) c.id, e.at, e.detail
		FROM cases c JOIN events e ON e.task_id = c.task_id AND e.kind = $2
		AND e.detail->>'case_id' = c.id::text
		WHERE c.repository = $1 AND c.`+cases.CaseLive+` ORDER BY c.id, e.id DESC`, repository, kernel.EventQuestionAsked)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	asks := map[int64]cases.CaseAsk{}
	for rows.Next() {
		var id int64
		var a cases.CaseAsk
		var detail []byte
		if err := rows.Scan(&id, &a.At, &detail); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(detail, &a.Detail); err != nil {
			return nil, err
		}
		asks[id] = a
	}
	return asks, rows.Err()
}
