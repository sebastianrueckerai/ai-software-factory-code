package messenger_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
)

// A proposal is taken once, as its kind, by its human, on its project,
// until it expires: another human's take leaves it, another project's or
// another kind's finds none and leaves it too.
func TestAProposalIsTakenOnceByItsHumanOnItsProject(t *testing.T) {
	s, ctx := factorydtest.Store(t, "messenger"), context.Background()
	now := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	p := factoryd.ChatProposal{Token: "tok-1", Kind: "proposal", Repository: "sf/code", Login: "anna", Tool: "new_card",
		Args: json.RawMessage(`{"title": "Cache metrics", "track": "direct"}`), Description: "File a card, title Cache metrics, track direct",
		ExpiresAt: now.Add(30 * time.Minute)}
	if err := s.PutProposal(ctx, p); err != nil {
		t.Fatal(err)
	}
	usedAt := func(token string) *time.Time {
		var at *time.Time
		if err := s.DB().QueryRowContext(ctx, `SELECT used_at FROM chat_proposals WHERE token = $1`, token).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	if _, err := s.TakeProposal(ctx, "proposal", "tok-1", "sf/code", "bob", now); !errors.Is(err, factoryd.ErrOthersProposal) {
		t.Fatalf("bob's take = %v, want factoryd.ErrOthersProposal", err)
	}
	if at := usedAt("tok-1"); at != nil {
		t.Fatalf("used_at after bob's take = %v, want NULL", at)
	}
	if _, err := s.TakeProposal(ctx, "proposal", "tok-1", "linkshort/linkshort", "anna", now); !errors.Is(err, factoryd.ErrNoProposal) {
		t.Fatalf("a take on another project = %v, want factoryd.ErrNoProposal", err)
	}
	if _, err := s.TakeProposal(ctx, "undo", "tok-1", "sf/code", "anna", now); !errors.Is(err, factoryd.ErrNoProposal) {
		t.Fatalf("a take as an undo = %v, want factoryd.ErrNoProposal", err)
	}
	if at := usedAt("tok-1"); at != nil {
		t.Fatalf("used_at after the take as an undo = %v, want NULL", at)
	}
	got, err := s.TakeProposal(ctx, "proposal", "tok-1", "sf/code", "anna", now)
	if err != nil {
		t.Fatal(err)
	}
	if !got.ExpiresAt.Equal(p.ExpiresAt) {
		t.Fatalf("expires_at = %v, want %v", got.ExpiresAt, p.ExpiresAt)
	}
	got.ExpiresAt = p.ExpiresAt
	if !reflect.DeepEqual(got, p) {
		t.Fatalf("taken = %+v\nwant    %+v", got, p)
	}
	if at := usedAt("tok-1"); at == nil || !at.Equal(now) {
		t.Fatalf("used_at = %v, want %v", at, now)
	}
	if _, err := s.TakeProposal(ctx, "proposal", "tok-1", "sf/code", "anna", now); !errors.Is(err, factoryd.ErrUsedProposal) {
		t.Fatalf("a second take = %v, want factoryd.ErrUsedProposal", err)
	}
	undo := factoryd.ChatProposal{Token: "tok-2", Kind: "undo", Repository: "sf/code", Login: "anna", Tool: "set_accent",
		Args: json.RawMessage(`{"accent": "blue", "task_id": "t-m"}`), Description: "set_accent", ExpiresAt: now}
	if err := s.PutProposal(ctx, undo); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TakeProposal(ctx, "undo", "tok-2", "sf/code", "anna", now.Add(time.Second)); !errors.Is(err, factoryd.ErrNoProposal) {
		t.Fatalf("a take a second after expiry = %v, want factoryd.ErrNoProposal", err)
	}
}
