package forge_test

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

// serveDiff answers the diff of pull request 7 of sf/repo with the body
// its setter last set.
func serveDiff(f *forgetest.Forgejo, body string) (set func(string)) {
	var mu sync.Mutex
	f.Handle("GET /api/v1/repos/sf/repo/pulls/7.diff", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = w.Write([]byte(body))
	})
	return func(b string) { mu.Lock(); body = b; mu.Unlock() }
}

// A diff longer than max is cut at max with a note of what was cut; one
// that fits is whole.
func TestPullRequestDiffIsCutAtMax(t *testing.T) {
	ctx := context.Background()
	f, c := newForge(t)
	serveDiff(f, "0123456789")
	for _, tc := range []struct {
		max  int
		want string
	}{
		{20, "0123456789"},
		{10, "0123456789"},
		{4, "0123\n… (diff cut at 4 of 10 bytes)"},
		{0, "\n… (diff cut at 0 of 10 bytes)"},
	} {
		got, err := c.PullRequestDiff(ctx, "sf", "repo", 7, tc.max)
		if err != nil || got != tc.want {
			t.Errorf("max %d: %q, %v; want %q", tc.max, got, err, tc.want)
		}
	}
}
