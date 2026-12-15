package intake_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// An issue factory-chat filed takes its card's author from the console's
// card_filed row. Until that row exists the issue is no card; the next
// delivery after it files the card.
func TestAChatFilingTakesItsAuthorFromTheConsolesRow(t *testing.T) {
	r := newRig(t, "issues")
	ctx := context.Background()
	n := r.fj.AddIssue(codeRepo, kernel.ChatUser, "Bump the dep", "Bump it.", "agent").Number
	p := issuePayload("opened", n, kernel.ChatUser, "Bump the dep", "Bump it.", "agent")
	if rr := r.post("issues", p); rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body)
	}
	if c := issuesTaskCount(r); c != 0 {
		t.Fatalf("%d cards before the console's row, want none", c)
	}
	if _, err := r.pg.Record(ctx, kernel.Event{Repository: codeRepo, IssueNumber: n, Kind: kernel.EventCardFiled,
		Actor: writer, Via: kernel.ViaChat}); err != nil {
		t.Fatal(err)
	}
	if rr := r.post("issues", p); rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body)
	}
	got, ok, err := r.pg.TaskByIssue(ctx, codeRepo, n)
	if err != nil || !ok || got.Author != writer || !got.AuthorWriter || !got.ChatFiled || issuesTaskCount(r) != 1 {
		t.Fatalf("card %+v (%v, %v), %d cards; want one card authored by %s, a writer, filed by the chat", got, ok, err, issuesTaskCount(r), writer)
	}
}
