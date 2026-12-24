package chain_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const (
	codeRepo = "sf/code"
	webRepo  = "acme/web"
)

// merged files a merged card of repo with pull request pr and issue.
func merged(t *testing.T, s *factoryd.PGStore, id, repo string, pr, issue int64) {
	t.Helper()
	now := time.Now()
	file(t, s, kernel.Task{ID: id, Kind: "agent", Track: "direct", BudgetEUR: 1, Status: "merged", FinishedAt: &now,
		Repository: repo, PRNumber: pr, IssueNumber: issue})
}

func file(t *testing.T, s *factoryd.PGStore, tk kernel.Task) {
	t.Helper()
	if err := s.CreateTask(context.Background(), tk); err != nil {
		t.Fatalf("CreateTask %s: %v", tk.ID, err)
	}
}

// chainRow is one chain_runs row as the table holds it.
type chainRow struct {
	sha        string
	run, index int64
	status     string
	updated    time.Time
	dismissed  bool
	missing    bool
}

func readRow(t *testing.T, s *factoryd.PGStore, repo string, pr int64) chainRow {
	t.Helper()
	var r chainRow
	var dismissed sql.NullTime
	err := s.DB().QueryRowContext(context.Background(), `SELECT sha, run_id, run_index, status, updated_at, dismissed_at
		FROM chain_runs WHERE repository = $1 AND pr_number = $2`, repo, pr).
		Scan(&r.sha, &r.run, &r.index, &r.status, &r.updated, &dismissed)
	if errors.Is(err, sql.ErrNoRows) {
		return chainRow{missing: true}
	}
	if err != nil {
		t.Fatal(err)
	}
	r.dismissed = dismissed.Valid
	return r
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
