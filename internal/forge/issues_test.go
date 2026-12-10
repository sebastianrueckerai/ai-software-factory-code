package forge_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func issueForge(t *testing.T) (*factoryd.Forgejo, func(number int64) (title, body, state string)) {
	t.Helper()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"README.md": "r"})
	return c, func(number int64) (string, string, string) {
		is := f.Issue("sf/r", number)
		return is.Title, is.Body, is.State
	}
}

func TestCreateIssueReturnsTheNumberAndTheLinkFilesTheTitleAndBody(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"README.md": "r"})
	ref, err := c.CreateIssue(context.Background(), "sf", "r", "first", "the body")
	if err != nil {
		t.Fatal(err)
	}
	if ref.Number != 1 || ref.URL != f.URL+"/sf/r/issues/1" {
		t.Errorf("ref = %+v, want number 1 and url %s/sf/r/issues/1", ref, f.URL)
	}
	is := f.Issue("sf/r", 1)
	if is.Title != "first" || is.Body != "the body" || is.User != f.BotUser || is.State != "open" {
		t.Errorf("filed issue = %+v", is)
	}
	ref, err = c.CreateIssue(context.Background(), "sf", "r", "second", "")
	if err != nil || ref.Number != 2 {
		t.Errorf("second ref = %+v, %v; want number 2", ref, err)
	}
}

func TestCreateIssueNamesTheRepositoryWhenForgejoRefuses(t *testing.T) {
	_, c := newForge(t)
	_, err := c.CreateIssue(context.Background(), "sf", "missing", "t", "b")
	if err == nil || !strings.Contains(err.Error(), "POST /api/v1/repos/sf/missing/issues") {
		t.Errorf("error = %v, want one naming the POST path", err)
	}
}

func TestCreateIssueRefusesAnAnswerThatIsNotAnIssue(t *testing.T) {
	for _, tc := range []struct{ name, answer, want string }{
		{"not json", `<html>`, "forgejo create issue sf/r:"},
		{"no number", `{"html_url":"u"}`, "forgejo create issue sf/r: response carries no issue number"},
		{"zero number", `{"number":0}`, "response carries no issue number"},
	} {
		f, c := newForge(t)
		newRepo(t, f, "sf/r", nil)
		f.Fail("POST /api/v1/repos/sf/r/issues", http.StatusCreated, tc.answer)
		if _, err := c.CreateIssue(context.Background(), "sf", "r", "t", "b"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want it to contain %q", tc.name, err, tc.want)
		}
	}
}

func TestEditIssueSetsTitleAndBodyEvenOnAClosedIssue(t *testing.T) {
	c, issue := issueForge(t)
	ctx := context.Background()
	if _, err := c.CreateIssue(ctx, "sf", "r", "old", "old body"); err != nil {
		t.Fatal(err)
	}
	if err := c.CloseIssue(ctx, "sf", "r", 1); err != nil {
		t.Fatal(err)
	}
	if err := c.EditIssue(ctx, "sf", "r", 1, "new", "new body"); err != nil {
		t.Fatal(err)
	}
	if title, body, state := issue(1); title != "new" || body != "new body" || state != "closed" {
		t.Errorf("issue = %q %q %q, want new / new body / closed", title, body, state)
	}
	if err := c.CloseIssue(ctx, "sf", "r", 1); err != nil {
		t.Errorf("closing a closed issue: %v", err)
	}
}

func TestCloseAndReopenIssueMoveTheStateAndTheCloser(t *testing.T) {
	c, issue := issueForge(t)
	ctx := context.Background()
	if _, err := c.CreateIssue(ctx, "sf", "r", "t", "b"); err != nil {
		t.Fatal(err)
	}
	if closed, err := c.IssueClosed(ctx, "sf", "r", 1); err != nil || closed {
		t.Fatalf("new issue closed = %v, %v", closed, err)
	}
	if closer, at, err := c.IssueClosedBy(ctx, "sf", "r", 1); err != nil || closer != "" || !at.IsZero() {
		t.Errorf("open issue closed by %q at %v, %v; want nobody", closer, at, err)
	}
	if err := c.CloseIssue(ctx, "sf", "r", 1); err != nil {
		t.Fatal(err)
	}
	if _, _, state := issue(1); state != "closed" {
		t.Errorf("state after close = %q", state)
	}
	if closed, err := c.IssueClosed(ctx, "sf", "r", 1); err != nil || !closed {
		t.Errorf("closed = %v, %v; want true", closed, err)
	}
	closer, at, err := c.IssueClosedBy(ctx, "sf", "r", 1)
	if err != nil || closer != c.BotUser || at.IsZero() {
		t.Errorf("closed by %q at %v, %v; want the bot and a time", closer, at, err)
	}
	if err := c.ReopenIssue(ctx, "sf", "r", 1); err != nil {
		t.Fatal(err)
	}
	if _, _, state := issue(1); state != "open" {
		t.Errorf("state after reopen = %q", state)
	}
	if closer, _, err := c.IssueClosedBy(ctx, "sf", "r", 1); err != nil || closer != "" {
		t.Errorf("reopened issue closed by %q, %v; want nobody", closer, err)
	}
}

func TestIssueClosedByNamesTheLastCloser(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	f.AddUser("rita", "pw")
	f.AddIssue("sf/r", "rita", "t", "b")
	f.Close("sf/r", 1, "rita")
	ctx := context.Background()
	if err := c.ReopenIssue(ctx, "sf", "r", 1); err != nil {
		t.Fatal(err)
	}
	if err := c.CloseIssue(ctx, "sf", "r", 1); err != nil {
		t.Fatal(err)
	}
	closer, _, err := c.IssueClosedBy(ctx, "sf", "r", 1)
	if err != nil || closer != c.BotUser {
		t.Errorf("closed by %q, %v; want the bot, who closed it last", closer, err)
	}
}

func TestIssueClosedByRefusesAClosedIssueWithoutACloseEvent(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	f.AddIssue("sf/r", f.BotUser, "t", "b")
	is := f.Issue("sf/r", 1)
	f.Edit(func() { is.State = "closed" })
	_, _, err := c.IssueClosedBy(context.Background(), "sf", "r", 1)
	if err == nil || !strings.Contains(err.Error(), "forgejo issue sf/r#1: closed with no close event on its timeline") {
		t.Errorf("error = %v", err)
	}
}

func TestIssueClosedByReportsTheTimeOfTheCloseEvent(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	f.AddIssue("sf/r", f.BotUser, "t", "b")
	f.Close("sf/r", 1, "rita")
	closer, at, err := c.IssueClosedBy(context.Background(), "sf", "r", 1)
	if err != nil || closer != "rita" {
		t.Fatalf("closed by %q, %v", closer, err)
	}
	if want := f.Issue("sf/r", 1).ClosedAt; !at.Equal(want) || at.IsZero() {
		t.Errorf("closed at %v, want the fake's ClosedAt %v", at, want)
	}
}

func TestIssueAndIssueClosedRefuseAnIssueThatIsNotThere(t *testing.T) {
	c, _ := issueForge(t)
	ctx := context.Background()
	if _, err := c.IssueClosed(ctx, "sf", "r", 9); err == nil || !strings.Contains(err.Error(), "GET /api/v1/repos/sf/r/issues/9") {
		t.Errorf("IssueClosed error = %v", err)
	}
	if _, _, err := c.IssueClosedBy(ctx, "sf", "r", 9); err == nil {
		t.Error("IssueClosedBy of a missing issue returned no error")
	}
	_, _, ok, err := c.Issue(ctx, "sf", "r", 9)
	if err != nil || ok {
		t.Errorf("Issue of a missing issue: ok = %v, err = %v; want ok false and no error", ok, err)
	}
}

func TestIssueReadsTitleAndState(t *testing.T) {
	c, _ := issueForge(t)
	ctx := context.Background()
	if _, err := c.CreateIssue(ctx, "sf", "r", "the title", "b"); err != nil {
		t.Fatal(err)
	}
	title, state, ok, err := c.Issue(ctx, "sf", "r", 1)
	if err != nil || !ok || title != "the title" || state != "open" {
		t.Errorf("Issue = %q %q %v %v", title, state, ok, err)
	}
	if err := c.CloseIssue(ctx, "sf", "r", 1); err != nil {
		t.Fatal(err)
	}
	if _, state, _, _ := c.Issue(ctx, "sf", "r", 1); state != "closed" {
		t.Errorf("state = %q, want closed", state)
	}
}

func TestIssueRefusesAMalformedAnswer(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	f.Fail("GET /api/v1/repos/sf/r/issues/1", http.StatusOK, `[`)
	ctx := context.Background()
	if _, _, _, err := c.Issue(ctx, "sf", "r", 1); err == nil {
		t.Error("Issue accepted a malformed answer")
	}
	if _, err := c.IssueClosed(ctx, "sf", "r", 1); err == nil {
		t.Error("IssueClosed accepted a malformed answer")
	}
}

func TestIssueListsKeepTheirScopeAndPage(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", map[string]string{"README.md": "r"})
	f.AddUser("rita", "pw")
	f.AddIssue("sf/r", f.BotUser, "bot open", "b")
	f.AddIssue("sf/r", "rita", "rita open", "b")
	f.AddIssue("sf/r", f.BotUser, "bot closed", "b")
	f.Close("sf/r", 3, f.BotUser)
	f.Commit("sf/r", "x", "work", map[string]string{"x": "1"})
	f.AddPull("sf/r", "sf/r", "x", "main", f.BotUser, "a pull")
	ctx := context.Background()

	open, err := c.OpenIssues(ctx, "sf", "r")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(open); got != 2 {
		t.Errorf("OpenIssues = %d issues, want 2 (the pull request and the closed issue left out)", got)
	}
	all, err := c.Issues(ctx, "sf", "r")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(all); got != 3 {
		t.Errorf("Issues = %d, want 3 (open and closed, no pull request)", got)
	}
	found, more, err := c.SearchOpenIssues(ctx, "sf", "r", "open")
	if err != nil || more {
		t.Fatalf("SearchOpenIssues = %v, more %v, %v", found, more, err)
	}
	if len(found) != 1 {
		t.Errorf("SearchOpenIssues found %d issues, want 1 (the bot's open one; rita's is another's)", len(found))
	}
}

func TestSearchOpenIssuesStopsAfterTwoPagesAndSaysThereIsMore(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	f.MaxItems = 2
	for range 5 {
		f.AddIssue("sf/r", f.BotUser, "dup", "b")
	}
	f.MaxItems = 2
	found, more, err := c.SearchOpenIssues(context.Background(), "sf", "r", "dup")
	if err != nil {
		t.Fatal(err)
	}
	if !more || len(found) != 4 {
		t.Errorf("found %d, more %v; want 4 and more (2 pages of 2 out of 5)", len(found), more)
	}
	f.MaxItems = 50
	found, more, err = c.SearchOpenIssues(context.Background(), "sf", "r", "dup")
	if err != nil || more || len(found) != 5 {
		t.Errorf("found %d, more %v, %v; want all 5 and no more", len(found), more, err)
	}
}

func TestIssuesPageThroughEveryPage(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	for range 120 {
		f.AddIssue("sf/r", f.BotUser, "i", "b")
	}
	all, err := c.Issues(context.Background(), "sf", "r")
	if err != nil || len(all) != 120 {
		t.Errorf("Issues = %d, %v; want 120 over three pages of 50", len(all), err)
	}
	lists := 0
	for _, r := range f.Requests() {
		if r.Method == http.MethodGet && r.Path == "/api/v1/repos/sf/r/issues" {
			lists++
		}
	}
	if lists != 4 {
		t.Errorf("%d list calls, want 4 (three pages, then the empty one that ends the list)", lists)
	}
}

func TestListFailureIsReturned(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	f.Fail("GET /api/v1/repos/sf/r/issues", http.StatusInternalServerError, `{"message":"boom"}`)
	ctx := context.Background()
	if _, err := c.OpenIssues(ctx, "sf", "r"); err == nil || !strings.Contains(err.Error(), "status 500") {
		t.Errorf("OpenIssues error = %v", err)
	}
	if _, err := c.Issues(ctx, "sf", "r"); err == nil {
		t.Error("Issues returned no error")
	}
	if _, _, err := c.SearchOpenIssues(ctx, "sf", "r", "q"); err == nil {
		t.Error("SearchOpenIssues returned no error")
	}
}

func TestIssueReturnsAServerErrorAndKeepsNotFoundApart(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	f.Fail("GET /api/v1/repos/sf/r/issues/1", http.StatusInternalServerError, `{"message":"boom"}`)
	_, _, ok, err := c.Issue(context.Background(), "sf", "r", 1)
	if ok || err == nil || !strings.Contains(err.Error(), "status 500") {
		t.Errorf("ok = %v, err = %v; want a 500 error", ok, err)
	}
}

func TestIssueClosedByReturnsATimelineFailure(t *testing.T) {
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	f.AddIssue("sf/r", f.BotUser, "t", "b")
	f.Close("sf/r", 1, f.BotUser)
	f.Fail("GET /api/v1/repos/sf/r/issues/1/timeline", http.StatusInternalServerError, `{"message":"boom"}`)
	closer, _, err := c.IssueClosedBy(context.Background(), "sf", "r", 1)
	if err == nil || closer != "" || !strings.Contains(err.Error(), "status 500") {
		t.Errorf("closer = %q, err = %v", closer, err)
	}
}
