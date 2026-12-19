package codehealth_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

func store(t *testing.T) (*codehealth.Store, *sql.DB) {
	t.Helper()
	_, db := schematest.Empty(t, "codehealth")
	return codehealth.NewStore(db), db
}

func TestLastCommitIsTheNewestCommittedAndEmptyWithoutRows(t *testing.T) {
	s, _ := store(t)
	ctx := context.Background()
	if c, err := s.LastCommit(ctx, "sf/code"); err != nil || c != "" {
		t.Fatalf("empty: %q, %v", c, err)
	}
	if _, err := s.AddChanges(ctx, "sf/code", []codehealth.Change{
		{Commit: "old", CommittedAt: day(1), Path: "a"}, {Commit: "new", CommittedAt: day(3), Path: "a"}, {Commit: "mid", CommittedAt: day(2), Path: "a"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddChanges(ctx, "sf/other", []codehealth.Change{{Commit: "other", CommittedAt: day(9), Path: "a"}}); err != nil {
		t.Fatal(err)
	}
	if c, err := s.LastCommit(ctx, "sf/code"); err != nil || c != "new" {
		t.Fatalf("got %q, %v, want new", c, err)
	}
}

// The second call repeats one change and adds one: 3 rows after the first call (2 inserted),
// then 1 inserted, 3 rows in all, and the rename keeps its previous path while a plain change has none.
func TestAddChangesCountsInsertedRowsAndKeepsExistingOnes(t *testing.T) {
	s, db := store(t)
	ctx := context.Background()
	first := []codehealth.Change{
		{Commit: "c1", CommittedAt: day(1), Path: "a.go", Added: 5, Deleted: 1},
		{Commit: "c1", CommittedAt: day(1), Path: "b.go", PreviousPath: "old.go", Added: 2},
	}
	if n, err := s.AddChanges(ctx, "sf/code", first); err != nil || n != 2 {
		t.Fatalf("first: %d, %v", n, err)
	}
	again := []codehealth.Change{first[0], {Commit: "c2", CommittedAt: day(2), Path: "a.go", Added: 9, Deleted: 9}}
	if n, err := s.AddChanges(ctx, "sf/code", again); err != nil || n != 1 {
		t.Fatalf("second: %d, %v, want 1", n, err)
	}
	if n, err := s.AddChanges(ctx, "sf/code", nil); err != nil || n != 0 {
		t.Fatalf("none: %d, %v", n, err)
	}
	var rows, renamed, plain int
	err := db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE previous_path = 'old.go'), count(*) FILTER (WHERE previous_path IS NULL)
		FROM code_changes WHERE repository = 'sf/code'`).Scan(&rows, &renamed, &plain)
	if err != nil || rows != 3 || renamed != 1 || plain != 2 {
		t.Fatalf("rows %d renamed %d plain %d, %v", rows, renamed, plain, err)
	}
}

// Postgres refuses a NUL byte in text, so the second row fails and the first must not stay.
func TestAddChangesStoresNothingWhenARowFails(t *testing.T) {
	s, _ := store(t)
	ctx := context.Background()
	_, err := s.AddChanges(ctx, "sf/code", []codehealth.Change{
		{Commit: "c1", CommittedAt: day(1), Path: "a.go"}, {Commit: "c1", CommittedAt: day(1), Path: "bad\x00"},
	})
	if err == nil {
		t.Fatal("no error")
	}
	if c, _ := s.LastCommit(ctx, "sf/code"); c != "" {
		t.Fatalf("row stayed: %q", c)
	}
}

// Numbers of commit c1 are replaced as a set; those of c2 and of another repository stay.
func TestAddNumbersReplacesTheNumbersOfTheCommit(t *testing.T) {
	s, db := store(t)
	ctx := context.Background()
	at := day(4)
	put := func(repo, commit string, ns ...codehealth.Number) {
		t.Helper()
		if err := s.AddNumbers(ctx, repo, commit, at, ns); err != nil {
			t.Fatal(err)
		}
	}
	put("sf/code", "c1", codehealth.Number{Metric: "loc", Path: "a.go", Value: 10, Unit: "lines", Better: "lower"}, codehealth.Number{Metric: "cov", Path: "a.go", Value: 1})
	put("sf/code", "c2", codehealth.Number{Metric: "loc", Path: "a.go", Value: 99})
	put("sf/other", "c1", codehealth.Number{Metric: "loc", Path: "a.go", Value: 77})
	put("sf/code", "c1", codehealth.Number{Metric: "loc", Path: "a.go", Value: 12, Better: "higher"})
	rows, err := db.QueryContext(ctx, `SELECT repository, commit, metric, value, unit, better, measured_at FROM code_numbers ORDER BY 1, 2, 3`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type row struct {
		repo, commit, metric string
		value                float64
		unit, better         string
	}
	var got []row
	for rows.Next() {
		var r row
		var m time.Time
		if err := rows.Scan(&r.repo, &r.commit, &r.metric, &r.value, &r.unit, &r.better, &m); err != nil {
			t.Fatal(err)
		}
		if !m.Equal(at) {
			t.Errorf("measured_at %v, want %v", m, at)
		}
		got = append(got, r)
	}
	want := []row{{"sf/code", "c1", "loc", 12, "", "higher"}, {"sf/code", "c2", "loc", 99, "", ""}, {"sf/other", "c1", "loc", 77, "", ""}}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestAddNumbersRefusesABetterOutsideTheSet(t *testing.T) {
	s, _ := store(t)
	ctx := context.Background()
	if err := s.AddNumbers(ctx, "sf/code", "c1", day(1), []codehealth.Number{{Metric: "m", Path: "p", Better: "up"}}); err == nil {
		t.Fatal("no error")
	}
}

func TestLastMeasuredIsTheCommitOfTheNewestMeasurementAndEmptyWithoutRows(t *testing.T) {
	s, _ := store(t)
	ctx := context.Background()
	if c, err := s.LastMeasured(ctx, "sf/code"); err != nil || c != "" {
		t.Fatalf("empty: %q, %v", c, err)
	}
	n := []codehealth.Number{{Metric: "m", Path: "."}}
	for _, m := range []struct {
		repo, commit string
		at           time.Time
	}{{"sf/code", "old", day(1)}, {"sf/code", "new", day(3)}, {"sf/code", "mid", day(2)}, {"sf/other", "other", day(9)}} {
		if err := s.AddNumbers(ctx, m.repo, m.commit, m.at, n); err != nil {
			t.Fatal(err)
		}
	}
	if c, err := s.LastMeasured(ctx, "sf/code"); err != nil || c != "new" {
		t.Fatalf("LastMeasured = %q, %v, want new", c, err)
	}
}

// A finding is new until it is added; seeing it again moves last_seen and
// leaves first_seen.
func TestSeeFindingKnowsOnlyAddedIdentitiesOfTheRepository(t *testing.T) {
	s, db := store(t)
	ctx := context.Background()
	f := codehealth.Finding{Rule: "r", File: "a.go", Identity: "id1"}
	if known, err := s.SeeFinding(ctx, "sf/code", "id1", day(1)); err != nil || known {
		t.Fatalf("before: %v, %v", known, err)
	}
	if err := s.AddFinding(ctx, "sf/code", f, day(1), "t1"); err != nil {
		t.Fatal(err)
	}
	if known, err := s.SeeFinding(ctx, "sf/other", "id1", day(2)); err != nil || known {
		t.Fatalf("other repository: %v, %v", known, err)
	}
	if known, err := s.SeeFinding(ctx, "sf/code", "id1", day(3)); err != nil || !known {
		t.Fatalf("after: %v, %v", known, err)
	}
	var first, last time.Time
	var task string
	if err := db.QueryRowContext(ctx, `SELECT first_seen, last_seen, task_id FROM code_findings`).Scan(&first, &last, &task); err != nil {
		t.Fatal(err)
	}
	if !first.Equal(day(1)) || !last.Equal(day(3)) || task != "t1" {
		t.Errorf("first %v, last %v, task %q", first, last, task)
	}
}
