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

// openStore is a PGStore on this package's one database.
func openStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	s, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, "chain"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// pgStore is openStore with the cards, chain rows, alerts, CI runs and
// events emptied.
func pgStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	s := openStore(t)
	if _, err := s.DB().ExecContext(context.Background(), `TRUNCATE tasks, chain_runs, alerts, ci_runs, plan_revisions, intake_events, events CASCADE`); err != nil {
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
