package forge_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func commentBodies(f *forgetest.Forgejo, number int64) []string {
	var out []string
	for _, c := range f.Issue("sf/r", number).Comments {
		out = append(out, c.Body)
	}
	return out
}

func TestCreateIssueCommentReturnsTheIDAndFilesTheBodyAsTheBot(t *testing.T) {
	f, c := issueWithLabels(t)
	ctx := context.Background()
	first, err := c.CreateIssueComment(ctx, "sf", "r", 1, "attempts exhausted")
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.CreateIssueComment(ctx, "sf", "r", 1, "again")
	if err != nil || first == 0 || second == first {
		t.Fatalf("ids = %d, %d, %v; want two distinct non-zero ids", first, second, err)
	}
	got := f.Issue("sf/r", 1).Comments
	if len(got) != 2 || got[0].Body != "attempts exhausted" || got[0].User != f.BotUser || got[0].ID != first {
		t.Errorf("comments = %+v", got)
	}
}

func TestCreateIssueCommentRefusesWhatForgejoRefuses(t *testing.T) {
	_, c := issueWithLabels(t)
	ctx := context.Background()
	if _, err := c.CreateIssueComment(ctx, "sf", "r", 1, ""); err == nil || !strings.Contains(err.Error(), `status 422: {"message":"[Body]: Required"`) {
		t.Errorf("an empty body: %v, want the 422 Body Required", err)
	}
	for _, body := range []string{" ", "\n"} {
		if _, err := c.CreateIssueComment(ctx, "sf", "r", 1, body); err != nil {
			t.Errorf("body %q: %v", body, err)
		}
	}
	if _, err := c.CreateIssueComment(ctx, "sf", "r", 9, "x"); err == nil {
		t.Error("a comment on a missing issue returned no error")
	}
}

func TestCreateIssueCommentRefusesAnAnswerWithoutAnID(t *testing.T) {
	f, c := issueWithLabels(t)
	f.Fail("POST /api/v1/repos/sf/r/issues/1/comments", http.StatusCreated, `[`)
	if _, err := c.CreateIssueComment(context.Background(), "sf", "r", 1, "x"); err == nil || !strings.Contains(err.Error(), "forgejo comment on sf/r#1:") {
		t.Errorf("error = %v", err)
	}
}

// Forgejo answers 200 to a comment edit, also on a closed issue, and the
// comment then holds the new body.
func TestEditIssueCommentChangesTheBodyOfAClosedIssuesComment(t *testing.T) {
	f, c := issueWithLabels(t)
	ctx := context.Background()
	id, err := c.CreateIssueComment(ctx, "sf", "r", 1, "c")
	if err != nil {
		t.Fatal(err)
	}
	f.Close("sf/r", 1, f.BotUser)
	if err := c.EditIssueComment(ctx, "sf", "r", id, "c2"); err != nil {
		t.Fatal(err)
	}
	if got := commentBodies(f, 1); len(got) != 1 || got[0] != "c2" {
		t.Errorf("comments = %q, want [c2]", got)
	}
	if err := c.EditIssueComment(ctx, "sf", "r", id+1000, "x"); err == nil {
		t.Error("edit of a missing comment succeeded")
	}
}

func TestListIssueCommentsIsOneRequestOldestFirstWithAuthors(t *testing.T) {
	f, c := issueWithLabels(t)
	ctx := context.Background()
	for i := range 60 {
		if _, err := c.CreateIssueComment(ctx, "sf", "r", 1, strings.Repeat("c", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	before := len(f.Requests())
	got, err := c.ListIssueComments(ctx, "sf", "r", 1)
	if err != nil || len(got) != 60 {
		t.Fatalf("ListIssueComments = %d comments, %v; want 60", len(got), err)
	}
	if n := len(f.Requests()) - before; n != 1 {
		t.Errorf("%d requests, want 1: Forgejo does not page the list", n)
	}
	if got[0].Body != "c" || got[59].Body != strings.Repeat("c", 60) || got[0].Author != f.BotUser || got[0].User.UserName != f.BotUser {
		t.Errorf("first %+v, last body length %d", got[0], len(got[59].Body))
	}
	if got[0].CreatedAt.IsZero() {
		t.Error("comment carries no time")
	}
}

func TestListIssueCommentsFailures(t *testing.T) {
	f, c := issueWithLabels(t)
	ctx := context.Background()
	if _, err := c.ListIssueComments(ctx, "sf", "r", 9); err == nil {
		t.Error("a missing issue returned no error")
	}
	f.Fail("GET /api/v1/repos/sf/r/issues/1/comments", http.StatusOK, `{"not":"a list"}`)
	if _, err := c.ListIssueComments(ctx, "sf", "r", 1); err == nil || !strings.Contains(err.Error(), "forgejo comments on sf/r#1:") {
		t.Errorf("error = %v", err)
	}
}

func TestCommentOncePostsOnlyWhenTheWordsAreNotThereYet(t *testing.T) {
	f, c := issueWithLabels(t)
	ctx := context.Background()
	for range 3 {
		if err := c.CommentOnce(ctx, "sf", "r", 1, "stuck"); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.CommentOnce(ctx, "sf", "r", 1, "stuck too"); err != nil {
		t.Fatal(err)
	}
	if got := commentBodies(f, 1); len(got) != 2 || got[0] != "stuck" || got[1] != "stuck too" {
		t.Errorf("comments = %q, want stuck once and stuck too once", got)
	}
}

func TestCommentTimesPostsTheTimesthEventAndNeverTwice(t *testing.T) {
	f, c := issueWithLabels(t)
	ctx := context.Background()
	// Each call is one event: the nth call posts when fewer than n are there.
	for call := 1; call <= 4; call++ {
		if err := c.CommentTimes(ctx, "sf", "r", 1, "retry", call); err != nil {
			t.Fatal(err)
		}
		if err := c.CommentTimes(ctx, "sf", "r", 1, "retry", call); err != nil {
			t.Fatal(err)
		}
		if got := len(commentBodies(f, 1)); got != call {
			t.Errorf("after event %d (called twice) %d comments, want %d", call, got, call)
		}
	}
	if err := c.CommentTimes(ctx, "sf", "r", 1, "retry", 0); err != nil || len(commentBodies(f, 1)) != 4 {
		t.Errorf("times 0 posted: %v, %d comments", err, len(commentBodies(f, 1)))
	}
}

func TestCommentTimesReturnsTheReadAndPostErrors(t *testing.T) {
	f, c := issueWithLabels(t)
	ctx := context.Background()
	if err := c.CommentOnce(ctx, "sf", "r", 9, "x"); err == nil {
		t.Error("a missing issue returned no error")
	}
	f.Fail("POST /api/v1/repos/sf/r/issues/1/comments", http.StatusForbidden, `{"message":"no"}`)
	if err := c.CommentOnce(ctx, "sf", "r", 1, "x"); err == nil || !strings.Contains(err.Error(), "status 403") {
		t.Errorf("a refused post: %v", err)
	}
}

func TestIssueAssetsAreTheIssuesOwnNotTheCommentsAndAttachmentReadsThemBack(t *testing.T) {
	f, c := issueWithLabels(t)
	ctx := context.Background()
	is := f.Issue("sf/r", 1)
	f.Edit(func() {
		is.Assets = []forgetest.Asset{{Name: "shot.png", Size: 5, UUID: "u-1"}, {Name: "log.txt", Size: 3, UUID: "u-2"}}
		is.Comments = append(is.Comments, forgetest.Comment{ID: 90, Body: "c", User: "x", Assets: []forgetest.Asset{{Name: "c.png", Size: 1, UUID: "u-3"}}})
	})
	f.AddAttachment("u-1", []byte("PNG!!"))
	got, err := c.IssueAssets(ctx, "sf", "r", 1)
	want := []factoryd.IssueAsset{{Name: "shot.png", Size: 5, UUID: "u-1"}, {Name: "log.txt", Size: 3, UUID: "u-2"}}
	if err != nil || len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("IssueAssets = %+v, %v; want %+v", got, err, want)
	}
	body, err := c.Attachment(ctx, "u-1", 5)
	if err != nil || string(body) != "PNG!!" {
		t.Errorf("Attachment = %q, %v", body, err)
	}
	if _, err := c.Attachment(ctx, "u-1", 4); !errors.Is(err, factoryd.ErrAnswerTooLong) {
		t.Errorf("Attachment over its limit: %v, want ErrAnswerTooLong", err)
	}
	if _, err := c.Attachment(ctx, "gone", 100); !errors.Is(err, kernel.ErrNotFound) {
		t.Errorf("Attachment of an unknown uuid: %v, want not found", err)
	}
	if _, err := c.IssueAssets(ctx, "sf", "r", 9); err == nil {
		t.Error("IssueAssets of a missing issue returned no error")
	}
	f.Fail("GET /api/v1/repos/sf/r/issues/1", http.StatusOK, `[`)
	if _, err := c.IssueAssets(ctx, "sf", "r", 1); err == nil {
		t.Error("IssueAssets accepted a malformed answer")
	}
}

func TestAttachmentEscapesTheUUIDInThePath(t *testing.T) {
	f, c := issueWithLabels(t)
	f.AddAttachment("a b", []byte("x"))
	if body, err := c.Attachment(context.Background(), "a b", 10); err != nil || string(body) != "x" {
		t.Errorf("Attachment = %q, %v", body, err)
	}
	if _, err := c.Attachment(context.Background(), "../api/v1/version", 10); err == nil {
		t.Error("a uuid with a path climbs out of /attachments")
	}
}
