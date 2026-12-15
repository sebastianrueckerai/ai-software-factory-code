package forge_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
)

func issueForge(t *testing.T) (*forge.Forgejo, func(number int64) (title, body, state string)) {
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
