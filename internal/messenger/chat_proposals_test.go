package messenger_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A proposal is taken once, as its kind, by its member, on its project,
// until it expires: another member's take leaves it, another project's or
// another kind's finds none and leaves it too.
func TestAProposalIsTakenOnceByItsMemberOnItsProject(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat_proposals"), context.Background()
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

// An ask binding is a proposal row of kind ask with the choice whose press runs it and no expiry.
// The thread's live read answers the bindings of its open asks and a purge leaves them. Once a later
// row closes the ask, the binding is dead to the read and the purge deletes it.
func TestAnAskBindingLivesWhileItsAskIsOpen(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat_proposals"), context.Background()
	now := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	put := func(token, choice string) {
		t.Helper()
		if err := s.PutProposal(ctx, factoryd.ChatProposal{Token: token, Kind: "ask", Repository: "sf/code", Login: "anna", Tool: "approve_merge",
			Args: json.RawMessage(`{}`), Description: "Approve the merge of #22", Choice: choice, Conversation: 3}); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(token string) {
		t.Helper()
		if id, err := s.AddChatMessage(ctx, "sf/code", "anna", factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessageAsk,
			Content: "Approve the merge of #22?", Choices: []string{"approve it", "hold"}, Conversation: 3, Proposal: token}); err != nil || id == 0 {
			t.Fatalf("the ask row = %d, %v", id, err)
		}
	}
	live := func(login string, n int64, at time.Time) []string {
		t.Helper()
		binds, err := s.LiveAskBinds(ctx, "sf/code", login, n, at)
		if err != nil {
			t.Fatal(err)
		}
		var tokens []string
		for _, b := range binds {
			tokens = append(tokens, b.Token)
		}
		return tokens
	}
	put("ask-1", "approve it")
	put("ask-2", "merge it")
	ask("ask-1")
	if n, err := s.PurgeProposals(ctx, now.Add(24*time.Hour)); err != nil || n != 0 {
		t.Fatalf("the purge a day later = %d, %v, want nothing purged", n, err)
	}
	binds, err := s.LiveAskBinds(ctx, "sf/code", "anna", 3, now.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(binds) != 1 || binds[0].Token != "ask-1" || binds[0].Tool != "approve_merge" || binds[0].Choice != "approve it" ||
		binds[0].Description != "Approve the merge of #22" {
		t.Fatalf("LiveAskBinds = %+v, want ask-1 alone", binds)
	}
	if got := live("anna", 4, now); got != nil {
		t.Fatalf("another thread's LiveAskBinds = %q", got)
	}
	if got := live("bob", 3, now); got != nil {
		t.Fatalf("another human's thread 3 LiveAskBinds = %q", got)
	}
	rows, err := s.ChatMessages(ctx, "sf/code", "anna", 3, 10)
	if err != nil || len(rows) != 1 || rows[0].Proposal != "ask-1" {
		t.Fatalf("the ask row reads back = %+v, %v", rows, err)
	}
	if p, err := s.ReadProposal(ctx, "ask", "ask-1", "sf/code", "anna", now.Add(24*time.Hour)); err != nil || !p.ExpiresAt.IsZero() || p.Choice != "approve it" {
		t.Fatalf("the read a day later = %+v, %v", p, err)
	}
	p, err := s.TakeProposal(ctx, "ask", "ask-1", "sf/code", "anna", now.Add(24*time.Hour))
	if err != nil || p.Choice != "approve it" || p.Tool != "approve_merge" || !p.ExpiresAt.IsZero() {
		t.Fatalf("the take a day later = %+v, %v", p, err)
	}
	if got := live("anna", 3, now); got != nil {
		t.Fatalf("LiveAskBinds after the take = %q", got)
	}
	if _, err := s.TakeProposal(ctx, "ask", "ask-1", "sf/code", "anna", now); !errors.Is(err, factoryd.ErrUsedProposal) {
		t.Fatalf("a second take of the used binding = %v, want factoryd.ErrUsedProposal", err)
	}
	put("ask-3", "approve it")
	ask("ask-3")
	if got := live("anna", 3, now); !slices.Equal(got, []string{"ask-3"}) {
		t.Fatalf("LiveAskBinds of the later ask = %q, want ask-3", got)
	}
	if _, err := s.AddChatMessage(ctx, "sf/code", "anna", factoryd.ChatMessage{Role: "user", Content: "hold it for now", Conversation: 3}); err != nil {
		t.Fatal(err)
	}
	if got := live("anna", 3, now); got != nil {
		t.Fatalf("LiveAskBinds once the human answered in words = %q, want none", got)
	}
	if n, err := s.PurgeProposals(ctx, now); err != nil || n != 2 {
		t.Fatalf("the purge of the closed asks' bindings = %d, %v, want 2", n, err)
	}
	if _, err := s.ReadProposal(ctx, "ask", "ask-2", "sf/code", "anna", now); err != nil {
		t.Fatalf("the binding no ask row names = %v, want it kept", err)
	}
	if _, err := s.DB().ExecContext(ctx, `INSERT INTO chat_proposals (token, kind, repository, login, tool, args, expires_at, conversation, choice)
		VALUES ('ask-old', 'ask', 'sf/code', 'anna', 'approve_merge', '{}', $1, 3, 'approve it')`, now.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	ask("ask-old")
	if got := live("anna", 3, now.Add(29*time.Minute)); !slices.Equal(got, []string{"ask-old"}) {
		t.Fatalf("LiveAskBinds of the old rule's binding before its expiry = %q, want ask-old", got)
	}
	if got := live("anna", 3, now.Add(31*time.Minute)); got != nil {
		t.Fatalf("LiveAskBinds of the old rule's binding past its expiry = %q, want none", got)
	}
	if err := s.PutProposal(ctx, factoryd.ChatProposal{Token: "ask-dated", Kind: "ask", Repository: "sf/code", Login: "anna", Tool: "approve_merge",
		Args: json.RawMessage(`{}`), ExpiresAt: now.Add(time.Hour), Conversation: 3}); !errors.Is(err, factoryd.ErrProposalExpiry) {
		t.Fatalf("an ask binding with an expiry = %v, want factoryd.ErrProposalExpiry", err)
	}
	for _, kind := range []string{"proposal", "undo"} {
		if err := s.PutProposal(ctx, factoryd.ChatProposal{Token: kind + "-undated", Kind: kind, Repository: "sf/code", Login: "anna", Tool: "approve_merge",
			Args: json.RawMessage(`{}`), Conversation: 3}); !errors.Is(err, factoryd.ErrProposalExpiry) {
			t.Fatalf("a %s without an expiry = %v, want factoryd.ErrProposalExpiry", kind, err)
		}
	}
}

// The purge deletes the rows expired before its time, used or not, but a
// used proposal, which stays so the conversation reads it used; it keeps
// the rows not yet expired.
func TestThePurgeDeletesExpiredRowsAndKeepsUsedProposals(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat_proposals"), context.Background()
	now := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	for _, p := range []struct {
		token, kind string
		expires     time.Time
	}{
		{"old-1", "proposal", now.Add(-10 * time.Minute)}, {"old-2", "proposal", now.Add(-time.Second)},
		{"used", "proposal", now.Add(20 * time.Minute)}, {"open", "proposal", now.Add(20 * time.Minute)},
		{"used-old", "proposal", now.Add(-time.Second)}, {"undo-old", "undo", now.Add(-time.Second)},
	} {
		if err := s.PutProposal(ctx, factoryd.ChatProposal{Token: p.token, Kind: p.kind, Repository: "sf/code", Login: "anna", Tool: "new_card",
			Args: json.RawMessage(`{}`), ExpiresAt: p.expires}); err != nil {
			t.Fatal(err)
		}
	}
	for _, take := range []struct {
		kind, token string
		at          time.Time
	}{{"proposal", "used", now.Add(-5 * time.Minute)}, {"proposal", "used-old", now.Add(-10 * time.Minute)}, {"undo", "undo-old", now.Add(-10 * time.Minute)}} {
		if _, err := s.TakeProposal(ctx, take.kind, take.token, "sf/code", "anna", take.at); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.PurgeProposals(ctx, now)
	if err != nil || n != 3 {
		t.Fatalf("purged %d, %v, want 3", n, err)
	}
	var left []string
	rows, err := s.DB().QueryContext(ctx, `SELECT token FROM chat_proposals ORDER BY token`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var token string
		if err := rows.Scan(&token); err != nil {
			t.Fatal(err)
		}
		left = append(left, token)
	}
	if want := []string{"open", "used", "used-old"}; !slices.Equal(left, want) {
		t.Fatalf("rows left = %q, want %q", left, want)
	}
}

// ProposalStates answers each token's state in the order asked: pending, used or expired. A token
// with no proposal row of the human on the project counts as expired. A pool capture's row carries
// its safe preview with its state, and a capture that previews no whole cents carries none.
func TestProposalStatesAnswerPendingUsedOrExpired(t *testing.T) {
	s, ctx := chatStoreOf(t, "chat_proposals"), context.Background()
	now := time.Date(2026, 10, 11, 9, 0, 0, 0, time.UTC)
	set := &factoryd.PoolCapture{Action: "set", Reason: "the findings cost money", Source: "blob-set", From: 800, EUR: 10}
	top := &factoryd.PoolCapture{Action: "top_up", Reason: "a second finding", Source: "blob-top", From: 1000, EUR: 5}
	for _, p := range []factoryd.ChatProposal{
		{Token: "pending", Kind: "proposal", Login: "anna", ExpiresAt: now, Pool: set},
		{Token: "used", Kind: "proposal", Login: "anna", ExpiresAt: now.Add(30 * time.Minute), Pool: top},
		{Token: "expired", Kind: "proposal", Login: "anna", ExpiresAt: now.Add(-time.Second), Pool: top},
		{Token: "bobs", Kind: "proposal", Login: "bob", ExpiresAt: now.Add(30 * time.Minute), Pool: set},
		{Token: "undo", Kind: "undo", Login: "anna", ExpiresAt: now.Add(30 * time.Minute)},
		{Token: "subcent", Kind: "proposal", Login: "anna", ExpiresAt: now.Add(30 * time.Minute),
			Pool: &factoryd.PoolCapture{Action: "top_up", Reason: "no whole cents", Source: "blob", From: 1000, EUR: 0.005}},
	} {
		p.Repository, p.Tool, p.Args = "sf/code", "set_pool", json.RawMessage(`{}`)
		if err := s.PutProposal(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.TakeProposal(ctx, "proposal", "used", "sf/code", "anna", now); err != nil {
		t.Fatal(err)
	}
	states, err := s.ProposalStates(ctx, "sf/code", "anna", []string{"pending", "used", "expired", "missing", "bobs", "undo", "subcent"}, now)
	want := []factoryd.ProposalState{
		{Token: "pending", State: "pending", Pool: &factoryd.PoolPreview{Action: "set", EUR: 10, FromEUR: 8, ToEUR: 10, Reason: "the findings cost money"}},
		{Token: "used", State: "used", Pool: &factoryd.PoolPreview{Action: "top_up", EUR: 5, FromEUR: 10, ToEUR: 15, Reason: "a second finding"}},
		{Token: "expired", State: "expired", Pool: &factoryd.PoolPreview{Action: "top_up", EUR: 5, FromEUR: 10, ToEUR: 15, Reason: "a second finding"}},
		{Token: "missing", State: "expired"},
		{Token: "bobs", State: "expired"},
		{Token: "undo", State: "expired"},
		{Token: "subcent", State: "pending"},
	}
	if err != nil || !reflect.DeepEqual(states, want) {
		t.Fatalf("states = %+v, %v, want %+v", states, err, want)
	}
	if states, err := s.ProposalStates(ctx, "sf/code", "anna", nil, now); err != nil || len(states) != 0 {
		t.Fatalf("states of no token = %+v, %v, want none", states, err)
	}
	// the projection is safe in serialization too: the state carries the
	// preview's five display fields and never the capture's source
	b, err := json.Marshal(want[0])
	if err != nil || string(b) != `{"token":"pending","state":"pending","pool":{"action":"set","eur":10,"from_eur":8,"to_eur":10,"reason":"the findings cost money"}}` {
		t.Fatalf("the pending state's JSON = %s, %v", b, err)
	}
	b, err = json.Marshal(want[3])
	if err != nil || string(b) != `{"token":"missing","state":"expired"}` {
		t.Fatalf("a state without a capture's JSON = %s, %v", b, err)
	}
}
