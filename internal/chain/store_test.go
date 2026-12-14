package chain_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

const (
	codeRepo = "sf/code"
	webRepo  = "acme/web"
)

// pgStore is a PGStore on this package's database, its cards, chain rows,
// alerts and CI runs emptied.
func pgStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	s, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, "chainstore"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.DB().ExecContext(context.Background(), `TRUNCATE tasks, chain_runs, alerts, ci_runs CASCADE`); err != nil {
		t.Fatal(err)
	}
	return s
}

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
	rerun      bool
	dismissed  bool
	missing    bool
}

func readRow(t *testing.T, s *factoryd.PGStore, repo string, pr int64) chainRow {
	t.Helper()
	var r chainRow
	var rerun, dismissed sql.NullTime
	err := s.DB().QueryRowContext(context.Background(), `SELECT sha, run_id, run_index, status, updated_at, rerun_at, dismissed_at
		FROM chain_runs WHERE repository = $1 AND pr_number = $2`, repo, pr).
		Scan(&r.sha, &r.run, &r.index, &r.status, &r.updated, &rerun, &dismissed)
	if errors.Is(err, sql.ErrNoRows) {
		return chainRow{missing: true}
	}
	if err != nil {
		t.Fatal(err)
	}
	r.rerun, r.dismissed = rerun.Valid, dismissed.Valid
	return r
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Every read of a closed store answers its error.
func TestAClosedStoreAnswersAnError(t *testing.T) {
	s := pgStore(t)
	must(t, s.Close())
	ctx := context.Background()
	for name, read := range map[string]func() error{
		"ChainCovered":          func() error { _, err := s.ChainCovered(ctx, codeRepo); return err },
		"MergedCardCommits":     func() error { _, err := s.MergedCardCommits(ctx, codeRepo, []string{"a"}); return err },
		"ChainHeldIssues":       func() error { _, err := s.ChainHeldIssues(ctx, codeRepo); return err },
		"UnmappedChainRuns":     func() error { _, err := s.UnmappedChainRuns(ctx); return err },
		"UnsettledChainCommits": func() error { _, err := s.UnsettledChainCommits(ctx, codeRepo, []string{"a"}); return err },
	} {
		if err := read(); err == nil {
			t.Errorf("%s of a closed store succeeded", name)
		}
	}
}
