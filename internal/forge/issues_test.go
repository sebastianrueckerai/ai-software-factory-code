package forge_test

import (
	"context"
	"net/http"
	"testing"
)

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
