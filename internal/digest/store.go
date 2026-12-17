package digest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// Store is the card editor's SQL on the engine's store, whose reads and
// writes it holds as well.
type Store struct{ *factoryd.PGStore }

func (s *Store) UneditedCases(ctx context.Context, perRepo int) ([]cases.Case, error) {
	return s.QueryCases(ctx, `SELECT `+factoryd.CasesColumns+` FROM (SELECT *, row_number() OVER (PARTITION BY repository ORDER BY id) AS n
		FROM cases c WHERE status = $1 AND (next_wake_at IS NULL OR next_wake_at <= now())
		AND (edit_error = '' OR edit_error NOT LIKE $2)
		AND (edit IS NULL OR (edit->>'ask_at')::timestamptz IS DISTINCT FROM (SELECT e.at FROM events e
			WHERE e.task_id = c.task_id AND e.kind = $4 AND e.detail->>'case_id' = c.id::text ORDER BY e.id DESC LIMIT 1))) c
		WHERE n <= $3 ORDER BY id`, cases.CaseAtHuman, EditTerminal+"%", perRepo, kernel.EventQuestionAsked)
}

func (s *Store) SetCaseEdit(ctx context.Context, id int64, e cases.CardEdit) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = s.DB().ExecContext(ctx, `UPDATE cases SET edit = $2, edit_error = '' WHERE id = $1`, id, raw)
	return err
}

func (s *Store) SetCaseEditError(ctx context.Context, id int64, e string) error {
	_, err := s.DB().ExecContext(ctx, `UPDATE cases SET edit_error = $2 WHERE id = $1`, id, e)
	return err
}

func (s *Store) CaseAskOf(ctx context.Context, c cases.Case) (cases.CaseAsk, error) {
	var a cases.CaseAsk
	var detail []byte
	err := s.DB().QueryRowContext(ctx, `SELECT e.at, e.detail FROM events e
		WHERE e.task_id = $1 AND e.kind = $2 AND e.detail->>'case_id' = $3 ORDER BY e.id DESC LIMIT 1`,
		c.TaskID, kernel.EventQuestionAsked, strconv.FormatInt(c.ID, 10)).Scan(&a.At, &detail)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return cases.CaseAsk{}, err
	default:
		if err := json.Unmarshal(detail, &a.Detail); err != nil {
			return cases.CaseAsk{}, err
		}
	}
	err = s.DB().QueryRowContext(ctx, `SELECT e.detail FROM events e
		WHERE e.task_id = $1 AND e.kind = $2 AND e.at >= $3 AND e.detail->>'case_id' = $4 ORDER BY e.id DESC LIMIT 1`,
		c.TaskID, kernel.EventAnalysisAttached, c.OpenedAt, strconv.FormatInt(c.ID, 10)).Scan(&detail)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return a, nil
	case err != nil:
		return cases.CaseAsk{}, err
	}
	var analysis map[string]any
	if err := json.Unmarshal(detail, &analysis); err != nil {
		return cases.CaseAsk{}, err
	}
	a.Analysis = factoryd.AnalysisLine(analysis)
	return a, nil
}
