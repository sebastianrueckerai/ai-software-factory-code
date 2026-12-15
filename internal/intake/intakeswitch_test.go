package intake_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
)

// No row is an open intake; a close holds who closed it and when, and a
// later switch replaces both.
func TestTheIntakeSwitchIsOpenUntilClosedAndKeepsWhoSetIt(t *testing.T) {
	ctx := context.Background()
	s := factorydtest.Store(t, "intake")
	state := func(repo string) (bool, factoryd.IntakeRow, bool) {
		t.Helper()
		closed, err := s.ChatIntakeClosed(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		row, ok, err := s.ChatIntake(ctx, repo)
		if err != nil {
			t.Fatal(err)
		}
		return closed, row, ok
	}
	if closed, row, ok := state(demoRepo); closed || ok || row != (factoryd.IntakeRow{}) {
		t.Fatalf("no row: closed %v, row %+v, %v; want open, no row", closed, row, ok)
	}
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	if err := s.SetChatIntake(ctx, demoRepo, true, "sebastian", at); err != nil {
		t.Fatal(err)
	}
	if closed, row, ok := state(demoRepo); !closed || !ok || !row.Closed || row.By != "sebastian" || !row.At.Equal(at) {
		t.Fatalf("closed: %v, row %+v, %v; want closed by sebastian at %v", closed, row, ok, at)
	}
	if err := s.SetChatIntake(ctx, demoRepo, false, "anna", at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if closed, row, ok := state(demoRepo); closed || !ok || row.Closed || row.By != "anna" || !row.At.Equal(at.Add(time.Hour)) {
		t.Fatalf("reopened: %v, row %+v, %v; want open by anna an hour later", closed, row, ok)
	}
}
