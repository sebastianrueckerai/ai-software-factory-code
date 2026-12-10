//go:build intake_projectalerts

package intake_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// No row is an open intake; a close holds who closed it and when, and a
// later switch replaces both. Each repository has its own switch, and a
// store that cannot be read is an error, never an open intake.
func TestTheIntakeSwitchIsOpenUntilClosedAndKeepsWhoSetIt(t *testing.T) {
	ctx := context.Background()
	s := pgStore(t, "projectalerts")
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
	if closed, _, ok := state(codeRepo); closed || ok {
		t.Fatalf("another repository: closed %v, row %v; want open, no row", closed, ok)
	}
	if err := s.SetChatIntake(ctx, demoRepo, false, "anna", at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if closed, row, ok := state(demoRepo); closed || !ok || row.Closed || row.By != "anna" || !row.At.Equal(at.Add(time.Hour)) {
		t.Fatalf("reopened: %v, row %+v, %v; want open by anna an hour later", closed, row, ok)
	}

	down := pgStore(t, "projectalerts")
	down.Close()
	if closed, err := down.ChatIntakeClosed(ctx, demoRepo); err == nil || closed {
		t.Fatalf("a store that is down: closed %v, %v; want an error", closed, err)
	}
	if _, ok, err := down.ChatIntake(ctx, demoRepo); err == nil || ok {
		t.Fatalf("a store that is down: row %v, %v; want an error", ok, err)
	}
}
