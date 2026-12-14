package pg

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// pgStore opens the test database name, closed when the test ends, and
// runs reset on it first unless reset is empty.
func pgStore(t *testing.T, name, reset string) *PGStore {
	t.Helper()
	s, err := OpenStore(context.Background(), schematest.DSN(t, name))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	if reset != "" {
		if _, err := s.DB().ExecContext(context.Background(), reset); err != nil {
			t.Fatalf("reset %q: %v", reset, err)
		}
	}
	return s
}

func freezeAskRows(t *testing.T, s *PGStore, id string) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRowContext(context.Background(), `SELECT count(*) FROM events WHERE task_id = $1 AND kind = $2`, id, EventQuestionAsked).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
