package factoryd

import (
	"context"
	"testing"
)

// pgSessionStore is pgBriefStore with no sessions and no stored texts.
func pgSessionStore(t *testing.T) *PGStore {
	t.Helper()
	s := pgBriefStore(t)
	if _, err := s.db.ExecContext(context.Background(), `TRUNCATE sessions, session_briefs`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return s
}
